// Package mediajobs is the media conversion job table's simulation (plan 2
// Task 1, spec §5.3): randomized interleavings of the real transition code
// in internal/mediajobs against fake engine, grants and stores, checking
// I1 to I10 after every step.
//
// MEDIASIM_SEEDS sets the seed count (default 200); MEDIASIM_SEED=n runs
// one seed and prints its trace.
package mediajobs

import (
	"os"
	"reflect"
	"sort"
	"strconv"
	"testing"
)

// seedsFromEnv is the sweep size: MEDIASIM_SEEDS, else def.
func seedsFromEnv(def int) int {
	if s := os.Getenv("MEDIASIM_SEEDS"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return n
		}
	}
	return def
}

// eventFloors are the events the sweep claims to exercise, each with the
// least count 200 seeds must reach (about a quarter of what they reach),
// scaled up for a larger sweep. Every event the sweep counts must be
// here: a counter nothing asserts on is deleted, not just logged
// (whole-branch review round 2, P3-3).
var eventFloors = map[string]int{
	"submitted":                   900,
	"repeat-submit":               100,
	"door-no-store":               250,
	"door-writes-denied":          400,
	"door-too-large":              50,
	"door-retired":                10,
	"dispatched":                  500,
	"launched":                    15,
	"launch-rejected":             40,
	"launch-ambiguous":            70,
	"launch-stale":                100,
	"launch-cancelled-grant":      15,
	"launch-cancelled-before-run": 15,
	"crash-before-launch":         90,
	"start-failed":                10,
	"hostile-result":              2,
	"oversized-result":            2,
	"deadline-exact":              2,
	"deadline-inside-grace":       3,
	"expired":                     50,
	"misconfigured":               120,
	"requeued":                    130,
	"finished-before-stop":        10,
	"finished-then-bad-exit":      6,
	"finished-then-lost":          2,
	"finished-then-retired":       2,
	"hidden":                      4,
	"list-empty-task-hidden":      15,
	"engine-lost-observed":        4,
	"engine-lost-unobserved":      250,
	"purge":                       70,
	"purge-refused":               25,
	"destroy":                     90,
	"destroy-refused":             25,
	"recreated":                   100,
	"charged-above-1080p":         1,
	"above-1080p-on-short":        2,
	"leaked-put-accepted":         12,
	"leaked-put-expired":          150,
}

// checkFloors fails the sweep of n seeds when a claimed event fell short
// of its floor, an event has no floor, or an action never completed.
// Sweeps under 200 seeds (quick runs) are not held to the floors.
func checkFloors(t *testing.T, n int, events, done map[string]int) {
	t.Helper()
	if n < 200 {
		t.Logf("%d seeds: the event floors apply from 200", n)
		return
	}
	for name, floor := range eventFloors {
		if want := (floor*n + 199) / 200; events[name] < want {
			t.Errorf("event %s happened %d times in %d seeds, want at least %d", name, events[name], n, want)
		}
	}
	for name := range events {
		if _, ok := eventFloors[name]; !ok {
			t.Errorf("event %s is counted and has no floor: give it one in eventFloors or delete the counter", name)
		}
	}
	for _, a := range actions {
		if done[a.name] == 0 {
			t.Errorf("action %s never completed in %d seeds", a.name, n)
		}
	}
}

// TestMediaJobs is the sweep.
func TestMediaJobs(t *testing.T) {
	if s := os.Getenv("MEDIASIM_SEED"); s != "" {
		seed, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatalf("MEDIASIM_SEED=%q: %v", s, err)
		}
		w := runSeed(seed, true)
		defer w.close()
		for _, line := range w.trace {
			t.Log(line)
		}
		for _, v := range w.violations {
			t.Errorf("seed %d: %s", seed, v)
		}
		return
	}
	n := seedsFromEnv(200)
	failed := 0
	count := map[string]int{}
	firstSeed := map[string]int64{}
	stats, done, events := map[string]int{}, map[string]int{}, map[string]int{}
	for seed := int64(1); seed <= int64(n); seed++ {
		w := runSeed(seed, false)
		w.close()
		for k, v := range w.stats {
			stats[k] += v
		}
		for k, v := range w.done {
			done[k] += v
		}
		for k, v := range w.events {
			events[k] += v
		}
		if len(w.violations) == 0 {
			continue
		}
		failed++
		for _, v := range w.violations {
			id := invariantOf(v)
			count[id]++
			if _, ok := firstSeed[id]; !ok {
				firstSeed[id] = seed
				t.Logf("seed %d: %s", seed, v)
			}
		}
	}
	t.Logf("%d seeds, %d failed", n, failed)
	t.Logf("actions chosen: %v", stats)
	t.Logf("actions completed: %v", done)
	t.Logf("events: %v", events)
	ids := make([]string, 0, len(count))
	for id := range count {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		t.Logf("  %4d x %s (first seed %d; replay with MEDIASIM_SEED=%d)", count[id], id, firstSeed[id], firstSeed[id])
	}
	if failed > 0 {
		t.Fatalf("%d of %d seeds violated an invariant", failed, n)
	}
	checkFloors(t, n, events, done)
}

// TestSeedDeterministic: one seed gives one trace, or no reported seed can
// be replayed.
func TestSeedDeterministic(t *testing.T) {
	a := runSeed(7, false)
	a.close()
	b := runSeed(7, false)
	b.close()
	if len(a.trace) == 0 {
		t.Fatal("the trace is empty, so equality proves nothing")
	}
	if !reflect.DeepEqual(a.trace, b.trace) || !reflect.DeepEqual(a.events, b.events) || !reflect.DeepEqual(a.violations, b.violations) {
		t.Fatal("two runs of seed 7 differ")
	}
	allow := map[int64]bool{}
	for s := int64(1); s <= 20; s++ {
		w := newWorld(s, false)
		for _, v := range w.allowance {
			allow[v] = true
		}
		w.close()
	}
	for _, v := range []int64{0, 20, 30, 600} {
		if !allow[v] {
			t.Errorf("no seed of 1 to 20 draws an allowance of %d minutes", v)
		}
	}
}
