package edge

// The per-instance rate limit (#358) on the request path: fair share of an
// instance's in-flight slots while it is busy, and a per-client backstop
// bucket always. The decisions are internal/ratelimit's; this file decides
// which requests are judged, keys them, and answers the refusals.
//
// ServeHTTP calls rateAdmit at the last point before a request would reach
// the activator or the proxy: after the meter (a refusal is counted and
// observed like any answer), after the password gate, and, on the ordinary
// path, after the cache check (a hit costs the instance nothing). A refused
// request therefore never wakes a sleeping instance.

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
)

// rateLimitBody is the whole body of a rate-limit refusal. Plain text,
// because callers may be scripts.
const rateLimitBody = "Too many requests. Try again in a moment."

// RateMode is the box-wide switch for the limiter, CARLOS_RATE_LIMIT. It is
// a kill switch and a rollout mode, not where the numbers live: those are on
// each instance's record.
type RateMode int

const (
	// RateOff never consults the limiter.
	RateOff RateMode = iota
	// RateObserve judges every request and counts and logs what it would
	// refuse, but refuses nothing. The default, so a release can ship the
	// limiter and its counts can be read before anything is refused.
	RateObserve
	// RateEnforce refuses.
	RateEnforce
)

func (m RateMode) String() string {
	switch m {
	case RateOff:
		return "off"
	case RateObserve:
		return "observe"
	case RateEnforce:
		return "enforce"
	}
	return "RateMode(?)"
}

// rateModeFromEnv reads CARLOS_RATE_LIMIT: off, observe or enforce. Unset is
// observe, and so is anything else, with a log line: a typo must not turn the
// limiter off, and must not start refusing either.
func rateModeFromEnv() RateMode {
	switch v := os.Getenv("CARLOS_RATE_LIMIT"); v {
	case "off":
		return RateOff
	case "", "observe":
		return RateObserve
	case "enforce":
		return RateEnforce
	default:
		log.Printf("edge: CARLOS_RATE_LIMIT=%q is not off, observe or enforce; observing", v)
		return RateObserve
	}
}

// SetRateCeilingFor installs the plan ceiling hook: the most a route's plan
// lets its owner set (internal/host's planRateCeilingFor). It is consulted
// per request, so a plan change applies on the next request without a
// reload. nil, the default and every box without a plan catalog, is no
// ceiling. Safe to call while serving.
func (e *Edge) SetRateCeilingFor(f func(registry.Route) ratelimit.Ceiling) {
	if f == nil {
		e.rateCeiling.Store(nil)
		return
	}
	e.rateCeiling.Store(&f)
}

// parseRateSettings is Reload's reading of a route's rate_limit column. A
// column the edge cannot use, unparseable or out of range, costs the
// instance its own settings and never its service: it runs at the defaults,
// and the edge says so, throttled, since the row repeats on every reload.
func (e *Edge) parseRateSettings(rt registry.Route) ratelimit.Settings {
	if rt.RateLimit == "" {
		return ratelimit.Settings{}
	}
	s, err := ratelimit.Parse(rt.RateLimit)
	if err == nil {
		err = s.Validate()
	}
	if err != nil {
		e.logThrottled("ratelimit-bad-column "+rt.Host, fmt.Sprintf(
			"route %s: unusable rate_limit column (%v); limiting at the defaults", rt.Host, err))
		return ratelimit.Settings{}
	}
	return s
}

// rateAdmit judges r for up. When ok is false the 429 has been written and
// the caller returns. Otherwise release is nil when the request holds no
// slot (not judged, or admitted untracked), and when it is not, the caller
// must call it once the request is done; it gives the slot back if the slot
// writer has not already. An upgrade holds one like any request, until its
// handshake is answered.
//
// Not judged: anything but an instance or a forward row (fleet public
// routes §4.8: the hub judges a forward row once, with the app's own
// settings from the row's rate_limit column), a door caller (the box
// itself, on this box or on the box that backhauled it, hopDoorFrom), and a
// request that arrived over a fleet tunnel. On the fleet side of a tunnel
// every request comes from the hub, so keying on it would put every client
// in one bucket; the hub has the route row and the real client, and limits
// there (its route is viaTunnel).
func (e *Edge) rateAdmit(w http.ResponseWriter, r *http.Request, up upstream) (release func(), ok bool) {
	if e.rateMode == RateOff || (up.route.Kind != "instance" && !up.route.IsForward()) {
		return nil, true
	}
	if _, door := doorCallerFrom(r.Context()); door || hopDoorFrom(r.Context()) || fromTunnel(r.Context()) {
		return nil, true
	}
	client, ok := ratelimit.ClientKey(clientIP(r))
	if !ok {
		// No address to key on, so nothing to be fair between.
		return nil, true
	}
	var ceiling ratelimit.Ceiling
	if f := e.rateCeiling.Load(); f != nil {
		ceiling = (*f)(up.route)
	}
	eff := ratelimit.Resolve(up.rate, ceiling)
	observe := e.rateMode == RateObserve
	// A resize is judged by its source's path, as a request for the source
	// would be. This is the box in front of a tunnelled app too, whose own box
	// judges nothing that came through the tunnel.
	path := r.URL.Path
	if source, ok := imageSourcePath(path); ok {
		path = source
	}
	// Keyed on the route's host, never the request's: an alias, a wildcard
	// name and the primary are one instance with one set of buckets.
	t, d, retryAfter := e.rateLimiter.Admit(up.route.Host, eff, client, path, true, observe)
	if d != ratelimit.Allow {
		e.noteRateLimited(up.route, d, client.String(), observe)
		if !observe {
			writeRateLimited(w, retryAfter)
			return nil, false
		}
	}
	return t.Release, true
}

// noteRateLimited counts one refusal (or, observing, one that would have
// been) and logs it, throttled per host and reason.
func (e *Edge) noteRateLimited(rt registry.Route, d ratelimit.Decision, client string, observe bool) {
	if m := e.usageMeter.Load(); m != nil {
		m.RecordRateLimited(rt, d)
	}
	reason := "backstop"
	if d == ratelimit.Shed {
		reason = "fair-share"
	}
	verb := "refused"
	if observe {
		verb = "would refuse"
	}
	// The key is the host and the reason, both the box's own values; the
	// client is only in the message, so a stream of addresses cannot grow
	// the throttle map.
	e.logThrottled("ratelimit "+rt.Host+" "+reason, fmt.Sprintf(
		"rate limit: %s a request for %s (%s), client %s", verb, rt.Host, reason, client))
}

// writeRateLimited answers a refusal: 429, Retry-After in whole seconds (at
// least one), never stored by anyone, and the plain-text body.
func writeRateLimited(w http.ResponseWriter, retryAfter time.Duration) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Retry-After", strconv.FormatInt(max(int64(retryAfter/time.Second), 1), 10))
	w.WriteHeader(http.StatusTooManyRequests)
	io.WriteString(w, rateLimitBody)
}

// slotWriter gives a request's slot back when the instance starts its
// answer: the first final WriteHeader, Write or Flush, or a Hijack. The busy count
// measures work the instance is doing, not how fast a client downloads, so a
// long body or an event stream stops counting once its headers are out. An
// informational (1xx) header is not the answer and keeps the slot.
//
// It wraps the writer handed to the activator too, so a request waiting on a
// wake holds its slot until the woken instance answers or the activator
// answers for it.
type slotWriter struct {
	http.ResponseWriter
	release func()
	done    bool
}

func (s *slotWriter) free() {
	if !s.done {
		s.done = true
		s.release()
	}
}

func (s *slotWriter) WriteHeader(code int) {
	if code >= 200 {
		s.free()
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *slotWriter) Write(p []byte) (int, error) {
	s.free()
	return s.ResponseWriter.Write(p)
}

func (s *slotWriter) Flush() {
	s.free()
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack gives the slot back and forwards like countingWriter's. On an
// upgrade the stdlib reverse proxy hijacks once the instance has answered
// 101, so this is where an upgrade's slot goes back; the open connection is
// not work the instance is doing for the busy count.
func (s *slotWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("edge: underlying ResponseWriter does not support http.Hijacker")
	}
	s.free()
	return hj.Hijack()
}

// Unwrap lets http.ResponseController reach the writers below.
func (s *slotWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
