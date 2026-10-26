package regionha

import (
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// seedsFromEnv is the sweep size: RHASIM_SEEDS, else def.
func seedsFromEnv(def int) int {
	if s := os.Getenv("RHASIM_SEEDS"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return n
		}
	}
	return def
}

// TestRegionHA is the sweep. RHASIM_SEEDS sets the seed count (default
// 200); RHASIM_SEED=n runs one seed and prints its trace.
func TestRegionHA(t *testing.T) {
	if s := os.Getenv("RHASIM_SEED"); s != "" {
		seed, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatalf("RHASIM_SEED=%q: %v", s, err)
		}
		w := runSeed(seed, true)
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
	t.Logf("%d seeds, %d failed; mutated=%q", n, failed, mutated)
	t.Logf("actions chosen: %v", stats)
	t.Logf("actions completed: %v", done)
	t.Logf("events: %v", events)
	ids := make([]string, 0, len(count))
	for id := range count {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		t.Logf("  %4d x %s (first seed %d)", count[id], id, firstSeed[id])
	}
	if failed > 0 {
		t.Fatalf("%d of %d seeds violated an invariant", failed, n)
	}
}

// TestSeedDeterministic: one seed gives one trace, or no reported seed can
// be replayed.
func TestSeedDeterministic(t *testing.T) {
	a, b := runSeed(7, false), runSeed(7, false)
	if len(a.trace) == 0 {
		t.Fatal("the trace is empty, so equality proves nothing")
	}
	if !reflect.DeepEqual(a.trace, b.trace) || !reflect.DeepEqual(a.events, b.events) || !reflect.DeepEqual(a.violations, b.violations) {
		t.Fatal("two runs of seed 7 differ")
	}
	sizes := map[int]bool{}
	for s := int64(1); s <= 20; s++ {
		sizes[len(newWorld(s, false).boxes)] = true
	}
	for n := 2; n <= 5; n++ {
		if !sizes[n] {
			t.Errorf("no seed of 1 to 20 has %d boxes", n)
		}
	}
}

// TestMain handles RHASIM_LIST=1 before any test runs: it prints the rules
// a run would check, one per line, and exits 0 without running a test (the
// mutation harness reads this list).
func TestMain(m *testing.M) {
	if os.Getenv("RHASIM_LIST") == "1" {
		for _, r := range allRules {
			fmt.Println(r)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestListPrintsRulesAndRunsNothing runs this test binary with
// RHASIM_LIST=1 and requires exactly the rule list, and no test run.
func TestListPrintsRulesAndRunsNothing(t *testing.T) {
	run := func(list bool) string {
		cmd := exec.Command(os.Args[0], "-test.v", "-test.run=TestOnMutation")
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "RHASIM_LIST=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		if list {
			cmd.Env = append(cmd.Env, "RHASIM_LIST=1")
		}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("list=%v: %v", list, err)
		}
		return string(out)
	}
	if control := run(false); !strings.Contains(control, "=== RUN") {
		t.Fatalf("control run printed no test markers: %q", control)
	}
	want := ""
	for _, r := range allRules {
		want += r + "\n"
	}
	if got := run(true); got != want {
		t.Fatalf("RHASIM_LIST=1 output = %q, want exactly the rule list %q", got, want)
	}
}

// TestOnMutation: on is false only for a rule named in the mutation set.
func TestOnMutation(t *testing.T) {
	saved := mutated
	defer func() { mutated = saved }()
	mutated = ""
	if !on("any-rule") {
		t.Fatal("no mutation: every rule is on")
	}
	mutated = "a-rule,b-rule"
	if on("a-rule") || on("b-rule") || !on("c-rule") {
		t.Fatal("only the named rules are off")
	}
}

// TestFailOncePerInvariant: fail keeps the first violation of each
// invariant id.
func TestFailOncePerInvariant(t *testing.T) {
	w := newWorld(1, false)
	w.fail("I1", "first %d", 1)
	w.fail("I1", "second %d", 2)
	w.fail("I2", "other")
	if len(w.violations) != 2 || w.violations[0] != "I1: first 1" || w.violations[1] != "I2: other" {
		t.Fatalf("violations = %v", w.violations)
	}
}

// TestEveryActionFires: over 200 seeds of the unmutated walk every action
// completes a transition, and every protocol path a rule guards is
// reached: a rule that guards a path no seed takes is untested however
// green the sweep looks.
func TestEveryActionFires(t *testing.T) {
	saved := mutated
	mutated = ""
	defer func() { mutated = saved }()
	names := map[string]bool{}
	for _, a := range actions {
		if names[a.name] {
			t.Errorf("action %q registered twice", a.name)
		}
		names[a.name] = true
		if a.weight <= 0 {
			t.Errorf("action %q has weight %d", a.name, a.weight)
		}
	}
	done, events := map[string]int{}, map[string]int{}
	for seed := int64(1); seed <= 200; seed++ {
		w := runSeed(seed, false)
		for k, v := range w.done {
			done[k] += v
		}
		for k, v := range w.events {
			events[k] += v
		}
	}
	for _, a := range actions {
		if done[a.name] == 0 {
			t.Errorf("action %q never completed a transition over 200 seeds", a.name)
		}
	}
	for _, e := range []string{
		"served", "fresh", "kept", "restored", "same-box-retake",
		"refused-held", "refused-other-expired", "refused-same-box", "refused-leftover-data",
		"reclassified", "late-ack", "failed-restore", "failed-after-replication", "crash-before-restore",
		"marker-clean", "marker-unclean", "marker-owed", "obligation-discharged",
		"release-held", "failed-wake-held", "ha-lock-on-legacy-path", "hang-resumed", "manifest-committed",
	} {
		if events[e] == 0 {
			t.Errorf("no %s over 200 seeds", e)
		}
	}
	t.Logf("completed: %v; events: %v", done, events)
}
