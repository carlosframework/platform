package activator

import (
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// stopEventGate is an EventSink that holds a terminal stop at its first
// line ("instance stopping"), before it reads the sidecar join, until the
// test lets it go: the stop's read of the join can then be placed after
// anything the test arranges.
type stopEventGate struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func newStopEventGate() *stopEventGate {
	return &stopEventGate{entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *stopEventGate) App(string, string, string, string) {}

func (g *stopEventGate) Event(_, _, _, _, msg string) {
	if msg != "instance stopping" {
		return
	}
	first := false
	g.once.Do(func() { first = true })
	if !first {
		return
	}
	close(g.entered)
	<-g.release
}

// shrinkSidecarJoinWait shortens a flag-off stop's bounded wait on an
// in-flight sidecar start for one test.
func shrinkSidecarJoinWait(t *testing.T) {
	t.Helper()
	prev := sidecarStartJoinWait
	sidecarStartJoinWait = 50 * time.Millisecond
	t.Cleanup(func() { sidecarStartJoinWait = prev })
}

// Fix wave 1, item 1 (Astra final review 1, finding 1): the missed-join
// window. A sidecar restart returns while its entry is stopping, and the
// stop reads the join only after the restart's critical section has run
// but while its cleanup is still stopping the sidecar it brought back. The
// stop must still see the join, and the lease goes only once that sidecar
// is stopped.
func TestAStopThatReadsTheJoinDuringTheRestartsCleanupWaitsForIt(t *testing.T) {
	shrinkSidecarJoinWait(t)
	a, b, _, _ := testActivator(t, time.Hour)
	h := &hostEmptyFake{fakeBackend: b}
	a.backend = h
	g := newStopEventGate()
	a.Logs = g
	b.sidecarStaged = true
	host := "missed-join.example.com"

	arrangeAwake(t, a, testRoute(host))
	h.reset()
	b.lastSidecar().exit() // the sweeper now wants a restart

	startGate, entered := make(chan struct{}), make(chan struct{})
	scStopGate := make(chan struct{})
	b.mu.Lock()
	b.sidecarGate, b.sidecarStartEntered = startGate, entered
	b.sidecarStopGate = scStopGate // the returned sidecar's stop blocks
	b.mu.Unlock()
	a.sweepOnce()
	<-entered

	rep := b.lastRep()
	if !a.Bounce(host) {
		t.Fatal("Bounce did not find the awake entry")
	}
	<-g.entered // the stop is running, and has not read the join yet

	close(startGate) // the restart returns onto a stopping entry
	waitFor(t, "the restart to bring back its sidecar", func() bool { return b.sidecarStartCount() == 2 })
	sc := b.lastSidecar()
	rep.setOnClose(func() {
		if !sc.isStopped() {
			t.Error("the lease was released while the sidecar the restart brought back was still being stopped")
		}
	})
	waitFor(t, "the restart's cleanup to begin stopping it", func() bool { return sc.stopEntered() >= 1 })
	close(g.release) // now the stop reads the join

	time.Sleep(4 * sidecarStartJoinWait)
	for range 3 {
		a.sweepOnce()
	}
	if rep.isClosed() {
		t.Fatal("the lease went while the returned sidecar's stop was still in flight")
	}

	close(scStopGate)
	waitFor(t, "the stop to finish once the returned sidecar is stopped", func() bool {
		a.sweepOnce()
		return rep.isClosed() && a.entryCount() == 0
	})
}

// Fix wave 1, item 1: a nested instance's restart returns a sidecar whose
// stop cannot prove its exit (ErrStillRunning). Nested rows skip the
// host-cgroup proof, so the sidecar's own stop proof is the only one: the
// stop stays pending with the lease, the sweep re-stops the sidecar, and
// the lease goes only after it has exited.
func TestANestedStopKeepsTheLeaseOverAReturnedSidecarItCannotProve(t *testing.T) {
	shrinkSidecarJoinWait(t)
	a, b, _, _ := testActivator(t, time.Hour)
	h := &hostEmptyFake{fakeBackend: b}
	a.backend = h
	b.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
	b.sidecarStaged = true
	host := "nested-stuck.example.com"

	arrangeAwake(t, a, testRoute(host))
	h.reset()
	b.lastSidecar().exit()

	startGate, entered := make(chan struct{}), make(chan struct{})
	b.mu.Lock()
	b.sidecarGate, b.sidecarStartEntered = startGate, entered
	b.sidecarStuck = true // the returned sidecar's stop answers ErrStillRunning
	b.mu.Unlock()
	a.sweepOnce()
	<-entered

	rep, inst := b.lastRep(), b.lastProc()
	if !a.Bounce(host) {
		t.Fatal("Bounce did not find the awake entry")
	}
	waitFor(t, "the instance to stop", inst.isStopped)
	close(startGate)
	waitFor(t, "the restart to bring back its sidecar", func() bool { return b.sidecarStartCount() == 2 })
	sc := b.lastSidecar()
	rep.setOnClose(func() {
		if !sc.Exited() {
			t.Error("the lease was released while the returned sidecar had not exited")
		}
	})
	waitFor(t, "the restart's stop of it", func() bool { return sc.stopCalls() >= 1 })
	time.Sleep(4 * sidecarStartJoinWait)
	for range 3 {
		a.sweepOnce()
	}
	if rep.isClosed() || a.entryCount() != 1 {
		t.Fatalf("closed=%v entries=%d: the lease went over a sidecar whose stop was unproven", rep.isClosed(), a.entryCount())
	}
	waitFor(t, "the sweep to re-stop the unproven sidecar", func() bool {
		a.sweepOnce()
		return sc.stopCalls() >= 2
	})

	sc.exit()
	waitFor(t, "the stop to finish once the sidecar exited", func() bool {
		a.sweepOnce()
		return rep.isClosed() && a.entryCount() == 0
	})
	if n := h.count(); n != 0 {
		t.Fatalf("host proofs = %d: a nested stop has no host-cgroup proof", n)
	}
}

// Fix wave 1, item 1: the co-stop's own sidecar, flag off and nested, whose
// stop cannot prove its exit, is held to the same rule: the lease is kept
// until it has exited.
func TestANestedStopKeepsTheLeaseOverItsCoStoppedSidecarUntilItExits(t *testing.T) {
	t.Parallel()
	a, b, _, _ := testActivator(t, time.Hour)
	h := &hostEmptyFake{fakeBackend: b}
	a.backend = h
	b.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
	b.sidecarStaged = true
	b.sidecarStuck = true
	host := "nested-costop.example.com"

	arrangeAwake(t, a, testRoute(host))
	sc := b.lastSidecar()
	rep, inst := b.lastRep(), b.lastProc()
	rep.setOnClose(func() {
		if !sc.Exited() {
			t.Error("the lease was released while the co-stopped sidecar had not exited")
		}
	})
	if !a.Bounce(host) {
		t.Fatal("Bounce did not find the awake entry")
	}
	waitFor(t, "the instance to stop", inst.isStopped)
	for range 3 {
		a.sweepOnce()
	}
	if rep.isClosed() || a.entryCount() != 1 {
		t.Fatalf("closed=%v entries=%d: the lease went over a sidecar whose stop was unproven", rep.isClosed(), a.entryCount())
	}
	sc.exit()
	waitFor(t, "the stop to finish once the sidecar exited", func() bool {
		a.sweepOnce()
		return rep.isClosed() && a.entryCount() == 0
	})
}
