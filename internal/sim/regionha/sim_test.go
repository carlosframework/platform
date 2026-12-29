package regionha

import (
	"fmt"
	"math/rand"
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
		"terminate", "takeover", "late-upload", "confirm-error", "placed-request",
		// storage generations (generations_test.go)
		"gen-switch-on", "gen-first", "gen-take", "gen-from-root", "gen-switch", "gen-take-paused",
		"gen-listing-gap", "gen-refused", "gen-retired-left", "gen-retired-root", "gen-retired-abandoned",
		"gen-kept-young", "gen-retire-stopped", "gen-bound-held",
		"gen-snapshot", "gen-snapshot-ahead", "gen-snapshot-late", "gen-start-at-snapshot", "gen-left-snapshot", "gen-point", "gen-point-snapshot", "gen-start-after-point",
	} {
		if events[e] == 0 {
			t.Errorf("no %s over 200 seeds", e)
		}
	}
	t.Logf("completed: %v; events: %v", done, events)
}

// TestLateUploadOnlyWithinLease: only a running agent with time left on
// its lease has an upload in flight when it dies, and that upload lands
// within the lease. An agent that hung past its lease's expiry sends
// nothing: its death creates no late upload (Task 5 review r1, P2).
func TestLateUploadOnlyWithinLease(t *testing.T) {
	saved := mutated
	mutated = ""
	defer func() { mutated = saved }()
	sent := 0
	for seed := int64(1); seed <= 40; seed++ {
		for _, hung := range []bool{true, false} {
			w := newWorldN(seed, rand.New(rand.NewSource(seed)), 2, []string{sh})
			A := w.boxes[0]
			if r := w.wake(A, sh, wakeOpts{}, nil); r != "served" {
				t.Fatalf("seed %d: A's wake: %s", seed, r)
			}
			w.tenantWrite(A, sh, true)
			if hung {
				w.hang(A, ttlTicks+5)
				w.advance(ttlTicks + 3) // the lease expired at step 15; A still hangs
			} else {
				w.advance(3)
			}
			expires := stepOf(A.Entries[sh].Expires)
			if seed%2 == 0 {
				w.crash(A)
			} else {
				w.terminate(A)
			}
			if hung {
				if n := w.events["late-upload"]; n != 0 || w.s3[sh].MaxTXID != 0 {
					t.Errorf("seed %d: the death after an expired hang sent %d uploads (replica head %d)", seed, n, w.s3[sh].MaxTXID)
				}
			} else {
				sent += w.events["late-upload"]
				for _, lw := range w.late {
					if lw.At < w.step || lw.At >= expires {
						t.Errorf("seed %d: an upload sent at step %d lands at step %d, outside the lease ending at step %d", seed, w.step, lw.At, expires)
					}
				}
			}
			w.advance(ttlTicks)
			if len(w.violations) > 0 {
				t.Errorf("seed %d (hung %v): %v", seed, hung, w.violations)
			}
		}
	}
	if sent == 0 {
		t.Fatal("no running agent's death had an upload in flight over 40 seeds; the check proves nothing")
	}
}

// TestFinalAllTerminated: with every box of the host's pool terminated,
// the finalization restarts none of them and I5 does not apply to the
// host stranded behind the dead box's lease.
func TestFinalAllTerminated(t *testing.T) {
	saved := mutated
	mutated = ""
	defer func() { mutated = saved }()
	w := newWitness()
	A, _, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	for _, b := range w.boxes {
		w.terminate(b)
	}
	lock := w.lockString(sh)
	w.final()
	for _, b := range w.boxes {
		if b.Agent != agentDown {
			t.Errorf("box%d is %s after the finalization; a terminated box never restarts", b.ID, b.Agent)
		}
	}
	if w.events["restart"] != 0 || w.events["takeover"] != 0 || w.lockString(sh) != lock {
		t.Errorf("restarts %d, takeovers %d, lock %s (was %s)", w.events["restart"], w.events["takeover"], w.lockString(sh), lock)
	}
	if len(w.violations) > 0 {
		dump(t, w)
		t.Fatalf("with no live box of the pool, I5 does not apply: %v", w.violations)
	}
}
