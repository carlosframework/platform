package rollout

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

const replicaHost = "blog.example.com"

var replicaCreated = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// replicaAct is the harness's activator with its replica half: the policy
// SetReplicaDeploy received, and every permitted step ReplicaSwap ran.
// result decides a step; the default switches and proves it.
type replicaAct struct {
	*probeAct
	mu     sync.Mutex
	policy map[string]replicas.Deploy
	steps  []activator.Attempt
	result func(at activator.Attempt) activator.SwapResult
}

func (r *replicaAct) SetReplicaDeploy(host string, d replicas.Deploy, box string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.policy == nil {
		r.policy = map[string]replicas.Deploy{}
	}
	r.policy[host] = d
}

func (r *replicaAct) ReplicaSwap(_ context.Context, at activator.Attempt, d replicas.Deploy, box string, _ func(string) uint64) activator.SwapResult {
	r.mu.Lock()
	r.steps = append(r.steps, at)
	decide := r.result
	r.mu.Unlock()
	res := activator.SwapResult{Outcome: activator.SwapDone, Proven: true}
	if decide != nil {
		res = decide(at)
	}
	if res.Outcome == activator.SwapDone {
		r.fakeAct.serve(at.Host, at.Build)
		res.Gen, _ = r.fakeAct.Current(at.Host)
	}
	return res
}

func (r *replicaAct) stepCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.steps)
}

func (r *replicaAct) lastStep() activator.Attempt {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.steps[len(r.steps)-1]
}

// newReplicaHarness is the harness with blog.example.com a set row assigned
// to box-0 and box-1 (the harness's own box), awake on v1, and a manager
// whose activator has the replica half.
func newReplicaHarness(t *testing.T) (*harness, *replicaAct) {
	t.Helper()
	h := newHarness(t, replicaHost)
	h.stage("v2", "v3")
	ra := &replicaAct{probeAct: h.probe}
	inc, err := provision.Incarnation("bab", "blog", replicaHost, replicaCreated)
	if err != nil {
		t.Fatal(err)
	}
	r := h.rows.get(replicaHost)
	r.FleetBoxes, r.Copies, r.ReplicaRevision, r.ReplicaIncarnation, r.Stateless = `["box-0","box-1"]`, 2, 1, inc, true
	h.rows.put(r)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.m = NewManager(ctx, Deps{
		Act: ra, Routes: h.rows, Book: h.book, OptDir: h.opt, DataDir: h.data, Box: "box-1",
		Demand: h.demand, Policy: h.policy, Pointer: h.pointerFor, Events: h.events,
		Touch: func() { h.touched.Add(1) }, Now: h.clock, Logf: func(string, ...any) {},
	})
	return h, ra
}

// note feeds the manager the record observation the agent's reconcile pass
// would, with d as its deploy.
func noteReplica(h *harness, d *replicas.Deploy) {
	inc, _ := provision.Incarnation("bab", "blog", replicaHost, replicaCreated)
	rec := provision.Record{Schema: 1, Account: "bab", App: "blog", Host: replicaHost, Channel: "edge", Region: "fleet/pi", CreatedAt: replicaCreated,
		ReplicaAssignment: &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"box-0", "box-1"}}}
	if d != nil {
		c := d.Clone()
		c.Incarnation = inc
		rec.ReplicaDeploy = &c
	}
	h.m.NoteReplicaDeploy(rec)
}

func deployOf(target, from string, phase string, swap replicas.Swap) *replicas.Deploy {
	d := &replicas.Deploy{ID: "deploy-" + target, Target: replicas.Build{Version: target, Digest: "canonical-" + target}, Previous: replicas.Build{Version: from, Digest: "canonical-" + from}, Phase: phase, Term: "term", Revision: 7, Swap: swap}
	d.LastGood = d.Previous
	if replicas.ReleasePassed(phase) {
		d.LastGood = d.Target
	}
	return d
}

// plainSwaps counts the scheduler's ordinary Swap calls onto build.
func plainSwaps(h *harness, build string) int {
	_, started, _ := h.act.snapshot()
	n := 0
	for _, s := range started {
		if s == replicaHost+":"+build {
			n++
		}
	}
	return n
}

// settle lets the scheduler act on everything it has been told, past any
// abandoned attempt's deferral.
func settle(h *harness) {
	for i := 0; i < 3; i++ {
		time.Sleep(30 * time.Millisecond)
		h.advance(abandonDeferral + time.Second)
		h.pass()
	}
	time.Sleep(30 * time.Millisecond)
}

// TestReplicaOrderedOverlapWaitsForPermit (Task 2): the local scheduler does
// not move a set row onto a target on its own. Once the target's release has
// begun or passed, the adoption waits; the only attempt onto it is the
// permitted step, run through ReplicaSwap as a settled canary, and its
// outcome is what the box acknowledges. A build whose release has not begun
// gets one ordinary attempt, which is how the release runs.
func TestReplicaOrderedOverlapWaitsForPermit(t *testing.T) {
	t.Run("permit", func(t *testing.T) {
		h, ra := newReplicaHarness(t)
		noteReplica(h, deployOf("v2", "v1", "pending", replicas.Swap{}))
		h.install("v2", replicaHost)
		settle(h)
		noteReplica(h, deployOf("v2", "v1", "released", replicas.Swap{Order: []string{"box-0", "box-1"}, ActiveBox: "box-0", Permit: 8}))
		settle(h)
		if n := plainSwaps(h, "v2"); n != 0 || ra.stepCount() != 0 {
			t.Fatalf("a waiting copy moved: %d plain swaps, %d steps", n, ra.stepCount())
		}
		if _, ok := h.m.ReplicaOutcome(replicaHost, "deploy-v2", 8); ok {
			t.Fatal("an outcome for another box's permit")
		}
		permit := replicas.Swap{Order: []string{"box-0", "box-1"}, Completed: []string{"box-0"}, ActiveBox: "box-1", Permit: 9}
		noteReplica(h, deployOf("v2", "v1", "released", permit))
		waitFor(t, "the permitted step", func() bool { return ra.stepCount() == 1 })
		if at := ra.lastStep(); at.Build != "v2" || !at.Canary || at.Mode != activator.ModeOverlap {
			t.Fatalf("step: %+v", at)
		}
		waitFor(t, "its outcome", func() bool {
			answer, ok := h.m.ReplicaOutcome(replicaHost, "deploy-v2", 9)
			switched := answer.Switched
			return ok && switched
		})
		if _, ok := h.m.ReplicaOutcome(replicaHost, "deploy-v2", 8); ok {
			t.Fatal("the outcome answers another permit")
		}
		// The ack has not landed yet: the record still shows the permit.
		noteReplica(h, deployOf("v2", "v1", "released", permit))
		settle(h)
		if ra.stepCount() != 1 || plainSwaps(h, "v2") != 0 {
			t.Fatalf("the step ran again: %d steps, %d plain swaps", ra.stepCount(), plainSwaps(h, "v2"))
		}
	})
	t.Run("release not begun", func(t *testing.T) {
		h, _ := newReplicaHarness(t)
		h.act.outcome = func(a activator.Attempt) activator.SwapOutcome {
			// The activator refuses a target this copy is not allowed.
			if a.Build == "v3" {
				return activator.SwapAbandoned
			}
			return activator.SwapDone
		}
		noteReplica(h, deployOf("v2", "v1", "done", replicas.Swap{Order: []string{"box-0", "box-1"}, Completed: []string{"box-0", "box-1"}}))
		h.install("v3", replicaHost)
		h.pass()
		waitFor(t, "the attempt that runs the release", func() bool { return plainSwaps(h, "v3") == 1 })
		noteReplica(h, deployOf("v3", "v2", "released", replicas.Swap{Order: []string{"box-0", "box-1"}, ActiveBox: "box-0", Permit: 8}))
		settle(h)
		if n := plainSwaps(h, "v3"); n != 1 {
			t.Fatalf("the waiting copy kept retrying: %d attempts", n)
		}
	})
	t.Run("a new deploy waits for the open step", func(t *testing.T) {
		h, _ := newReplicaHarness(t)
		noteReplica(h, deployOf("v2", "v1", "released", replicas.Swap{Order: []string{"box-0", "box-1"}, ActiveBox: "box-0", Permit: 8}))
		h.install("v3", replicaHost)
		settle(h)
		if n := plainSwaps(h, "v3"); n != 0 {
			t.Fatalf("a new deploy began under an open permit: %d", n)
		}
	})
}

// TestReplicaReturnsAfterDeploy (Task 2, D4): a set row's wake is planned
// from the record's deploy, never from the row's local good build. A copy
// that returns after the deploy finished boots the committed target; one
// that returns while it waits for its permit boots the attempt's baseline.
func TestReplicaReturnsAfterDeploy(t *testing.T) {
	h, _ := newReplicaHarness(t)
	h.act.mu.Lock()
	delete(h.act.gens, replicaHost)
	h.act.mu.Unlock()
	h.install("v2", replicaHost)
	r := h.rows.get(replicaHost)
	// Stale local state: a good build the record never passed.
	r.GoodVersion, r.GoodDigest = "v0", "sha-v0"
	h.rows.put(r)
	noteReplica(h, deployOf("v2", "v1", "done", replicas.Swap{Order: []string{"box-0"}, Completed: []string{"box-0"}}))
	plan := h.m.Plan(context.Background(), h.rows.get(replicaHost))
	if plan.Refuse != "" || plan.Boot.Version != "v2" || plan.Fallback != nil {
		t.Fatalf("returning copy: %+v", plan)
	}
	noteReplica(h, deployOf("v2", "v1", "released", replicas.Swap{Order: []string{"box-0", "box-1"}, ActiveBox: "box-0", Permit: 8}))
	plan = h.m.Plan(context.Background(), h.rows.get(replicaHost))
	if plan.Refuse != "" || plan.Boot.Version != "v1" || plan.Boot.StagedPath != release.VersionPath(h.opt, "bab", "v1", "blog") {
		t.Fatalf("waiting copy: %+v", plan)
	}
}

// TestReplicaReturnDuringFailedRelease (Task 2): while the target's release
// failed or its result is unknown, a returning copy boots LastGood, the
// record's Previous, never the target and never the row's local good build.
// With no build the record ever passed, it boots nothing.
func TestReplicaReturnDuringFailedRelease(t *testing.T) {
	for _, phase := range []string{"failed", "unknown"} {
		t.Run(phase, func(t *testing.T) {
			h, _ := newReplicaHarness(t)
			h.act.mu.Lock()
			delete(h.act.gens, replicaHost)
			h.act.mu.Unlock()
			h.install("v2", replicaHost)
			r := h.rows.get(replicaHost)
			r.GoodVersion, r.GoodDigest = "v0", "sha-v0"
			h.rows.put(r)
			noteReplica(h, deployOf("v2", "v1", phase, replicas.Swap{}))
			plan := h.m.Plan(context.Background(), h.rows.get(replicaHost))
			if plan.Refuse != "" || plan.Boot.Version != "v1" {
				t.Fatalf("plan: %+v", plan)
			}
			first := deployOf("v2", "", phase, replicas.Swap{})
			first.Previous, first.LastGood = replicas.Build{}, replicas.Build{}
			noteReplica(h, first)
			if plan := h.m.Plan(context.Background(), h.rows.get(replicaHost)); plan.Refuse == "" {
				t.Fatalf("booted with no passed build: %+v", plan)
			}
		})
	}
}

// TestReplicaSwapUnknownHaltsWithoutOutcome (Task 2): a step whose old
// generation is not proven stopped, or that was refused before it ran,
// leaves no outcome, so the box sends no ACK and the permit stays open; the
// scheduler asks again and only a proven step answers. A failed successor
// answers "kept", which halts the deploy.
func TestReplicaSwapUnknownHaltsWithoutOutcome(t *testing.T) {
	permit := replicas.Swap{Order: []string{"box-0", "box-1"}, Completed: []string{"box-0"}, ActiveBox: "box-1", Permit: 9}
	t.Run("unproven, then proven", func(t *testing.T) {
		h, ra := newReplicaHarness(t)
		calls := 0
		ra.result = func(activator.Attempt) activator.SwapResult {
			calls++
			return activator.SwapResult{Outcome: activator.SwapDone, Proven: calls > 1}
		}
		h.install("v2", replicaHost)
		noteReplica(h, deployOf("v2", "v1", "released", permit))
		h.pass()
		waitFor(t, "the first step", func() bool { return ra.stepCount() >= 1 })
		if _, ok := h.m.ReplicaOutcome(replicaHost, "deploy-v2", 9); ok && ra.stepCount() == 1 {
			t.Fatal("an unproven step answered")
		}
		settle(h)
		waitFor(t, "the proof", func() bool {
			answer, ok := h.m.ReplicaOutcome(replicaHost, "deploy-v2", 9)
			switched := answer.Switched
			return ok && switched
		})
		if at := ra.lastStep(); at.Build != "v2" {
			t.Fatalf("proof step: %+v", at)
		}
	})
	t.Run("refused start", func(t *testing.T) {
		h, ra := newReplicaHarness(t)
		var refuse sync.Mutex
		refusing := true
		ra.result = func(activator.Attempt) activator.SwapResult {
			refuse.Lock()
			defer refuse.Unlock()
			if refusing {
				return activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: activator.ErrTenantAdmission.Error(), Err: activator.ErrTenantAdmission}
			}
			return activator.SwapResult{Outcome: activator.SwapDone, Proven: true}
		}
		h.install("v2", replicaHost)
		noteReplica(h, deployOf("v2", "v1", "released", permit))
		h.pass()
		waitFor(t, "the refused step", func() bool { return ra.stepCount() == 1 })
		time.Sleep(30 * time.Millisecond)
		if _, ok := h.m.ReplicaOutcome(replicaHost, "deploy-v2", 9); ok {
			t.Fatal("a refused start answered the permit")
		}
		refuse.Lock()
		refusing = false
		refuse.Unlock()
		settle(h)
		waitFor(t, "the retried step", func() bool {
			answer, ok := h.m.ReplicaOutcome(replicaHost, "deploy-v2", 9)
			switched := answer.Switched
			return ok && switched
		})
	})
	t.Run("failed successor", func(t *testing.T) {
		h, ra := newReplicaHarness(t)
		ra.result = func(activator.Attempt) activator.SwapResult {
			return activator.SwapResult{Outcome: activator.SwapFailed, Reason: "health check failed", Executed: true, Proven: true}
		}
		h.install("v2", replicaHost)
		noteReplica(h, deployOf("v2", "v1", "released", permit))
		h.pass()
		waitFor(t, "the kept answer", func() bool {
			answer, ok := h.m.ReplicaOutcome(replicaHost, "deploy-v2", 9)
			switched := answer.Switched
			return ok && !switched
		})
		settle(h)
		if ra.stepCount() != 1 || plainSwaps(h, "v2") != 0 {
			t.Fatalf("the failed step was retried: %d steps, %d plain", ra.stepCount(), plainSwaps(h, "v2"))
		}
	})
}

// TestReplicaSwapUnknownHaltsUntilProof (fix round 1): a failed successor
// whose stop is not proven leaves no answer; the next step proves the stop
// and only then answers kept. A halted permit whose answer was lost (a new
// manager: an agent restart) is stepped, and its proof-only answer is
// kept, so the permit resolves.
func TestReplicaSwapUnknownHaltsUntilProof(t *testing.T) {
	t.Run("failed successor, stop unproven", func(t *testing.T) {
		h, ra := newReplicaHarness(t)
		calls := 0
		ra.result = func(activator.Attempt) activator.SwapResult {
			calls++
			if calls == 1 {
				return activator.SwapResult{Outcome: activator.SwapFailed, Reason: "health check failed", Executed: true}
			}
			return activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "kept", Proven: true}
		}
		h.install("v2", replicaHost)
		noteReplica(h, deployOf("v2", "v1", "released", replicas.Swap{Order: []string{"box-0", "box-1"}, Completed: []string{"box-0"}, ActiveBox: "box-1", Permit: 9}))
		h.pass()
		waitFor(t, "the failed step", func() bool { return ra.stepCount() >= 1 })
		time.Sleep(30 * time.Millisecond)
		if _, ok := h.m.ReplicaOutcome(replicaHost, "deploy-v2", 9); ok && ra.stepCount() == 1 {
			t.Fatal("kept was answered before the failed successor's stop was proven")
		}
		settle(h)
		waitFor(t, "the proven kept answer", func() bool {
			answer, ok := h.m.ReplicaOutcome(replicaHost, "deploy-v2", 9)
			switched := answer.Switched
			return ok && !switched
		})
	})
	for _, kept := range []bool{true, false} {
		t.Run(map[bool]string{true: "halted, kept", false: "halted, switched"}[kept], func(t *testing.T) {
			h, ra := newReplicaHarness(t)
			ra.result = func(activator.Attempt) activator.SwapResult {
				if kept {
					return activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "kept", Proven: true}
				}
				return activator.SwapResult{Outcome: activator.SwapDone, Proven: true}
			}
			h.install("v2", replicaHost)
			noteReplica(h, deployOf("v2", "v1", "released", replicas.Swap{Order: []string{"box-0", "box-1"}, Completed: []string{"box-0"}, ActiveBox: "box-1", Permit: 9, Halted: true}))
			h.pass()
			waitFor(t, "the halted permit's answer", func() bool {
				answer, ok := h.m.ReplicaOutcome(replicaHost, "deploy-v2", 9)
				switched := answer.Switched
				return ok && switched == !kept
			})
		})
	}
}
