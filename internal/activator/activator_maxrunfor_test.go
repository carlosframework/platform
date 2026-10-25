package activator

import (
	"context"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// The plans continuous-awake hook (plans 4c): an awake-throttled account's
// instance sleeps after 15 minutes awake even while busy, and wakes on its
// next request.

func maxRunFor(d time.Duration) func(registry.Route) time.Duration {
	return func(registry.Route) time.Duration { return d }
}

func TestMaxRunForStopsABusyInstance(t *testing.T) {
	t.Parallel()
	a, _, clk, _ := testActivator(t, 15*time.Minute)
	a.SetMaxRunFor(maxRunFor(15 * time.Minute))
	release, err := a.beginRequest(context.Background(), testRoute("one.example.com"))
	if err != nil {
		t.Fatalf("beginRequest: %v", err)
	}
	defer release() // held in flight throughout
	clk.advance(14 * time.Minute)
	a.sweepOnce()
	if a.entryCount() != 1 {
		t.Fatal("stopped before the 15-minute ceiling")
	}
	clk.advance(time.Minute + time.Second)
	a.sweepOnce()
	waitFor(t, "ceiling stop of a busy instance", func() bool { return a.entryCount() == 0 })
	wakeInstance(t, a, "one.example.com")
	if a.entryCount() != 1 {
		t.Fatal("the next request did not wake it")
	}
}

func TestMaxRunForZeroUnchanged(t *testing.T) {
	t.Parallel()
	a, _, clk, _ := testActivator(t, 15*time.Minute)
	a.SetMaxRunFor(maxRunFor(0))
	release, err := a.beginRequest(context.Background(), testRoute("one.example.com"))
	if err != nil {
		t.Fatalf("beginRequest: %v", err)
	}
	defer release()
	clk.advance(2 * time.Hour)
	a.sweepOnce()
	if a.entryCount() != 1 {
		t.Fatal("a zero ceiling stopped a busy instance")
	}
}

func TestMaxRunForLeavesWorkersAlone(t *testing.T) {
	t.Parallel()
	a, _, clk, _ := testActivator(t, 15*time.Minute)
	a.SetMaxRunFor(maxRunFor(time.Minute))
	rt := testWorkerRoute("bot.x.internal")
	rt.Hibernate = false // always on: no idle clock, so only a ceiling could stop it
	if err := a.WakeWorker(rt); err != nil {
		t.Fatalf("WakeWorker: %v", err)
	}
	clk.advance(5 * time.Minute)
	a.sweepOnce()
	if !a.entryAwake("bot.x.internal") {
		t.Fatal("the instance ceiling stopped a worker")
	}
}
