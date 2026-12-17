package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
)

// stopRig is a consoleStop wired to fakes that record what happened in
// which order: one worker that returns when its context ends, a capacity
// observer that is joined when cancelled, and a lease release.
type stopRig struct {
	t      *testing.T
	stop   *consoleStop
	sigs   chan os.Signal
	mu     sync.Mutex
	events []string
	logs   []string
}

func newStopRig(t *testing.T, drain, cutGrace, workerWait time.Duration) *stopRig {
	return buildStopRig(t, drain, cutGrace, workerWait, false)
}

// newBareStopRig has no worker and an observer already joined, for the
// tests about one worker or one signal, so nothing else races their bound.
func newBareStopRig(t *testing.T, drain, cutGrace, workerWait time.Duration) *stopRig {
	return buildStopRig(t, drain, cutGrace, workerWait, true)
}

func buildStopRig(t *testing.T, drain, cutGrace, workerWait time.Duration, bare bool) *stopRig {
	t.Helper()
	r := &stopRig{t: t, sigs: make(chan os.Signal, 2)}
	work := newWorkers(context.Background(), time.Now)
	capacityCtx, stopCapacity := context.WithCancel(work.ctx)
	capacityDone := make(chan struct{})
	if bare {
		close(capacityDone)
	} else {
		go func() {
			<-capacityCtx.Done()
			r.event("capacity joined")
			close(capacityDone)
		}()
		work.Go("loop", func(ctx context.Context) {
			<-ctx.Done()
			r.event("worker joined")
		})
	}
	// Registered first, so it runs after each test's own cleanups (which
	// free what the test held stuck): cancel and join the fixture's
	// goroutines.
	t.Cleanup(func() {
		work.cancel()
		stopCapacity()
		<-capacityDone
		<-work.run.done()
	})
	r.stop = &consoleStop{
		work:         work,
		stopCapacity: stopCapacity,
		capacityDone: capacityDone,
		release:      func(context.Context) { r.event("lease released") },
		drain:        drain,
		cutGrace:     cutGrace,
		workerWait:   workerWait,
		logf: func(format string, a ...any) {
			r.mu.Lock()
			r.logs = append(r.logs, fmt.Sprintf(format, a...))
			r.mu.Unlock()
		},
		now: time.Now,
	}
	return r
}

func (r *stopRig) event(e string) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
}

func (r *stopRig) eventList() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

func (r *stopRig) log() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.logs, "\n")
}

// serve attaches h through the production constructor and serves it on a
// loopback listener. It returns the address, a channel closed once Shutdown
// has closed the listener, and the serve result.
func (r *stopRig) serve(h http.Handler) (addr string, shutdownStarted <-chan struct{}, result <-chan int) {
	r.t.Helper()
	srv := console.NewHTTPServer(h)
	r.stop.attach(srv)
	started := make(chan struct{})
	// Shutdown runs its hooks after it has closed the listeners.
	srv.RegisterOnShutdown(func() { close(started) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		r.t.Fatal(err)
	}
	res := make(chan int, 1)
	go func() { res <- r.stop.serve(ln, r.sigs) }()
	return ln.Addr().String(), started, res
}

// guard fails the test rather than hang it when ch never delivers.
func guard[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: nothing after 30s", what)
		panic("unreachable")
	}
}

func indexOf(t *testing.T, events []string, e string) int {
	t.Helper()
	i := slices.Index(events, e)
	if i < 0 {
		t.Fatalf("no %q in %v", e, events)
	}
	return i
}

// A request in flight at SIGTERM completes; a new connection after the
// signal is refused; the workers and the capacity observer are joined after
// the drain, and the lease is released last.
func TestConsoleStopDrainsInFlightRequest(t *testing.T) {
	r := newStopRig(t, time.Minute, time.Minute, time.Minute)
	entered, proceed := make(chan struct{}), make(chan struct{})
	addr, shutdownStarted, result := r.serve(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		close(entered)
		<-proceed
		io.WriteString(w, "done")
		r.event("handler returned")
	}))
	type reply struct {
		status int
		body   string
		err    error
	}
	got := make(chan reply, 1)
	go func() {
		resp, err := http.Get("http://" + addr + "/slow")
		if err != nil {
			got <- reply{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		got <- reply{resp.StatusCode, string(b), err}
	}()
	guard(t, entered, "request entering the handler")
	r.sigs <- syscall.SIGTERM
	guard(t, shutdownStarted, "Shutdown starting")

	if c, err := net.Dial("tcp", addr); err == nil {
		c.Close()
		t.Fatal("a new connection was accepted after the signal")
	}
	select {
	case code := <-result:
		t.Fatalf("serve returned %d with a request still in flight", code)
	default:
	}
	if slices.Contains(r.eventList(), "lease released") {
		t.Fatal("the lease was released while a request was in flight")
	}

	close(proceed)
	rep := guard(t, got, "the in-flight reply")
	if rep.err != nil || rep.status != http.StatusOK || rep.body != "done" {
		t.Fatalf("in-flight request: status %d body %q err %v; want 200 \"done\"", rep.status, rep.body, rep.err)
	}
	if code := guard(t, result, "serve returning"); code != 0 {
		t.Fatalf("exit status %d, want 0", code)
	}
	ev := r.eventList()
	handler, worker, capacity, release := indexOf(t, ev, "handler returned"), indexOf(t, ev, "worker joined"), indexOf(t, ev, "capacity joined"), indexOf(t, ev, "lease released")
	if handler > worker || handler > capacity {
		t.Errorf("workers stopped before the drain finished: %v", ev)
	}
	if release < worker || release < capacity {
		t.Errorf("lease released before the workers and capacity observer were joined: %v", ev)
	}
	if strings.Contains(r.log(), "cut") {
		t.Errorf("a clean drain logged a cut:\n%s", r.log())
	}
}

// A handler that ignores its context and never returns is cut at the
// drain bound: the stop names it, the client's connection is closed, the
// lease is still released, and serve returns.
func TestConsoleStopCutsStuckHandlerAtBound(t *testing.T) {
	r := newStopRig(t, 50*time.Millisecond, 50*time.Millisecond, time.Minute)
	entered, unstick := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unstick) })
	addr, _, result := r.serve(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		close(entered)
		<-unstick
	}))
	clientErr := make(chan error, 1)
	go func() {
		resp, err := http.Get("http://" + addr + "/stuck?token=secret")
		if err == nil {
			resp.Body.Close()
		}
		clientErr <- err
	}()
	guard(t, entered, "request entering the handler")
	r.sigs <- syscall.SIGTERM
	if code := guard(t, result, "serve returning"); code != 0 {
		t.Fatalf("exit status %d, want 0", code)
	}
	if err := guard(t, clientErr, "the client"); err == nil {
		t.Error("the cut request's client got a response")
	}
	log := r.log()
	if !strings.Contains(log, "cut 1 request(s) still running after 50ms: GET /stuck (") {
		t.Errorf("the cut is not named:\n%s", log)
	}
	if strings.Contains(log, "secret") {
		t.Errorf("a query string reached the log:\n%s", log)
	}
	if !strings.Contains(log, "1 handler(s) still running 50ms after the cut") {
		t.Errorf("the handler left running is not named:\n%s", log)
	}
	ev := r.eventList()
	if indexOf(t, ev, "lease released") < indexOf(t, ev, "capacity joined") {
		t.Errorf("lease released before the capacity observer was joined: %v", ev)
	}
}

// Upgraded connections (the WebSocket doors), which Shutdown does not wait
// for, are closed as the stop starts, so a session cannot hold the drain to
// its bound.
func TestConsoleStopClosesUpgradedConnections(t *testing.T) {
	r := newStopRig(t, time.Hour, time.Hour, time.Minute)
	closedLogged := make(chan struct{})
	logf := r.stop.logf
	r.stop.logf = func(format string, a ...any) {
		logf(format, a...)
		if strings.Contains(format, "upgraded connection(s)") {
			close(closedLogged)
		}
	}
	upgraded := make(chan struct{})
	addr, _, result := r.serve(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: test\r\nConnection: Upgrade\r\n\r\n")
		buf.Flush()
		close(upgraded)
		_, _ = io.Copy(io.Discard, c) // until the connection is closed
		r.event("session returned")
	}))
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET /session HTTP/1.1\r\nHost: console\r\nUpgrade: test\r\nConnection: Upgrade\r\n\r\n")
	if line, err := bufio.NewReader(c).ReadString('\n'); err != nil || !strings.Contains(line, "101") {
		t.Fatalf("upgrade: %q %v", line, err)
	}
	guard(t, upgraded, "the upgrade")
	r.sigs <- syscall.SIGTERM
	if code := guard(t, result, "serve returning"); code != 0 {
		t.Fatalf("exit status %d, want 0", code)
	}
	ev := r.eventList()
	if indexOf(t, ev, "session returned") > indexOf(t, ev, "lease released") {
		t.Errorf("the session handler returned after the lease release: %v", ev)
	}
	// Shutdown runs its hooks on their own goroutines and does not wait for
	// them, and this one logs after it has closed the connection: serve can
	// return before the line is written (#1250).
	guard(t, closedLogged, "the log line for the closed session")
	if !strings.Contains(r.log(), "closed 1 upgraded connection(s)") {
		t.Errorf("the closed session is not logged:\n%s", r.log())
	}
	if strings.Contains(r.log(), "cut") {
		t.Errorf("the session was cut at the bound, not closed at the start:\n%s", r.log())
	}
}

// A second signal stops waiting: the stuck request is named and cut, the
// lease is left to expire, and the exit status is 1.
func TestConsoleStopSecondSignal(t *testing.T) {
	r := newStopRig(t, time.Hour, time.Hour, time.Hour)
	entered, unstick := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unstick) })
	addr, shutdownStarted, result := r.serve(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		close(entered)
		<-unstick
	}))
	go func() {
		if resp, err := http.Get("http://" + addr + "/stuck"); err == nil {
			resp.Body.Close()
		}
	}()
	guard(t, entered, "request entering the handler")
	r.sigs <- syscall.SIGTERM
	guard(t, shutdownStarted, "Shutdown starting")
	r.sigs <- os.Interrupt
	if code := guard(t, result, "serve returning"); code != 1 {
		t.Fatalf("exit status %d, want 1", code)
	}
	if slices.Contains(r.eventList(), "lease released") {
		t.Error("the lease was released after a second signal")
	}
	log := r.log()
	for _, want := range []string{"interrupt again: stopping now", "cut 1 request(s) still running at the second signal: GET /stuck (", "not released (second signal)"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
}

// A worker that ignores its context is named at the worker bound and the
// lease is still released, since the capacity observer was joined. An
// observer that is not joined keeps the lease from being released.
func TestConsoleStopWorkerBound(t *testing.T) {
	t.Run("stuck worker", func(t *testing.T) {
		r := newBareStopRig(t, time.Minute, time.Minute, 50*time.Millisecond)
		unstick := make(chan struct{})
		t.Cleanup(func() { close(unstick) })
		r.stop.work.Go("StartStuckPass", func(context.Context) { <-unstick })
		if r.stop.stop(r.sigs) {
			t.Fatal("reported a second signal")
		}
		if !strings.Contains(r.log(), "1 background worker(s) did not stop within 50ms, cut: StartStuckPass (") {
			t.Errorf("the stuck worker is not named:\n%s", r.log())
		}
		if !slices.Contains(r.eventList(), "lease released") {
			t.Error("the lease was not released")
		}
	})
	t.Run("capacity observer not joined", func(t *testing.T) {
		r := newBareStopRig(t, time.Minute, time.Minute, 50*time.Millisecond)
		r.stop.capacityDone = make(chan struct{}) // never closed
		if r.stop.stop(r.sigs) {
			t.Fatal("reported a second signal")
		}
		if slices.Contains(r.eventList(), "lease released") {
			t.Error("the lease was released before the capacity observer was joined")
		}
		if !strings.Contains(r.log(), "HA capacity observer did not stop") {
			t.Errorf("the skipped release is not logged:\n%s", r.log())
		}
	})
}

// A signal before serving begins stops the workers, releases the lease and
// exits 0; with no signal, handOff stands the early handler down so the
// next signal reaches serve.
func TestConsoleStopBeforeServing(t *testing.T) {
	t.Run("signal", func(t *testing.T) {
		r := newStopRig(t, time.Minute, time.Minute, time.Minute)
		exited := make(chan int, 1)
		r.stop.untilServing(r.sigs, func(code int) { exited <- code })
		r.sigs <- syscall.SIGTERM
		if code := guard(t, exited, "the early stop exiting"); code != 0 {
			t.Fatalf("exit status %d, want 0", code)
		}
		ev := r.eventList()
		if indexOf(t, ev, "lease released") < indexOf(t, ev, "capacity joined") || indexOf(t, ev, "lease released") < indexOf(t, ev, "worker joined") {
			t.Errorf("lease released before the joins: %v", ev)
		}
	})
	t.Run("hand off", func(t *testing.T) {
		r := newStopRig(t, time.Minute, time.Minute, time.Minute)
		handOff := r.stop.untilServing(r.sigs, func(code int) { t.Errorf("early stop exited %d", code) })
		handOff()
		r.sigs <- syscall.SIGTERM
		if len(r.sigs) != 1 {
			t.Fatal("the early handler took a signal after the hand-off")
		}
	})
}

// running.done is closed at once when nothing runs, a start after a done
// that saw it empty is waited for by the next done, and once admission is
// closed a start is refused.
func TestRunningDoneRearms(t *testing.T) {
	r := newRunning(time.Now)
	if !closed(r.done()) {
		t.Fatal("empty: done not closed")
	}
	e := r.start("late")
	if closed(r.done()) {
		t.Fatal("done closed with one running")
	}
	r.end(e)
	if !closed(r.done()) {
		t.Fatal("after end: done not closed")
	}
	r.closeAdmission()
	if r.start("later") != nil {
		t.Fatal("a start was admitted after admission closed")
	}
	if !closed(r.done()) {
		t.Fatal("a refused start reopened done")
	}
}

// testWorkers is a workers whose goroutines the test's cleanup cancels and
// joins.
func testWorkers(t *testing.T) *workers {
	t.Helper()
	w := newWorkers(context.Background(), time.Now)
	t.Cleanup(func() {
		w.cancel()
		<-w.run.done()
	})
	return w
}

// A second signal already queued when the waits have all finished is taken
// at the release decision: no release, exit status 1. The new stop takes it
// there whatever the scheduling. GOMAXPROCS(1) only makes it likely, not
// certain (the scheduler can still preempt), that the old asynchronous
// watcher had not run by then, which is how this test caught the old race.
func TestConsoleStopQueuedSecondSignalBeforeRelease(t *testing.T) {
	defer runtimeGOMAXPROCS(1)()
	r := newBareStopRig(t, time.Minute, time.Minute, time.Minute)
	r.sigs <- os.Interrupt
	if !r.stop.stop(r.sigs) {
		t.Fatal("a queued second signal did not make the stop forced")
	}
	if slices.Contains(r.eventList(), "lease released") {
		t.Fatal("the lease was released with a second signal queued")
	}
}

// A second signal while a worker is still running ends the worker wait,
// names the worker, and leaves the lease unreleased.
func TestConsoleStopSecondSignalDuringWorkerWait(t *testing.T) {
	r := newBareStopRig(t, time.Minute, time.Minute, time.Hour)
	cancelled, unstick := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unstick) })
	r.stop.work.Go("StartStuckPass", func(ctx context.Context) {
		<-ctx.Done()
		close(cancelled)
		<-unstick
	})
	forced := make(chan bool, 1)
	go func() { forced <- r.stop.stop(r.sigs) }()
	guard(t, cancelled, "the worker's cancellation")
	r.sigs <- os.Interrupt
	if !guard(t, forced, "the stop returning") {
		t.Fatal("not reported as forced")
	}
	if slices.Contains(r.eventList(), "lease released") {
		t.Error("the lease was released after a second signal")
	}
	if !strings.Contains(r.log(), "1 background worker(s) did not stop at the second signal, cut: StartStuckPass (") {
		t.Errorf("the cut worker is not named:\n%s", r.log())
	}
}

// A second signal during the lease release returns at once with status 1,
// without waiting for a release that does not return.
func TestConsoleStopSecondSignalDuringRelease(t *testing.T) {
	r := newBareStopRig(t, time.Minute, time.Minute, time.Minute)
	started, unstick := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unstick) })
	r.stop.release = func(context.Context) {
		close(started)
		<-unstick // a release that ignores its context
	}
	forced := make(chan bool, 1)
	go func() { forced <- r.stop.stop(r.sigs) }()
	guard(t, started, "the release starting")
	r.sigs <- os.Interrupt
	if !guard(t, forced, "the stop returning") {
		t.Fatal("not reported as forced")
	}
	if !strings.Contains(r.log(), "exiting during the policy writer lease release") {
		t.Errorf("the abandoned release is not logged:\n%s", r.log())
	}
}

// Once the stop has begun joining the workers, a worker start is refused
// and never runs, and the join does not end with it running.
func TestConsoleStopRefusesWorkersAfterJoinBegins(t *testing.T) {
	r := newBareStopRig(t, time.Minute, time.Minute, time.Hour)
	cancelled, unstick := make(chan struct{}), make(chan struct{})
	r.stop.work.Go("StartSlowPass", func(ctx context.Context) {
		<-ctx.Done()
		close(cancelled)
		<-unstick
	})
	result := make(chan bool, 1)
	go func() { result <- r.stop.stop(r.sigs) }()
	guard(t, cancelled, "the worker's cancellation")
	ran := make(chan struct{})
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	if r.stop.work.Go("late", func(context.Context) { close(ran); <-never }) {
		t.Error("Go admitted a worker after the join began")
	}
	if r.stop.work.Spawn("lateSpawn", func(context.Context) <-chan struct{} { close(ran); return never }) {
		t.Error("Spawn admitted a worker after the join began")
	}
	close(unstick)
	if guard(t, result, "the stop returning") {
		t.Fatal("reported as forced")
	}
	if closed(ran) {
		t.Fatal("a worker started after the join began ran")
	}
	if left := r.stop.work.run.labels(); len(left) != 0 {
		t.Fatalf("still running after the join: %v", left)
	}
	if !slices.Contains(r.eventList(), "lease released") {
		t.Error("the lease was not released")
	}
}

// A worker whose own goroutine runs past its entry point (Spawn, as the
// verify reader is started) is waited for until that goroutine ends, and
// named when it outlasts the bound.
func TestConsoleStopNamesASpawnedWorker(t *testing.T) {
	r := newBareStopRig(t, time.Minute, time.Minute, 50*time.Millisecond)
	unstick := make(chan struct{})
	t.Cleanup(func() { close(unstick) })
	if !r.stop.work.Spawn("StartVerifyReader", func(ctx context.Context) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			<-unstick // a tick that ignores ctx
		}()
		return done
	}) {
		t.Fatal("Spawn refused before any stop")
	}
	if r.stop.stop(r.sigs) {
		t.Fatal("reported as forced")
	}
	if !strings.Contains(r.log(), "1 background worker(s) did not stop within 50ms, cut: StartVerifyReader (") {
		t.Errorf("the spawned worker is not named:\n%s", r.log())
	}
}

// The GeoIP follower runs as a worker and ends with work's context; the
// override's expiry watcher ends when its context does.
func TestConsoleGeoReaderRunsAsAWorker(t *testing.T) {
	t.Setenv("CARLOS_DATA_DIR", t.TempDir())
	w := newWorkers(context.Background(), time.Now)
	if consoleGeoReader("", w) == nil {
		t.Fatal("no follower reader")
	}
	if left := w.run.labels(); len(left) != 1 || !strings.HasPrefix(left[0], "geoipFollower (") {
		t.Fatalf("workers running: %v, want the follower", left)
	}
	w.cancel()
	guard(t, w.run.done(), "the follower ending")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		watchGeoIPExpiry(ctx, nil, "override.mmdb", time.Hour, time.Now)
	}()
	guard(t, ended, "the expiry watcher ending")
}

func runtimeGOMAXPROCS(n int) (restore func()) {
	old := runtime.GOMAXPROCS(n)
	return func() { runtime.GOMAXPROCS(old) }
}
