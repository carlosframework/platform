package activator

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// Production, 2026-11-24: a new instance's first generation started before
// its config file was written, ran without its config, and was swapped for
// a configured one seconds later. The agent is now asked before the wake is
// planned (step 0.69), so the plan's delivered revision and the spawn's
// read both come after the file is in place.
func TestConfigIsAskedForBeforeAWakeIsPlannedOrStarted(t *testing.T) {
	// The planned first wake opens a first-wake observation, and the test
	// waits for it to settle: at the real 10 s it outlived the test and held
	// up the next test's setKnob join (carlos CI on 991d04535).
	setKnob(t, &firstWakeSettle, 50*time.Millisecond)
	dir := t.TempDir()
	good, next := stagedID(t, dir, "v1"), stagedID(t, dir, "v2")
	a, b, evs := planActivator(t, WakePlan{})
	var mu sync.Mutex
	var order []string
	note := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, s)
	}
	a.ConfigBeforeWake = func(_ context.Context, rt registry.Route) {
		if len(b.started()) != 0 {
			note("config after a start")
			return
		}
		note("config " + rt.Host)
	}
	a.Planner = func(context.Context, registry.Route) WakePlan {
		note("plan")
		return WakePlan{Boot: next, Mode: ModeOverlap, FirstWake: true, Fallback: &good}
	}
	done, err := a.beginRequest(context.Background(), testRoute("one.example.com"))
	if err != nil {
		t.Fatalf("the wake failed: %v", err)
	}
	done()
	evs.wait(t, GenHealthy)
	evs.wait(t, GenSettled)
	mu.Lock()
	got := slices.Clone(order)
	mu.Unlock()
	if want := []string{"config one.example.com", "plan"}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v: the config is delivered before the plan snapshots its revision", got, want)
	}
	if gens := b.started(); len(gens) != 1 || gens[0].Build != "v2" {
		t.Fatalf("spawned %+v, want v2 alone", gens)
	}
}

// A hold swap's pinned wake and a fallback's second pass are not asked:
// the file was settled before either, and neither is the first read of it.
func TestConfigIsNotAskedForOnAPinnedOrFallbackWake(t *testing.T) {
	a, _, _ := planActivator(t, WakePlan{})
	asked := 0
	a.ConfigBeforeWake = func(context.Context, registry.Route) { asked++ }
	rt := testRoute("one.example.com")
	a.configBeforeWake(context.Background(), &actEntry{pin: &Gen{Build: "v1"}}, rt)
	a.configBeforeWake(context.WithValue(context.Background(), wakeFallbackKey{}, WakePlan{}), &actEntry{}, rt)
	if asked != 0 {
		t.Fatalf("asked %d times for a pinned wake and a fallback pass", asked)
	}
	a.configBeforeWake(context.Background(), &actEntry{}, rt)
	if asked != 1 {
		t.Fatalf("asked %d times for an ordinary wake, want 1", asked)
	}
	a.ConfigBeforeWake = nil
	a.configBeforeWake(context.Background(), &actEntry{}, rt) // no hook: nothing to call
}
