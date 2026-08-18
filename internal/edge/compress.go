// Edge response compression: one gzip ResponseWriter wrapper applied at the
// client-write boundary in Edge.ServeHTTP, so every serving class — cache
// hits, proxied misses, static trees, the status host — compresses through a
// single site. Apps ship identity bytes; transport is the platform's problem.
//
// The wrapper sits BELOW recordingResponseWriter and ABOVE countingWriter:
// the cache keeps storing identity bodies (one variant, compressed after
// retrieval on every delivery) and the usage meter counts what actually
// crossed the wire.
package edge

import (
	"net/http"
	"strconv"
	"strings"
)

// acceptsGzip reports whether r's Accept-Encoding admits gzip. Parsed as the
// q-valued token list RFC 9110 §12.5.3 defines rather than a substring search:
// "gzip;q=0" is a client REFUSING gzip, and answering it with a compressed
// body is a broken response, not a missed optimization.
//
// A specific token outranks the wildcard, so the first gzip token decides —
// "gzip;q=0, *" is a refusal. The wildcard only speaks when gzip is unnamed.
//
// Read through joinHeader, not Header.Get: a field may legally arrive on
// several lines, and Get returns only the first (the same class of bug
// joinHeader's doc comment describes for Vary and Cache-Control).
func acceptsGzip(h http.Header) bool {
	var wildcard, wildcardOK bool
	for _, part := range strings.Split(joinHeader(h, "Accept-Encoding"), ",") {
		token, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		switch strings.ToLower(strings.TrimSpace(token)) {
		case "gzip", "x-gzip":
			return qValue(params) > 0
		case "*":
			wildcard, wildcardOK = true, qValue(params) > 0
		}
	}
	if wildcard {
		return wildcardOK
	}
	return false
}

// qValue reads the q parameter out of one Accept-Encoding element's parameter
// string ("q=0.5", "q=0"). Absent or malformed means q=1: a client whose
// header we cannot fully parse is treated as accepting, which is the same
// default the stdlib's own negotiation takes.
func qValue(params string) float64 {
	for _, p := range strings.Split(params, ";") {
		name, val, ok := strings.Cut(strings.TrimSpace(p), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(name), "q") {
			continue
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
		if err != nil {
			return 1
		}
		return f
	}
	return 1
}

// minCompressSize is the Content-Length below which compressing is not worth
// the CPU: gzip's own header and trailer are 18 bytes, and a sub-kilobyte
// response often lands in one packet either way. A response whose length is
// UNKNOWN (streamed, chunked) is compressed regardless — refusing those would
// exempt most proxied HTML, which is the bulk of what there is to save.
const minCompressSize = 1024

// compressible reports whether a response with these headers and this status
// should be gzipped. The request-side questions — does the client accept
// gzip, is this a HEAD — are settled once at wrapper construction
// (newGzipWriter), so this reads the response alone.
//
// Every false below is a response that would be WRONG or pointless to
// compress, not merely unprofitable:
//
//   - 204/205 have no body; 304 has none and must keep the validators of the
//     representation it refers to; 206 is a byte range of a larger body, and
//     compressing a range makes the offsets it names meaningless.
//   - An existing Content-Encoding means the origin already encoded it.
//     Compressing again produces a body no client can decode without knowing
//     we did it.
//   - Cache-Control: no-transform is the origin forbidding exactly this
//     (RFC 9110 §5.5).
//
// A MISSING Content-Type is refused rather than sniffed. Sniffing is the
// stdlib's job and it runs on the bytes we would have already compressed —
// it would read gzip's magic number and label the response application/x-gzip.
func compressible(h http.Header, status int) bool {
	switch status {
	case http.StatusNoContent, http.StatusResetContent,
		http.StatusPartialContent, http.StatusNotModified:
		return false
	}
	if h.Get("Content-Range") != "" {
		return false
	}
	if h.Get("Content-Encoding") != "" {
		return false
	}
	if hasCCDirective(joinHeader(h, "Cache-Control"), "no-transform") {
		return false
	}
	if n, err := strconv.Atoi(h.Get("Content-Length")); err == nil && n < minCompressSize {
		return false
	}
	return compressibleType(h.Get("Content-Type"))
}

// compressibleType reports whether a media type is text underneath. text/* is
// the bulk of it; the structured suffixes (+json, +xml) catch types nobody has
// enumerated yet, which is why they are here rather than a longer switch.
//
// text/event-stream is the one text type excluded: it is an open stream a
// client consumes event by event, and buffering it inside a compressor is a
// hang, not a saving.
func compressibleType(ct string) bool {
	mt, _, _ := strings.Cut(ct, ";")
	mt = strings.ToLower(strings.TrimSpace(mt))
	if mt == "" || mt == "text/event-stream" {
		return false
	}
	if strings.HasPrefix(mt, "text/") ||
		strings.HasSuffix(mt, "+json") || strings.HasSuffix(mt, "+xml") {
		return true
	}
	switch mt {
	case "application/json", "application/javascript", "application/x-javascript",
		"application/xml", "application/wasm":
		return true
	}
	return false
}

// weakenETag downgrades a strong validator to a weak one, in place. A gzipped
// body is a different representation of the same resource, so an ETag that
// claims byte-for-byte equality with the identity body is a lie — and the one
// thing that lie breaks is a Range request served against the wrong bytes.
// Conditional requests keep working: If-None-Match compares weakly for GET,
// so a client returning W/"abc" still matches the origin's "abc" and gets its
// 304.
func weakenETag(h http.Header) {
	if et := h.Get("ETag"); strings.HasPrefix(et, `"`) {
		h.Set("ETag", `W/`+et)
	}
}
