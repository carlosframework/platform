package activator

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

// The plans turned-off hook (plans 4d): a route a lapse turned off is never
// woken, and a running one stops. A move's probe wake still works.

func disabledFor(hosts ...string) func(registry.Route) bool {
	set := map[string]bool{}
	for _, h := range hosts {
		set[h] = true
	}
	return func(rt registry.Route) bool { return set[rt.Host] }
}

func TestDisabledForRefusesAWake(t *testing.T) {
	t.Parallel()
	a, b, _, _ := testActivator(t, 15*time.Minute)
	a.SetDisabledFor(disabledFor("one.example.com"))
	if release, err := a.beginRequest(context.Background(), testRoute("one.example.com")); err == nil {
		release()
		t.Fatal("a turned-off route woke")
	}
	if _, _, starts := b.counts(); starts != 0 {
		t.Fatalf("starts = %d, want 0", starts)
	}
}

func TestDisabledForSkipsDueAndAlwaysOn(t *testing.T) {
	t.Parallel()
	a, b, clk, reg := testActivator(t, time.Hour)
	due := testWorkerRoute("due.x.internal")
	if err := reg.Upsert(due); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetNextDue(due.Host, clk.now().Unix()-1); err != nil {
		t.Fatal(err)
	}
	inst := testRoute("due.example.com")
	inst.Status = "ready"
	if err := reg.Upsert(inst); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetNextDue(inst.Host, clk.now().Unix()-1); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(alwaysOnWorkerRoute("bot.x.internal")); err != nil {
		t.Fatal(err)
	}
	a.SetDisabledFor(disabledFor("due.x.internal", "due.example.com", "bot.x.internal"))
	for i := 0; i < 3; i++ {
		a.sweepOnce()
		clk.advance(time.Minute)
	}
	time.Sleep(100 * time.Millisecond)
	if n := b.workerStarts(); n != 0 || b.startCount() != 0 || a.entryCount() != 0 {
		t.Fatalf("worker starts %d, starts %d, entries %d; want nothing started", n, b.startCount(), a.entryCount())
	}
	// Turned back on: the next sweep starts them.
	a.SetDisabledFor(disabledFor())
	a.sweepOnce()
	waitFor(t, "the workers back on", func() bool { return b.workerStarts() == 2 })
}

func TestServeScheduledRefusesDisabled(t *testing.T) {
	t.Parallel()
	a, b, _, _ := testActivator(t, time.Hour)
	a.SetDisabledFor(disabledFor("one.example.com"))
	req := httptest.NewRequest(http.MethodPost, "https://one.example.com/_carlos/run", nil)
	req, answered := edge.WithAnswerFlag(req)
	out := httptest.NewRecorder()
	proxied := false
	proxy := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied = true })
	if !a.ServeScheduled(out, req, testRoute("one.example.com"), proxy) || proxied || !*answered || out.Code != http.StatusServiceUnavailable {
		t.Fatalf("scheduled request to a turned-off route: code %d proxied %v answered %v", out.Code, proxied, *answered)
	}
	if _, _, starts := b.counts(); starts != 0 {
		t.Fatalf("starts = %d, want 0", starts)
	}
}

func TestDisabledForStopsALiveEntry(t *testing.T) {
	t.Parallel()
	a, _, clk, _ := testActivator(t, time.Hour)
	release, err := a.beginRequest(context.Background(), testRoute("one.example.com"))
	if err != nil {
		t.Fatalf("beginRequest: %v", err)
	}
	defer release() // busy: only the hook can stop it
	busy := testRoute("cmd.example.com")
	wakeInstance(t, a, busy.Host)
	a.mu.Lock()
	a.entries[busy.Host].cmd = &cmdHold{}
	a.mu.Unlock()
	a.SetDisabledFor(disabledFor("one.example.com", "cmd.example.com"))
	clk.advance(time.Second)
	a.sweepOnce()
	waitFor(t, "the turned-off instance stopped", func() bool { return !a.Owns("one.example.com") })
	if !a.entryAwake(busy.Host) {
		t.Fatal("a mid-command entry was stopped")
	}
	a.mu.Lock()
	a.entries[busy.Host].cmd = nil
	a.mu.Unlock()
	a.sweepOnce()
	waitFor(t, "the entry stopped once its command ended", func() bool { return !a.Owns(busy.Host) })
}

func TestDisabledForLeavesProbeWakes(t *testing.T) {
	r := &pwRuntime{observed: pwFlip(), stop: errors.New("materialize failed")}
	a, _ := pwService(t, r)
	a.SetDisabledFor(func(registry.Route) bool { return true })
	cfg := pwConfig()
	_, _ = a.ProbeWake(t.Context(), cfg)
	if got := strings.Join(r.calls, ","); got != "prerequisites,admit,prepare,restore,reserve,materialize,failed" {
		t.Fatalf("a probe wake on a turned-off route did not run: %s", got)
	}
}

func TestDisabledForNilUnchanged(t *testing.T) {
	t.Parallel()
	a, b, _, _ := testActivator(t, time.Hour)
	a.SetDisabledFor(nil)
	wakeInstance(t, a, "one.example.com")
	if _, _, starts := b.counts(); starts != 1 {
		t.Fatalf("starts = %d, want 1", starts)
	}
	a.SetDisabledFor(func(registry.Route) bool { return false })
	wakeInstance(t, a, "two.example.com")
	if _, _, starts := b.counts(); starts != 2 {
		t.Fatalf("a hook answering false: starts = %d, want 2", starts)
	}
}

// Astra plans-4d finding 4: a crash-looping worker that a lapse turned off
// is not restarted by the supervisor; it stands down.
func TestDisabledForStopsACrashedWorkerInsteadOfRestarting(t *testing.T) {
	t.Parallel()
	a, b, _, _ := testActivator(t, time.Hour)
	if err := a.WakeWorker(alwaysOnWorkerRoute("bot.x.internal")); err != nil {
		t.Fatalf("WakeWorker: %v", err)
	}
	a.SetDisabledFor(disabledFor("bot.x.internal"))
	b.lastWorker().kill()
	a.sweepOnce()
	waitFor(t, "the turned-off worker to stand down", func() bool { return !a.Owns("bot.x.internal") })
	if n := b.workerStarts(); n != 1 {
		t.Fatalf("worker starts = %d, want 1 (no restart of a turned-off worker)", n)
	}
}

// Astra plans-4d finding 5: an entry that began as a move's probe and is now
// managed (the move finished) is an ordinary instance: a lapse stops it.
func TestDisabledForStopsAFinishedProbeEntry(t *testing.T) {
	t.Parallel()
	a, _, clk, _ := testActivator(t, time.Hour)
	wakeInstance(t, a, "moved.example.com")
	a.mu.Lock()
	a.entries["moved.example.com"].probe = &probeEntry{managed: true}
	a.mu.Unlock()
	a.SetDisabledFor(disabledFor("moved.example.com"))
	clk.advance(time.Second)
	a.sweepOnce()
	waitFor(t, "the finished probe entry stopped", func() bool { return !a.Owns("moved.example.com") })
}
