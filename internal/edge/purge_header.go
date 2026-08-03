package edge

import (
	"fmt"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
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
//
// # The contract, precisely
//
//   - RESPONSE ONLY, and only the FINAL response. The edge reads and strips
//     the header off the final response's header block. 1xx informational
//     responses (103 Early Hints) and HTTP trailers are neither honoured nor
//     stripped — see purgeModifier's note. An app must declare its purges in
//     final-response headers, and nowhere else.
//   - An app must NEVER name Carlos-Purge in the response's Connection
//     header. That marks it hop-by-hop, and net/http/httputil deletes
//     hop-by-hop headers BEFORE ModifyResponse runs — the declaration is
//     silently eaten and nothing is purged. Pinned by
//     TestPurgeHeaderListedInConnectionIsEatenBeforeTheHook.
//   - It is never read from a REQUEST, and is scrubbed off every proxied
//     request before the app sees it (scrubInboundPurgeHeader).
const PurgeHeader = "Carlos-Purge"

// Bounds on one response's purge declaration. Beyond either, the edge
// degrades to a whole-host purge rather than partially applying — the
// failure direction is deliberately OVER-purge, never under-purge, because
// an extra re-fetch is cheap and the parent spec's decision 3 puts freshness
// above cleverness.
//
// They exist to bound the WORK one response can demand on the request hot
// path: without them a single response could name a million targets and drive
// a million locked cache operations before the client gets its bytes.
//
// Degrading is NOT the cheap path — it is the SIMPLE one, and it is more
// expensive than honouring the declaration. Honouring 64 targets is 128 map
// lookups (each target hits the GET and HEAD index groups); PurgeHost takes
// the same global lock and scans EVERY entry in the cache, which at
// DefaultCacheMaxEntries (4096) is an order of magnitude more work — roughly
// 32x at a full cache, and worse the fuller the cache is. So an app gains
// nothing by exceeding the bound except a bigger blast radius on its own
// cache; the bound is a cliff in behaviour (targeted -> whole host), not an
// invitation. What the caps genuinely buy is that the per-response cost has a
// CEILING that does not scale with the header's length — one host scan
// instead of unbounded lookups.
//
// 64 targets is well above what a real write invalidates (a page, its
// paginated index, a couple of locale variants). 8 KiB bounds the joined
// header itself, since 64 targets says nothing about how long each one is.
const (
	maxPurgeTargets     = 64
	maxPurgeHeaderBytes = 8 << 10 // 8 KiB
)

// scrubInboundPurgeHeader removes Carlos-Purge from a request on its way to
// the app. Both proxy Rewrite funcs call it (unixProxy and tcpProxy have
// separate ones, so this must be applied to each).
//
// The edge already ignores a request-borne Carlos-Purge — it only ever reads
// the header off responses — so this is not about the edge being fooled. It
// is about the APP being fooled into laundering it. An app that reflects
// request headers onto its response (a debug echo, a framework's pass-through
// list, a CORS mirror) would turn a client-supplied Carlos-Purge into an
// app-DECLARED one, and app-declared ones are honoured. That would hand every
// client on the internet the purge channel this design exists to keep
// unreachable, and it would do it through a bug in the tenant's code that the
// edge cannot audit. Deleting the header on the way in makes the laundering
// impossible regardless of how any app behaves.
func scrubInboundPurgeHeader(pr *httputil.ProxyRequest) {
	pr.Out.Header.Del(PurgeHeader)
}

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
// # What this seam does NOT cover
//
// ModifyResponse is handed the FINAL response only. Two header blocks
// therefore pass through the edge without ever reaching this code, and the
// contract states plainly that neither is a purge channel:
//
//   - 1xx INFORMATIONAL responses. A 103 Early Hints block is forwarded to the
//     client by the stdlib's 1xx path; ModifyResponse is not called for it. A
//     Carlos-Purge on a 103 is therefore neither honoured nor stripped, and
//     the client MAY see it.
//   - TRAILERS. A header announced via Trailer and sent after the body is not
//     in resp.Header when this runs, so it is likewise neither honoured nor
//     stripped.
//
// Both are pinned by tests rather than fixed. Fixing them would mean wrapping
// the client's ResponseWriter to filter 1xx and trailer writes, and the
// upgrade path deliberately hands the RAW ResponseWriter to the stdlib — a
// wrapper there re-opens the WebSocket-breakage class this package has
// already paid for. Narrowing the promise is the honest trade: apps declare
// purges in final-response headers, which is where every app already puts
// them.
//
// # Ordering is per-response, not global
//
// "Purge strictly before store" holds for THIS response and no other. A
// different request for the same URL that is already in flight — its response
// received from the app, not yet stored — will still be stored AFTER this
// purge runs, resurrecting a body that predates the write. The window is the
// span between an in-flight response leaving the app and maybeStore running,
// and the staleness it can reintroduce is bounded by the entry's TTL ceiling
// rather than eliminated. This is pre-existing and identical for purge.go's
// socket channel; a fix would need store-time fencing (a per-URL purge
// generation counter checked in Put), which is deferred.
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
		e.logPurgeIssue("oversize", host, fmt.Sprintf(
			"%s declared a %d-byte Carlos-Purge (max %d) — purging the whole host instead",
			host, len(joined), maxPurgeHeaderBytes))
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
		e.logPurgeIssue("count", host, fmt.Sprintf(
			"%s declared %d Carlos-Purge targets (max %d) — purging the whole host instead",
			host, len(targets), maxPurgeTargets))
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
		path, rawQuery, exact, ok := purgeTargetKey(t)
		if !ok {
			rejected++
			if firstBad == "" {
				firstBad = t
			}
			continue
		}
		if exact {
			e.cache.PurgeURL(host, path, rawQuery)
		} else {
			e.cache.PurgePath(host, path)
		}
	}
	if rejected > 0 {
		// One line per response, not one per target: a hostile app could
		// otherwise turn every request into 64 log lines. The count is the
		// signal; the first offender is the diagnostic. %q quotes any control
		// bytes rather than emitting them into the journal.
		e.logPurgeIssue("malformed", host, fmt.Sprintf(
			"%s: ignored %d malformed Carlos-Purge target(s), first %q — a target must be an absolute path or \"*\", and may never carry a host",
			host, rejected, truncateForLog(firstBad)))
	}
}

// logPurgeIssue rate-limits one class of purge complaint for one host, using
// the same first-then-every-300th shape as the registry watcher in edge.go.
//
// Every one of these lines is triggered by a REMOTE party — the app's own
// response — on the request hot path, so an app that emits a malformed
// declaration on every response would otherwise write one journal line per
// request, indefinitely. That is a disk-fill and a log-noise problem at the
// same time, and it drowns the one occurrence an operator needed to see. The
// first is always logged (nothing is silently swallowed) and the running
// count travels with each line, so the rate is visible in the journal.
//
// Counters are per (class, host). Hosts come from the edge's own routing
// table, never from the header, so the map is bounded by the number of routes
// on the box and cannot be grown by a remote party.
func (e *Edge) logPurgeIssue(kind, host, msg string) {
	e.purgeLogMu.Lock()
	if e.purgeLogN == nil {
		e.purgeLogN = make(map[string]int)
	}
	key := kind + " " + host
	e.purgeLogN[key]++
	n := e.purgeLogN[key]
	e.purgeLogMu.Unlock()
	if n == 1 || n%300 == 0 {
		log.Printf("edge: %s (occurrence #%d)", msg, n)
	}
}

// purgeTargetKey turns one declared target into the cache-key components it
// addresses, or reports ok=false to refuse it outright.
//
// exact distinguishes the two forms the contract defines:
//
//   - "/events/42" (NO "?") addresses the PATH: every cached entry under it is
//     purged regardless of query string. This is what an app almost always
//     means — after a write to /events/42, the cached /events/42?utm_source=x
//     that a campaign link populated is just as stale as the bare one, and
//     leaving it served the old body until its TTL expired. exact=false.
//   - "/events/42?lang=fr" (WITH "?") addresses that one variant exactly, for
//     an app that really does mean "only the French one". exact=true.
//   - "/events/42?" is the empty-query variant, exactly: a "?" was written, so
//     the target is exact and RawQuery is "". It purges the entry stored for a
//     request to "/events/42" and no other. The bare form is the way to ask
//     for "all of them"; this is the way to ask for "just the unqueried one".
//
// # Percent-encoding: the path is DECODED, the query is RAW
//
// This asymmetry is not a choice, it is what the store side does, and purge
// must key identically or it silently purges nothing. edge.go builds every
// cache key as:
//
//	CacheKey{..., Path: r.URL.Path, RawQuery: r.URL.RawQuery}
//
// net/url's URL.Path is the DECODED path ("/caf%C3%A9" on the wire is stored
// under "/café"), while URL.RawQuery is the query byte-for-byte as received,
// never decoded. So a declared target is PathUnescape'd on its path half and
// left verbatim on its query half. A target declaring "?q=caf%C3%A9" matches
// an entry stored from a request whose query was literally "q=caf%C3%A9", and
// does NOT match one whose query was "q=café" — raw compares to raw.
//
// A path that will not decode (a truncated "%A" or "%zz") is refused, not
// guessed at: net/http would have rejected the same bytes in a request line,
// so no cache entry can exist under them anyway.
//
// The decoded bytes are re-checked, because decoding can manufacture exactly
// the shapes the raw gate refuses — "/%2F%2Fhost" decodes to "//host" and
// "/%5Chost" to "/\host". One difference, deliberately: a decoded SPACE is
// allowed where a raw one is refused. A raw space in a header value means a
// malformed declaration, but %20 decodes to a real space that r.URL.Path
// genuinely contains, so refusing it would make "/a b" permanently
// unpurgeable — an under-purge, which is the failure direction this design
// refuses to take.
func purgeTargetKey(t string) (path, rawQuery string, exact, ok bool) {
	if !validPurgeTarget(t) {
		return "", "", false, false
	}
	rawPath, rawQuery, exact := strings.Cut(t, "?")
	path, err := url.PathUnescape(rawPath)
	if err != nil || !validDecodedPurgePath(path) {
		return "", "", false, false
	}
	return path, rawQuery, exact, true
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
// the honoured set. This gate runs on the target AS DECLARED; purgeTargetKey
// re-checks the percent-decoded path with validDecodedPurgePath.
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

// validDecodedPurgePath re-applies the shape gate to a percent-DECODED path.
// Same refusals as validPurgeTarget with one exception: SP (0x20) is allowed
// here, because a decoded space is a legitimate byte of r.URL.Path (see
// purgeTargetKey). Control bytes and DEL stay refused — "%00", "%0a" and
// friends must not reach the honoured set or the journal.
func validDecodedPurgePath(p string) bool {
	if p == "" || p[0] != '/' {
		return false
	}
	if len(p) > 1 && (p[1] == '/' || p[1] == '\\') {
		return false
	}
	for i := 0; i < len(p); i++ {
		if c := p[i]; c < ' ' || c == 0x7f {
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
