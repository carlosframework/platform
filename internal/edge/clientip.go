package edge

// Client address claims (#1791): every header a client could send to claim
// a visitor's address (internal/clientip) is removed on every path to an
// app. The edge's own answer, X-Forwarded-For, is written by setForwarded.
//
// The invariant, enforced in one place each:
//
//   - On arrival (ServeHTTP, before any branch reads the request) every
//     claim leaves the header and the trailers, CF-Connecting-IP and
//     True-Client-IP included. Those two, in their hyphen spelling, are
//     kept aside in the request's context (cdnStash), not in the header.
//     Every path in enters there: public, backhaul hop, tunnel, door,
//     hairpin and linked. The door, the hairpin and a linked request have
//     already lost everything (stripLocalClaims): their callers are
//     processes or apps, never a CDN.
//   - edgeRulesAdmit, on the final upstream, puts the pair back on the
//     header only for an app that opted in (edgerules.Rules.CDNClientIP),
//     and marks the stash released. So the header every later stage reads
//     (the caches and their Vary, held streams, the activator, the proxy)
//     is exactly what that app is sent.
//   - setForwarded, which every proxy Rewrite here calls first
//     (clientip_guard_test.go), strips the outbound header again, keeping
//     the pair only when released. No leg to another box carries it: a
//     backhaul hop happens before admission, so its stash is never
//     released, and tunnelRewrite and links strip it outright. Nor does a
//     box release a pair another box delivered (releaseCDN). The opt-in
//     reaches the app when the CDN reaches the box that serves it (#1791
//     R2, cut after two rounds of findings on carrying the pair across
//     boxes).
//
// An opted-in app is never held and never served from the far cache
// (edgerules.Matcher.Empty counts the opt-in): those deliveries outlive
// the admission that decided the request's headers.
//
// The platform's own forwarding headers in their real spelling are never
// in the list: X-Forwarded-For carries a hop's chain and a hub's chain
// (#1348), and setForwarded owns all four.

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/clientip"
)

// cdnStash is the CDN pair as it arrived, set aside from the header, and
// whether edgeRulesAdmit released it to the app.
type cdnStash struct {
	pair     http.Header
	released atomic.Bool
}

type cdnStashKey struct{}

func cdnStashFrom(ctx context.Context) *cdnStash {
	s, _ := ctx.Value(cdnStashKey{}).(*cdnStash)
	return s
}

// cdnReleased reports whether the request was admitted for an app that
// keeps its CDN's address headers.
func cdnReleased(ctx context.Context) bool {
	s := cdnStashFrom(ctx)
	return s != nil && s.released.Load()
}

// releaseCDN puts the stashed pair back on r's header for an app that
// opted in, and marks it released for setForwarded. Called by
// edgeRulesAdmit only. A request with nothing stashed is left alone, and
// so is one another box delivered (a verified hop, a tunnel or a link):
// the pair counts only on a request the CDN sent to this box directly
// (#1791 R2 cut, R3).
func releaseCDN(r *http.Request) {
	ctx := r.Context()
	s := cdnStashFrom(ctx)
	if s == nil || hopVerified(ctx) || fromTunnel(ctx) || linkedRequest(ctx) {
		return
	}
	for k, vv := range s.pair {
		r.Header[k] = slices.Clone(vv)
	}
	s.released.Store(true)
}

// stripArrivingClaims is ServeHTTP's strip on arrival: every claim leaves
// the header and the declared trailers (and those again at EOF, when their
// values arrive), and the CDN pair's hyphen spelling is stashed in the
// returned request's context. A field the request's Connection header
// nominates is not stashed: the reverse proxy drops it before Rewrite, so
// the app would never see it, and a cache keyed on it must not either
// (#1791 R2).
func stripArrivingClaims(r *http.Request) *http.Request {
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !smallRead(r) {
		r = r.WithContext(context.WithValue(r.Context(), oversizedRead{}, true))
	}
	var pair http.Header
	hop := map[string]bool{}
	for _, line := range r.Header.Values("Connection") {
		for _, tok := range strings.Split(line, ",") {
			hop[strings.ToLower(strings.TrimSpace(tok))] = true
		}
	}
	for k, vv := range r.Header {
		if strings.Contains(k, "_") || hop[strings.ToLower(k)] {
			continue
		}
		for _, n := range clientip.CDNHeaders {
			if strings.EqualFold(k, n) {
				if pair == nil {
					pair = http.Header{}
				}
				pair[http.CanonicalHeaderKey(k)] = append(pair[http.CanonicalHeaderKey(k)], vv...)
			}
		}
	}
	stripLocalClaims(r)
	// A fresh stash on every arrival, even an empty one, so a context that
	// already held one (a re-entry) cannot carry it in. And a copy of the
	// request before the body is wrapped: the server's own request keeps
	// its body, so net/http still recognises an unread Expect: 100-continue
	// body and closes after an early refusal instead of draining an upload
	// the client was never told to send (#1791 R3).
	out := r.WithContext(context.WithValue(r.Context(), cdnStashKey{}, &cdnStash{pair: pair}))
	if r.Body != nil && r.Body != http.NoBody {
		// The EOF scrub looks at the request ServeHTTP was handed, whose
		// trailer map this copy shares when trailers were declared.
		out.Body = &claimTrailerBody{ReadCloser: r.Body, request: r}
	}
	return out
}

// stripLocalClaims removes every claim from the header and the trailers,
// keeping nothing: the door's, the hairpin's and a linked request's strip,
// and arrival's.
func stripLocalClaims(r *http.Request) {
	clientip.Strip(r.Header, false)
	clientip.Strip(r.Trailer, false)
}

// claimTrailerBody strips the claim trailers again at EOF, when their
// values arrive, as edgeRulesTrailerBody does for reserved ones. Once:
// two readers can both reach EOF (an early answer's drain beside the
// transport), and only one may touch the map.
//
// The trailer invariant (#1791 census): no client address claim trailer
// reaches an app or the console. Every Rewrite here strips claim names
// from the trailers it sends on (setForwarded); this scrub removes
// declared claim trailers for anything in-process that reads them.
// TestClientIPTrailersNeverReachTheApp pins it through real servers, on
// the public path and through the door, with trailers declared, not
// declared, and mixed.
type claimTrailerBody struct {
	io.ReadCloser
	request *http.Request
	once    sync.Once
}

func (b *claimTrailerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.once.Do(func() { clientip.Strip(b.request.Trailer, false) })
	}
	return n, err
}
