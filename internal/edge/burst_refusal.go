package edge

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// burstRefusalCopy is the body of a probe-burst refusal, copy deck row
// PB-C01, with {code} standing for the refusal's reference code. It is the
// only place the text lives.
const burstRefusalCopy = "Too many requests for pages that do not exist came from your network. Try again in a few minutes. Reference: {code}"

// writeBurstRefusal answers a catalogue request from a client in a
// probe-burst cool-down: 429 with Retry-After the cool-down's remaining
// whole seconds, rounded up (at least one), and the reference code in a
// header and in the body. Never stored: a code names one request.
func writeBurstRefusal(w http.ResponseWriter, code string, remaining time.Duration) {
	secs := max(int64((remaining+time.Second-1)/time.Second), 1)
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Carlos-Ref", code)
	h.Set("Retry-After", strconv.FormatInt(secs, 10))
	w.WriteHeader(http.StatusTooManyRequests)
	io.WriteString(w, strings.ReplaceAll(burstRefusalCopy, "{code}", code))
	io.WriteString(w, "\n")
}
