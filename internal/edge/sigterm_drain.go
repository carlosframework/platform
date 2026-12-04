package edge

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"
)

// SigtermDrain is the public servers' SIGTERM shutdown (hub HA S4):
// stop accepting at once, then serve every connection already accepted
// to completion, within the caller's bound, and only then shut down.
//
// http.Server.Shutdown alone is not enough once the listening sockets
// outlive the process (the unit's file-descriptor store). It closes the
// listeners and then drops, without an answer, any request it reads after
// it began: a connection accepted a moment before SIGTERM whose TLS
// handshake or request headers were still arriving is closed with
// nothing sent, and the client sees EOF (net/http's conn.serve returns on
// shuttingDown after readRequest). Those clients did reach the edge; with
// the store keeping the socket, every later one queues for the next
// process instead. So the order here is:
//
//  1. Each public listener's accept gate closes this process's copy of the
//     listening socket (the store's copy stays open, so new connections
//     queue in the kernel for the next process) and parks the server's
//     accept loop, which has by then registered every connection it
//     accepted.
//  2. Keep-alives go off: idle HTTP/1 connections close, and every
//     response from here carries Connection: close, so each connection
//     ends after the request it is serving.
//  3. It waits, within ctx, until every connection accepted has had its
//     request read: none is new (a new one older than 5 s counts as idle,
//     as in Shutdown), and none has just turned active with its request
//     not yet handed to the handler. That is the window net/http's
//     shuttingDown check (conn.serve, right after readRequest) closes
//     without an answer. Active requests are not waited for here.
//  4. Shutdown, within the same ctx: it sends HTTP/2 GOAWAY at once (an
//     idle HTTP/2 connection ignores keep-alives being off, Go issue
//     26303, and would otherwise take new streams until the process
//     exits), closes idle connections and waits for active requests.
//     Hijacked connections, WebSockets and tunnels, are not waited for.
type SigtermDrain struct {
	servers []*http.Server
	gates   []*acceptGate
	conns   *connTracker
}

// NewSigtermDrain gates lns (returned in the same order, to be served,
// wrapped by anything else, in place of the originals) and tracks the
// connection states of servers.
func NewSigtermDrain(servers []*http.Server, lns ...net.Listener) (*SigtermDrain, []net.Listener) {
	d := &SigtermDrain{servers: servers, conns: newConnTracker()}
	for _, s := range servers {
		s.ConnState = d.conns.hook(s.ConnState)
		s.ConnContext = d.conns.connContext(s.ConnContext)
		s.Handler = d.conns.handler(s.Handler)
	}
	out := make([]net.Listener, len(lns))
	for i, ln := range lns {
		g := newAcceptGate(ln)
		d.gates = append(d.gates, g)
		out[i] = g
	}
	return d, out
}

// Shutdown is steps 1 to 4. It returns once every server has shut down,
// or when ctx ends.
func (d *SigtermDrain) Shutdown(ctx context.Context) {
	d.serveAccepted(ctx)
	for _, s := range d.servers {
		_ = s.Shutdown(ctx)
	}
}

// serveAccepted is steps 1 to 3.
func (d *SigtermDrain) serveAccepted(ctx context.Context) {
	parked := make([]<-chan struct{}, 0, len(d.gates))
	for _, g := range d.gates {
		parked = append(parked, g.stop())
	}
	for _, s := range d.servers {
		s.SetKeepAlivesEnabled(false)
	}
	for _, p := range parked {
		select {
		case <-p:
		case <-ctx.Done():
			return
		}
	}
	d.conns.waitQuiet(ctx)
}

// acceptGate is a public listener that can stop accepting without ending
// its server's accept loop. stop closes the listener underneath (this
// process's copy) and makes Accept block instead of failing, until Close
// (Shutdown's) releases it with net.ErrClosed, which Serve reports as
// http.ErrServerClosed. An accept loop blocked in the gate has registered
// every connection the gate returned before (Serve tracks a connection
// before it accepts again), which is what parked reports.
type acceptGate struct {
	net.Listener
	mu        sync.Mutex
	stopped   bool
	parked    chan struct{}
	parkOnce  sync.Once
	closed    chan struct{}
	closeOnce sync.Once
}

func newAcceptGate(ln net.Listener) *acceptGate {
	return &acceptGate{Listener: ln, parked: make(chan struct{}), closed: make(chan struct{})}
}

func (g *acceptGate) Accept() (net.Conn, error) {
	c, err := g.Listener.Accept()
	if err == nil {
		return c, nil
	}
	g.mu.Lock()
	stopped := g.stopped
	g.mu.Unlock()
	if !stopped {
		return nil, err
	}
	g.parkOnce.Do(func() { close(g.parked) })
	<-g.closed
	return nil, net.ErrClosed
}

// stop closes the listener underneath, once, and returns parked: closed
// when the accept loop waits in the gate, or the gate is closed.
func (g *acceptGate) stop() <-chan struct{} {
	g.mu.Lock()
	first := !g.stopped
	g.stopped = true
	g.mu.Unlock()
	if first {
		_ = g.Listener.Close()
	}
	return g.parked
}

// Close releases a parked accept loop and closes the listener underneath
// (a second close of a stopped one is not an error here).
func (g *acceptGate) Close() error {
	g.closeOnce.Do(func() { close(g.closed) })
	g.parkOnce.Do(func() { close(g.parked) })
	g.mu.Lock()
	stopped := g.stopped
	g.stopped = true
	g.mu.Unlock()
	if stopped {
		return nil
	}
	return g.Listener.Close()
}

// connTracker follows the servers' connection states (http.Server's
// ConnState), and whether an active connection's request has reached the
// handler, for waitQuiet.
type connTracker struct {
	mu      sync.Mutex
	conns   map[net.Conn]trackedConn
	changed chan struct{}
}

type trackedConn struct {
	state http.ConnState
	since time.Time
	// handled: a request on this connection reached the handler since it
	// last turned active, so net/http's shuttingDown check is behind it.
	handled bool
}

// trackedConnKey is the request context key for the connection a request
// arrived on (connContext).
type trackedConnKey struct{}

// connContext returns a ConnContext function that records the connection
// in its context, after previous.
func (t *connTracker) connContext(previous func(context.Context, net.Conn) context.Context) func(context.Context, net.Conn) context.Context {
	return func(ctx context.Context, c net.Conn) context.Context {
		if previous != nil {
			ctx = previous(ctx, c)
		}
		return context.WithValue(ctx, trackedConnKey{}, c)
	}
}

// handler returns next (http.DefaultServeMux when nil) marking, as each
// request reaches it, that its connection's request is past the
// shuttingDown check.
func (t *connTracker) handler(next http.Handler) http.Handler {
	if next == nil {
		next = http.DefaultServeMux
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, ok := r.Context().Value(trackedConnKey{}).(net.Conn); ok {
			t.handled(c)
		}
		next.ServeHTTP(w, r)
	})
}

// handled marks c's request as handed to the handler.
func (t *connTracker) handled(c net.Conn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tc, ok := t.conns[c]
	if !ok || tc.state != http.StateActive || tc.handled {
		return
	}
	tc.handled = true
	t.conns[c] = tc
	close(t.changed)
	t.changed = make(chan struct{})
}

// staleNew is how long a connection may stay new (nothing read) before
// it counts as idle: http.Server.Shutdown's rule (Go issue 22682).
const staleNew = 5 * time.Second

func newConnTracker() *connTracker {
	return &connTracker{conns: map[net.Conn]trackedConn{}, changed: make(chan struct{})}
}

// hook returns a ConnState function that records each change, then calls
// previous.
func (t *connTracker) hook(previous func(net.Conn, http.ConnState)) func(net.Conn, http.ConnState) {
	return func(c net.Conn, s http.ConnState) {
		t.mu.Lock()
		switch s {
		case http.StateHijacked, http.StateClosed:
			delete(t.conns, c)
		default:
			prev, seen := t.conns[c]
			next := trackedConn{state: s, since: time.Now()}
			if seen && prev.state == s {
				next = prev
			}
			t.conns[c] = next
		}
		close(t.changed)
		t.changed = make(chan struct{})
		t.mu.Unlock()
		if previous != nil {
			previous(c, s)
		}
	}
}

// busy counts the connections waitQuiet waits for at now: new ones not
// yet stale, and active ones whose request has not reached the handler.
// It returns the channel closed at the next change.
func (t *connTracker) busy(now time.Time) (int, <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, c := range t.conns {
		switch {
		case c.state == http.StateActive && !c.handled:
			n++
		case c.state == http.StateNew && now.Sub(c.since) < staleNew:
			n++
		}
	}
	return n, t.changed
}

// waitQuiet returns when every tracked connection's request has been read
// and handed on (busy is zero), or when ctx ends. A new connection turning
// stale is noticed within a second.
func (t *connTracker) waitQuiet(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		n, changed := t.busy(time.Now())
		if n == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-tick.C:
		}
	}
}
