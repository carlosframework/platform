package edge

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
)

// The pure half of the asset cache's fill: whether a response may be stored,
// when it expires, whether its trailers veto it, and which of its headers are
// kept with the entry. Nothing here touches a store, a clock or a request, so
// the home's fill, a far edge's fill and the header-time storability test the
// home answers with (X-Carlos-Asset-Expires) all ask the same questions of the
// same code.

const (
	// maxAssetLifetime is the longest an entry may live whatever the app says.
	// There is no shorter clamp: a declared prefix plus an explicit lifetime is
	// the app saying the bytes hold.
	maxAssetLifetime = 365 * 24 * time.Hour

	// maxAssetAge bounds an Age header before it is added to anything, so a
	// hostile or absurd value cannot overflow a Duration.
	maxAssetAge = 10 * 365 * 24 * time.Hour
)

// assetVerdict is assetAdmit's answer. When Store is false, Reason names the
// first rule that refused and the other fields are zero. When Store is true,
// Reason is empty, Lifetime is the capped lifetime the app declared, Expires
// is the entry's absolute expiry and Gzip says whether a gzip copy should be
// made at fill.
type assetVerdict struct {
	Store    bool
	Reason   string
	Expires  time.Time
	Lifetime time.Duration
	Gzip     bool
}

func assetRefuse(reason string) assetVerdict { return assetVerdict{Reason: reason} }

// assetAdmit applies the header-time storage rules (spec 5.3), in order, to a
// response that has just arrived. requestTime is when the request left,
// responseTime when the response headers arrived, declared whether the build
// that answered declared the prefix. A refused response is still served; the
// verdict only says it is not kept.
//
// The body-time rules (a short body, a body past the cap while streaming, a
// failed reservation, a trailer carrying Set-Cookie) are the caller's.
func assetAdmit(status int, h http.Header, requestTime, responseTime time.Time, declared bool) assetVerdict {
	if status != http.StatusOK {
		return assetRefuse("status")
	}
	if len(h.Values("Set-Cookie")) > 0 {
		return assetRefuse("set-cookie")
	}

	cc := joinHeader(h, "Cache-Control")
	if strings.TrimSpace(cc) == "" {
		return assetRefuse("no-cache-control")
	}
	for _, d := range []string{"private", "no-store", "no-cache"} {
		if hasCCDirective(cc, d) {
			return assetRefuse("cache-control")
		}
	}
	lifetime, ok := parseMaxAge(cc)
	if !ok || lifetime <= 0 {
		return assetRefuse("no-lifetime")
	}
	if lifetime > maxAssetLifetime {
		lifetime = maxAssetLifetime
	}

	if !assetVaryOK(h) {
		return assetRefuse("vary")
	}
	for _, v := range h.Values("Content-Encoding") {
		for _, tok := range strings.Split(v, ",") {
			if tok = strings.TrimSpace(tok); tok != "" && !strings.EqualFold(tok, "identity") {
				return assetRefuse("content-encoding")
			}
		}
	}

	mt, _, _ := strings.Cut(h.Get("Content-Type"), ";")
	mt = strings.ToLower(strings.TrimSpace(mt))
	if mt == "" {
		return assetRefuse("content-type")
	}
	if mt == "text/html" || mt == "application/xhtml+xml" {
		return assetRefuse("html")
	}

	if vs := h.Values("Access-Control-Allow-Origin"); len(vs) > 0 {
		if len(vs) != 1 || strings.TrimSpace(vs[0]) != "*" {
			return assetRefuse("allow-origin")
		}
	}
	if !declared {
		return assetRefuse("undeclared")
	}
	if cl := strings.TrimSpace(h.Get("Content-Length")); cl != "" {
		n, err := strconv.ParseInt(cl, 10, 64)
		if err != nil || n < 0 {
			return assetRefuse("content-length")
		}
		if n > assetcache.MaxBody {
			return assetRefuse("too-large")
		}
	}

	age := correctedInitialAge(h, requestTime, responseTime)
	if age >= lifetime {
		return assetRefuse("expired")
	}
	return assetVerdict{
		Store:    true,
		Expires:  responseTime.Add(lifetime - age),
		Lifetime: lifetime,
		Gzip:     compressible(h, http.StatusOK),
	}
}

// assetVaryOK reports whether Vary is absent or names only Accept-Encoding.
// Compression is the one variation the cache keeps itself (an identity body
// and a gzip copy); any other axis would need a key the cache does not have.
func assetVaryOK(h http.Header) bool {
	for _, v := range h.Values("Vary") {
		for _, tok := range strings.Split(v, ",") {
			if tok = strings.TrimSpace(tok); tok != "" && !strings.EqualFold(tok, "Accept-Encoding") {
				return false
			}
		}
	}
	return true
}

// correctedInitialAge is RFC 9111 4.2.3: the larger of the apparent age (how
// far the response's Date lags behind its arrival) and the Age header plus the
// response delay. Unreadable or negative Age and Date count as absent, a Date
// in the future is no age at all, and a response time before the request time
// (a stepped clock) is a zero delay.
func correctedInitialAge(h http.Header, requestTime, responseTime time.Time) time.Duration {
	var apparent time.Duration
	if d, err := http.ParseTime(h.Get("Date")); err == nil {
		if a := responseTime.Sub(d); a > 0 {
			apparent = min(a, maxAssetAge)
		}
	}

	var ageValue time.Duration
	if s := strings.TrimSpace(h.Get("Age")); s != "" {
		secs, err := strconv.ParseUint(s, 10, 64)
		switch {
		case err == nil && secs <= uint64(maxAssetAge/time.Second):
			ageValue = time.Duration(secs) * time.Second
		case errors.Is(err, strconv.ErrRange) || err == nil:
			ageValue = maxAssetAge
		}
	}

	delay := max(responseTime.Sub(requestTime), 0)
	return max(apparent, ageValue+delay)
}

// assetTrailerVeto reports whether a response's trailers carry Set-Cookie,
// announced in the Trailer header (the key is present in the map, valued or
// not) or sent unannounced under http.TrailerPrefix. A cookie that arrives
// after the headers were judged must still keep the response out of a shared
// store, so every fill, home and far, asks this after the last body byte and
// before Commit. A far edge passes the backhauled response's own trailers,
// which the transport carries through.
func assetTrailerVeto(trailer http.Header) bool {
	for k := range trailer {
		if len(k) >= len(http.TrailerPrefix) && strings.EqualFold(k[:len(http.TrailerPrefix)], http.TrailerPrefix) {
			k = k[len(http.TrailerPrefix):]
		}
		if strings.EqualFold(strings.TrimSpace(k), "Set-Cookie") {
			return true
		}
	}
	return false
}

// assetStoredHeader returns a clone of h holding what an entry keeps: every
// end-to-end response header (so Content-Security-Policy,
// Cross-Origin-Resource-Policy and the rest reach a hit as they reached the
// miss), without
//
//   - hop-by-hop headers: Connection and every name it lists, Keep-Alive,
//     Transfer-Encoding, Upgrade, TE, Trailer, Proxy-*;
//   - Date (regenerated), Age (recomputed), Content-Length (recomputed per
//     representation);
//   - the purge headers, every X-Carlos-* header and the app scrub
//     vocabulary (Carlos-Cache, Carlos-Page-Cache, Carlos-Image), which belong
//     to the platform and are never the app's to store or replay.
func assetStoredHeader(h http.Header) http.Header {
	out := h.Clone()
	if out == nil {
		return http.Header{}
	}
	listed := map[string]bool{}
	for k, vs := range out {
		if strings.EqualFold(k, "Connection") {
			for _, v := range vs {
				for _, name := range strings.Split(v, ",") {
					if name = strings.TrimSpace(name); name != "" {
						listed[strings.ToLower(name)] = true
					}
				}
			}
		}
	}
	for k := range out {
		lk := strings.ToLower(k)
		switch {
		case listed[lk]:
			delete(out, k)
		case strings.HasPrefix(lk, "proxy-"), strings.HasPrefix(lk, "x-carlos-"):
			delete(out, k)
		case lk == "connection", lk == "keep-alive", lk == "transfer-encoding", lk == "upgrade",
			lk == "te", lk == "trailer", lk == "date", lk == "age", lk == "content-length",
			lk == "carlos-purge", lk == "carlos-purge-host", isAppScrubVocabulary(k):
			delete(out, k)
		}
	}
	return out
}
