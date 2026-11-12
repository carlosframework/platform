package activator

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// replicaSetRig is box label's copy of acme/shop, a set row assigned to
// boxes a and b, over wakeRelRig. The pointer installed v2; v1 is the build
// the record last passed, and v0 is a stale local good build the record
// never passed. The record's deploy lives in store, so the release path and
// the final exec gate read the same evidence.
type replicaSetRig struct {
	*wakeRelRig
	store *replicaReleaseStore
	inc   string
	label string
	stale release.StagedIdentity
}

var (
	replicaGood   = replicas.Build{Version: "v1", Digest: "canonical-v1"}
	replicaTarget = replicas.Build{Version: "v2", Digest: "canonical-v2"}
)

func newReplicaSetRig(t *testing.T, label string, state func(inc string) *replicas.Deploy) *replicaSetRig {
	t.Helper()
	return newReplicaSetRigOn(t, label, nil, state)
}

// newReplicaSetRigOn is newReplicaSetRig whose record and coordinator are
// shared, when shared is set: two boxes of one instance.
func newReplicaSetRigOn(t *testing.T, label string, shared *replicaReleaseStore, state func(inc string) *replicas.Deploy) *replicaSetRig {
	t.Helper()
	r := newWakeRelRig(t)
	store := wireStatelessRig(r)
	if shared != nil {
		store = shared
		r.a.Coordinator = shared
	}
	store.assigned = true
	rec := provision.Record{Schema: 1, Host: r.rt.Host, Account: r.rt.Account, App: r.rt.App, Channel: r.rt.Channel, Environment: r.rt.Environment, Runtime: r.rt.Runtime, Region: "fleet/pi", CreatedAt: time.Unix(1, 0), Hibernate: new(bool), ReplicaAssignment: &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"a", "b"}}}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	r.rt.Region = rec.Region
	r.rt.FleetBoxes = `["a","b"]`
	r.rt.Copies = 2
	r.rt.ReplicaRevision = 1
	r.rt.ReplicaIncarnation = inc
	r.rt.Stateless = true
	r.rt.Version = "v2"
	stale := stagedID(t, t.TempDir(), "v0")
	r.routes.set(r.rt)
	r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
	r.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
		return true, "canonical-" + id.Version, nil
	}
	record := func() provision.Record {
		current := rec
		current.ReplicaDeploy = store.snapshot()
		return current
	}
	r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: label, Record: func(context.Context, registry.Route) (*provision.Record, error) {
		current := record()
		return &current, nil
	}}
	r.a.cfg.ReplicaRecord = func(registry.Route) (RecordFacts, error) { return RecordFactsOf(record()) }
	r.a.cfg.Record = func(_ context.Context, rt registry.Route) (RecordFacts, error) { return r.a.cfg.ReplicaRecord(rt) }
	if d := state(inc); d != nil {
		store.d = d
		r.a.SetReplicaDeploy(r.rt.Host, *d, label)
	} else if d := store.snapshot(); d != nil {
		r.a.SetReplicaDeploy(r.rt.Host, *d, label)
	}
	return &replicaSetRig{wakeRelRig: r, store: store, inc: inc, label: label, stale: stale}
}

// replicaAttempt is deploy-v2 in phase with swap, as the writer leaves it:
// it began from v1, and a passed release made v2 its LastGood.
func replicaAttempt(phase string, swap replicas.Swap) func(string) *replicas.Deploy {
	return func(inc string) *replicas.Deploy {
		d := &replicas.Deploy{ID: "deploy-v2", Incarnation: inc, Target: replicaTarget, Previous: replicaGood, LastGood: replicaGood, Phase: phase, Term: "term", Revision: 5, Swap: swap}
		if replicas.ReleasePassed(phase) {
			d.LastGood = replicaTarget
		}
		return d
	}
}

// The release states a box b may meet. In every one but permitted and done,
// b may not start v2.
var replicaStates = []struct {
	name   string
	state  func(string) *replicas.Deploy
	target bool // b may run v2
	good   bool // b may run v1
}{
	{"absent", func(string) *replicas.Deploy { return nil }, false, false},
	{"failed", replicaAttempt("failed", replicas.Swap{}), false, true},
	{"unknown", replicaAttempt("unknown", replicas.Swap{}), false, true},
	{"waiting", replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, ActiveBox: "a", Permit: 4}), false, true},
	{"halted", replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, Halted: true}), false, true},
	{"permitted", replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 5}), true, true},
	// Done: every copy runs the target; the previous build is no fallback,
	// and returning to it is a new attempt (fix round 1, Fable 1).
	{"done", replicaAttempt("done", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a", "b"}}), true, false},
}

func (r *replicaSetRig) started(build string) bool {
	return slices.Contains(r.b.events(), "start:"+build)
}

// awake wakes the copy on v1, the record's baseline, for the paths that
// begin from a running copy.
func (r *replicaSetRig) awake(t *testing.T) {
	t.Helper()
	r.awakeOn(t, r.good)
}

func (r *replicaSetRig) awakeOn(t *testing.T, id release.StagedIdentity) {
	t.Helper()
	r.setPlan(WakePlan{Boot: id, Mode: ModeOverlap, Token: 1})
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatalf("baseline wake: %v", err)
	}
	r.a.mu.Lock()
	e := r.a.entries[r.rt.Host]
	awake := e != nil && e.state == actAwake && e.gen.Build == id.Version && e.firstWatch == nil
	r.a.mu.Unlock()
	if !awake {
		t.Fatalf("not awake on %s", id.Version)
	}
}

func (r *replicaSetRig) attempt(cause Cause, mode SwapMode) Attempt {
	return Attempt{Host: r.rt.Host, Cause: cause, Build: "v2", StagedPath: r.next.StagedPath, Digest: r.next.Digest, Mode: mode, SchedRev: 1}
}

func newestOne(string) uint64 { return 1 }

// permittedDeploy is d with its passed release taken through to done, as
// the coordinator's ordered swaps would leave it: for the tests of other
// gates whose copy must be allowed its target (Task 2).
func permittedDeploy(d *replicas.Deploy) *replicas.Deploy {
	if d != nil && d.Phase == "released" {
		d.Phase = "done"
	}
	return d
}

// TestReplicaWakeAndAdoptCannotBypassRelease (Task 2): every launch path of
// a set row onto the target asks the record's release result and this box's
// permit, and a set row's baseline comes from the record, never from local
// good-build state (D4). Paths: the planned first wake (a cold wake, or the
// wake after a box returns), its fallback, F10 recovery onto a local good
// build, an overlap swap, a restart, a hold swap (with its pinned wake), and
// ConvergeAdopted. States: absent, failed, unknown, released while waiting
// for the permit, halted, and the two that allow the target.
func TestReplicaWakeAndAdoptCannotBypassRelease(t *testing.T) {
	for _, st := range replicaStates {
		t.Run(st.name, func(t *testing.T) {
			t.Run("planned first wake", func(t *testing.T) {
				r := newReplicaSetRig(t, "b", st.state)
				r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, FirstWake: true, Fallback: &r.good, Token: 1})
				err := waitErr(t, r.wake(r.a))
				if r.started("v2") != st.target {
					t.Fatalf("v2 started=%t, want %t (wake: %v; events %v)", r.started("v2"), st.target, err, r.b.events())
				}
				if !st.target && r.started("v1") {
					t.Fatalf("the fallback started without a failed start of v2: %v", r.b.events())
				}
			})
			t.Run("baseline wake", func(t *testing.T) {
				r := newReplicaSetRig(t, "b", st.state)
				r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap, Token: 1})
				err := waitErr(t, r.wake(r.a))
				if r.started("v1") != st.good {
					t.Fatalf("v1 started=%t, want %t (wake: %v)", r.started("v1"), st.good, err)
				}
			})
			t.Run("local good recovery", func(t *testing.T) {
				r := newReplicaSetRig(t, "b", st.state)
				r.rt.GoodVersion, r.rt.GoodDigest = r.stale.Version, r.stale.Digest
				r.routes.set(r.rt)
				before := r.store.snapshot()
				r.setPlan(WakePlan{Boot: r.stale, Mode: ModeOverlap, Token: 1})
				waitErr(t, r.wake(r.a))
				if r.started("v0") {
					t.Fatalf("a set row booted its local good build: %v", r.b.events())
				}
				// No copy begins a release attempt for a build its row does
				// not name.
				if after := r.store.snapshot(); (before == nil) != (after == nil) || (after != nil && after.ID != before.ID) {
					t.Fatalf("the recovery began a release attempt: %+v", after)
				}
			})
			if !st.good {
				return
			}
			t.Run("overlap swap", func(t *testing.T) {
				r := newReplicaSetRig(t, "b", st.state)
				r.awake(t)
				res := r.a.Swap(context.Background(), r.attempt(CauseRelease, ModeOverlap), newestOne)
				if (res.Outcome == SwapDone) != st.target || r.started("v2") != st.target {
					t.Fatalf("swap %+v, v2 started=%t; want %t", res, r.started("v2"), st.target)
				}
				if len(r.b.releaseStarts()) != 0 {
					t.Fatalf("a copy ran a release: %v", r.b.releaseStarts())
				}
				// A copy waiting for its permit is refused before the parent
				// raise and the spawn, not only at the exec gate.
				if (st.name == "waiting" || st.name == "halted") && res.Err != errReplicaTurn {
					t.Fatalf("waiting copy refused late: %+v", res)
				}
			})
			t.Run("restart", func(t *testing.T) {
				r := newReplicaSetRig(t, "b", st.state)
				r.awake(t)
				res := r.a.Swap(context.Background(), r.attempt(CauseRestart, ModeOverlap), newestOne)
				if !st.target && (res.Outcome == SwapDone || r.started("v2")) {
					t.Fatalf("restart moved onto v2: %+v", res)
				}
			})
			t.Run("hold swap", func(t *testing.T) {
				r := newReplicaSetRig(t, "b", st.state)
				r.awake(t)
				res := r.a.Swap(context.Background(), r.attempt(CauseRelease, ModeHold), newestOne)
				if res.Outcome != SwapAbandoned || r.started("v2") {
					t.Fatalf("a set row hold-swapped: %+v", res)
				}
				if g, ok := r.a.Current(r.rt.Host); !ok || g.Build != "v1" {
					t.Fatal("the hold refusal stopped the serving copy")
				}
			})
			t.Run("converge adopted", func(t *testing.T) {
				r := newReplicaSetRig(t, "b", st.state)
				r.awake(t)
				r.a.liveVer = func(string) (string, error) { return "v2", nil }
				if r.a.ConvergeAdopted(r.rt.Host, "v2") {
					t.Fatal("repointing the live link cycled a copy")
				}
				if g, ok := r.a.Current(r.rt.Host); !ok || g.Build != "v1" {
					t.Fatal("the copy stopped")
				}
			})
		})
	}
}

// TestReplicaReturnsAfterDeploy (Task 2, D4): box b was down for the whole
// deploy and returns with stale local state (good build v1, a stale v0 on
// its row). Its wake cold-starts the committed target from the record: no
// release runs, and exactly one generation is left running. A row with no
// assignment keeps F10's local recovery.
func TestReplicaReturnsAfterDeploy(t *testing.T) {
	r := newReplicaSetRig(t, "b", replicaAttempt("done", replicas.Swap{Order: []string{"a"}, Completed: []string{"a"}}))
	r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, FirstWake: true, Fallback: &r.good, Token: 1})
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	// Current hides a first wake under its observation; the entry is read.
	r.a.mu.Lock()
	g := r.a.entries[r.rt.Host].gen
	r.a.mu.Unlock()
	returnedVersion, targetVersion := g.Build, replicaTarget.Version
	extraReleaseRuns := len(r.b.releaseStarts())
	staleProcesses := 0
	for _, started := range r.b.started() {
		if p := r.b.procOf(started.N); started.N != g.N && p != nil && !p.Exited() {
			staleProcesses++
		}
	}
	// TestReplicaReturnsAfterDeploy
	if returnedVersion != targetVersion || extraReleaseRuns != 0 || staleProcesses != 0 {
		t.Fatalf("returning copy did not join committed target: returned %s, releases %d, stale %d; events %v", returnedVersion, extraReleaseRuns, staleProcesses, r.b.events())
	}
	if d := r.store.snapshot(); d.ID != "deploy-v2" || d.Revision != 5 {
		t.Fatalf("the return wrote the record: %+v", d)
	}

	// No assignment: F10's local committed good build still recovers a
	// failed release (the record names no baseline for such a row).
	plain := newWakeRelRig(t)
	store := wireStatelessRig(plain)
	plain.rt.Version, plain.rt.Stateless = "v2", true
	plain.routes.set(plain.rt)
	plain.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
	inc, _ := provision.Incarnation(plain.rt.Account, plain.rt.App, plain.rt.Host, time.Unix(1, 0))
	store.d = &replicas.Deploy{ID: "deploy-v2", Incarnation: inc, Target: replicas.Build{Version: "v2", Digest: "canonical"}, Phase: "failed", Term: "term", Revision: 3}
	plain.setPlan(WakePlan{Boot: plain.good, Mode: ModeOverlap, Token: 1})
	if err := waitErr(t, plain.wake(plain.a)); err != nil {
		t.Fatalf("F10 recovery without an assignment: %v", err)
	}
	if g, ok := plain.a.Current(plain.rt.Host); !ok || g.Build != "v1" {
		t.Fatalf("F10 recovery: %+v", g)
	}
}

// TestReplicaSwapAcksOnlyAfterProof (Task 2): ReplicaSwap runs the permitted
// overlap with its settle window and reports Proven, the only result a box
// may acknowledge, once the new generation is current and every earlier
// generation and worker is proven stopped. An unproven stop keeps the step
// outstanding; asking again proves it without a second swap. A start gate
// that is closed, a hold, or a box without the permit swaps nothing. An
// admission ticket left open across the swap does not hold it up (R8).
func TestReplicaSwapAcksOnlyAfterProof(t *testing.T) {
	prev := swapSettle
	swapSettle = 20 * time.Millisecond
	t.Cleanup(func() { swapSettle = prev })
	permitted := replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 5})
	ctx := context.Background()

	t.Run("proven", func(t *testing.T) {
		r := newReplicaSetRig(t, "b", permitted)
		r.awake(t)
		old, _ := r.a.Current(r.rt.Host)
		res := r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
		if res.Outcome != SwapDone || !res.Proven || res.Gen.Build != "v2" {
			t.Fatalf("permitted swap: %+v", res)
		}
		if p := r.b.procOf(old.N); p == nil || !p.Exited() {
			t.Fatal("proven before the old generation stopped")
		}
		if len(r.b.releaseStarts()) != 0 {
			t.Fatal("the copy ran a release")
		}
	})
	t.Run("unproven stop", func(t *testing.T) {
		r := newReplicaSetRig(t, "b", permitted)
		r.awake(t)
		old, _ := r.a.Current(r.rt.Host)
		p := r.b.procOf(old.N)
		p.mu.Lock()
		p.stuck = true
		p.mu.Unlock()
		t.Cleanup(p.exit) // a failed assertion must not leave Shutdown waiting on it
		res := r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
		if res.Outcome != SwapDone || res.Proven {
			t.Fatalf("an unproven stop was acknowledgeable: %+v", res)
		}
		starts := len(r.b.started())
		p.exit()
		waitFor(t, "the sweep's stop proof", func() bool {
			r.a.sweepOnce()
			res = r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
			return res.Proven
		})
		if res.Outcome != SwapDone || len(r.b.started()) != starts {
			t.Fatalf("the proof swapped again: %+v, starts %d -> %d", res, starts, len(r.b.started()))
		}
	})
	t.Run("successor fails", func(t *testing.T) {
		r := newReplicaSetRig(t, "b", permitted)
		r.awake(t)
		r.a.genHealth = func(_ context.Context, g Gen) error {
			if g.Build == "v2" {
				return context.DeadlineExceeded
			}
			return nil
		}
		res := r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
		if res.Outcome != SwapFailed || !res.Proven {
			t.Fatalf("failed successor, its stop proven, not answered kept: %+v", res)
		}
		if g, ok := r.a.Current(r.rt.Host); !ok || g.Build != "v1" {
			t.Fatal("the incumbent stopped serving")
		}
	})
	for _, tc := range []struct {
		name  string
		state func(string) *replicas.Deploy
		edit  func(*replicaSetRig, *Attempt)
	}{
		{"start gate closed", permitted, func(r *replicaSetRig, _ *Attempt) { r.a.TenantStartsClosed = func() bool { return true } }},
		{"hold demand", permitted, func(_ *replicaSetRig, at *Attempt) { at.Mode = ModeHold }},
		{"another box's permit", replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, ActiveBox: "a", Permit: 4}), func(*replicaSetRig, *Attempt) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReplicaSetRig(t, "b", tc.state)
			r.awake(t)
			at := r.attempt(CauseRelease, ModeOverlap)
			tc.edit(r, &at)
			res := r.a.ReplicaSwap(ctx, at, *r.store.snapshot(), "b", newestOne)
			if res.Outcome != SwapAbandoned || res.Proven || r.started("v2") {
				t.Fatalf("%s: %+v", tc.name, res)
			}
		})
	}
}

// TestReplicaWakeAndAdoptRollbackAfterDone (fix round 1, Fable 1): v2's
// deploy is done on boxes a and b, and the pointer is rolled back to v1,
// the attempt's Previous. Neither box starts v1 without an attempt: the
// rollback begins one new attempt, once, and v1 waits for its permits like
// any promotion (D3). A cold wake of the last passed build, v2, still
// starts while the rollback waits, so nothing wedges.
func TestReplicaWakeAndAdoptRollbackAfterDone(t *testing.T) {
	store := &replicaReleaseStore{held: newOwnedLease(time.Now().Add(time.Hour), false)}
	done := replicaAttempt("done", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a", "b"}})
	a := newReplicaSetRigOn(t, "a", store, done)
	b := newReplicaSetRigOn(t, "b", store, func(string) *replicas.Deploy { return nil })
	for _, r := range []*replicaSetRig{a, b} {
		r.rt.Version = "v1" // the rolled-back pointer
		r.routes.set(r.rt)
		r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap, FirstWake: true, Token: 1})
		waitErr(t, r.wake(r.a))
		if r.started("v1") {
			t.Fatalf("box %s rolled back without an attempt: %v", r.label, r.b.events())
		}
	}
	d := store.snapshot()
	if d.ID != "deploy-v1" || d.Target.Version != "v1" || !replicas.ReleasePassed(d.Phase) || d.Previous != replicaTarget || store.acquires != 1 {
		t.Fatalf("the rollback is not one new attempt: %+v (acquires %d)", d, store.acquires)
	}
	// Box b's copy is down; its cold wake boots the last passed build.
	b.setPlan(WakePlan{Boot: b.next, Mode: ModeOverlap, FirstWake: true, Token: 2})
	if err := waitErr(t, b.wake(b.a)); err != nil || !b.started("v2") {
		t.Fatalf("cold wake of the last passed build wedged: %v %v", err, b.b.events())
	}

	// The same for a box that completed its switch before a halt: v1 is
	// still the attempt's baseline, but a pointer naming it is a rollback,
	// and a rollback is a new attempt.
	halted := newReplicaSetRig(t, "a", replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, Halted: true}))
	halted.rt.Version = "v1"
	halted.routes.set(halted.rt)
	halted.setPlan(WakePlan{Boot: halted.good, Mode: ModeOverlap, FirstWake: true, Token: 1})
	waitErr(t, halted.wake(halted.a))
	if halted.started("v1") || halted.store.snapshot().ID != "deploy-v1" {
		t.Fatalf("a completed box rolled back without an attempt: %v %+v", halted.b.events(), halted.store.snapshot())
	}
}

// TestReplicaReturnsAfterDeployWithStaleInstall (fix round 1, Astra 3): the
// committed target controls a copy whatever its installed state says. A box
// whose row still installs v1 boots the done target v2.
func TestReplicaReturnsAfterDeployWithStaleInstall(t *testing.T) {
	r := newReplicaSetRig(t, "b", replicaAttempt("done", replicas.Swap{Order: []string{"a"}, Completed: []string{"a"}}))
	r.rt.Version = "v1"
	r.routes.set(r.rt)
	r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, FirstWake: true, Token: 1})
	if err := waitErr(t, r.wake(r.a)); err != nil || !r.started("v2") || r.started("v1") {
		t.Fatalf("stale install vetoed the committed target: %v %v", err, r.b.events())
	}
	if len(r.b.releaseStarts()) != 0 || r.store.snapshot().ID != "deploy-v2" {
		t.Fatal("the return began a release")
	}
}

// TestReplicaSwapProofOnlySteps (fix round 1): steps that must not swap
// prove what the copy runs instead, with the start gate closed because
// nothing starts. A halted permit after lost answers: kept on the
// baseline, switched on the target. A successor that failed with an
// unproven stop: no answer until its stop is proven, then kept, never a
// second swap. A permit whose pointer moved on still switches.
func TestReplicaSwapProofOnlySteps(t *testing.T) {
	prev := swapSettle
	swapSettle = 20 * time.Millisecond
	t.Cleanup(func() { swapSettle = prev })
	ctx := context.Background()
	permit := replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 5}
	halted := permit
	halted.Halted = true
	closed := func() bool { return true }

	t.Run("halted, kept", func(t *testing.T) {
		r := newReplicaSetRig(t, "b", replicaAttempt("released", halted))
		r.awake(t)
		r.a.TenantStartsClosed = closed
		res := r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
		if res.Outcome != SwapAbandoned || !res.Proven || r.started("v2") {
			t.Fatalf("halted, on the baseline: %+v", res)
		}
	})
	t.Run("halted, switched", func(t *testing.T) {
		r := newReplicaSetRig(t, "b", replicaAttempt("released", permit))
		r.awake(t)
		if res := r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne); !res.Proven {
			t.Fatalf("switch: %+v", res)
		}
		// The answer was lost (an agent restart) and placement halted.
		r.store.d = replicaAttempt("released", halted)(r.inc)
		r.a.TenantStartsClosed = closed
		starts := len(r.b.started())
		res := r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
		if res.Outcome != SwapDone || !res.Proven || len(r.b.started()) != starts {
			t.Fatalf("halted, on the target: %+v", res)
		}
	})
	t.Run("failed successor, stop unproven", func(t *testing.T) {
		r := newReplicaSetRig(t, "b", replicaAttempt("released", permit))
		r.awake(t)
		var successor *fakeProc
		r.a.genHealth = func(_ context.Context, g Gen) error {
			if g.Build != "v2" {
				return nil
			}
			successor = r.b.procOf(g.N)
			successor.mu.Lock()
			successor.stuck = true
			successor.mu.Unlock()
			return context.DeadlineExceeded
		}
		res := r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
		t.Cleanup(successor.exit)
		if res.Outcome != SwapFailed || res.Proven {
			t.Fatalf("kept before the failed successor's stop was proven: %+v", res)
		}
		starts := len(r.b.started())
		if again := r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne); again.Proven {
			t.Fatalf("answered while the successor's stop is unproven: %+v", again)
		}
		successor.exit()
		waitFor(t, "the sweep's proof of the failed successor", func() bool {
			r.a.sweepOnce()
			res = r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
			return res.Proven
		})
		if res.Outcome != SwapAbandoned || len(r.b.started()) != starts {
			t.Fatalf("the proof swapped again: %+v", res)
		}
		if g, ok := r.a.Current(r.rt.Host); !ok || g.Build != "v1" {
			t.Fatal("the incumbent stopped serving")
		}
	})
	t.Run("pointer moved on", func(t *testing.T) {
		r := newReplicaSetRig(t, "b", replicaAttempt("released", permit))
		r.awake(t)
		r.rt.Version = "v3"
		r.routes.set(r.rt)
		res := r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
		if res.Outcome != SwapDone || !res.Proven || res.Gen.Build != "v2" {
			t.Fatalf("a newer pointer stranded the open permit: %+v", res)
		}
	})
}

// TestReplicaSwapWaitsForWorkers (fix rounds 1 and 2): right after the
// switch the step is not proven while the new workers have not started.
// It then answers: switched and clean when every worker started and is
// alive; switched with WorkersFailed when a worker crashed, so the permit
// resolves and the deploy halts instead of staying open. Nothing restarts
// a worker to try for a clean proof.
func TestReplicaSwapWaitsForWorkers(t *testing.T) {
	prev := swapSettle
	swapSettle = 20 * time.Millisecond
	t.Cleanup(func() { swapSettle = prev })
	ctx := context.Background()
	// A worker that never starts is judged against its start bound
	// (TestReplicaSwapWorkerProofTiming, fix round 3).
	for _, tc := range []string{"started", "crashes on start"} {
		t.Run(tc, func(t *testing.T) {
			r := newReplicaSetRig(t, "b", replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 5}))
			workers := &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}
			r.a.backend = &statelessWakeBackend{r.b, workers}
			r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}, "jobs": {Command: []string{"jobs"}}}
			r.awake(t)
			res := r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
			if res.Outcome != SwapDone || res.Proven {
				t.Fatalf("answered before its workers started: %+v", res)
			}
			r.a.rootfsTick()
			waitFor(t, "the worker", func() bool { return workers.alive() == 1 })
			if tc == "crashes on start" {
				workers.lastWorker(t, "jobs").exit("exited", "1")
			}
			launches := workers.launchCount("jobs")
			res = r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
			failed := tc != "started"
			if res.Outcome != SwapDone || !res.Proven || res.WorkersFailed != failed {
				t.Fatalf("%s: %+v", tc, res)
			}
			if workers.launchCount("jobs") != launches {
				t.Fatal("the proof restarted a worker")
			}
		})
	}
}

// TestReplicaWakeAndAdoptLaggingPointer (fix round 2): what a copy starts
// without a release is decided per box from the record, whatever its
// pointer says. A waiting box whose pointer still names the previous build
// restarts on it, while another box holds the permit and while another box
// runs the release: no release, no refusal, the record untouched.
func TestReplicaWakeAndAdoptLaggingPointer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state func(string) *replicas.Deploy
	}{
		{"another box holds the permit", replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, ActiveBox: "a", Permit: 4})},
		{"another box runs the release", replicaAttempt("releasing", replicas.Swap{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReplicaSetRig(t, "b", tc.state)
			r.rt.Version = "v1" // the pointer has not caught up
			r.routes.set(r.rt)
			before := *r.store.snapshot()
			r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap, Token: 1})
			if err := waitErr(t, r.wake(r.a)); err != nil || !r.started("v1") {
				t.Fatalf("the waiting copy could not restart on its baseline: %v %v", err, r.b.events())
			}
			if after := *r.store.snapshot(); after.ID != before.ID || after.Revision != before.Revision || r.store.acquires != 0 || len(r.b.releaseStarts()) != 0 {
				t.Fatalf("the restart touched the release: %+v (acquires %d)", after, r.store.acquires)
			}
		})
	}
}

// TestReplicaSwapRetiresAfterRoutedRequests (R8 as amended by the
// controller): replica routes never enter the move gate, so no ticket is
// involved. The old generation stops only after the request already routed
// to it finishes (its drain), while successor requests keep arriving, are
// served and are never awaited; the answer follows the stop proof.
func TestReplicaSwapRetiresAfterRoutedRequests(t *testing.T) {
	prev := swapSettle
	swapSettle = 20 * time.Millisecond
	t.Cleanup(func() { swapSettle = prev })
	r := newReplicaSetRig(t, "b", replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 5}))
	r.awake(t)
	old, _ := r.a.Current(r.rt.Host)
	p := r.b.procOf(old.N)
	// The request routed to the old generation: its drain holds the stop.
	routed := make(chan struct{})
	p.setStopGate(routed)
	t.Cleanup(func() {
		select {
		case <-routed:
		default:
			close(routed)
		}
	})
	out := make(chan SwapResult, 1)
	go func() {
		out <- r.a.ReplicaSwap(context.Background(), r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
	}()
	waitFor(t, "the old generation's drain", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.stopEnters > 0
	})
	for i := 0; i < 5; i++ {
		done, err := r.a.beginRequest(context.Background(), r.rt)
		if err != nil {
			t.Fatalf("successor request %d was held: %v", i, err)
		}
		done()
		if g, ok := r.a.Current(r.rt.Host); !ok || g.Build != "v2" {
			t.Fatalf("successor request %d not on the new generation", i)
		}
	}
	select {
	case res := <-out:
		t.Fatalf("answered before the routed request finished: %+v", res)
	case <-time.After(50 * time.Millisecond):
	}
	close(routed)
	select {
	case res := <-out:
		if res.Outcome != SwapDone || !res.Proven || !p.Exited() {
			t.Fatalf("after the drain: %+v", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("retirement did not end once the routed request finished")
	}
}

// TestReplicaSwapWorkerProofTiming (fix round 3): a worker is judged only
// once its start could have ended. A start in flight keeps the step open
// (no answer), then proves clean once it has started. A start a gate
// refused is not a failure: the retry that succeeds proves clean. A worker
// that never started is answered "workers failed" only after residentPoll
// + workerStartBound from its registration, which bounds the wait.
func TestReplicaSwapWorkerProofTiming(t *testing.T) {
	prev := swapSettle
	swapSettle = 20 * time.Millisecond
	t.Cleanup(func() { swapSettle = prev })
	ctx := context.Background()
	setup := func(t *testing.T) (*replicaSetRig, *fakeWorkerBackend) {
		r := newReplicaSetRig(t, "b", replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 5}))
		workers := &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}
		r.a.backend = &statelessWakeBackend{r.b, workers}
		r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}, "jobs": {Command: []string{"jobs"}}}
		r.awake(t)
		if res := r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne); res.Outcome != SwapDone || res.Proven {
			t.Fatalf("switch: %+v", res)
		}
		return r, workers
	}
	step := func(r *replicaSetRig) SwapResult {
		return r.a.ReplicaSwap(ctx, r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
	}

	t.Run("start in flight", func(t *testing.T) {
		r, workers := setup(t)
		block, entered := make(chan struct{}), make(chan string, 1)
		workers.wmu.Lock()
		workers.block, workers.entered = block, entered
		workers.wmu.Unlock()
		t.Cleanup(func() {
			select {
			case <-block:
			default:
				close(block)
			}
		})
		r.a.rootfsTick()
		<-entered
		r.clk.advance(residentPoll + workerStartBound + time.Second) // even past the bound
		if res := step(r); res.Proven {
			t.Fatalf("answered while a worker start is in flight: %+v", res)
		}
		close(block)
		waitFor(t, "the worker", func() bool { return workers.alive() == 1 })
		if res := step(r); res.Outcome != SwapDone || !res.Proven || res.WorkersFailed {
			t.Fatalf("after the start: %+v", res)
		}
	})
	t.Run("gate refused, then started", func(t *testing.T) {
		r, workers := setup(t)
		r.a.TenantStartsClosed = func() bool { return true }
		r.a.rootfsTick()
		waitFor(t, "the refused start", func() bool {
			r.a.mu.Lock()
			defer r.a.mu.Unlock()
			wk := r.a.entries[r.rt.Host].rootfsWorkers["jobs"]
			return wk != nil && !wk.starting && wk.startFailed
		})
		if res := step(r); res.Proven {
			t.Fatalf("a refused start was judged: %+v", res)
		}
		r.a.TenantStartsClosed = nil
		r.clk.advance(sidecarRestartBase + time.Second)
		r.a.rootfsTick()
		waitFor(t, "the retried worker", func() bool { return workers.alive() == 1 })
		if res := step(r); res.Outcome != SwapDone || !res.Proven || res.WorkersFailed {
			t.Fatalf("after the retry: %+v", res)
		}
	})
	t.Run("never started", func(t *testing.T) {
		r, _ := setup(t)
		if res := step(r); res.Proven {
			t.Fatalf("judged before the bound: %+v", res)
		}
		r.clk.advance(residentPoll + workerStartBound + time.Second)
		if res := step(r); res.Outcome != SwapDone || !res.Proven || !res.WorkersFailed {
			t.Fatalf("after the bound: %+v", res)
		}
	})
}

// TestReplicaReturnsAfterDeployUnderRetry (fix round 3): a box that
// completed its switch, under a halt with a retry requested, cold-starts
// its baseline (the target) with no release and no refusal; consuming the
// retry stays with the coordinator's release path.
func TestReplicaReturnsAfterDeployUnderRetry(t *testing.T) {
	r := newReplicaSetRig(t, "a", func(inc string) *replicas.Deploy {
		d := replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, Halted: true})(inc)
		d.RetryOf = d.ID
		return d
	})
	r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, FirstWake: true, Token: 1})
	if err := waitErr(t, r.wake(r.a)); err != nil || !r.started("v2") {
		t.Fatalf("the completed box could not restart under a requested retry: %v %v", err, r.b.events())
	}
	if d := r.store.snapshot(); d.ID != "deploy-v2" || d.Revision != 5 || r.store.acquires != 0 || len(r.b.releaseStarts()) != 0 {
		t.Fatalf("the restart consumed the retry: %+v (acquires %d)", d, r.store.acquires)
	}
}
