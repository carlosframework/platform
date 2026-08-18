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
