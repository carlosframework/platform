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
	draining  atomic.Bool
	queueStop chan struct{}
	mu        sync.Mutex
	// barrier: closed under mu by DrainConnections; a request arriving
	// after it is refused, never counted or forwarded. It also marks
	// §25's drain as on until EndConnectionDrain, for the guard.
	barrier bool
	// ingress: the fixed box's ingress drain is on (W6, ingressdrain.go).
	// Set once under mu and never cleared: the stop it is for follows.
	ingress bool
	next    uint64
	// ended counts the requests that have finished, for step 3's report.
	ended  uint64
	active map[uint64]trackedRequest
	// changed is closed and replaced whenever a request ends.
	changed chan struct{}
	servers []*http.Server
}

// trackedRequest is one request in flight: its cancel, the connection it
// arrived on (nil when the server was not registered with serve), and
// the writer it was tracked with, through which cutBefore ends its stream
// alone.
type trackedRequest struct {
	cancel context.CancelFunc
	conn   net.Conn
	w      http.ResponseWriter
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
	d.active[id] = trackedRequest{cancel: cancel, conn: c, w: w}
	d.mu.Unlock()
	if d.draining.Load() {
		w.Header().Set("Connection", "close")
	}
	return r.WithContext(ctx), func() {
		d.mu.Lock()
		delete(d.active, id)
		d.ended++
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

// cut ends every request still in flight: its context is cancelled and
// its connection closed (a hijacked one included). It returns how many.
func (d *connDrain) cut() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.active {
		t.cancel()
		if t.conn != nil {
			_ = t.conn.Close()
		}
	}
	return len(d.active)
}

// boundary is the drain cohort's limit (hub HA spec §3.2): the id of the
// last request tracked so far. Every request tracked from now on has a
// larger id, so ids at or below it are the requests admitted before.
func (d *connDrain) boundary() uint64 {
	limit, _ := d.cohort()
	return limit
}

// cohort is boundary and, taken under the same lock, how many requests
// are in flight at it (all of them at or below it).
func (d *connDrain) cohort() (uint64, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.next, len(d.active)
}

// waitIdleBefore is waitIdle for the cohort only: it waits until no
// request with an id at or below limit is in flight, or until done fires.
// Requests tracked after the boundary do not hold it.
func (d *connDrain) waitIdleBefore(limit uint64, done <-chan struct{}) bool {
	var left []uint64
	d.mu.Lock()
	for id := range d.active {
		if id <= limit {
			left = append(left, id)
		}
	}
	d.mu.Unlock()
	for {
		d.mu.Lock()
		// The cohort only shrinks: nothing at or below limit is tracked
		// again, so only the ids still left need checking.
		left = slices.DeleteFunc(left, func(id uint64) bool {
			_, ok := d.active[id]
			return !ok
		})
		if len(left) == 0 {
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

// cutBefore is cut for the cohort only, and connection-aware. Each
// request with an id at or below limit is ended on its own stream first:
// its read and write deadlines are set in the past through its writer
// (http.ResponseController), so a handler blocked reading the body (an
// upload stalled in replicaReplayableBody's io.ReadFull) or writing the
// response returns an error, and an HTTP/2 stream is reset (RST_STREAM)
// while its connection carries on. Then its context is cancelled, and its
// connection is closed only when no newer request shares it: an HTTP/1
// connection carries one request at a time, so it closes as under cut, a
// hijacked one included. Newer requests are left running. It returns how
// many it cut and does not wait for them: the caller joins with
// waitIdleBefore, under its own deadline.
//
// The deadlines are set under d.mu: a request still in active has not
// passed its untrack, so its handler has not returned and its writer is
// still live (an HTTP/2 writer must not be used after its handler
// returns).
func (d *connDrain) cutBefore(limit uint64) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	shared := make(map[net.Conn]bool)
	for id, t := range d.active {
		if id > limit && t.conn != nil {
			shared[t.conn] = true
		}
	}
	n := 0
	for id, t := range d.active {
		if id > limit {
			continue
		}
		n++
		if t.w != nil {
			rc := http.NewResponseController(t.w)
			_ = rc.SetReadDeadline(cutDeadline)
			_ = rc.SetWriteDeadline(cutDeadline)
		}
		t.cancel()
		if t.conn != nil && !shared[t.conn] {
			_ = t.conn.Close()
		}
	}
	return n
}

// cutDeadline is the past deadline cutBefore sets: a deadline already
// passed fires at once (an HTTP/2 stream resets as the call returns).
var cutDeadline = time.Unix(1, 0)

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
// EndConnectionDrain. It refuses with ErrIngressDrainOn, changing nothing,
// while the ingress drain is on (W6 §4.3).
func (e *Edge) DrainConnections(ctx context.Context, bound time.Duration) (int, error) {
	d := &e.conns
	d.mu.Lock()
	if d.ingress {
		d.mu.Unlock()
		return 0, ErrIngressDrainOn
	}
	// Under mu, as EndConnectionDrain's transition is: a cancellation
	// cannot interleave with it.
	d.barrier = true
	d.startDraining()
	for _, s := range d.servers {
		s.SetKeepAlivesEnabled(false)
	}
	d.mu.Unlock()
	e.closeAllHeld()
	wctx, wcancel := context.WithTimeout(ctx, bound)
	defer wcancel()
	if d.waitIdle(wctx.Done()) {
		return 0, nil
	}
	n := d.cut()
	jctx, jcancel := context.WithTimeout(context.Background(), drainJoinBound)
	defer jcancel()
	if !d.waitIdle(jctx.Done()) {
		return n, ErrDrainNotIdle
	}
	return n, nil
}

// EndConnectionDrain undoes DrainConnections (drain --cancel): the barrier
// opens, keep-alives come back and responses no longer close their
// connections. While the ingress drain is on it does nothing: the
// guard refused DrainConnections, so there is nothing of §25's to undo,
// and Connection: close and the servers belong to the ingress drain.
func (e *Edge) EndConnectionDrain() {
	d := &e.conns
	d.mu.Lock()
	if d.ingress {
		d.mu.Unlock()
		return
	}
	// The whole transition happens under mu, so an ingress drain cannot
	// start between the barrier opening and Connection: close turning
	// off, and then have its Connection: close undone.
	d.barrier = false
	if endConnectionDrainGap != nil {
		endConnectionDrainGap()
	}
	d.draining.Store(false)
	d.queueStop = nil
	for _, s := range d.servers {
		s.SetKeepAlivesEnabled(true)
	}
	d.mu.Unlock()
}

// endConnectionDrainGap is a test seam inside EndConnectionDrain's
// transition.
var endConnectionDrainGap func()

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
// (§25.4 step 4), and returns how many it closed.
func (e *Edge) closeAllHeld() int {
	if e.held == nil {
		return 0
	}
	n := 0
	for _, h := range e.held.hosts() {
		n += e.held.closeHost(h)
	}
	return n
}
