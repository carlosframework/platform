package activator

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// A ceiling changed while an always-on worker runs reaches that worker. Its
// entry outlives every max_run recycle, so before the sweep read the row back
// a worker made under a 1h ceiling was recycled every hour for ever, whatever
// its manifest said afterwards.
func TestAlwaysOnWorkerFollowsARaisedMaxRun(t *testing.T) {
	t.Parallel()
	a, b, clk, reg := testActivator(t, time.Hour)
	rt := alwaysOnWorkerRoute("bot.x.internal")
	rt.IdleSeconds, rt.MaxRunSeconds = 300, 3600
	if err := reg.Upsert(rt); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := a.WakeWorker(rt); err != nil {
		t.Fatalf("WakeWorker: %v", err)
	}

	// The old ceiling is in force until the row says otherwise.
	clk.advance(time.Hour + time.Second)
	a.sweepOnce()
	waitForRestart(t, a, b, rt.Host, 2)

	if err := reg.SetWorkerLimits(rt.Host, 300, 24*3600); err != nil {
		t.Fatalf("SetWorkerLimits: %v", err)
	}
	for range 23 {
		clk.advance(time.Hour)
		a.sweepOnce()
	}
	if n := b.workerStarts(); n != 2 {
		t.Fatalf("workerStarts = %d, want 2: the worker was recycled at a ceiling its row no longer states", n)
	}

	// And the new ceiling is a ceiling.
	clk.advance(time.Hour + time.Second)
	a.sweepOnce()
	waitForRestart(t, a, b, rt.Host, 3)
	if b.lastRep().isClosed() {
		t.Fatal("the lease was released: a changed ceiling must not cost the entry")
	}
}

// A lowered ceiling counts from the child's own start, so a child already past
// it is recycled at the next sweep: the operator asked for a shorter leash.
func TestAlwaysOnWorkerFollowsALoweredMaxRun(t *testing.T) {
	t.Parallel()
	a, b, clk, reg := testActivator(t, time.Hour)
	rt := alwaysOnWorkerRoute("bot.x.internal")
	rt.IdleSeconds, rt.MaxRunSeconds = 300, 24*3600
	if err := reg.Upsert(rt); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := a.WakeWorker(rt); err != nil {
		t.Fatalf("WakeWorker: %v", err)
	}
	clk.advance(2 * time.Hour)
	a.sweepOnce()
	if n := b.workerStarts(); n != 1 {
		t.Fatalf("workerStarts = %d, want 1 before the ceiling changed", n)
	}
	if err := reg.SetWorkerLimits(rt.Host, 300, 3600); err != nil {
		t.Fatalf("SetWorkerLimits: %v", err)
	}
	a.sweepOnce()
	waitForRestart(t, a, b, rt.Host, 2)
}

// A row the sweep could not read is no news about the ceilings.
func TestWorkerKeepsItsLimitsWhenTheRowsCannotBeRead(t *testing.T) {
	t.Parallel()
	a, _, _, _ := testActivator(t, time.Hour)
	rt := alwaysOnWorkerRoute("bot.x.internal")
	rt.IdleSeconds, rt.MaxRunSeconds = 300, 3600
	if err := a.WakeWorker(rt); err != nil {
		t.Fatalf("WakeWorker: %v", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.followWorkerLimitsLocked(nil)
	if got, want := a.entries[rt.Host].workerLimits, (workerLimits{idle: 5 * time.Minute, maxRun: time.Hour}); got != want {
		t.Fatalf("limits = %+v, want %+v", got, want)
	}
}

// The rows are read before the lock is taken, so a sweep can hold the always-on
// row of a host that has since been re-woken as a hibernating worker. Its new
// ceilings stand: no later sweep reads that host's row to correct them.
func TestAStaleAlwaysOnRowLeavesAHibernatingWorkersLimitsAlone(t *testing.T) {
	t.Parallel()
	a, _, _, _ := testActivator(t, time.Hour)
	stale := alwaysOnWorkerRoute("bot.x.internal")
	stale.IdleSeconds, stale.MaxRunSeconds = 600, 24*3600
	now := testWorkerRoute(stale.Host) // Hibernate: true
	now.IdleSeconds, now.MaxRunSeconds = 300, 3600
	if err := a.WakeWorker(now); err != nil {
		t.Fatalf("WakeWorker: %v", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.followWorkerLimitsLocked([]registry.Route{stale})
	if got, want := a.entries[now.Host].workerLimits, workerLimitsOf(now); got != want {
		t.Fatalf("limits = %+v, want %+v", got, want)
	}
}
