package activator

// #1865: a rootfs worker's change of what RootfsWorkers reports asks for an
// early box report (OnWorkerChange). Before it, the rollout's own early
// report caught a swapped-in worker still pending, and WORKERS read 0/1
// until the regular report five to six minutes later. A worker that stays
// in its crash loop asks nothing on each exit and restart, so a loop does
// not raise the report rate.
//
// These tests drive the tick themselves and wait on each start's startDone
// (the hook is called before it closes), never on a poll.

import (
	"context"
	"slices"
	"testing"
	"time"
)

// workerChanges sets a's OnWorkerChange to a counting hook, a non-blocking
// send of the host, as the agent's is.
func workerChanges(a *Service) chan string {
	ch := make(chan string, 256)
	a.mu.Lock()
	a.OnWorkerChange = func(host string) {
		select {
		case ch <- host:
		default:
			panic("workerChanges: the test's buffer is full")
		}
	}
	a.mu.Unlock()
	return ch
}

// takeChanges drains ch and answers how many changes named host.
func takeChanges(ch chan string, host string) int {
	n := 0
	for {
		select {
		case h := <-ch:
			if h == host {
				n++
			}
		default:
			return n
		}
	}
}

// tickAndSettle runs one rootfs tick and waits for every worker start it
// began to end (startDone), so every hook call the tick causes has been
// made by the time it returns.
func tickAndSettle(t *testing.T, a *Service, host string) {
	t.Helper()
	a.rootfsTick()
	var done []chan struct{}
	a.mu.Lock()
	if e := a.entries[host]; e != nil {
		for _, wk := range e.rootfsWorkers {
			if wk.starting {
				done = append(done, wk.startDone)
			}
		}
	}
	a.mu.Unlock()
	timeout := time.After(10 * time.Second)
	for _, d := range done {
		select {
		case <-d:
		case <-timeout:
			t.Fatal("a worker start the tick began did not end")
		}
	}
}

func wantWorkers(t *testing.T, a *Service, host string, want []WorkerReport, what string) {
	t.Helper()
	if got := a.RootfsWorkers(host); !slices.Equal(got, want) {
		t.Fatalf("after %s RootfsWorkers = %+v, want %+v", what, got, want)
	}
}

func wantChanges(t *testing.T, ch chan string, host string, want int, what string) {
	t.Helper()
	if n := takeChanges(ch, host); n != want {
		t.Fatalf("after %s the hook fired %d times, want %d", what, n, want)
	}
}

func TestWorkerStateChangesAskForAReport(t *testing.T) {
	h := newHandoverFixtureDeclared(t, "jobs")
	changes := workerChanges(h.a)

	// Gen 1's worker starts on the tick: the hook fires, and it reads
	// running.
	tickAndSettle(t, h.a, h.host)
	wantChanges(t, changes, h.host, 1, "gen 1's start")
	wantWorkers(t, h.a, h.host, []WorkerReport{{Name: "jobs", State: WorkerRunning}}, "gen 1's start")

	// The swap hands over: gen 2's worker is registered, not started, so
	// the report the rollout asks for as the attempt ends reads restarting.
	res := h.a.Swap(context.Background(), h.attempt(ModeOverlap), h.newest)
	if res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	wantWorkers(t, h.a, h.host, []WorkerReport{{Name: "jobs", State: WorkerRestarting}}, "the handover")
	takeChanges(changes, h.host)

	// The tick starts it: the hook fires again, so a report follows that
	// reads running (the bug: nothing asked, and 0/1 stood for minutes).
	tickAndSettle(t, h.a, h.host)
	wantChanges(t, changes, h.host, 1, "gen 2's start")
	wantWorkers(t, h.a, h.host, []WorkerReport{{Name: "jobs", State: WorkerRunning}}, "gen 2's start")

	// It exits: the tick notes the exit, the hook fires, and it reads
	// restarting with one restart.
	h.w.lastWorker(t, "jobs").exit("exited", "1")
	tickAndSettle(t, h.a, h.host)
	wantChanges(t, changes, h.host, 1, "the exit")
	wantWorkers(t, h.a, h.host, []WorkerReport{{Name: "jobs", State: WorkerRestarting, Restarts: 1}}, "the exit")
}

// A crash loop asks for a report as the worker enters it and as it leaves,
// never on each exit and restart inside it.
func TestWorkerCrashLoopAsksOnlyOnEnterAndLeave(t *testing.T) {
	h := newHandoverFixtureDeclared(t, "jobs")
	changes := workerChanges(h.a)
	tickAndSettle(t, h.a, h.host)
	wantChanges(t, changes, h.host, 1, "the first start")

	// cycle: the worker exits at once, the tick notes it, the backoff
	// passes and the tick starts it again. It answers the hook calls of
	// the exit and of the restart.
	cycle := func() (exit, start int) {
		t.Helper()
		h.w.lastWorker(t, "jobs").exit("exited", "1")
		tickAndSettle(t, h.a, h.host)
		exit = takeChanges(changes, h.host)
		h.clk.advance(sidecarRestartMax) // past any backoff
		tickAndSettle(t, h.a, h.host)
		return exit, takeChanges(changes, h.host)
	}
	inLoop := func() bool {
		h.a.mu.Lock()
		defer h.a.mu.Unlock()
		return h.a.entries[h.host].rootfsWorkers["jobs"].crashLoop
	}

	// Outside the loop each exit and each restart asks; the exit that
	// enters the loop asks once, and the restart after it does not.
	entered := false
	for i := 1; i <= 10 && !entered; i++ {
		exit, start := cycle()
		entered = inLoop()
		if exit != 1 {
			t.Fatalf("cycle %d: the exit asked %d times, want once", i, exit)
		}
		if want := map[bool]int{false: 1, true: 0}[entered]; start != want {
			t.Fatalf("cycle %d (in the loop: %v): the restart asked %d times, want %d", i, entered, start, want)
		}
	}
	if !entered {
		t.Fatal("the worker never entered its crash loop")
	}

	// Inside it: nothing, however many cycles.
	for i := range 12 {
		if exit, start := cycle(); exit+start != 0 {
			t.Fatalf("in-loop cycle %d asked %d times (exit) and %d (restart), want none", i, exit, start)
		}
	}
	h.w.lastWorker(t, "jobs").exit("exited", "1")
	tickAndSettle(t, h.a, h.host)
	wantChanges(t, changes, h.host, 0, "an exit inside the loop")
	wantWorkers(t, h.a, h.host, []WorkerReport{{Name: "jobs", State: WorkerCrashLoop, Restarts: 6 + 12 + 1}}, "an exit inside the loop")

	// It leaves: a healthy run, then an exit, asks once; the restart
	// outside the loop asks once more.
	h.clk.advance(sidecarRestartMax)
	tickAndSettle(t, h.a, h.host)
	wantChanges(t, changes, h.host, 0, "a restart inside the loop")
	h.clk.advance(sidecarHealthyRun)
	h.w.lastWorker(t, "jobs").exit("exited", "1")
	tickAndSettle(t, h.a, h.host)
	if inLoop() {
		t.Fatal("still in the crash loop after a healthy run")
	}
	wantChanges(t, changes, h.host, 1, "leaving the loop")
	h.clk.advance(sidecarRestartMax)
	tickAndSettle(t, h.a, h.host)
	wantChanges(t, changes, h.host, 1, "the restart after the loop")
	wantWorkers(t, h.a, h.host, []WorkerReport{{Name: "jobs", State: WorkerRunning, Restarts: 6 + 12 + 2}}, "the restart after the loop")
}

// A launch that fails read restarting and still does: it asks nothing,
// until failures push the worker into its crash loop, which asks once.
func TestWorkerFailedLaunchAsksOnlyOnTheCrashLoop(t *testing.T) {
	h := newHandoverFixtureDeclared(t, "jobs")
	changes := workerChanges(h.a)
	h.w.wmu.Lock()
	h.w.failStarts = 1
	h.w.wmu.Unlock()
	tickAndSettle(t, h.a, h.host)
	wantChanges(t, changes, h.host, 0, "a failed first launch")
	wantWorkers(t, h.a, h.host, []WorkerReport{{Name: "jobs", State: WorkerRestarting, Restarts: 1}}, "a failed first launch")

	h.w.wmu.Lock()
	h.w.failStarts = 20
	h.w.wmu.Unlock()
	asked := 0
	for range 10 {
		h.clk.advance(sidecarRestartMax)
		tickAndSettle(t, h.a, h.host)
		asked += takeChanges(changes, h.host)
	}
	if asked != 1 {
		t.Fatalf("ten failed launches asked %d times, want once (entering the crash loop)", asked)
	}
	if r := h.a.RootfsWorkers(h.host); len(r) != 1 || r[0].State != WorkerCrashLoop {
		t.Fatalf("RootfsWorkers = %+v, want jobs in its crash loop", r)
	}
	h.w.wmu.Lock()
	h.w.failStarts = 0
	h.w.wmu.Unlock()
}

// An awake entry that stops, with no rollout behind it, asks once: its
// workers read stopped from then on.
func TestWorkerStopAsksForAReport(t *testing.T) {
	h := newHandoverFixtureDeclared(t, "jobs")
	changes := workerChanges(h.a)
	tickAndSettle(t, h.a, h.host)
	wantChanges(t, changes, h.host, 1, "the start")

	h.a.mu.Lock()
	e := h.a.entries[h.host]
	h.a.mu.Unlock()
	if !h.a.Bounce(h.host) {
		t.Fatal("Bounce did not stop the entry")
	}
	wantChanges(t, changes, h.host, 1, "the stop's start")
	h.a.mu.Lock()
	stopped := e.stopped
	h.a.mu.Unlock()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop did not finish")
	}
	wantChanges(t, changes, h.host, 0, "the stop's end")
}

// The plain case: a rootfs row with no workers never fires the hook, so it
// asks for no extra report, through a start, a swap and a stop.
func TestWorkerChangeHookQuietWithoutWorkers(t *testing.T) {
	h := newHandoverFixtureDeclared(t)
	changes := workerChanges(h.a)
	tickAndSettle(t, h.a, h.host)
	if res := h.a.Swap(context.Background(), h.attempt(ModeOverlap), h.newest); res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	tickAndSettle(t, h.a, h.host)
	h.a.mu.Lock()
	e := h.a.entries[h.host]
	h.a.mu.Unlock()
	if !h.a.Bounce(h.host) {
		t.Fatal("Bounce did not stop the entry")
	}
	h.a.mu.Lock()
	stopped := e.stopped
	h.a.mu.Unlock()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop did not finish")
	}
	if n := len(changes); n != 0 {
		t.Fatalf("the hook fired %d times for a row with no workers", n)
	}
}
