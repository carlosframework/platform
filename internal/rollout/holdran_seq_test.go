package rollout

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
)

// sleepHost makes host a sleeper: no current generation, no entry.
func (h *harness) sleepHost(host string) {
	h.act.mu.Lock()
	defer h.act.mu.Unlock()
	delete(h.act.gens, host)
	delete(h.act.owned, host)
}

// Final review wave 2, N2, the reviewer's sequence: instance h serves its
// good build v1, and its hold attempt onto v2 runs v2's process. A sibling's
// first wake then fails v2, and the cohort-failure transition supersedes h's
// attempt, which the activator abandons after v2 ran (Executed). Nothing is
// held down on h: it was superseded, not seen to fail. h stops. Its next
// wake must not boot v1: v2 may have migrated h's database (spec §6.4). The
// sibling's record blocks v2 for h, so before the marker the planner sent
// the wake to the good build. It boots v2 again instead, in hold mode, with
// nothing behind it.
func TestASupersededHoldThatRanKeepsTheInstanceOffItsGoodBuild(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, "h", "s")
	h.swap = appconfig.SwapHold
	h.stage("v2")
	h.act.mode = activator.ModeHold
	h.act.executed = func(a activator.Attempt, _ activator.SwapOutcome) bool { return a.Build == "v2" }
	h.sleepHost("s")
	h.pass()

	gate := h.act.hold("h")
	h.install("v2", "h", "s")
	h.pass()
	waitFor(t, "h's hold attempt onto v2", func() bool {
		_, started, _ := h.act.snapshot()
		return len(started) == 1 && started[0] == "h:v2"
	})

	// The sibling's first wake of v2 fails, in hold: a record for v2 (held
	// down on s), and the halt supersedes h's attempt.
	h.wakeHost("s")
	sp := h.m.Plan(ctx, h.rows.get("s"))
	if !sp.FirstWake || sp.Boot.Version != "v2" || sp.Mode != activator.ModeHold {
		t.Fatalf("s's plan %+v: want a hold first wake of v2", sp)
	}
	h.m.OnGen(activator.GenEvent{Kind: activator.GenFailed, Route: h.rows.get("s"), Failed: sp.Boot, Mode: sp.Mode,
		FirstWake: true, Reason: "health check failed", Token: sp.Token, ConfigRev: sp.ConfigRev})
	close(gate)
	waitFor(t, "h's attempt to finish", func() bool { return !h.m.attemptRunning("h") })
	calls, _, _ := h.act.snapshot()
	if len(calls) != 1 || calls[0].outcome != activator.SwapAbandoned {
		t.Fatalf("calls %+v: want h's attempt abandoned (superseded by the halt)", calls)
	}
	if h.book.HeldDown("bab", "blog", "v2", "h") {
		t.Fatal("h is held down: a superseded attempt is no failure of the build")
	}

	// h stops, and wakes again.
	h.sleepHost("h")
	h.wakeHost("h")
	p := h.m.Plan(ctx, h.rows.get("h"))
	if p.Refuse != "" || p.Boot.Version != "v2" || !p.FirstWake || p.Fallback != nil || p.Mode != activator.ModeHold {
		t.Fatalf("h's plan %+v: want v2 again, a hold first wake with no fallback, never the good v1", p)
	}
	if p.Check == nil || p.Check("v2") != nil {
		t.Fatal("h's check refuses v2, the build its database may now need")
	}
	if p.Check("v1") == nil {
		t.Fatal("h's check lets the good v1 boot after the hold build ran")
	}
}
