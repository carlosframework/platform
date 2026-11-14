package activator

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// installJoin is box b's permitted join of deploy-v2 at permit (and
// revision) rev, copies 1 -> 2: a ran the release and is Completed.
func installJoin(rev uint64) func(string) *replicas.Deploy {
	return func(inc string) *replicas.Deploy {
		return &replicas.Deploy{ID: "deploy-v2", Incarnation: inc, Target: replicaTarget, BaselineSet: true, LastGood: replicaTarget, Phase: "released", Term: "term", Revision: rev,
			Swap: replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: rev}}
	}
}

// installRig is an always-on joining copy on box b whose planner refuses
// every wake as not installed (WakePlan.Installing) until the test says
// otherwise, with wake and a proof-only (or awake) step of the permit.
type installRig struct {
	*replicaSetRig
	t *testing.T
}

var (
	planNotInstalled = WakePlan{Refuse: "no build is installed for this instance yet", Installing: true, Token: 2}
	// planUnconfirmed is the same words unmarked: a row the planner could
	// not read (a registry outage; fix round 1, P2).
	planUnconfirmed = WakePlan{Refuse: "no build is installed for this instance yet", Token: 3}
	// planMoving is the rollout planner's moving refusal: untyped.
	planMoving = WakePlan{Refuse: "this instance is still moving to another build", Token: 4}
)

func newInstallRig(t *testing.T) *installRig {
	t.Helper()
	return newInstallRigIn(t, installJoin(5))
}

// newInstallRigIn is newInstallRig with the record's deploy in state.
func newInstallRigIn(t *testing.T, state func(string) *replicas.Deploy) *installRig {
	t.Helper()
	prev := swapSettle
	swapSettle = 20 * time.Millisecond
	t.Cleanup(func() { swapSettle = prev })
	r := newReplicaSetRig(t, "b", state)
	r.rt.Hibernate = false
	r.routes.set(r.rt)
	r.setPlan(planNotInstalled)
	return &installRig{replicaSetRig: r, t: t}
}

// wakeWith wakes once under plan and returns the wake's error.
func (r *installRig) wakeWith(plan WakePlan) error {
	r.t.Helper()
	r.setPlan(plan)
	return waitErr(r.t, r.wake(r.a))
}

func (r *installRig) step(awake bool) SwapResult {
	at := Attempt{Host: r.rt.Host, Cause: CauseRelease, Build: "v2", StagedPath: r.next.StagedPath, Mode: ModeOverlap, SchedRev: 1, ProofOnly: true}
	if awake {
		at = r.attempt(CauseRelease, ModeOverlap)
	}
	return r.a.ReplicaSwap(context.Background(), at, *r.store.snapshot(), "b", newestOne)
}

// refused wakes once as not installed and asserts the typed refusal, its
// text unchanged, and no resident backoff from it.
func (r *installRig) refused(when string) {
	r.t.Helper()
	r.a.mu.Lock()
	var before int
	if st := r.a.residents[r.rt.Host]; st != nil {
		before = st.failures
	}
	r.a.mu.Unlock()
	err := r.wakeWith(planNotInstalled)
	if !errors.Is(err, errBuildNotInstalled) {
		r.t.Fatalf("%s: the wake was not refused as not installed: %v", when, err)
	}
	if want := r.rt.Host + ": refusing to wake: no build is installed for this instance yet"; err.Error() != want {
		r.t.Fatalf("%s: the refusal's text changed: %q, want %q", when, err.Error(), want)
	}
	r.a.mu.Lock()
	st := r.a.residents[r.rt.Host]
	failures, retryAt, now := st.failures, st.retryAt, r.a.now()
	r.a.mu.Unlock()
	if failures != before || retryAt.After(now) {
		r.t.Fatalf("%s: the not-installed refusal was counted as a crash: failures %d (before %d), retry in %s", when, failures, before, retryAt.Sub(now))
	}
}

// backedOff wakes once under plan, a refusal that is not an install wait,
// and asserts it was counted toward the backoff.
func (r *installRig) backedOff(plan WakePlan, when string) {
	r.t.Helper()
	r.a.mu.Lock()
	var before int
	if st := r.a.residents[r.rt.Host]; st != nil {
		before = st.failures
	}
	r.a.mu.Unlock()
	err := r.wakeWith(plan)
	if err == nil || errors.Is(err, errBuildNotInstalled) {
		r.t.Fatalf("%s: want an untyped refusal, got %v", when, err)
	}
	r.a.mu.Lock()
	failures := r.a.residents[r.rt.Host].failures
	r.a.mu.Unlock()
	if failures != before+1 {
		r.t.Fatalf("%s: the refusal kept no backoff: failures %d, want %d", when, failures, before+1)
	}
}

func (r *installRig) since() time.Time {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	return r.a.installWaitLocked(r.rt)
}

func (r *installRig) open(res SwapResult, when string) {
	r.t.Helper()
	if res.Proven || res.WebFailed {
		r.t.Fatalf("%s: the waiting copy's step answered: %+v", when, res)
	}
}

func (r *installRig) kept(res SwapResult, when string) {
	r.t.Helper()
	if !res.Proven || res.WebFailed || res.Outcome == SwapDone || res.Reason != replicaInstallRefusal {
		r.t.Fatalf("%s: not answered kept for the install: %+v", when, res)
	}
}

func (r *installRig) switchedFailed(res SwapResult, when string) {
	r.t.Helper()
	if !res.Proven || !res.WebFailed {
		r.t.Fatalf("%s: not answered switched-failed: %+v", when, res)
	}
}

// TestJoinInstallWaitKeepsStepOpen (#1061 W1, fix round 2): a joining
// permit holder whose wakes are refused because no build is installed on
// its box yet keeps its step open past replicaRestartBound, up to
// releaseInstallBound from the first such refusal, and is never answered
// switched-failed while it waits. The refusal grows no backoff. The wait
// is set and cleared in one place (noteInstallWaitLocked): only a started
// generation, its crash, or a new row lifetime or target clears it; a
// registry outage, the moving refusal or a new permit does not.
func TestJoinInstallWaitKeepsStepOpen(t *testing.T) {
	t.Run("installed at 60s", func(t *testing.T) {
		r := newInstallRig(t)
		r.refused("first wake")
		r.open(r.step(false), "at once")
		r.clk.advance(60 * time.Second)
		r.refused("wake at 60s")
		r.open(r.step(false), "past replicaRestartBound")
		if err := r.wakeWith(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 5}); err != nil {
			t.Fatalf("wake with the build installed: %v", err)
		}
		if !r.since().IsZero() {
			t.Fatal("a started generation left the install wait set")
		}
		res := r.step(true)
		if res.Outcome != SwapDone || !res.Proven || res.WebFailed {
			t.Fatalf("the joined copy's switch was not proven: %+v", res)
		}
	})
	t.Run("never installed", func(t *testing.T) {
		r := newInstallRig(t)
		r.refused("first wake")
		r.open(r.step(false), "at once")
		for gone := 50 * time.Second; gone < releaseInstallBound; gone += 50 * time.Second {
			r.clk.advance(50 * time.Second)
			r.refused("wake after " + gone.String())
			r.open(r.step(false), "within the bound")
		}
		r.clk.advance(50 * time.Second)
		r.refused("wake past the bound")
		r.kept(r.step(false), "past the bound")
		r.kept(r.step(false), "the repeated step")
		if err := r.wakeWith(planNotInstalled); !errors.Is(err, ErrFenced) {
			t.Fatalf("a wake before the ACK was not refused by the kept fence: %v", err)
		}
		cur := *r.store.snapshot()
		next, err := replicas.NextDeploy(cur, replicas.DeployChange{Op: "ack", ID: cur.ID, Box: "b", Revision: cur.Revision, Target: cur.Target, Permit: cur.Swap.Permit}, replicas.Coordinator{}, time.Now())
		if err != nil || next.PermitOutstanding() || !next.Swap.Halted || slices.Contains(next.Swap.Completed, "b") {
			t.Fatalf("the join did not halt with b out of Completed: %v %+v", err, next.Swap)
		}
		r.a.SetReplicaDeploy(r.rt.Host, next, "b")
		r.a.mu.Lock()
		fence := r.a.fences[r.rt.Host]
		r.a.mu.Unlock()
		if fence != 0 {
			t.Fatalf("the kept fence outlived its ACK: %d", fence)
		}
	})
	// Astra re-review 1, P1: install refusal and a step at 0; a registry
	// error at 40 s; the registry recovers with no wake before the next
	// step. That step stays open (the outage kept its backoff and did not
	// clear the wait), and past the bound from the first refusal it is
	// kept, never switched-failed.
	t.Run("a registry outage between steps", func(t *testing.T) {
		r := newInstallRig(t)
		r.refused("first wake")
		r.open(r.step(false), "at once")
		r.clk.advance(40 * time.Second)
		r.backedOff(planUnconfirmed, "the registry error at 40s")
		r.clk.advance(5 * time.Second)
		r.open(r.step(false), "past replicaRestartBound after the outage")
		r.clk.advance(releaseInstallBound)
		r.kept(r.step(false), "past the bound after the outage")
	})
	// install, moving, install ... is one deadline from the first install
	// refusal. The moving refusal keeps its crash backoff (P3 reverted),
	// so the wakes are spaced past the backoff's 72 s ceiling.
	t.Run("install, moving, install keeps one deadline", func(t *testing.T) {
		r := newInstallRig(t)
		r.refused("first wake")
		first := r.since()
		gap := 75 * time.Second
		for gone := time.Duration(0); gone+2*gap < releaseInstallBound; gone += 2 * gap {
			r.clk.advance(gap)
			r.backedOff(planMoving, "moving")
			if got := r.since(); !got.Equal(first) {
				t.Fatalf("the moving refusal moved the install deadline: %s, want %s", got, first)
			}
			r.open(r.step(false), "a moving refusal last")
			r.clk.advance(gap)
			r.refused("install")
			if got := r.since(); !got.Equal(first) {
				t.Fatalf("the install deadline restarted: %s, want %s", got, first)
			}
			r.open(r.step(false), "within the bound")
		}
		r.clk.advance(releaseInstallBound)
		r.backedOff(planMoving, "moving past the bound")
		r.kept(r.step(false), "past the one deadline")
	})
	// Astra re-review 2 (final fix, option A): a confirmed install refusal
	// seen before this box's permit; the permit and the first step at
	// t=0; no further wake of this copy (starts queue behind the backoff
	// and the start limit); the step at 45 s stays open, never
	// switched-failed. The wait is keyed by row lifetime and target only,
	// so the permit's arrival does not orphan it.
	t.Run("an install refusal before the permit", func(t *testing.T) {
		r := newInstallRigIn(t, func(inc string) *replicas.Deploy {
			d := installJoin(4)(inc)
			d.Swap = replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "a", Permit: 4}
			return d
		})
		r.a.mu.Lock()
		p := r.a.replicaPolicies[r.rt.Host]
		r.a.mu.Unlock()
		if p.deploy.Swap.ActiveBox != "a" {
			t.Fatalf("setup: the observed deploy is not before b's permit: %+v", p.deploy.Swap)
		}
		r.refused("before the permit")
		first := r.since()
		r.clk.advance(10 * time.Second)
		permitted := *installJoin(5)(r.inc)
		r.store.mu.Lock()
		r.store.d = &permitted
		r.store.mu.Unlock()
		r.a.SetReplicaDeploy(r.rt.Host, permitted, "b")
		r.open(r.step(false), "the permit's first step")
		if got := r.since(); !got.Equal(first) {
			t.Fatalf("the permit's arrival moved the install wait: %s, want %s", got, first)
		}
		r.clk.advance(45 * time.Second)
		r.open(r.step(false), "45 s after the permit, no wake since")
		r.clk.advance(releaseInstallBound)
		r.kept(r.step(false), "past the bound from the first refusal")
	})
	// The old rules stand where no install wait is set: a started
	// generation that crashes, then cold wakes that fail, answers
	// switched-failed past replicaRestartBound; and an outage alone backs
	// off and follows the same 32 s rule.
	t.Run("a started generation that crashes", func(t *testing.T) {
		r := newInstallRig(t)
		r.refused("first wake")
		if err := r.wakeWith(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 5}); err != nil {
			t.Fatalf("wake with the build installed: %v", err)
		}
		r.a.mu.Lock()
		n := r.a.entries[r.rt.Host].gen.N
		r.a.mu.Unlock()
		r.b.procOf(n).exit()
		r.a.sweepOnce()
		waitFor(t, "the crashed entry to go", func() bool {
			r.a.mu.Lock()
			defer r.a.mu.Unlock()
			return r.a.entries[r.rt.Host] == nil
		})
		if !r.since().IsZero() {
			t.Fatal("an install wait survived the started generation")
		}
		r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
			return false, "", errors.New("the staged build cannot be read")
		}
		r.clk.advance(2 * time.Second)
		if err := r.wakeWith(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 6}); err == nil {
			t.Fatal("the cold wake served")
		}
		r.open(r.step(false), "within replicaRestartBound")
		r.clk.advance(replicaRestartBound + time.Second)
		r.switchedFailed(r.step(false), "past replicaRestartBound")
	})
	t.Run("an outage alone", func(t *testing.T) {
		r := newInstallRig(t)
		r.backedOff(planUnconfirmed, "the first outage")
		if !r.since().IsZero() {
			t.Fatal("an outage set an install wait")
		}
		r.open(r.step(false), "at once")
		r.clk.advance(replicaRestartBound + time.Second)
		r.backedOff(planUnconfirmed, "the outage past the bound")
		r.switchedFailed(r.step(false), "past replicaRestartBound")
	})
}

// TestInstallWaitRules (#1061 fix round 2): noteInstallWaitLocked is the
// one place the wait is set and cleared. Set by an install refusal for a
// key (row lifetime, target) with no wait; kept by every other wake outcome that started nothing
// (a registry outage, the moving refusal, a fence, a crash-classified
// refusal); cleared by a started generation and by its crash; and a wait
// of another target or row lifetime is no wait; a new permit or deploy
// of the same target keeps it.
func TestInstallWaitRules(t *testing.T) {
	r := newInstallRig(t)
	rt := r.rt
	note := func(rt registry.Route, err error) time.Time {
		r.a.mu.Lock()
		defer r.a.mu.Unlock()
		r.a.noteResidentWakeLocked(&actEntry{host: rt.Host, route: rt}, err)
		return r.a.installWaitLocked(rt)
	}
	start := r.clk.now()
	if got := note(rt, planRefusal(rt.Host, planNotInstalled)); !got.Equal(start) {
		t.Fatalf("the first install refusal did not start the wait: %s", got)
	}
	r.clk.advance(time.Minute)
	for _, err := range []error{
		planRefusal(rt.Host, planUnconfirmed), planRefusal(rt.Host, planMoving), ErrFenced,
		errors.New("registry: disk I/O error"), planRefusal(rt.Host, planNotInstalled),
	} {
		if got := note(rt, err); !got.Equal(start) {
			t.Fatalf("%v moved the wait to %s, want %s kept", err, got, start)
		}
	}
	if got := note(rt, nil); !got.IsZero() {
		t.Fatalf("a started generation kept the wait %s", got)
	}
	note(rt, planRefusal(rt.Host, planNotInstalled))
	r.a.mu.Lock()
	r.a.noteResidentStopLocked(&actEntry{host: rt.Host, route: rt, stopWhy: StopExited, spawnedAt: r.clk.now()})
	crashed := r.a.installWaitLocked(rt)
	r.a.mu.Unlock()
	if !crashed.IsZero() {
		t.Fatalf("a started generation's crash kept the wait %s", crashed)
	}
	// Another permit, or another deploy, of the same target keeps the wait
	// (final fix, option A): it can only make a step answer kept.
	note(rt, planRefusal(rt.Host, planNotInstalled))
	kept := note(rt, planRefusal(rt.Host, planNotInstalled))
	retry := *installJoin(7)(r.inc)
	retry.ID = "deploy-v2-retry"
	r.a.SetReplicaDeploy(rt.Host, retry, "b")
	r.a.mu.Lock()
	same := r.a.installWaitLocked(rt)
	r.a.mu.Unlock()
	if kept.IsZero() || !same.Equal(kept) {
		t.Fatalf("a new permit of the same target lost the wait: %s, want %s", same, kept)
	}
	// Another target: the observed deploy moves to v3.
	note(rt, planRefusal(rt.Host, planNotInstalled))
	moved := *installJoin(5)(r.inc)
	moved.ID, moved.Target = "deploy-v3", replicas.Build{Version: "v3", Digest: "canonical-v3"}
	r.a.SetReplicaDeploy(rt.Host, moved, "b")
	r.a.mu.Lock()
	other := r.a.installWaitLocked(rt)
	r.a.mu.Unlock()
	if !other.IsZero() {
		t.Fatalf("the old target's wait counts for the new target: %s", other)
	}
	r.clk.advance(time.Minute)
	if got := note(rt, planRefusal(rt.Host, planNotInstalled)); !got.Equal(r.clk.now()) {
		t.Fatalf("the new target's first install refusal did not start its own wait: %s", got)
	}
	// Another row lifetime.
	life := rt
	life.ReplicaIncarnation = "another-lifetime"
	r.a.mu.Lock()
	gone := r.a.installWaitLocked(life)
	r.a.mu.Unlock()
	if !gone.IsZero() {
		t.Fatalf("another row lifetime inherited the wait %s", gone)
	}
	// A wait begun before any deploy was observed counts for the target
	// observed since, from its own start.
	note(rt, nil)
	r.a.SetReplicaDeploy(rt.Host, replicas.Deploy{}, "b")
	r.clk.advance(time.Minute)
	early := note(rt, planRefusal(rt.Host, planNotInstalled))
	r.a.SetReplicaDeploy(rt.Host, *installJoin(5)(r.inc), "b")
	r.a.mu.Lock()
	adopted := r.a.installWaitLocked(rt)
	r.a.mu.Unlock()
	if early.IsZero() || !adopted.Equal(early) {
		t.Fatalf("a wait begun before any target was observed: %s, want %s", adopted, early)
	}
	// Backoff is separate: an install refusal counts nothing, the same
	// words unmarked do.
	if residentFailure(planRefusal(rt.Host, planNotInstalled)) || !residentFailure(planRefusal(rt.Host, planUnconfirmed)) {
		t.Fatal("the install refusal and the outage are not told apart for the backoff")
	}
}

// TestInstallWaitBindsToFirstTarget (Astra final check, P2): a wait begun
// before any deploy was observed binds to the first target observed, by
// the observation itself. A later deploy of another target on the same
// row lifetime starts its own wait, and never inherits the earlier
// target's expired deadline.
func TestInstallWaitBindsToFirstTarget(t *testing.T) {
	r := newInstallRig(t)
	rt := r.rt
	wait := func() time.Time {
		r.a.mu.Lock()
		defer r.a.mu.Unlock()
		return r.a.installWaitLocked(rt)
	}
	r.a.SetReplicaDeploy(rt.Host, replicas.Deploy{}, "b") // no deploy observed
	r.refused("before any deploy")
	first := wait()
	r.a.SetReplicaDeploy(rt.Host, *installJoin(5)(r.inc), "b") // observe v2; no further wake
	if got := wait(); !got.Equal(first) {
		t.Fatalf("the first target observed did not take the wait: %s, want %s", got, first)
	}
	r.clk.advance(releaseInstallBound + time.Minute) // v2's window expires
	v3 := *installJoin(6)(r.inc)
	v3.ID, v3.Target, v3.LastGood = "deploy-v3", replicas.Build{Version: "v3", Digest: "canonical-v3"}, replicas.Build{Version: "v3", Digest: "canonical-v3"}
	r.a.SetReplicaDeploy(rt.Host, v3, "b")
	if got := wait(); !got.IsZero() {
		t.Fatalf("v3 inherited v2's wait from %s", got)
	}
	r.refused("v3's first refusal")
	if got := wait(); !got.Equal(r.clk.now()) {
		t.Fatalf("v3's wait starts at %s, want its own first refusal (%s)", got, r.clk.now())
	}
}

// TestInstallWaitIsPacedForTheTick (Fable final P2-2, #1061): every plan
// of an install wait runs the host's install pass, so the resident tick
// plans it again only after installWaitPace, not every residentPoll. The
// pacing is waitUntil, not a backoff: a request still plans at once, and
// nothing is counted as a crash.
func TestInstallWaitIsPacedForTheTick(t *testing.T) {
	r := newInstallRig(t)
	var plans atomic.Int64
	inner := r.a.Planner
	r.a.Planner = func(ctx context.Context, rt registry.Route) WakePlan {
		plans.Add(1)
		return inner(ctx, rt)
	}
	r.a.residentLister, r.a.residentJitter = residentRows{rows: r.routes}, func() float64 { return 0 }
	want := func(n int64, when string) {
		t.Helper()
		if got := plans.Load(); got != n {
			t.Fatalf("%s: %d plans, want %d", when, got, n)
		}
	}
	paced := func(when string) {
		t.Helper()
		r.a.mu.Lock()
		st := *r.a.residents[r.rt.Host]
		delay := r.a.residentDelayLocked(r.rt.Host)
		r.a.mu.Unlock()
		if st.failures != 0 || delay != 0 || st.waitUntil.Sub(r.clk.now()) != installWaitPace {
			t.Fatalf("%s: not a paced wait: failures %d, backoff %s, waitUntil in %s", when, st.failures, delay, st.waitUntil.Sub(r.clk.now()))
		}
	}

	tickSettled(t, r.a)
	want(1, "the first tick")
	paced("after the first tick")
	tickSettled(t, r.a)
	want(1, "a tick at once")
	r.clk.advance(installWaitPace - time.Second)
	tickSettled(t, r.a)
	want(1, "a tick within the pace")

	r.refused("a request within the pace")
	want(2, "a request within the pace")
	paced("after the request")

	r.clk.advance(installWaitPace)
	tickSettled(t, r.a)
	want(3, "a tick once the pace has passed")
}
