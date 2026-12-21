package edge

// The sender hold (hub HA spec §3.5, S3; plan deviation D2). A backhaul
// whose destination refuses before any connection is obtained (a refused
// dial, a reset or a timeout before the TLS handshake ends) is not
// answered at once with a 502. The edge waits 250 ms, 500 ms, then 1 s
// between tries and asks the SAME transport (the same destination, pool
// and attempt) again, for up to backhaulHoldFor from the first failure,
// then answers 503 backhaul-unreachable (backhaulAttempt's onError).
//
// It is a RoundTripper directly beneath backhaulHolderTransport, around
// the per-destination *http.Transport, so TLS failures (which surface
// from the transport, not its dialer) are held too, and the test seams
// that replace the transport's DialContext still run beneath it.
//
// The hold is one forward attempt throughout (I4): it never calls
// nextForwardAttempt, and it never moves to another box. A try is retried
// only when nothing of the request can have reached the destination: no
// connection was obtained (httptrace GotConn never fired) and the body
// wrapper counted no byte read. The transport closes the outbound body
// when acquisition fails; holdBody's Close is a no-op, so a later try can
// still read it, and the client's body is never closed under it.
//
// Region HA's fallbacks are not delayed: when another eligible claimant
// exists (hasAlternative), the error goes back at once and onError's
// connect fallback runs exactly as before. Bounds keep a destination that
// never returns from piling up waiters: backhaulHoldPerHost per request
// host and backhaulHoldPerEdge in all; over either, the request gets the
// 503 at once.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"
)

// backhaulHoldFor is the sender hold bound: the longest a request is held,
// from its first failure. A var so a test can shorten it; zero or less
// turns the hold off (today's 502).
var backhaulHoldFor = 20 * time.Second

// backhaulHoldBackoff is the wait before each try after the first failure;
// the last step repeats.
var backhaulHoldBackoff = []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second}

const (
	// backhaulHoldPerHost and backhaulHoldPerEdge cap the requests held at
	// once, per request host and in all.
	backhaulHoldPerHost = 64
	backhaulHoldPerEdge = 1024
)

// backhaulUnreachableError is a request an engaged hold gave up on: at its
// bound, or at once over a cap. It wraps the last connection failure, so
// errors.As still finds a forwardConnectError for the suspect mark.
type backhaulUnreachableError struct{ err error }

func (e *backhaulUnreachableError) Error() string {
	return "unreachable through the hold: " + e.err.Error()
}

func (e *backhaulUnreachableError) Unwrap() error { return e.err }

// backhaulHolds is one edge's held requests: per host, in all, and per
// destination the current hold episode, for its one log line.
type backhaulHolds struct {
	mu       sync.Mutex
	held     int
	perHost  map[string]int
	episodes map[string]*backhaulHoldEpisode

	// admitted and released are test seams, nil in production: called
	// with the host when a request is held and when its hold ends.
	admitted, released func(host string)
}

// backhaulHoldEpisode is a destination's run of holds: live now, and n
// held since the run began.
type backhaulHoldEpisode struct{ live, n int }

// admit takes a place for one held request of host toward dest; false at
// a cap.
func (h *backhaulHolds) admit(host, dest string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held >= backhaulHoldPerEdge || h.perHost[host] >= backhaulHoldPerHost {
		return false
	}
	if h.perHost == nil {
		h.perHost = make(map[string]int)
		h.episodes = make(map[string]*backhaulHoldEpisode)
	}
	h.held++
	h.perHost[host]++
	ep := h.episodes[dest]
	if ep == nil {
		ep = &backhaulHoldEpisode{}
		h.episodes[dest] = ep
	}
	ep.live++
	ep.n++
	return true
}

// release gives the place back. n is non-zero when this ended dest's
// episode: how many requests it held.
func (h *backhaulHolds) release(host, dest string) (n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held--
	if h.perHost[host]--; h.perHost[host] <= 0 {
		delete(h.perHost, host)
	}
	if ep := h.episodes[dest]; ep != nil {
		if ep.live--; ep.live <= 0 {
			delete(h.episodes, dest)
			return ep.n
		}
	}
	return 0
}

// endBackhaulHold releases one hold and, at the end of dest's episode,
// logs it once.
func (e *Edge) endBackhaulHold(host, dest string) {
	if n := e.backhaulHolds.release(host, dest); n > 0 {
		e.logThrottled("backhaul-hold "+dest, fmt.Sprintf("backhaul hold: %s refused; held %d request(s) for up to %v", dest, n, backhaulHoldFor))
	}
	if seam := e.backhaulHolds.released; seam != nil {
		seam(host)
	}
}

// heldBackhaul is rt, the transport for dest, with the sender hold.
// hasAlternative reports whether another eligible box could take the
// request instead (onError's connect fallback); while it does, nothing is
// held.
func (e *Edge) heldBackhaul(dest string, rt http.RoundTripper, hasAlternative func() bool) http.RoundTripper {
	return backhaulHold{e: e, dest: dest, rt: rt, hasAlternative: hasAlternative}
}

type backhaulHold struct {
	e              *Edge
	dest           string
	rt             http.RoundTripper
	hasAlternative func() bool
}

// holdBody is the outbound body for every try: it counts what the
// transport read, and its Close does not reach the client's body.
type holdBody struct {
	inner io.Reader
	n     *atomic.Int64
}

func (b holdBody) Read(p []byte) (int, error) {
	n, err := b.inner.Read(p)
	b.n.Add(int64(n))
	return n, err
}

func (holdBody) Close() error { return nil }

// withGotConn is req under ctx with get called each time the transport
// starts to acquire a connection and got when it has one, beside any
// trace ctx already carries (backhaulAttempt's, the proxy's). The
// transport acquires more than once for one RoundTrip when a request it
// may replay (a GET with no body) meets a pooled connection the far end
// is closing: it dials afresh by itself. Only the last acquisition
// decides whether the request may have reached the destination, so get
// resets what got set.
func withGotConn(req *http.Request, ctx context.Context, get, got func()) *http.Request {
	return req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { get() },
		GotConn: func(httptrace.GotConnInfo) { got() },
	}))
}

func (h backhaulHold) RoundTrip(req *http.Request) (*http.Response, error) {
	read := new(atomic.Int64)
	if req.Body != nil && req.Body != http.NoBody {
		out := req.WithContext(req.Context())
		out.Body = holdBody{inner: req.Body, n: read}
		req = out
	}
	var got atomic.Bool
	var resp *http.Response
	var err error
	if cutoff, queued := req.Context().Value(queueCutoffKey{}).(time.Time); queued {
		t := h.try(req, cutoff, func() {})
		if t.aborted {
			return nil, &backhaulUnreachableError{t.err}
		}
		resp, err = t.resp, t.err
		got.Store(t.got)
	} else {
		resp, err = h.rt.RoundTrip(withGotConn(req, req.Context(), func() { got.Store(false) }, func() { got.Store(true) }))
	}
	if err == nil {
		return resp, nil
	}
	// Any failure before the last connection was obtained engages the
	// hold, not only a refusal, reset or timeout: an expired or untrusted
	// certificate is tried again too, for up to backhaulHoldFor, and then
	// answered 503 rather than 502. That costs a held request against a
	// misconfigured box, never a duplicate: nothing was sent.
	if got.Load() || read.Load() != 0 || req.Context().Err() != nil || backhaulHoldFor <= 0 || h.hasAlternative() {
		return nil, err
	}
	return h.hold(req, read, err)
}

// hold is the wait after the first failure, first: it ends with a
// response, the error of a try that cannot be retried, or a
// backhaulUnreachableError at the deadline or over a cap.
func (h backhaulHold) hold(req *http.Request, read *atomic.Int64, first error) (*http.Response, error) {
	deadline := time.Now().Add(backhaulHoldFor)
	if cutoff, ok := req.Context().Value(queueCutoffKey{}).(time.Time); ok && cutoff.Before(deadline) {
		deadline = cutoff
	}
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	holds := &h.e.backhaulHolds
	if !holds.admit(host, h.dest) {
		return nil, &backhaulUnreachableError{first}
	}
	if seam := holds.admitted; seam != nil {
		seam(host)
	}
	// The place is given back once: when a try obtains its connection, or
	// when the hold returns.
	var once sync.Once
	end := func() { once.Do(func() { h.e.endBackhaulHold(host, h.dest) }) }
	defer end()
	ctx := req.Context()
	last := first
	for i := 0; ; i++ {
		wait := min(backhaulHoldBackoff[min(i, len(backhaulHoldBackoff)-1)], time.Until(deadline))
		if wait <= 0 {
			return nil, &backhaulUnreachableError{last}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, last
		case <-timer.C:
		}
		if !time.Now().Before(deadline) {
			return nil, &backhaulUnreachableError{last}
		}
		t := h.try(req, deadline, end)
		switch {
		case t.err == nil:
			return t.resp, nil
		case t.got || read.Load() != 0 || ctx.Err() != nil:
			return nil, t.err
		case t.aborted:
			// Cut at the deadline: last stays the failure that explains it.
			return nil, &backhaulUnreachableError{last}
		}
		last = t.err
		if h.hasAlternative() {
			return nil, t.err
		}
	}
}

// holdTry is one try's outcome: got, a connection was obtained; aborted,
// the hold's deadline cut it before one was.
type holdTry struct {
	resp         *http.Response
	err          error
	got, aborted bool
}

// try sends req once more, under a context the hold's deadline cancels
// until a connection is obtained. A connected try is never cancelled by
// the deadline; its context ends when its response body is closed.
func (h backhaulHold) try(req *http.Request, deadline time.Time, connected func()) holdTry {
	if !time.Now().Before(deadline) {
		return holdTry{err: context.DeadlineExceeded, aborted: true}
	}
	ctx, cancel := context.WithCancel(req.Context())
	// A pooled connection can be followed by a fresh dial inside the
	// transport. Rearm against the same instant, never a new duration.
	// The generation check makes a timer already running at Stop harmless.
	var mu sync.Mutex
	var got, expired bool
	var timer *time.Timer
	var generation int
	_, queued := req.Context().Value(queueCutoffKey{}).(time.Time)
	get := func() {
		mu.Lock()
		defer mu.Unlock()
		// Arm once for ordinary holds. Only a queued read carries an
		// absolute acquisition cutoff across a transport redial.
		rearm := timer == nil || (got && queued)
		got = false
		if !rearm {
			return
		}
		generation++
		current := generation
		if timer != nil {
			timer.Stop()
		}
		timer = time.AfterFunc(time.Until(deadline), func() {
			mu.Lock()
			defer mu.Unlock()
			if generation == current && !got {
				expired = true
				cancel()
			}
		})
	}
	acquired := func() {
		mu.Lock()
		got = true
		generation++
		timer.Stop()
		mu.Unlock()
		connected()
	}
	get()
	resp, err := h.rt.RoundTrip(withGotConn(req, ctx, get, acquired))
	mu.Lock()
	generation++
	timer.Stop()
	result := holdTry{err: err, got: got, aborted: expired && !got}
	mu.Unlock()
	if err != nil {
		cancel()
		return result
	}
	resp.Body = holdResponseBody(resp.Body, cancel)
	return holdTry{resp: resp, got: true}
}

// holdResponse ends a held try's context when its body is closed.
type holdResponse struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b holdResponse) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// holdUpgrade is holdResponse for a switched protocol: the proxy needs
// the body's write half (io.ReadWriteCloser) to carry an upgrade.
type holdUpgrade struct {
	holdResponse
	w io.Writer
}

func (b holdUpgrade) Write(p []byte) (int, error) { return b.w.Write(p) }

func holdResponseBody(body io.ReadCloser, cancel context.CancelFunc) io.ReadCloser {
	if body == nil {
		cancel()
		return nil
	}
	b := holdResponse{ReadCloser: body, cancel: cancel}
	if rw, ok := body.(io.ReadWriteCloser); ok {
		return holdUpgrade{holdResponse: b, w: rw}
	}
	return b
}
