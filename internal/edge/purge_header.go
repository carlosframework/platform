package edge

import (
	"log"
	"net/http"
	"strings"
)

// PurgeHeader is the response header an app sets to invalidate its OWN
// cached entries — the response-header purge channel from
// docs/superpowers/specs/2026-08-03-unit-tenant-purge-channel.md §4(e)/§6.1,
// the follow-on to the cache spec's §3 "local purge channel".
//
// The app signals the purge on the response it is already returning from the
// write:
//
//	HTTP/1.1 302 Found
//	Location: /events/42
//	Carlos-Purge: /events/42, /events/42?lang=fr
//
// Why a header rather than a socket, a port, or a token: the tenant-isolation
// invariant ("a tenant may purge only its own host's entries") holds here by
// CONSTRUCTION, not by permission bookkeeping. The host is the one the edge
// already resolved this request to out of its own routing table — the header
// carries no host field and the edge never accepts one, so there is no field
// in which one tenant could address another. There is also nothing to reach:
// no socket, no port, no path, no secret, so "which tenants can reach this
// channel" has no answer beyond "each tenant's own responses." That closes
// the reachability half of the invariant, which the exec-backed control
// socket (purge.go) explicitly does NOT — see its same-uid sibling note — and
// which a DynamicUser unit tenant could never reach at all.
//
// This is the Surrogate-Key/Surrogate-Control (Fastly, Varnish) and
// X-Accel-* (nginx) family: an upstream steering its own cache through
// response metadata.
//
// It is an ADDITIONAL channel, not a replacement: CARLOS_CONTROL_SOCKET and
// ListenPurge are unchanged for exec-backed instances and the two coexist.
const PurgeHeader = "Carlos-Purge"

// Bounds on one response's purge declaration. Beyond either, the edge
// degrades to a whole-host purge rather than partially applying — the
// failure direction is deliberately OVER-purge, never under-purge, because
// an extra re-fetch is cheap and the parent spec's decision 3 puts freshness
// above cleverness.
//
// They exist so a compromised or buggy app cannot turn one response into
// unbounded edge work: without them, a single response could name a million
// targets and drive a million PurgeURL calls (each taking the cache lock) on
// the request hot path. Degrading is strictly cheaper than honouring — one
// PurgeHost scan replaces N lookups — so the cheap path and the safe path are
// the same path, and there is nothing to gain by exceeding the bound.
//
// 64 targets is well above what a real write invalidates (a page, its
// paginated index, a couple of locale variants) and small enough that the
// worst case is 64 map lookups. 8 KiB bounds the joined header itself, since
// 64 targets says nothing about how long each one is.
const (
	maxPurgeTargets     = 64
	maxPurgeHeaderBytes = 8 << 10 // 8 KiB
)

// purgeModifier builds the httputil.ReverseProxy ModifyResponse hook for one
// route: it applies that response's declared purges and strips the header.
//
// ModifyResponse is the ONLY correct seam for this, and deliberately so:
//
//   - It runs before ReverseProxy copies any header onto the real
//     ResponseWriter, so the strip is what makes "no client ever sees it"
//     true — including on the upgrade path, where the stdlib calls
//     ModifyResponse on a 101 before handing the connection to
//     handleUpgradeResponse.
//   - It runs before the response reaches recordingResponseWriter at all, so
//     it is strictly BEFORE maybeStore for the same response. A cacheable GET
//     that also purges therefore stores its fresh self rather than purging
//     what it just stored, and the stripped header can never be captured into
//     a stored response's headers.
//   - Every proxied path in Edge.ServeHTTP — the upgrade bypass, the
//     hibernation/activator branch (the activator calls this very proxy), the
//     cacheable GET branch, and the plain pass-through — funnels through this
//     one ReverseProxy. Hooking anywhere in ServeHTTP itself would have to be
//     repeated four times and would already be too late to strip.
//
// The purge is honoured on ANY status and ANY method: a write is typically a
// POST, which never enters the GET/HEAD caching path, and a POST-redirect-GET
// signals on its 302. This is deliberately decoupled from cacheability, which
// stays 2xx-only.
//
// host is the route's own host — the key Edge.ServeHTTP resolved r.Host to in
// the upstream map, and therefore byte-identical to the Host component of
// every cache key this request could touch. Taking it from the routing table
// rather than re-reading it off the proxied response means no header, on
// either side, can influence which host gets purged.
func (e *Edge) purgeModifier(host string) func(*http.Response) error {
	return func(resp *http.Response) error {
		e.applyPurgeHeader(host, resp.Header)
		return nil
	}
}

// applyPurgeHeader honours and then removes h's Carlos-Purge lines.
//
// The strip is unconditional — before the cache nil-check, before parsing,
// and even when the value is unusable. Carlos-Purge is an edge-internal
// signal; a box with caching disabled must not forward it to clients any more
// than a box with a cache does.
func (e *Edge) applyPurgeHeader(host string, h http.Header) {
	// joinHeader, never h.Get: Carlos-Purge is legitimately list-valued and
	// may arrive on several lines (RFC 9110 §5.3 — one comma-joined line and
	// several lines mean the same thing, and http.Header.Add produces the
	// latter). h.Get returns only the FIRST line, which is the exact bug this
	// package has paid for on Cache-Control, Vary, and Connection. Here it
	// would silently drop every target after the first line — an under-purge,
	// i.e. a stale page nobody notices until a customer does.
	joined := joinHeader(h, PurgeHeader)
	h.Del(PurgeHeader)
	if joined == "" || e.cache == nil {
		return
	}
	e.applyPurgeTargets(host, joined)
}

// applyPurgeTargets parses one response's joined Carlos-Purge value and
// applies it to host's entries.
func (e *Edge) applyPurgeTargets(host, joined string) {
	if len(joined) > maxPurgeHeaderBytes {
		log.Printf("edge: %s declared a %d-byte Carlos-Purge (max %d) — purging the whole host instead",
			host, len(joined), maxPurgeHeaderBytes)
		e.cache.PurgeHost(host)
		return
	}
	targets := make([]string, 0, 8)
	for _, t := range strings.Split(joined, ",") {
		if t = strings.TrimSpace(t); t != "" {
			targets = append(targets, t)
		}
	}
	if len(targets) > maxPurgeTargets {
		log.Printf("edge: %s declared %d Carlos-Purge targets (max %d) — purging the whole host instead",
			host, len(targets), maxPurgeTargets)
		e.cache.PurgeHost(host)
		return
	}
	rejected, firstBad := 0, ""
	for _, t := range targets {
		if t == "*" {
			// "every cache entry for this host" — and it subsumes any other
			// target in the same declaration, so there is nothing left to do.
			e.cache.PurgeHost(host)
			return
		}
		if !validPurgeTarget(t) {
			rejected++
			if firstBad == "" {
				firstBad = t
			}
			continue
		}
		// The target is used as an exact cache-key component and is never
		// re-parsed, resolved, or unescaped: Path and RawQuery here match
		// CacheKey.Path/RawQuery literally, the same as purge.go's socket
		// channel does with purgeRequest.Path/Query. Nothing about a target
		// can therefore be reinterpreted into a host.
		path, rawQuery, _ := strings.Cut(t, "?")
		e.cache.PurgeURL(host, path, rawQuery)
	}
	if rejected > 0 {
		// One line per response, not one per target: a hostile app could
		// otherwise turn every request into 64 log lines. The count is the
		// signal; the first offender is the diagnostic. %q quotes any control
		// bytes rather than emitting them into the journal.
		log.Printf("edge: %s: ignored %d malformed Carlos-Purge target(s), first %q — a target must be an absolute path or \"*\", and may never carry a host",
			host, rejected, truncateForLog(firstBad))
	}
}

// validPurgeTarget reports whether t is an acceptable purge target: an
// absolute-path URL with an optional query string.
//
// It is a REFUSAL gate, not a normaliser. A target that is absolute-URL-shaped
// ("https://a.example/x"), authority-shaped ("a.example/x"), or
// protocol-relative ("//a.example/x", and "/\a.example/x" — browsers and
// several URL parsers treat a backslash as a slash, so it is the same
// smuggle) is ignored outright and nothing is purged for it. It is never
// stripped down to its path and honoured, because "purge /x" and "purge
// a.example/x" are different requests and the second one is not a request
// this channel accepts.
//
// Bytes at or below SP, and DEL, are refused wholesale: a real path is
// percent-encoded, so a raw space or control byte in a target means the value
// is malformed, and refusing them keeps anything log-injection-shaped out of
// the honoured set.
func validPurgeTarget(t string) bool {
	if t == "" || t[0] != '/' {
		return false
	}
	if len(t) > 1 && (t[1] == '/' || t[1] == '\\') {
		return false
	}
	for i := 0; i < len(t); i++ {
		if c := t[i]; c <= ' ' || c == 0x7f {
			return false
		}
	}
	return true
}

// truncateForLog bounds one logged target so an app cannot write an 8 KiB
// line into the journal per request.
func truncateForLog(s string) string {
	const max = 128
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
