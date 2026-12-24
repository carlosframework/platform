package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/consolebackup"
)

// How long each step of a graceful stop may take. console.service names no
// TimeoutStopSec (the unit is written on each console box and is in no
// repo), so systemd's DefaultTimeoutStopSec applies: SIGTERM, then SIGKILL
// 90 s later. The adopt pass's `systemctl try-restart` waits for that stop
// before its settle window starts. The worst case here is drain 20 s + cut
// grace 2 s + workers 10 s + the policy lease release's own 5 s budget
// (policyLeaseReleaseBudget) + the database's last copy 10 s = 47 s, well
// inside the 90.
//
// The drain is the one a roll feels: the listener closes as the stop
// starts, so for as long as a request is still running the edge in front
// gets refused connections. An ordinary page or API call finishes in well
// under a second; 20 s also covers a policy write's signing attempt
// (policyAttemptWindow, 10 s). A longer upload or stream is cut.
const (
	stopDrainBound  = 20 * time.Second
	stopCutGrace    = 2 * time.Second
	stopWorkerBound = 10 * time.Second
	stopBackupBound = 10 * time.Second
)

// consoleStop is the console's graceful stop (SIGTERM or SIGINT), in order:
//
//  1. Stop accepting and drain: http.Server.Shutdown closes the listener at
//     once (a new connection is refused) and waits for the requests in
//     flight, for up to drain. Upgraded connections (the WebSocket doors:
//     interactive sessions, run and demo box legs), which Shutdown does not
//     track, are closed as it starts, so their handlers wind down inside the
//     same bound. At the bound, whatever still runs is named in the log and
//     cut: request contexts cancelled, connections closed, and cutGrace for
//     the handlers to return.
//
//  2. Close worker admission (a worker started from here on never runs),
//     cancel the background workers' context and the HA capacity observer's,
//     and wait for both for up to workerWait, naming any worker that did not
//     return.
//
//  3. Release the app policy writer lease, so a successor need not wait out
//     its TTL, and only once the capacity observer has been joined (the
//     order the stand-down has always kept). An observer still running
//     leaves the lease to expire instead.
//
//  4. Copy the database's last changes to the bucket and release the copy's
//     lock (internal/consolebackup), when the console keeps a copy. Last,
//     so nothing is left to write to the database.
//
// A second signal stops waiting: what is running is named and cut, and the
// process exits 1. Taken before the release decision, it also leaves the
// lease to expire. Taken while a release is under way, the stop exits
// without waiting for it, but a release request already sent to the store
// cannot be called back, so the lease may be released anyway.
type consoleStop struct {
	srv *http.Server // nil until serving: a stop before it has no requests to drain
	// also are listeners srv serves beside the main one (the fleet socket):
	// one Shutdown closes and drains them all, and a failure of one is
	// logged, never the console's exit.
	also           []net.Listener
	reqs           *requests
	cancelRequests context.CancelFunc

	work         *workers
	stopCapacity func()
	capacityDone <-chan struct{}
	release      func(context.Context)
	backup       *consolebackup.Runner // nil when the console keeps no copy

	drain, cutGrace, workerWait time.Duration
	logf                        func(string, ...any)
	now                         func() time.Time
}

// attach makes h the server a stop drains: request contexts derive from one
// the cut cancels, each handler is counted while it runs, and upgraded
// connections are tracked so the stop can close them.
func (p *consoleStop) attach(h *http.Server) {
	reqCtx, cancel := context.WithCancel(context.Background())
	p.reqs = newRequests(p.now)
	p.cancelRequests = cancel
	h.BaseContext = func(net.Listener) context.Context { return reqCtx }
	connCtx := h.ConnContext
	h.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		if connCtx != nil {
			ctx = connCtx(ctx, c)
		}
		return context.WithValue(ctx, connKey{}, c)
	}
	connState := h.ConnState
	h.ConnState = func(c net.Conn, st http.ConnState) {
		if connState != nil {
			connState(c, st)
		}
		if st == http.StateHijacked {
			p.reqs.hijacked(c)
		}
	}
	h.Handler = p.reqs.wrap(h.Handler)
	h.RegisterOnShutdown(func() {
		if n := p.reqs.closeHijacked(); n > 0 {
			p.logf("console: stop: closed %d upgraded connection(s) (WebSocket sessions and box legs)", n)
		}
	})
	p.srv = h
}

// untilServing handles a signal that arrives while serve is still starting
// (workers running, nothing listening yet): the same stop with no requests
// to drain, then exit. The returned handOff is called just before serving;
// it returns once the early handler has stood down, or never if a signal
// already started a stop (exit ends the process).
func (p *consoleStop) untilServing(sigs <-chan os.Signal, exit func(int)) (handOff func()) {
	early := *p // no server yet; main may set p.srv while this goroutine waits
	taken := make(chan struct{})
	go func() {
		select {
		case sig := <-sigs:
			early.logf("console: %v before serving: stopping", sig)
			code := 0
			if early.stop(sigs) {
				code = 1
			}
			exit(code)
		case taken <- struct{}{}:
		}
	}()
	return func() { <-taken }
}

// serve serves ln until a signal (or a failed Serve), then stops, and
// returns the exit status: 0 after a requested stop, even one whose bound
// cut something (the log names it); 1 after a second signal or when Serve
// itself failed.
func (p *consoleStop) serve(ln net.Listener, sigs <-chan os.Signal) int {
	for _, l := range p.also {
		go func() {
			if err := p.srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				p.logf("console: %s stopped serving: %v; the main listener carries on", l.Addr(), err)
			}
		}()
	}
	served := make(chan error, 1)
	go func() { served <- p.srv.Serve(ln) }()
	code := 0
	select {
	case sig := <-sigs:
		p.logf("console: %v: stopping", sig)
	case err := <-served:
		p.logf("console: serving failed: %v; stopping", err)
		code = 1
	}
	if p.stop(sigs) {
		code = 1
	}
	return code
}

// stopRun is one stop in progress. Its goroutine is the only reader of sigs
// from the first signal on, and it reads them only inside await and
// pending, so whether a second signal has been taken (forced) is decided in
// one place, in order with the waits, the release decision and the exit
// status: no other goroutine can hold a signal it has taken but not yet
// acted on.
type stopRun struct {
	*consoleStop
	sigs   <-chan os.Signal
	force  context.Context // cancelled by a second signal
	cancel context.CancelFunc
	forced bool
}

// hurry acts on a second signal: every wait derived from force ends.
func (r *stopRun) hurry(sig os.Signal) {
	if r.forced {
		return
	}
	r.forced = true
	r.logf("console: %v again: stopping now", sig)
	r.cancel()
}

// pending takes a second signal already queued, without waiting.
func (r *stopRun) pending() {
	select {
	case sig := <-r.sigs:
		r.hurry(sig)
	default:
	}
}

// await waits for done until ctx (derived from force) ends, taking a second
// signal if one comes, and reports whether done was closed. A done already
// closed wins over a ctx already ended.
func (r *stopRun) await(ctx context.Context, done <-chan struct{}) bool {
	for {
		select {
		case <-done:
			return true
		default:
		}
		select {
		case <-done:
			return true
		case <-ctx.Done():
			return closed(done)
		case sig := <-r.sigs:
			r.hurry(sig)
		}
	}
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// stop runs the four steps and reports whether a second signal cut it short.
func (p *consoleStop) stop(sigs <-chan os.Signal) (forced bool) {
	force, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &stopRun{consoleStop: p, sigs: sigs, force: force, cancel: cancel}
	if p.srv != nil {
		r.drainRequests()
	}
	capacityJoined := r.stopWorkers()
	if r.releasePolicy(capacityJoined) || r.stopBackup() {
		return true
	}
	p.logf("console: stopped")
	return false
}

// stopBackup is the database's last copy. It reports whether a second signal
// cut it short; the copy's lock then runs out by itself.
func (r *stopRun) stopBackup() (forced bool) {
	if r.backup == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(r.force, stopBackupBound)
	defer cancel()
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		err = r.backup.Stop(ctx)
	}()
	if !r.await(r.force, done) || r.forced {
		r.logf("console: stop: exiting during the database's last copy (second signal)")
		return true
	}
	if err != nil {
		r.logf("console: stop: the database's last changes may not be in the bucket, and the next start copies them: %v", err)
	}
	return false
}

// releasePolicy is the policy writer lease's release, when it is due one. It
// reports whether a second signal cut it short.
func (r *stopRun) releasePolicy(capacityJoined bool) (forced bool) {
	p := r.consoleStop
	// The release decision. A second signal queued by now counts.
	r.pending()
	switch {
	case r.forced:
		p.logf("console: stop: the policy writer lease was not released (second signal); a successor waits out its TTL")
		return true
	case !capacityJoined:
		p.logf("console: stop: the HA capacity observer did not stop within %s; the policy writer lease was not released and expires on its own", p.workerWait)
		return false
	}
	// From here a release is issued. A second signal stops the wait for it,
	// and the exit status is 1, but cannot undo a release request already
	// sent: the lease may be released anyway.
	released := make(chan struct{})
	go func() {
		defer close(released)
		p.release(r.force)
	}()
	if !r.await(r.force, released) || r.forced {
		p.logf("console: stop: exiting during the policy writer lease release (second signal); a release already sent may still land, otherwise a successor waits out its TTL")
		return true
	}
	r.pending()
	return r.forced
}

// why names what ended a wait early: the second signal, or else the bound.
func (r *stopRun) why(bound string) string {
	if r.forced {
		return "at the second signal"
	}
	return bound
}

func (r *stopRun) drainRequests() {
	p := r.consoleStop
	p.logf("console: stop: not accepting connections; draining requests for up to %s", p.drain)
	ctx, cancel := context.WithTimeout(r.force, p.drain)
	defer cancel()
	shut := make(chan struct{})
	var shutErr error
	go func() {
		defer close(shut)
		shutErr = p.srv.Shutdown(ctx)
	}()
	// Shutdown does not wait for upgraded connections' handlers; they were
	// closed as it started and wind down in the second wait.
	if r.await(ctx, shut) && shutErr == nil && r.await(ctx, p.reqs.run.done()) {
		return
	}
	left := p.reqs.run.labels()
	p.logf("console: stop: cut %d request(s) still running %s: %s", len(left), r.why(fmt.Sprintf("after %s", p.drain)), strings.Join(left, ", "))
	p.cancelRequests()
	p.srv.Close()
	p.reqs.closeHijacked()
	if r.forced {
		return
	}
	gctx, gcancel := context.WithTimeout(r.force, p.cutGrace)
	defer gcancel()
	if !r.await(gctx, p.reqs.run.done()) {
		left := p.reqs.run.labels()
		p.logf("console: stop: %d handler(s) still running %s after the cut, left to the exit: %s", len(left), p.cutGrace, strings.Join(left, ", "))
	}
}

// stopWorkers closes admission, cancels the workers and the capacity
// observer and waits for both; it reports whether the observer was joined.
func (r *stopRun) stopWorkers() bool {
	p := r.consoleStop
	p.work.run.closeAdmission()
	p.work.cancel()
	p.stopCapacity()
	ctx, cancel := context.WithTimeout(r.force, p.workerWait)
	defer cancel()
	if !r.await(ctx, p.work.run.done()) {
		left := p.work.run.labels()
		p.logf("console: stop: %d background worker(s) did not stop %s, cut: %s", len(left), r.why(fmt.Sprintf("within %s", p.workerWait)), strings.Join(left, ", "))
	}
	return r.await(ctx, p.capacityDone)
}

// workers runs the console's background loops on one context, so a stop
// cancels them together and can wait for them with a bound.
type workers struct {
	ctx    context.Context
	cancel context.CancelFunc
	run    *running
}

func newWorkers(parent context.Context, now func() time.Time) *workers {
	ctx, cancel := context.WithCancel(parent)
	return &workers{ctx: ctx, cancel: cancel, run: newRunning(now)}
}

// Go runs f(ctx) in its own goroutine, named so a stop that outlasts its
// bound can say which worker it cut. Once a stop has closed admission, f
// never runs and Go reports false.
func (w *workers) Go(name string, f func(context.Context)) bool {
	e := w.run.start(name)
	if e == nil {
		return false
	}
	go func() {
		defer w.run.end(e)
		f(w.ctx)
	}()
	return true
}

// Spawn is Go for an entry point that does its setup synchronously, starts
// its own goroutine and returns a channel closed when that goroutine ends
// (StartVerifyReader): start runs in the caller, and the worker counts as
// running until the channel closes. Once admission is closed, start is
// never called.
func (w *workers) Spawn(name string, start func(context.Context) <-chan struct{}) bool {
	e := w.run.start(name)
	if e == nil {
		return false
	}
	done := start(w.ctx)
	go func() {
		defer w.run.end(e)
		<-done
	}()
	return true
}

// requests counts the handlers running and the connections they upgraded.
type requests struct {
	run *running

	mu      sync.Mutex
	conns   map[net.Conn]struct{}
	closing bool
}

type connKey struct{}

func newRequests(now func() time.Time) *requests {
	return &requests{run: newRunning(now), conns: map[net.Conn]struct{}{}}
}

// wrap counts h's handlers. The writer and request pass through unchanged.
// Only the path is logged at a cut, never the query string.
func (q *requests) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e := q.run.start(r.Method + " " + r.URL.Path)
		defer q.run.end(e)
		if c, ok := r.Context().Value(connKey{}).(net.Conn); ok {
			defer q.forget(c)
		}
		h.ServeHTTP(w, r)
	})
}

// hijacked records a connection a handler took over; once the stop has
// started it is closed at once instead.
func (q *requests) hijacked(c net.Conn) {
	q.mu.Lock()
	if q.closing {
		q.mu.Unlock()
		c.Close()
		return
	}
	q.conns[c] = struct{}{}
	q.mu.Unlock()
}

// forget drops c when the handler that may have upgraded it returns.
func (q *requests) forget(c net.Conn) {
	q.mu.Lock()
	delete(q.conns, c)
	q.mu.Unlock()
}

// closeHijacked closes every upgraded connection and every one upgraded
// from now on, and returns how many it closed now.
func (q *requests) closeHijacked() int {
	q.mu.Lock()
	q.closing = true
	conns := make([]net.Conn, 0, len(q.conns))
	for c := range q.conns {
		conns = append(conns, c)
	}
	clear(q.conns)
	q.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
	return len(conns)
}

// running is a set of labelled things in progress, waited on with a bound.
// Not a sync.WaitGroup: an add after a wait has begun (a request read just
// as the server closes) is legal here, unless admission has been closed.
type running struct {
	now func() time.Time

	mu       sync.Mutex
	set      map[*runEntry]struct{}
	empty    chan struct{} // made by the first done; closed once the set is empty
	emptied  bool
	refusing bool // admission closed: start returns nil
}

type runEntry struct {
	label string
	since time.Time
}

func newRunning(now func() time.Time) *running {
	return &running{now: now, set: map[*runEntry]struct{}{}}
}

// start adds label, or returns nil once admission is closed.
func (r *running) start(label string) *runEntry {
	e := &runEntry{label: label, since: r.now()}
	r.mu.Lock()
	if r.refusing {
		r.mu.Unlock()
		return nil
	}
	if r.emptied {
		// A wait already saw the set empty and returned; the next one
		// waits afresh.
		r.empty, r.emptied = nil, false
	}
	r.set[e] = struct{}{}
	r.mu.Unlock()
	return e
}

func (r *running) end(e *runEntry) {
	r.mu.Lock()
	delete(r.set, e)
	r.signalLocked()
	r.mu.Unlock()
}

func (r *running) signalLocked() {
	if r.empty != nil && !r.emptied && len(r.set) == 0 {
		r.emptied = true
		close(r.empty)
	}
}

// closeAdmission makes every later start return nil, so the set can only
// shrink and a done that closes stays true.
func (r *running) closeAdmission() {
	r.mu.Lock()
	r.refusing = true
	r.mu.Unlock()
}

// done returns a channel closed once nothing is running. Before admission is
// closed, a later start makes the next done a fresh channel.
func (r *running) done() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.empty == nil {
		r.empty = make(chan struct{})
		r.signalLocked()
	}
	return r.empty
}

// labels names what is still running, oldest first, with how long each has
// run.
func (r *running) labels() []string {
	r.mu.Lock()
	entries := make([]*runEntry, 0, len(r.set))
	for e := range r.set {
		entries = append(entries, e)
	}
	r.mu.Unlock()
	sort.Slice(entries, func(i, j int) bool { return entries[i].since.Before(entries[j].since) })
	now := r.now()
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = fmt.Sprintf("%s (%s)", e.label, now.Sub(e.since).Round(time.Second))
	}
	return out
}
