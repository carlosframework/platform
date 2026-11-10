package edge

// The drain driver's edge half (region HA spec §25.4 steps 1, 3.4 and 4):
// the boxes whose acknowledgement a drain needs, the successor set a move
// chooses from, and the connection drain. The driver is internal/host's
// hadrain.go; nothing here runs unless it asks.

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/registry"
)

// DrainAckPeers is every other box with an edges file in this edge's fold,
// by its key, whatever the file's age. It only ADDS to a drain's
// acknowledgement population: the population is the verb's list, read once
// from its own listing of control/edges/ and carried in the drain request
// (§25.4 step 1; held floor capability ruling, 2026-11-10). The fold is a
// last-good routing map, so its completeness is never evidence: a failed
// LIST, unreadable files or a poll not yet run leave it as it was. A box
// the fold adds (one that published after the verb's listing) is asked
// like any other. Memory only. Sorted.
func (e *Edge) DrainAckPeers() []string {
	m := e.homes.Load()
	if m == nil {
		return nil
	}
	var out []string
	for key := range m.snapshot().files {
		box := strings.TrimSuffix(strings.TrimPrefix(key, edgesPrefix), ".json")
		if box == "" || box == m.self {
			continue
		}
		out = append(out, box)
	}
	slices.Sort(out)
	return out
}

// DrainSnapshot is the wake snapshot a move chooses its successor from
// (§25.4 step 3.4: ChooseRoomiest over the eligible serving set, §6.3).
// This box is draining, so it is local-denied and never in Serving.
func (e *Edge) DrainSnapshot(rt registry.Route) boxchoice.WakeSnapshot {
	m := e.homes.Load()
	s := m.wakeSnapshot(rt, time.Now())
	s.LocalDenied = true
	serving := s.Serving[:0:0]
	for _, c := range s.Serving {
		if c.BoxID != s.Self {
			serving = append(serving, c)
		}
	}
	s.Serving = serving
	return s
}

// drainJoinBound is how long DrainConnections waits, after it has ended
// the requests still running at its bound, for their handlers to return.
// A var so a test can shorten it.
var drainJoinBound = 10 * time.Second

// connDrain is the edge's connection drain (§25.4 step 4): every request
// ServeHTTP serves is counted, and can be ended, while the edge runs.
//
// The common path takes one mutex twice per request (register and
// unregister) and allocates a cancellable context; no header is set and
// nothing is refused unless a drain is running.
type connDrain struct {
	// draining: responses say Connection: close.
	draining atomic.Bool
	mu       sync.Mutex
	// barrier: closed under mu by DrainConnections; a request arriving
	// after it is refused, never counted or forwarded.
	barrier bool
	next    uint64
	active  map[uint64]trackedRequest
	// changed is closed and replaced whenever a request ends.
	changed chan struct{}
	servers []*http.Server
}

// trackedRequest is one request in flight: its cancel, and the connection
// it arrived on (nil when the server was not registered with serve).
type trackedRequest struct {
	cancel context.CancelFunc
	conn   net.Conn
}

type drainConnKey struct{}

// track counts r until the returned func runs, and makes its context
// cancellable and its connection closable by the drain's bound. ok is
// false once the drain's barrier is closed: the caller refuses r. While
// draining, the response says Connection: close (HTTP/2 reads it as a
// graceful GOAWAY).
//
// The returned func only stops counting r: it does not cancel r's
// context. That context is a child of the inbound one, which ends when
// the request ends, and a request can outlive Edge.ServeHTTP's return
// (a wrapping handler, or the upgrade reservation's backstop, which must
// fire at the request's end and not at ServeHTTP's). Only the drain's
// bound cancels it early.
func (d *connDrain) track(w http.ResponseWriter, r *http.Request) (*http.Request, func(), bool) {
	c, _ := r.Context().Value(drainConnKey{}).(net.Conn)
	d.mu.Lock()
	if d.barrier {
		d.mu.Unlock()
		return r, func() {}, false
	}
	ctx, cancel := context.WithCancel(r.Context())
	if d.active == nil {
		d.active = make(map[uint64]trackedRequest)
	}
	d.next++
	id := d.next
	d.active[id] = trackedRequest{cancel: cancel, conn: c}
	d.mu.Unlock()
	if d.draining.Load() {
		w.Header().Set("Connection", "close")
	}
	return r.WithContext(ctx), func() {
		d.mu.Lock()
		delete(d.active, id)
		if d.changed != nil {
			close(d.changed)
			d.changed = nil
		}
		d.mu.Unlock()
	}, true
}

// serve registers the edge's listeners' servers: their idle keep-alive
// connections are closed by the drain, and each request's connection is
// recorded (ConnContext, chained after any already set) so the drain can
// close it at its bound.
func (d *connDrain) serve(srvs ...*http.Server) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, srv := range srvs {
		previous := srv.ConnContext
		srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
			if previous != nil {
				ctx = previous(ctx, c)
			}
			return context.WithValue(ctx, drainConnKey{}, c)
		}
		d.servers = append(d.servers, srv)
	}
}

// waitIdle waits until no request is in flight, or until done fires.
func (d *connDrain) waitIdle(done <-chan struct{}) bool {
	for {
		d.mu.Lock()
		if len(d.active) == 0 {
			d.mu.Unlock()
			return true
		}
		if d.changed == nil {
			d.changed = make(chan struct{})
		}
		ch := d.changed
		d.mu.Unlock()
		select {
		case <-ch:
		case <-done:
			return false
		}
	}
}

// ErrDrainNotIdle is a connection drain that could not establish zero
// requests in flight: handlers still running after their contexts were
// cancelled and their connections closed.
var ErrDrainNotIdle = errors.New("connection drain: requests are still in flight after their connections were closed")

// DrainConnections is §25.4 step 4's connection drain, a barrier:
//
//  1. from now no new request is served (the barrier: today's 503 with
//     Retry-After through the bounded exit), every response says
//     Connection: close, idle keep-alive connections are closed, and the
//     edge-held streams still open here are closed at an event boundary;
//  2. it waits up to bound for the requests still in flight (forwarded
//     requests, streams, WebSockets) to finish;
//  3. those still running at the bound, or when ctx ends, are ended: their
//     contexts are cancelled and their connections closed (a hijacked
//     WebSocket included). Their number is returned: the report's
//     connections closed at the bound;
//  4. it joins them: their handlers must return within drainJoinBound, or
//     the drain fails with ErrDrainNotIdle.
//
// On success nothing is in flight and nothing new is admitted until
// EndConnectionDrain.
func (e *Edge) DrainConnections(ctx context.Context, bound time.Duration) (int, error) {
	d := &e.conns
	d.mu.Lock()
	d.barrier = true
	srvs := append([]*http.Server(nil), d.servers...)
	d.mu.Unlock()
	d.draining.Store(true)
	for _, s := range srvs {
		s.SetKeepAlivesEnabled(false)
	}
	e.closeAllHeld()
	wctx, wcancel := context.WithTimeout(ctx, bound)
	defer wcancel()
	if d.waitIdle(wctx.Done()) {
		return 0, nil
	}
	d.mu.Lock()
	n := len(d.active)
	for _, t := range d.active {
		t.cancel()
		if t.conn != nil {
			_ = t.conn.Close()
		}
	}
	d.mu.Unlock()
	jctx, jcancel := context.WithTimeout(context.Background(), drainJoinBound)
	defer jcancel()
	if !d.waitIdle(jctx.Done()) {
		return n, ErrDrainNotIdle
	}
	return n, nil
}

// EndConnectionDrain undoes DrainConnections (drain --cancel): the barrier
// opens, keep-alives come back and responses no longer close their
// connections.
func (e *Edge) EndConnectionDrain() {
	d := &e.conns
	d.mu.Lock()
	d.barrier = false
	srvs := append([]*http.Server(nil), d.servers...)
	d.mu.Unlock()
	d.draining.Store(false)
	for _, s := range srvs {
		s.SetKeepAlivesEnabled(true)
	}
}

// InFlight is the requests ServeHTTP is serving now.
func (e *Edge) InFlight() int {
	e.conns.mu.Lock()
	defer e.conns.mu.Unlock()
	return len(e.conns.active)
}

// CloseHeldHost closes host's edge-held streams on this edge at their next
// event boundary (the held task writes only whole events, and its close
// arm runs between them), so each browser reconnects with Last-Event-ID
// to the confirmed holder (§25.4 step 3.5, R3.5). Memory only.
func (e *Edge) CloseHeldHost(host string) {
	if e.held != nil {
		e.held.closeHost(host)
	}
}

// closeAllHeld closes every edge-held stream on this edge the same way
// (§25.4 step 4).
func (e *Edge) closeAllHeld() {
	if e.held == nil {
		return
	}
	for _, h := range e.held.hosts() {
		e.held.closeHost(h)
	}
}
