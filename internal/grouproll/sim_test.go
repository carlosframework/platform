//go:build linux || darwin

package grouproll

import (
	"fmt"
	"math/rand"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The seeded return simulation, ported from scripts/region_group_roll_test.py
// (SimulationJournal, SimulationFake, Simulation; :2301-2620). One seed is
// one roll of the fake's member with chaos after the validated row: a 4%
// describe failure at group and target reads, a 12% lost answer at every
// write, an 8% admission flip at reads and waits, and up to three process
// deaths at 0.7% per boundary. A death is a panic of simDeath out of the
// engine; the harness recovers it, and the next turn opens the state and
// the journal again from disk and resumes, as the script's simulation
// reloads its durable rows. Boundaries are every journal row (before and
// after it is written), before and after every provider call (so between
// an intent and its dispatch, and between the provider's answer and the
// response row: Review Focus 2) and every wait. The provider returns a
// hook or not, and after a hook it either returns the member itself or
// abandons it. Audits run at every boundary.

// simDeath is the simulated process dying at a boundary.
type simDeath struct{ at string }

// simFailure is a failed audit; its message is the script's assertion
// text.
type simFailure struct{ msg string }

type simTransition struct {
	at  time.Time
	raw string
}

type simulation struct {
	t        *testing.T
	seed     int64
	rng      *rand.Rand
	h        *harness
	f        *fake
	tx       string
	classify func(Facts) Decision

	coverage        map[string]int
	trace           []string
	deaths          int
	chaos           bool
	transitions     []simTransition
	providerReturns bool
	// last journaled row of each kind, kept as rows become durable.
	rows      map[string]Row
	forbidden []string // complete, desired or terminate calls seen
	// lock is the seed's DR-4 lock (V13): "" none, "before" a lock names
	// the member from the start, "minimum" one appears once the minimum
	// write is sent (after the first sweep, before Standby), "standby" one
	// appears once it enters Standby (between the two sweeps).
	lock string
}

// runSeed runs one seed and returns its coverage, or the first failed
// audit with the seed and the trace's tail. classify replaces the decider
// (nil is Classify); the audited wrapper always runs around it. Each seed
// gets its own state directory under base, removed afterwards.
func runSeed(t *testing.T, base string, seed int64, classify func(Facts) Decision) (coverage map[string]int, err error) {
	return runSeedWith(t, base, seed, classify, nil)
}

// runSeedWith is runSeed with mutate applied to the seed's harness before
// it runs (the executor mutants).
func runSeedWith(t *testing.T, base string, seed int64, classify func(Facts) Decision, mutate func(h *harness)) (coverage map[string]int, err error) {
	if classify == nil {
		classify = Classify
	}
	root, err := os.MkdirTemp(base, "seed-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	s := &simulation{t: t, seed: seed, rng: rand.New(rand.NewSource(seed)), classify: classify,
		coverage: map[string]int{}, rows: map[string]Row{}, tx: fmt.Sprintf("sim-%d", seed)}
	s.h = newHarnessAt(t, root, 2)
	s.f = s.h.f
	s.f.collect = true
	s.f.hook = s.rng.Intn(2) == 1
	s.f.targetWarmup = time.Duration(1+s.rng.Intn(80)) * time.Second
	s.providerReturns = s.rng.Intn(2) == 1
	s.f.intercept = s.request
	s.h.classify = s.decide
	s.h.beforeEvent = func(kind string, _ map[string]any) { s.journalStep("before", kind, nil) }
	s.h.afterEvent = func(kind string, row Row) { s.journalStep("after", kind, row) }
	// The lock draws from its own source, so each seed's chaos draws are
	// not shifted by it.
	switch rand.New(rand.NewSource(seed ^ 0x5eedd4)).Intn(8) {
	case 0:
		s.lock = "before"
		s.f.locks["shop"] = heldLock(ref(fakeIID), fakeIID)
	case 1:
		s.lock = "standby"
	case 2:
		s.lock = "minimum"
	}
	if s.lock != "" {
		s.coverage["lock:"+s.lock]++
	}
	if mutate != nil {
		mutate(s.h)
	}
	defer func() {
		if r := recover(); r != nil {
			f, ok := r.(simFailure)
			if !ok {
				panic(r)
			}
			coverage, err = nil, s.failure(f.msg)
		}
	}()
	return s.run(), nil
}

func (s *simulation) failure(msg string) error {
	tail := s.trace
	if len(tail) > 40 {
		tail = tail[len(tail)-40:]
	}
	return fmt.Errorf("seed=%d: %s\ntrace=%s", s.seed, msg, strings.Join(tail, " "))
}

func (s *simulation) fail(msg string) { panic(simFailure{msg}) }

func (s *simulation) check(ok bool, msg string) {
	if !ok {
		s.fail(msg)
	}
}

func (s *simulation) last(kind string) bool { _, ok := s.rows[kind]; return ok }

// active is the script simulation's store.active: whether the pointer
// file names a transaction (the engine's own reads check the journals).
func (s *simulation) active() bool {
	_, err := os.Lstat(s.h.state.activePath())
	if err != nil && !os.IsNotExist(err) {
		s.fail("active transaction unreadable: " + err.Error())
	}
	return err == nil
}

// journalStep is SimulationJournal.add's two boundaries.
func (s *simulation) journalStep(when, kind string, row Row) {
	if when == "after" {
		s.rows[kind] = row
		if kind == "validated" {
			s.chaos = true
		}
		switch kind {
		case "failed-probe", "return-hook", "divergence-held", "done", "lock-refused":
			s.trace = append(s.trace, "journal:"+kind)
		}
		switch kind {
		case "lock-refused":
			s.coverage["lock-refused"]++
		case "done":
			s.coverage[fmt.Sprintf("outcome:%v", row["outcome"])]++
		}
	}
	s.audit(when + ":journal:" + kind)
	s.maybeDie(when + ":journal:" + kind)
}

func (s *simulation) maybeDie(boundary string) {
	if s.chaos && s.deaths < 3 && s.rng.Float64() < 0.007 {
		s.deaths++
		s.trace = append(s.trace, "death@"+boundary)
		s.coverage["death"]++
		s.coverage["death:"+boundary]++
		// Review Focus 2: a death after an intent row and before its
		// dispatch, or after the provider answered and before the
		// response row.
		for _, side := range []string{"before-api", "after-api"} {
			if strings.HasPrefix(boundary, side+":") {
				s.coverage["death:"+side]++
			}
		}
		panic(simDeath{boundary})
	}
}

// environment flips the member's admission at reads and waits.
func (s *simulation) environment(boundary string) {
	if s.chaos && s.rng.Float64() < 0.08 {
		f := s.f
		f.admitted = !f.admitted
		if f.admitted {
			f.boxes[fakeIID]["health"] = map[string]any{"state": "healthy", "code": int64(200)}
			s.coverage["admission-recovery"]++
		} else {
			f.boxes[fakeIID]["health"] = map[string]any{"state": "unhealthy", "code": int64(503)}
			s.coverage["admission-drop"]++
		}
		s.trace = append(s.trace, fmt.Sprintf("admission=%v@%s", f.admitted, boundary))
	}
}

// advance is SimulationFake.advance: time passes, then the member's
// scheduled lifecycle transitions apply.
func (s *simulation) advance(d time.Duration) {
	s.f.sleep(d)
	for len(s.transitions) > 0 && !s.transitions[0].at.After(s.f.now) {
		raw := s.transitions[0].raw
		s.transitions = s.transitions[1:]
		s.f.states[fakeIID] = raw
		s.coverage["phase:"+string(fakePhase(raw))]++
		s.trace = append(s.trace, "transition:"+raw)
	}
}

// sleep is the engine's wait.
func (s *simulation) sleep(d time.Duration) {
	s.advance(d)
	s.environment("sleep")
	s.audit("sleep")
	s.maybeDie("sleep")
}

func (s *simulation) schedule(raws ...string) {
	at := s.f.now
	s.transitions = nil
	for _, raw := range raws {
		at = at.Add(time.Duration(1+s.rng.Intn(8)) * time.Second)
		s.transitions = append(s.transitions, simTransition{at, raw})
	}
}

// request is SimulationFake.request, the fake's intercept.
func (s *simulation) request(op string, args map[string]any, write bool, perform func() (any, error)) (any, error) {
	f := s.f
	s.advance(50 * time.Millisecond)
	// Admission changes at reads and waits, including both status reads.
	// A confirmed observation is stable through its immediate dispatch.
	if !write {
		s.environment(op)
	}
	s.maybeDie("before-api:" + op)
	s.audit("before-api:" + op)
	if s.chaos && (op == "group" || op == "targets") && s.rng.Float64() < 0.04 {
		s.coverage["describe-error"]++
		if s.last("return-hook") {
			s.coverage["describe-error-after-hook"]++
		}
		s.trace = append(s.trace, "describe-error:"+op)
		return nil, Uncertain{Key: "api"}
	}
	if v := pyNumber(args["value"]); op == "minimum" && v != nil && *v == 2 {
		s.check(!s.last("return-hook") && !s.last("divergence-hold"), "minimum restored in hold")
		// A DR-4 refusal before Standby restores the minimum of a member
		// that never left service (V13): only its state is required.
		neverLeft := countOf(f.writes, "enter") == 0 && f.states[fakeIID] == "InService"
		s.check(f.states[fakeIID] == "InService" && (neverLeft || f.tg[fakeIID] == "healthy" && f.admitted),
			"minimum restored before readiness")
		s.check(f.desired == 2, "minimum raised desired")
	}
	switch op {
	case "complete":
		s.forbidden = append(s.forbidden, op)
		s.fail("lifecycle completion attempted")
	case "desired", "terminate":
		s.forbidden = append(s.forbidden, op)
		s.fail("forbidden provider write")
	}
	if op == "session" && args["verb"] == "apply" {
		// V13: DR-4 restarts the edge with no drain.
		s.check(f.locks["shop"] == nil, "apply while a lock names the member under DR-4")
	}
	oldDesired := f.desired
	result, err := perform()
	if err != nil {
		return nil, err
	}
	if (op == "enter" && s.lock == "standby") || (op == "minimum" && s.lock == "minimum") {
		// The member takes a lease after the first sweep.
		f.locks["shop"] = heldLock(ref(fakeIID), fakeIID)
	}
	if op == "minimum" {
		s.check(f.desired == oldDesired, "minimum raised desired")
	}
	name := op
	if op == "session" {
		name, _ = args["verb"].(string)
	}
	if write {
		s.trace = append(s.trace, fmt.Sprintf("write:%s(%s,%d,%d)", name, f.states[fakeIID], f.minimum, f.desired))
		s.coverage["write:"+name]++
	}
	switch op {
	case "exit":
		if f.hook {
			f.states[fakeIID] = "Pending"
			s.schedule("Pending:Wait")
		} else {
			f.states[fakeIID] = "PreInService"
			s.schedule("Pending", "InService")
		}
	case "enter":
		s.transitions = nil
	}
	s.audit("after-api:" + op)
	s.maybeDie("after-api:" + op)
	if write && s.chaos && s.rng.Float64() < 0.12 {
		s.trace = append(s.trace, "response-loss:"+name)
		s.coverage["loss:"+name]++
		return nil, Uncertain{Key: "api"}
	}
	return result, nil
}

// audit is Simulation.audit: the invariants at every boundary.
func (s *simulation) audit(boundary string) {
	f := s.f
	s.check(f.continues == 0, "lifecycle completion attempted")
	s.check(f.exits <= 1, "duplicate accepted return write")
	s.check(len(s.forbidden) == 0, "forbidden provider write")
	s.check(len(f.violations) == 0, "box protocol breach: "+strings.Join(f.violations, "; "))
	if f.abandons > 0 {
		s.check(f.hook && f.states[fakeIID] == "Terminated" && f.launches == 1, "unexpected replacement")
		s.check(!s.last("done"), "terminated member recorded as pass")
	} else {
		s.check(len(f.states) == 2 && f.states[fakePeer] != "" && f.states[fakeIID] != "" &&
			f.states[fakeIID] != "Terminated", "same iid lost")
	}
	if s.last("return-hook") {
		s.check(blockedFlag(s.h), "divergence not flagged")
		s.check(!s.last("done"), "hook recorded as pass")
	}
	if s.last("divergence-hold") {
		s.check(f.minimum == 1, "minimum restored in hold")
	}
	if s.last("divergence-held") {
		s.check(f.states[fakeIID] == "Standby" && f.tg[fakeIID] == "unused" && f.desired == 1 && f.minimum == 1,
			"hold not verified")
		s.check(blockedFlag(s.h), "held group not blocked")
	}
	s.coverage["steps"]++
}

// decide is Simulation.decide: the decider under audit.
func (s *simulation) decide(facts Facts) Decision {
	d := s.classify(facts)
	readiness := facts.Readiness
	if readiness == "" {
		readiness = "unknown"
	}
	s.trace = append(s.trace, fmt.Sprintf("decide:%s:%s:%s:hook=%v:%s", facts.Context, facts.Phase, d.Action, facts.Hook, readiness))
	s.check(d.Action != "complete" && d.Action != "abandon", "lifecycle completion decision")
	if facts.Context == "return" && facts.Observed && !facts.DescribeError && !facts.OperationError {
		if facts.Phase == ReturnHeld {
			s.check(d.Action == "diverged", "divergence decision bypassed")
		}
		if facts.Phase == Absent || facts.Phase == Leaving || !facts.MembersMatch {
			if facts.ExitState != "none" || facts.Hook {
				s.check(d.Action == "failed", "terminated member recorded as pass")
			}
		}
	}
	if d.Action == "restore-minimum" {
		s.check(!facts.Hook && !facts.HoldStarted, "minimum decision in hold")
		s.check(facts.Phase == Serving && facts.TargetsHealthy && facts.Readiness == "ok",
			"minimum decision before readiness")
	}
	s.audit("classify")
	return d
}

// turn is one process: open the state, roll or resume, and maybe die.
func (s *simulation) turn(first bool) (err error, died bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(simDeath); !ok {
				panic(r)
			}
			died = true
		}
	}()
	state, oerr := OpenState(s.h.root, s.h.c, false)
	if oerr != nil {
		s.fail("state unreadable: " + oerr.Error())
	}
	state.fsync = s.h.state.fsync
	s.h.state = state
	err = s.h.locked(func(e *Engine) error {
		e.sleep = s.sleep
		if first {
			return e.Roll(bg, fakeIID, newSHA, s.tx)
		}
		return e.Resume(bg, s.tx)
	})
	return err, false
}

// run is Simulation.run: at most 40 turns, chaos and deaths in the first
// 20, then the transaction must converge.
func (s *simulation) run() map[string]int {
	f := s.f
	converged := false
	for turn := 0; turn < 40; turn++ {
		if turn >= 20 {
			s.chaos = false
			f.admitted = true
			f.boxes[fakeIID]["health"] = map[string]any{"state": "healthy", "code": int64(200)}
		}
		err, died := s.turn(turn == 0)
		switch {
		case isStop(err, "divergence-held"):
			s.check(s.last("divergence-held"), "divergence held without its row")
			converged = true
		case died || refusalOrUncertain(err):
			s.coverage["resume"]++
		case err != nil:
			s.fail("unexpected error: " + err.Error())
		}
		if converged {
			break
		}
		s.audit("operator-return")
		if !s.active() {
			converged = true
			break
		}
		if s.last("return-hook") && !s.last("divergence-hold") {
			s.check(blockedFlag(s.h), "divergence not flagged")
			if f.states[fakeIID] == "Pending:Wait" {
				s.coverage["diverged"]++
				// The tool stopped. Only the provider moves next.
				if s.providerReturns {
					f.deadline = time.Time{}
					f.states[fakeIID] = "Pending:Proceed"
					s.schedule("Pending", "InService")
					s.coverage["provider-return"]++
				} else {
					s.advance(901 * time.Second)
					s.coverage["provider-abandon"]++
				}
			}
			if s.last("failed-probe") {
				s.check(f.states[fakeIID] == "Terminated", "unexpected failed probe")
				s.coverage["failed"]++
				converged = true
				break
			}
		}
		s.advance(3 * time.Second)
	}
	s.check(converged, "did not converge after fault injection stopped")
	s.audit("end")
	outcome := s.rows["done"]["outcome"]
	if s.lock == "before" {
		// Refused up front: no group write, nothing to return.
		s.check(!s.active() && outcome == "floor-refused", "lock holder not refused up front")
		s.check(countOf(f.writes, "minimum") == 0 && countOf(f.writes, "enter") == 0,
			"group write before the DR-4 sweep")
		s.check(f.minimum == 2 && f.desired == 2 && f.maximum == 2 && f.states[fakeIID] == "InService",
			"DR-4 refusal changed the group")
		return s.coverage
	}
	if s.lock == "standby" || s.lock == "minimum" {
		s.check(countOf(f.writes, "apply") == 0 && f.boxes[fakeIID]["binary_sha256"] == oldSHA,
			"lease holder not returned unchanged")
		// Refused by the sweep before the action (a lock-refused row), or,
		// after a death before Standby, by a resumed process's sweep.
		s.check(s.last("lock-refused") || outcome == "lock-refused", "lease after the first sweep not refused")
		if !f.hook {
			s.check(outcome == "lock-refused", "lease after the first sweep not closed lock-refused")
		}
		if outcome == "lock-refused" && countOf(f.writes, "enter") == 0 {
			// Refused before Standby: the member never left, so no
			// return (and no hook) follows; the minimum is restored.
			s.check(!s.active() && f.minimum == 2 && f.desired == 2 && f.states[fakeIID] == "InService",
				"DR-4 refusal before Standby left the group changed")
			return s.coverage
		}
	}
	if f.hook {
		if s.providerReturns {
			s.check(s.last("divergence-held") && f.states[fakeIID] == "Standby", "hook return did not hold")
		} else {
			s.check(s.last("failed-probe") && f.states[fakeIID] == "Terminated", "provider loss not failed")
		}
		s.check(blockedFlag(s.h), "divergence not flagged")
		s.check(!s.last("done"), "hook recorded as pass")
	} else {
		s.check(!s.active() && f.states[fakeIID] == "InService", "ordinary return not finished")
		s.check(f.minimum == 2 && f.desired == 2 && f.maximum == 2, "ordinary return left the shape changed")
	}
	return s.coverage
}

// simSeeds is GROUPROLL_SIM_SEEDS (default 200) from GROUPROLL_SIM_START
// (default 0).
func simSeeds(t *testing.T) (start, count int64) {
	t.Helper()
	count, start = 200, 0
	for name, p := range map[string]*int64{"GROUPROLL_SIM_SEEDS": &count, "GROUPROLL_SIM_START": &start} {
		if v := os.Getenv(name); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				t.Fatalf("%s=%q", name, v)
			}
			*p = n
		}
	}
	return start, count
}

// TestSeededSimulation: every seed converges with every audit holding;
// with 50 or more seeds, every path the script's simulation covers is
// covered, and deaths fell both between an intent and its dispatch and
// between the provider's answer and its response row.
func TestSeededSimulation(t *testing.T) {
	start, count := simSeeds(t)
	base := stateRoot(t)
	began := time.Now()
	coverage := map[string]int{}
	for seed := start; seed < start+count; seed++ {
		c, err := runSeed(t, base, seed, nil)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range c {
			coverage[k] += v
		}
	}
	var keys []string
	for k := range coverage {
		if !strings.HasPrefix(k, "death:") || k == "death:before-api" || k == "death:after-api" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var summary []string
	for _, k := range keys {
		summary = append(summary, fmt.Sprintf("%s=%d", k, coverage[k]))
	}
	t.Logf("simulation seeds=%d..%d wall=%.3fs coverage={%s}", start, start+count-1,
		time.Since(began).Seconds(), strings.Join(summary, " "))
	if count >= 50 {
		for _, event := range []string{"describe-error", "diverged", "failed", "provider-return", "death", "resume",
			"admission-drop", "admission-recovery", "loss:exit", "phase:ReturnHeld", "phase:Returning",
			"phase:Serving", "death:before-api", "death:after-api", "lock:before", "lock:standby", "lock:minimum",
			"lock-refused", "outcome:floor-refused", "outcome:lock-refused"} {
			if coverage[event] == 0 {
				t.Errorf("coverage %s = 0", event)
			}
		}
	}
}

// simAssertion is the script's test_simulation_mutations pattern: the
// audits a classifier mutant must trip.
var simAssertion = "lifecycle completion decision|divergence decision bypassed|terminated member recorded as pass|minimum decision in hold"

// TestSimulationMutations: the script's five classifier mutants each fail
// the simulation within 50 seeds, on the script's assertion.
func TestSimulationMutations(t *testing.T) {
	base := stateRoot(t)
	swap := func(from string, to Decision) func(Facts) Decision {
		return func(f Facts) Decision {
			if d := Classify(f); d.Action == from {
				return to
			}
			return Classify(f)
		}
	}
	mutants := []struct {
		name     string
		classify func(Facts) Decision
	}{
		{"continue", swap("diverged", Decision{Action: "complete"})},
		{"abandon", swap("diverged", Decision{Action: "abandon"})},
		{"divergence-not-flagged", swap("diverged", Decision{Action: "wait", Delay: waitDelay})},
		{"terminated-pass", swap("failed", Decision{Action: "finish-return"})},
		{"minimum-in-hold", swap("hold", Decision{Action: "restore-minimum"})},
	}
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			for seed := int64(0); seed < 50; seed++ {
				_, err := runSeed(t, base, seed, m.classify)
				if err == nil {
					continue
				}
				first := strings.SplitN(strings.TrimPrefix(err.Error(), fmt.Sprintf("seed=%d: ", seed)), "\n", 2)[0]
				if !regexp.MustCompile(simAssertion).MatchString(first) {
					t.Fatalf("mutant failed on another assertion: %v", err)
				}
				t.Logf("simulation mutation caught: %s: seed %d: %s", m.name, seed, first)
				return
			}
			t.Fatalf("%s survived the simulation", m.name)
		})
	}
}

// The seeded depart simulation (Go-only: the script has no departure
// simulation). One seed is one replace (two or three members) or remove
// (three members) of the held fake's member, with Task 7's death model:
// up to three deaths at 0.7% per boundary (every journal row, before and
// after every provider call, every wait) once the validated row is
// written, then the next turn opens the state from disk and resumes. The
// chaos is the roll simulation's (4% describe errors, 12% lost write
// answers, 8% admission flips) plus cut sessions (a box session that
// times out after its effect, 3%), and per seed a drain outcome (ok,
// failed, refused, dropped once, the remote bound's 124, dropped while
// the move ran or after it finished, a status that cannot reach the
// agent, an agent restart), terminate activities that fail, are
// cancelled, succeed unsettled, stay pending, get stuck or report an
// unknown status, an edge that will not stop, and locks naming the
// member before the drain or after the stop. The operator resumes, runs
// cancel-drain when the tool says the drain may still move hosts, and
// fixes the provider after an explicit stop. Chaos stops at turn 20 of
// 40, and every seed must converge: replaced or removed, or returned
// after a failed drain.
//
// Audits (H4 and H5, at the provider, from the durable rows and the
// fake's truth):
//   - desired is never lowered except by EnterStandby of the header member;
//   - Terminate only after a drained row of this transaction, a
//     pre-action-checked row, an edge-stopped row with MainPID 0, and an
//     empty second sweep after that row (every listed host read, none
//     naming the member, every moved host seen), with the edge gone;
//   - ExitStandby only after a failed drain, and only when the status the
//     return acted on showed drain.state=known and no running move of
//     this transaction (and no such move runs);
//   - desired is raised only by the replace, after the terminate check,
//     with the member gone; minimum is restored only after desired, or by
//     the return once the member is serving;
//   - no fence-clear in a departure, no lifecycle completion, and a cut
//     session is terminated before the next box call.

type departSim struct {
	t        *testing.T
	seed     int64
	rng      *rand.Rand
	h        *harness
	f        *fake
	tx, kind string
	n        int

	coverage      map[string]int
	trace         []string
	deaths        int
	chaos         bool
	rows          []Row
	sessions      int
	pendingCut    string
	lockAfterStop bool
	needCancel    bool
	cancelled     bool
	fenceSeen     bool // the agent installed this transaction's fence
	// lowersOnTerminate is the audit control: a provider whose terminate
	// lowers desired though the call said no decrement.
	lowersOnTerminate bool
	// fenceBeforeTerminate is the fence audit's negative control: the
	// member's fence changes to this value just before the terminate.
	fenceBeforeTerminate *string
	lastAlert            string
}

func unknownDrain(map[string]any) map[string]any {
	return map[string]any{"state": "unknown", "incarnation": nil, "transaction": nil, "step": nil,
		"result": nil, "error": "context deadline exceeded"}
}

// runDepartSeed runs one depart seed. mutate, when set, applies a mutant
// (the engine's seams) before the run.
func runDepartSeed(t *testing.T, base string, seed int64, mutate func(s *departSim)) (coverage map[string]int, err error) {
	root, err := os.MkdirTemp(base, "seed-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	rng := rand.New(rand.NewSource(seed))
	s := &departSim{t: t, seed: seed, rng: rng, coverage: map[string]int{}, tx: fmt.Sprintf("dep-%d", seed),
		kind: "replace", n: 2 + rng.Intn(2)}
	if rng.Intn(3) == 0 {
		s.kind, s.n = "remove", 3
	}
	s.coverage["kind:"+s.kind]++
	s.h = newHeldHarnessAt(t, root, s.n, nil)
	s.f = s.h.f
	s.f.collect = true
	held := s.f.held
	modes := []string{"ok", "ok", "ok", "fail", "refused", "drop-once", "remote-timeout", "drop-done",
		"drop-running", "drop-running-unknown", "restart"}
	mode := modes[rng.Intn(len(modes))]
	s.coverage["drain-mode:"+mode]++
	switch mode {
	case "drop-running-unknown":
		held.drainMode, held.statusDrain = "drop-running", unknownDrain
	case "restart":
		held.afterDrain = s.f.restartAgent
	default:
		held.drainMode = mode
	}
	if rng.Float64() < 0.3 {
		// A drain report with a float in it, as the agent may print.
		held.reportEdit = func(r map[string]any) { r["holds"].(map[string]any)["longest_ms"] = 1500.5 }
	}
	if rng.Float64() < 0.1 {
		held.locks["mine"] = heldLock(ref(fakeIID), fakeIID)
		s.coverage["lock-before-drain"]++
	}
	s.lockAfterStop = rng.Float64() < 0.1
	if rng.Float64() < 0.1 {
		held.edgeStops = false
	}
	held.enteringPolls = rng.Intn(4)
	for i, k := 0, rng.Intn(4); i < k; i++ {
		switch rng.Intn(7) {
		case 0:
			held.outcomes = append(held.outcomes, termOutcome{status: "Failed"})
		case 1:
			held.outcomes = append(held.outcomes, termOutcome{status: "Cancelled"})
		case 2:
			held.outcomes = append(held.outcomes, termOutcome{lagging: true})
		case 3:
			held.outcomes = append(held.outcomes, termOutcome{status: "Successful", after: time.Duration(30+rng.Intn(170)) * time.Second})
		case 4:
			held.outcomes = append(held.outcomes, termOutcome{status: "InProgress", after: time.Duration(10+rng.Intn(90)) * time.Second})
		case 5:
			held.outcomes = append(held.outcomes, termOutcome{status: "InProgress", after: 700 * time.Second})
		default:
			held.outcomes = append(held.outcomes, termOutcome{status: "Mystery", after: time.Duration(10+rng.Intn(50)) * time.Second})
		}
	}
	s.f.sessions = func(string, string) []string {
		s.sessions++
		return []string{fmt.Sprintf("sess-%d", s.sessions)}
	}
	s.f.intercept = s.request
	s.h.beforeEvent = func(kind string, _ map[string]any) { s.journalStep("before", kind, nil) }
	s.h.afterEvent = func(kind string, row Row) { s.journalStep("after", kind, row) }
	if mutate != nil {
		mutate(s)
	}
	defer func() {
		if r := recover(); r != nil {
			f, ok := r.(simFailure)
			if !ok {
				panic(r)
			}
			coverage, err = nil, s.failure(f.msg)
		}
	}()
	return s.run(), nil
}

func (s *departSim) failure(msg string) error {
	tail := s.trace
	if len(tail) > 40 {
		tail = tail[len(tail)-40:]
	}
	return fmt.Errorf("seed=%d: %s\ntrace=%s", s.seed, msg, strings.Join(tail, " "))
}

func (s *departSim) fail(msg string) { panic(simFailure{msg}) }

func (s *departSim) check(ok bool, msg string) {
	if !ok {
		s.fail(msg)
	}
}

// lastRow is the latest durable row of kind, nil when none; index is its
// place in rows.
func (s *departSim) lastRow(kind string) (Row, int) {
	for i := len(s.rows) - 1; i >= 0; i-- {
		if s.rows[i]["kind"] == kind {
			return s.rows[i], i
		}
	}
	return nil, -1
}

func (s *departSim) has(kind string) bool { r, _ := s.lastRow(kind); return r != nil }

func (s *departSim) active() bool {
	_, err := os.Lstat(s.h.state.activePath())
	if err != nil && !os.IsNotExist(err) {
		s.fail("active transaction unreadable: " + err.Error())
	}
	return err == nil
}

func (s *departSim) journalStep(when, kind string, row Row) {
	if when == "after" {
		s.rows = append(s.rows, row)
		switch kind {
		case "validated":
			s.chaos = true
		case "terminate-decision":
			s.coverage[fmt.Sprintf("terminate:%v", row["action"])]++
			if reason, ok := row["reason"].(string); ok {
				s.coverage["terminate-reason:"+reason]++
			}
		case "alert":
			reason, _ := row["reason"].(string)
			s.lastAlert = reason
			s.coverage["alert:"+reason]++
		case "done":
			s.coverage[fmt.Sprintf("outcome:%v", row["outcome"])]++
		case "drain-uncertain", "drain-failed", "drained", "pre-action-checked", "edge-stopped",
			"departure-finished", "replacement-admitted", "report", "fence-moot", "return-refused-moving",
			"drain-cancelled", "terminate-checked":
			s.coverage[kind]++
		}
		switch kind {
		case "drain-failed", "drained", "edge-stopped", "terminate-checked", "done", "alert", "failed-probe":
			s.trace = append(s.trace, "journal:"+kind)
		}
	}
	s.audit(when + ":journal:" + kind)
	s.maybeDie(when + ":journal:" + kind)
}

func (s *departSim) maybeDie(boundary string) {
	if s.chaos && s.deaths < 3 && s.rng.Float64() < 0.007 {
		s.deaths++
		s.trace = append(s.trace, "death@"+boundary)
		s.coverage["death"]++
		for _, side := range []string{"before-api", "after-api"} {
			if strings.HasPrefix(boundary, side+":") {
				s.coverage["death:"+side]++
			}
		}
		panic(simDeath{boundary})
	}
}

// environment flips admission at reads and waits; the member's health
// follows only while its edge runs.
func (s *departSim) environment(boundary string) {
	if !s.chaos || s.rng.Float64() >= 0.08 {
		return
	}
	f := s.f
	f.admitted = !f.admitted
	if f.edge(fakeIID)["pid"] != nil {
		if f.admitted {
			f.boxes[fakeIID]["health"] = map[string]any{"state": "healthy", "code": int64(200)}
		} else {
			f.boxes[fakeIID]["health"] = map[string]any{"state": "unhealthy", "code": int64(503)}
		}
	}
	if f.admitted {
		s.coverage["admission-recovery"]++
	} else {
		s.coverage["admission-drop"]++
	}
	s.trace = append(s.trace, fmt.Sprintf("admission=%v@%s", f.admitted, boundary))
}

func (s *departSim) advance(d time.Duration) { s.f.sleep(d) }

func (s *departSim) sleep(d time.Duration) {
	s.advance(d)
	s.environment("sleep")
	s.audit("sleep")
	s.maybeDie("sleep")
}

func (s *departSim) memberGone() bool {
	st, ok := s.f.states[fakeIID]
	return !ok || strings.HasPrefix(st, "Terminat")
}

// request is the depart simulation's provider: chaos, deaths and the
// request-time audits around the held fake.
func (s *departSim) request(op string, args map[string]any, write bool, perform func() (any, error)) (any, error) {
	f := s.f
	s.advance(50 * time.Millisecond)
	if !write {
		s.environment(op)
	}
	s.maybeDie("before-api:" + op)
	s.audit("before-api:" + op)
	verb, _ := args["verb"].(string)
	switch op {
	case "session":
		s.check(s.pendingCut == "", "box call before the cut session was terminated")
		s.check(verb != "fence-clear", "fence-clear in a departure")
	case "terminate_session":
		if args["session_id"] == s.pendingCut {
			s.pendingCut = ""
			s.coverage["cut-terminated"]++
		}
	case "complete":
		s.fail("lifecycle completion attempted")
	case "terminate":
		if s.fenceBeforeTerminate != nil {
			f.held.fence = *s.fenceBeforeTerminate
		}
		s.auditTerminate(args)
		if len(f.held.outcomes) > 0 {
			o := f.held.outcomes[0]
			label := o.status
			if o.lagging {
				label = "lagging"
			} else if o.status == "InProgress" && o.after >= 600*time.Second {
				label = "stuck"
			}
			s.coverage["terminate-outcome:"+label]++
		}
	case "exit":
		s.auditExit()
	case "desired":
		s.check(s.kind == "replace" && s.has("terminate-checked") && s.memberGone(),
			"desired raised before the terminate check")
	case "minimum":
		if v := pyNumber(args["value"]); v != nil && *v == int64(s.n) {
			if s.has("drain-failed") {
				s.check(f.states[fakeIID] == "InService" && f.tg[fakeIID] == "healthy" && f.admitted,
					"minimum restored before readiness")
			} else {
				s.check(s.kind == "replace" && s.has("terminate-checked") && f.desired == s.n,
					"minimum restored before desired")
			}
		}
	}
	if s.chaos && (op == "group" || op == "targets") && s.rng.Float64() < 0.04 {
		s.coverage["describe-error"]++
		s.trace = append(s.trace, "describe-error:"+op)
		return nil, Uncertain{Key: "api"}
	}
	oldDesired := f.desired
	result, err := perform()
	if op == "terminate" && err == nil && s.lowersOnTerminate {
		f.desired--
	}
	parked := op == "enter" && args["iid"] == fakeIID && args["decrement"] == true
	s.check(f.desired >= oldDesired || parked, "desired lowered other than by Park of the member")
	if err != nil {
		return nil, err
	}
	name := op
	if op == "session" {
		name = verb
	}
	if write {
		s.trace = append(s.trace, fmt.Sprintf("write:%s(%s,%d,%d)", name, f.states[fakeIID], f.minimum, f.desired))
		s.coverage["write:"+name]++
	}
	if op == "enter" && f.held.enteringPolls > 0 {
		// Entry is asynchronous: still registered while it settles.
		f.states[fakeIID], f.tg[fakeIID] = "EnteringStandby", "draining"
	}
	if op == "session" && verb == "edge-stop" && s.lockAfterStop {
		f.held.locks["late"] = heldLock(ref(fakeIID), fakeIID)
		s.lockAfterStop = false
		s.coverage["lock-after-stop"]++
	}
	s.audit("after-api:" + op)
	s.maybeDie("after-api:" + op)
	if op == "session" && s.chaos && s.rng.Float64() < 0.03 {
		s.pendingCut = fmt.Sprintf("sess-%d", s.sessions)
		s.coverage["cut:"+verb]++
		s.trace = append(s.trace, "cut:"+verb)
		return nil, Uncertain{Key: "remote", Timeout: true}
	}
	if write && s.chaos && s.rng.Float64() < 0.12 {
		s.trace = append(s.trace, "response-loss:"+name)
		s.coverage["loss:"+name]++
		return nil, Uncertain{Key: "api"}
	}
	return result, nil
}

// namesMember is the sweep's rule, written again from §25.6 step 4 as the
// audit's oracle: a lock that is not a release marker names the member
// when its owner is not a string, or names the member's ref or iid.
func namesMember(v map[string]any) bool {
	if v["absent"] == true {
		return false
	}
	lock, _ := v["lock"].(map[string]any)
	owner, isStr := lock["owner"].(string)
	if lock != nil && (lock["carlos_release"] != nil || isStr && strings.HasPrefix(owner, "released/v1;")) {
		return false
	}
	if !isStr {
		return true
	}
	if rest, ok := strings.CutPrefix(owner, "box/v1;"); ok {
		for _, field := range strings.Split(rest, ";") {
			if field == "ref="+ref(fakeIID) || field == "iid="+fakeIID {
				return true
			}
		}
		return false
	}
	return strings.Contains(owner, ref(fakeIID)) || strings.Contains(owner, fakeIID)
}

// emptySweepAfter: after row index from, a lock_hosts answer and an
// answer for every listed host, none naming the member, and every host
// the drain moved found with a lock.
func (s *departSim) emptySweepAfter(from int, report map[string]any) bool {
	intents := map[int64]Row{}
	var hosts []any
	read := map[string]bool{}
	seen := map[string]bool{}
	for _, r := range s.rows[from+1:] {
		switch r["kind"] {
		case "intent":
			intents[rowSeq(r)] = r
		case "response":
			n := pyNumber(r["intent"])
			if n == nil {
				continue
			}
			args, _ := intents[*n]["args"].(map[string]any)
			switch r["op"] {
			case "lock_hosts":
				hosts, _ = r["result"].([]any)
				read, seen = map[string]bool{}, map[string]bool{}
			case "lock":
				host, _ := args["host"].(string)
				v, _ := r["result"].(map[string]any)
				if namesMember(v) {
					return false
				}
				read[host] = true
				if v["absent"] != true {
					seen[host] = true
				}
			}
		}
	}
	if hosts == nil {
		return false
	}
	for _, h := range hosts {
		if name, _ := h.(string); HostName.MatchString(name) && !read[name] {
			return false
		}
	}
	moved, _ := report["moved"].([]any)
	for _, m := range moved {
		host, _ := m.(map[string]any)["host"].(string)
		if !seen[host] {
			return false
		}
	}
	return true
}

func (s *departSim) auditTerminate(args map[string]any) {
	s.check(args["decrement"] == false, "terminate with decrement")
	s.check(!s.has("drain-failed"), "terminate after a failed drain")
	drained, _ := s.lastRow("drained")
	report, _ := drained["report"].(map[string]any)
	s.check(drained != nil && report["transaction"] == s.tx, "terminate without a drained row of this transaction")
	s.check(s.has("pre-action-checked"), "terminate without the pre-action check")
	stopped, at := s.lastRow("edge-stopped")
	systemd, _ := stopped["systemd"].(map[string]any)
	pid := pyNumber(systemd["main_pid"])
	s.check(stopped != nil && pid != nil && *pid == 0, "terminate before edge stop")
	fence, _ := stopped["fence"].(map[string]any)
	s.check(fence["state"] == "present" && fence["transaction"] == s.tx, "terminate without this transaction's fence")
	s.check(s.f.held.fence == s.tx, "terminate without this transaction's fence")
	s.check(s.emptySweepAfter(at, report), "terminate without an empty second sweep")
	s.check(s.f.edge(fakeIID)["pid"] == nil, "terminate while the edge runs")
	// The agent's own drain, not the engine's journal: this transaction's
	// move finished ok, under the incarnation that was running.
	d, incarnation := s.f.held.drainAtStop, s.f.held.incarnationAtStop
	if d == nil {
		d, incarnation = s.f.held.drainState, s.f.held.incarnation
	}
	s.check(d["state"] == "known" && d["transaction"] == s.tx && d["step"] == "move" && d["result"] == "ok" &&
		d["incarnation"] == incarnation, "terminate without the agent's finished drain")
}

func (s *departSim) auditExit() {
	s.check(s.has("drain-failed"), "exit without a failed drain")
	_, at := s.lastRow("exit-intent")
	var status map[string]any
	for i := at - 1; i >= 0; i-- {
		if r := s.rows[i]; r["kind"] == "readiness" && r["iid"] == fakeIID {
			status, _ = r["status"].(map[string]any)
			break
		}
	}
	d, _ := status["drain"].(map[string]any)
	running := func(d map[string]any) bool {
		return d["transaction"] == s.tx && d["step"] == "move" && d["result"] == "running"
	}
	s.check(at >= 0 && d["state"] == "known" && !running(d), "unpark while the drain may be moving")
	s.check(!running(s.f.held.drainState), "unpark while the move runs")
}

// audit runs at every boundary.
func (s *departSim) audit(boundary string) {
	f := s.f
	if f.held.fence == s.tx {
		s.fenceSeen = true
	}
	s.check(f.continues == 0, "lifecycle completion attempted")
	s.check(len(f.held.h4) == 0 && f.states[fakePeer] != "Terminated", "H4 violated: "+strings.Join(f.held.h4, "; "))
	s.check(len(f.violations) == 0, "box protocol breach: "+strings.Join(f.violations, "; "))
	s.check(f.desired <= f.maximum && f.minimum <= f.desired, "capacity out of shape")
	s.coverage["steps"]++
}

// fix is the operator after an explicit stop: the provider or the box is
// put right for the stop's reason.
func (s *departSim) fix() {
	held := s.f.held
	switch s.lastAlert {
	case Text("edge_running"):
		held.edgeStops = true
	case Text("lock_held_after_stop"):
		delete(held.locks, "late")
	case Text("terminate_failed"):
		held.outcomes = nil
	case Text("terminate_unsettled"), Text("terminate_stuck"), Text("terminate_status"):
		s.f.settleTerminates()
	case Text("terminate_left_standby"):
		s.fail("member left Standby without a terminate")
	}
	s.lastAlert = ""
}

// calm ends the chaos: the provider settles and the operator's fixes are in.
func (s *departSim) calm() {
	f := s.f
	s.chaos = false
	f.admitted = true
	if f.edge(fakeIID)["pid"] != nil {
		f.boxes[fakeIID]["health"] = map[string]any{"state": "healthy", "code": int64(200)}
	}
	f.held.outcomes = nil
	f.settleTerminates()
	f.held.edgeStops = true
	delete(f.held.locks, "late")
	s.lockAfterStop = false
}

func (s *departSim) turn(first bool) (err error, died bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(simDeath); !ok {
				panic(r)
			}
			died = true
			s.pendingCut = "" // the process that owed the cleanup is gone
		}
	}()
	state, oerr := OpenState(s.h.root, s.h.c, false)
	if oerr != nil {
		s.fail("state unreadable: " + oerr.Error())
	}
	state.fsync = s.h.state.fsync
	s.h.state = state
	err = s.h.locked(func(e *Engine) error {
		e.sleep = s.sleep
		switch {
		case first:
			return e.Depart(bg, fakeIID, s.kind, s.tx)
		case s.needCancel:
			if err := e.CancelDrain(bg, fakeIID, s.tx); err != nil {
				return err
			}
			s.needCancel, s.cancelled = false, true
			s.coverage["cancel-drain"]++
			return nil
		}
		return e.Resume(bg, s.tx)
	})
	return err, false
}

func (s *departSim) run() map[string]int {
	f := s.f
	converged := false
	for turn := 0; turn < 40; turn++ {
		if turn >= 20 {
			s.calm()
		}
		err, died := s.turn(turn == 0)
		switch {
		case died:
			s.coverage["resume"]++
		case isStop(err, "drain-moving"):
			s.check(s.has("return-refused-moving"), "drain-moving stop without its row")
			s.coverage["drain-moving"]++
			s.needCancel = true
		case isStop(err, "failed-probe"):
			s.fail("failed probe: " + err.Error())
		case err == nil:
		case refusalOrUncertain(err):
			s.coverage["resume"]++
			s.fix()
		default:
			s.fail("unexpected error: " + err.Error())
		}
		s.audit("operator-return")
		if !s.needCancel && !s.active() {
			converged = true
			break
		}
		s.advance(3 * time.Second)
	}
	s.check(converged, "did not converge after fault injection stopped")
	s.audit("end")
	done, _ := s.lastRow("done")
	outcome, _ := done["outcome"].(string)
	n := s.n
	switch outcome {
	case "replaced":
		s.check(s.kind == "replace", "replaced in a removal")
		s.check(f.states[fakeIID] == "Terminated" && f.held.departed[ref(fakeIID)], "replaced member not gone")
		s.check(f.minimum == n && f.desired == n && f.maximum == n, "replace left the shape changed")
		s.check(f.states[replacementIID] == "InService" && f.tg[replacementIID] == "healthy", "replacement not serving")
		s.check(s.has("report") && s.has("replacement-admitted"), "replace without its report")
	case "removed":
		s.check(s.kind == "remove", "removed in a replace")
		s.check(f.states[fakeIID] == "Terminated" && f.held.departed[ref(fakeIID)], "removed member not gone")
		s.check(f.minimum == n-1 && f.desired == n-1 && f.maximum == n, "remove left the wrong shape")
		_, launched := f.states[replacementIID]
		s.check(!launched, "a removal launched a replacement")
	case "drain-failed":
		s.check(f.states[fakeIID] == "InService" && f.minimum == n && f.desired == n, "failed drain not returned")
		for _, c := range f.calls {
			s.check(c.Op != "terminate" && !(c.Op == "session" && c.Args["verb"] == "edge-stop"),
				"a failed drain stopped or terminated the member")
		}
		if !s.cancelled {
			// The tool never clears the fence of a failed drain (a refused
			// or unanswered drain may have installed none).
			s.check(f.held.fence == s.tx || f.held.fence == "" && !s.fenceSeen, "a failed drain lost its fence")
			// The operator ends the drain on the closed transaction.
			s.chaos = false
			if err, _ := s.turnCancel(); err != nil {
				s.fail("cancel-drain after a closed failed drain: " + err.Error())
			}
		}
		s.check(f.held.fence == "", "the fence survived cancel-drain")
	default:
		s.fail("unexpected outcome " + outcome)
	}
	return s.coverage
}

func (s *departSim) turnCancel() (error, bool) {
	s.needCancel = true
	err, died := s.turn(false)
	return err, died
}

// TestSeededDepartSimulation: every replace and remove seed converges
// with every audit holding; with 50 or more seeds, every path is covered.
func TestSeededDepartSimulation(t *testing.T) {
	start, count := simSeeds(t)
	base := stateRoot(t)
	began := time.Now()
	coverage := map[string]int{}
	for seed := start; seed < start+count; seed++ {
		c, err := runDepartSeed(t, base, seed, nil)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range c {
			coverage[k] += v
		}
	}
	var keys []string
	for k := range coverage {
		if !strings.HasPrefix(k, "death:") || k == "death:before-api" || k == "death:after-api" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var summary []string
	for _, k := range keys {
		summary = append(summary, fmt.Sprintf("%s=%d", k, coverage[k]))
	}
	t.Logf("depart simulation seeds=%d..%d wall=%.3fs coverage={%s}", start, start+count-1,
		time.Since(began).Seconds(), strings.Join(summary, " "))
	if count >= 50 {
		for _, event := range []string{"kind:replace", "kind:remove", "outcome:replaced", "outcome:removed",
			"outcome:drain-failed", "drain-moving", "cancel-drain", "drain-uncertain", "return-refused-moving",
			"death", "death:before-api", "death:after-api", "resume", "describe-error", "loss:terminate",
			"loss:drain", "cut-terminated", "terminate:retry", "terminate:wait", "terminate:fail",
			"terminate-outcome:Failed", "terminate-outcome:Cancelled", "terminate-outcome:Successful",
			"terminate-outcome:InProgress", "terminate-outcome:stuck", "terminate-outcome:Mystery",
			"terminate-outcome:lagging", "departure-finished", "replacement-admitted", "fence-moot",
			"lock-after-stop", "lock-before-drain", "admission-drop"} {
			if coverage[event] == 0 {
				t.Errorf("coverage %s = 0", event)
			}
		}
	}
}
