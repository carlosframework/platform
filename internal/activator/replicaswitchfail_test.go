package activator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// switchedRig is box b holding the permit for v2 and already switched to
// it, its worker "jobs" registered and not yet started, so the step's
// switch proof is still open (the worker wait).
func switchedRig(t *testing.T) (*replicaSetRig, func() SwapResult) {
	t.Helper()
	prev := swapSettle
	swapSettle = 20 * time.Millisecond
	t.Cleanup(func() { swapSettle = prev })
	r := newReplicaSetRig(t, "b", replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 5}))
	// Copies need an always-on release (appcopies.go): a resident row.
	r.rt.Hibernate, r.rt.Kind = false, "instance"
	r.routes.set(r.rt)
	if !r.rt.Resident() {
		t.Fatalf("the rig's copy is not always on: %+v", r.rt)
	}
	workers := &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}
	r.a.backend = &statelessWakeBackend{r.b, workers}
	r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}, "jobs": {Command: []string{"jobs"}}}
	r.awake(t)
	step := func() SwapResult {
		return r.a.ReplicaSwap(context.Background(), r.attempt(CauseRelease, ModeOverlap), *r.store.snapshot(), "b", newestOne)
	}
	if res := step(); res.Outcome != SwapDone || res.Proven {
		t.Fatalf("switch: %+v", res)
	}
	return r, step
}

// webFailedAnswer checks a step's answer is switched with the build failed,
// with the failed generation stopped and no fence left behind.
func webFailedAnswer(t *testing.T, r *replicaSetRig, res SwapResult) {
	t.Helper()
	if !res.Proven || !res.WebFailed || res.Outcome == SwapDone {
		t.Fatalf("not answered switched, failed: %+v", res)
	}
	r.a.mu.Lock()
	e, fence := r.a.entries[r.rt.Host], r.a.fences[r.rt.Host]
	r.a.mu.Unlock()
	if e != nil || fence != 0 {
		t.Fatalf("after the answer: entry %v, fence %d", e != nil, fence)
	}
}

// TestReplicaSwitchedWebFailureResolves (#511 final wave, item 3; Astra
// I3): a copy that switched and whose new web generation fails during the
// worker wait, before its ACK, answers "switched, failed" once the failed
// generation is proven stopped: persistently unhealthy past its bound, an
// exit, and an exit whose cold recovery failed. The answer resolves the
// permit and halts the deploy (TestReplicaSwapWebFailedAckHalts). A
// healthy generation within the bound, and a transient unhealthy one
// before it, answer nothing yet.
func TestReplicaSwitchedWebFailureResolves(t *testing.T) {
	t.Run("persistent unhealth", func(t *testing.T) {
		r, step := switchedRig(t)
		r.a.genHealth = func(context.Context, Gen) error { return errors.New("GET / answered 502") }
		if res := step(); res.Proven || res.WebFailed {
			t.Fatalf("answered before its bound: %+v", res)
		}
		r.clk.advance(replicaWebFailBound + time.Second)
		webFailedAnswer(t, r, step())
	})
	t.Run("exit", func(t *testing.T) {
		r, step := switchedRig(t)
		r.a.mu.Lock()
		n := r.a.entries[r.rt.Host].gen.N
		r.a.mu.Unlock()
		r.b.procOf(n).exit()
		webFailedAnswer(t, r, step())
	})
	t.Run("failed cold recovery", func(t *testing.T) {
		r, step := switchedRig(t)
		r.a.mu.Lock()
		n := r.a.entries[r.rt.Host].gen.N
		r.a.mu.Unlock()
		r.b.procOf(n).exit()
		r.a.sweepOnce() // recycles the exited instance
		waitFor(t, "the recycled entry", func() bool {
			r.a.mu.Lock()
			defer r.a.mu.Unlock()
			return r.a.entries[r.rt.Host] == nil
		})
		r.b.mu.Lock()
		r.b.startErr = errors.New("never healthy")
		r.b.mu.Unlock()
		r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 2})
		if err := waitErr(t, r.wake(r.a)); err == nil {
			t.Fatal("the cold recovery started")
		}
		webFailedAnswer(t, r, step())
	})
	t.Run("healthy within the bound", func(t *testing.T) {
		_, step := switchedRig(t)
		if res := step(); res.Proven || res.WebFailed {
			t.Fatalf("answered during the worker wait: %+v", res)
		}
	})
}

// TestReplicaRestartedHolderResolves (#511 micro-fix, P1b; Astra I3): a
// copy switched under its permit, its web then died, and the agent
// restarted before the ACK, so the in-memory switch evidence is gone. Its
// cold wakes of the target keep failing. The step, proof only as the
// scheduler sends it for a sleeping copy, rebuilds the evidence from the
// record (ActiveBox, this revision's permit), the staged target and the
// absence of any generation: it answers nothing within
// replicaRestartBound, then "switched, failed" with the stop proven. The
// ACK resolves the permit and halts the deploy, and a retry can begin.
// Without the staged target it never answers.
func TestReplicaRestartedHolderResolves(t *testing.T) {
	for _, staged := range []bool{true, false} {
		name := "staged"
		if !staged {
			name = "not staged"
		}
		t.Run(name, func(t *testing.T) {
			r, _ := switchedRig(t)
			r.a.mu.Lock()
			n := r.a.entries[r.rt.Host].gen.N
			r.a.mu.Unlock()
			r.b.procOf(n).exit()
			r.a.sweepOnce()
			waitFor(t, "the recycled entry", func() bool {
				r.a.mu.Lock()
				defer r.a.mu.Unlock()
				return r.a.entries[r.rt.Host] == nil
			})
			// The agent restarts: its in-memory permit evidence and stop
			// history are gone.
			r.a.mu.Lock()
			r.a.replicaSwitched, r.a.replicaFailed, r.a.replicaPolicies, r.a.replicaNoGen = nil, nil, nil, nil
			r.a.stopHistory = nil
			r.a.mu.Unlock()
			// Every cold wake of the target fails before anything of it
			// starts (its staged build cannot be prepared), or meets the
			// resident backoff after the last failure.
			r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
				return false, "", errors.New("the staged build cannot be read")
			}
			coldWake := func() {
				t.Helper()
				r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 2})
				if err := waitErr(t, r.wake(r.a)); err == nil {
					t.Fatal("the cold wake served")
				}
				r.a.mu.Lock()
				defer r.a.mu.Unlock()
				if r.a.entries[r.rt.Host] != nil {
					t.Fatal("a failed cold wake left a generation")
				}
			}
			at := Attempt{Host: r.rt.Host, Cause: CauseRelease, Build: "v2", Mode: ModeOverlap, SchedRev: 1, ProofOnly: true}
			if staged {
				at.StagedPath = r.next.StagedPath
			}
			step := func() SwapResult {
				return r.a.ReplicaSwap(context.Background(), at, *r.store.snapshot(), "b", newestOne)
			}
			coldWake()
			if res := step(); res.Proven || res.WebFailed {
				t.Fatalf("answered with no bound passed: %+v", res)
			}
			r.clk.advance(replicaRestartBound / 2)
			coldWake()
			if res := step(); res.Proven || res.WebFailed {
				t.Fatalf("answered within its bound: %+v", res)
			}
			r.clk.advance(replicaRestartBound)
			coldWake()
			res := step()
			if !staged {
				if res.Proven || res.WebFailed {
					t.Fatalf("answered without the staged target: %+v", res)
				}
				return
			}
			webFailedAnswer(t, r, res)
			// The box's ACK resolves the permit and halts the deploy; an
			// explicit retry of it may then begin.
			cur := *r.store.snapshot()
			ack := replicas.DeployChange{Op: "ack", ID: cur.ID, Box: "b", Revision: cur.Revision, Target: cur.Target, Permit: cur.Swap.Permit, Switched: true, WebFailed: true}
			next, err := replicas.NextDeploy(cur, ack, replicas.Coordinator{}, time.Now())
			if err != nil || next.PermitOutstanding() || !next.Swap.Halted || next.Swap.WebFailed != "b" || !replicas.Retryable(&next) {
				t.Fatalf("ack: %v %+v", err, next.Swap)
			}
			next.RetryOf = next.ID
			if err := replicas.NewAttemptAllowed(&next, replicas.Deploy{ID: "deploy-v2-retry", Incarnation: next.Incarnation, Target: next.Target, Phase: "pending", RetryOf: next.ID}); err != nil {
				t.Fatalf("retry refused: %v", err)
			}
		})
	}
}

// TestReplicaRestartedHolderStartedWakeFails (#511, P1b after start;
// Astra final re-review 2, concern 2): as TestReplicaRestartedHolderResolves,
// but each cold wake of the target STARTS and then fails its health check.
// Its cleanup proves the generation stopped, so the stop is complete and,
// past replicaRestartBound, the permit resolves "switched, failed" and a
// retry can begin. Unproven (the started generation does not stop), the
// stop stays uncertain and the step stays open.
func TestReplicaRestartedHolderStartedWakeFails(t *testing.T) {
	for _, proven := range []bool{true, false} {
		name := "stop proven"
		if !proven {
			name = "stop not proven"
		}
		t.Run(name, func(t *testing.T) {
			r, _ := switchedRig(t)
			r.a.mu.Lock()
			n := r.a.entries[r.rt.Host].gen.N
			r.a.mu.Unlock()
			r.b.procOf(n).exit()
			r.a.sweepOnce()
			waitFor(t, "the recycled entry", func() bool {
				r.a.mu.Lock()
				defer r.a.mu.Unlock()
				return r.a.entries[r.rt.Host] == nil
			})
			r.a.mu.Lock()
			r.a.replicaSwitched, r.a.replicaFailed, r.a.replicaPolicies, r.a.replicaNoGen = nil, nil, nil, nil
			r.a.stopHistory = nil
			r.a.mu.Unlock()
			// Every cold wake of the target starts its generation, which
			// then fails its health check. Unproven, the started process
			// does not stop when asked.
			var started []*fakeProc
			r.a.genHealth = func(_ context.Context, g Gen) error {
				if g.Build != "v2" {
					return nil
				}
				p := r.b.procOf(g.N)
				started = append(started, p)
				if !proven {
					p.mu.Lock()
					p.stuck = true
					p.mu.Unlock()
					t.Cleanup(p.exit)
				}
				return errors.New("GET / answered 500")
			}
			coldWake := func() {
				t.Helper()
				r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 2})
				if err := waitErr(t, r.wake(r.a)); err == nil {
					t.Fatal("the cold wake served")
				}
				r.a.mu.Lock()
				defer r.a.mu.Unlock()
				if r.a.entries[r.rt.Host] != nil {
					t.Fatal("a failed cold wake left a generation")
				}
			}
			at := Attempt{Host: r.rt.Host, Cause: CauseRelease, Build: "v2", Mode: ModeOverlap, SchedRev: 1, ProofOnly: true, StagedPath: r.next.StagedPath}
			step := func() SwapResult {
				return r.a.ReplicaSwap(context.Background(), at, *r.store.snapshot(), "b", newestOne)
			}
			// Past the resident backoff the web's death started, so the
			// cold wake reaches its start.
			r.clk.advance(time.Minute)
			coldWake()
			if len(started) == 0 {
				t.Fatal("the cold wake did not start its generation")
			}
			if got := r.a.StopUncertain(r.rt.Host); got == proven {
				t.Fatalf("StopUncertain = %t after a failed started wake, stop proven %t", got, proven)
			}
			if res := step(); res.Proven || res.WebFailed {
				t.Fatalf("answered with no bound passed: %+v", res)
			}
			r.clk.advance(replicaRestartBound + time.Second)
			res := step()
			if !proven {
				if res.Proven || res.WebFailed {
					t.Fatalf("answered over an unproven stop: %+v", res)
				}
				if !r.a.StopUncertain(r.rt.Host) || !r.store.snapshot().PermitOutstanding() {
					t.Fatal("an unproven stop let the permit resolve")
				}
				return
			}
			webFailedAnswer(t, r, res)
			cur := *r.store.snapshot()
			ack := replicas.DeployChange{Op: "ack", ID: cur.ID, Box: "b", Revision: cur.Revision, Target: cur.Target, Permit: cur.Swap.Permit, Switched: true, WebFailed: true}
			next, err := replicas.NextDeploy(cur, ack, replicas.Coordinator{}, time.Now())
			if err != nil || next.PermitOutstanding() || !next.Swap.Halted || next.Swap.WebFailed != "b" || !replicas.Retryable(&next) {
				t.Fatalf("ack: %v %+v", err, next.Swap)
			}
			next.RetryOf = next.ID
			if err := replicas.NewAttemptAllowed(&next, replicas.Deploy{ID: "deploy-v2-retry", Incarnation: next.Incarnation, Target: next.Target, Phase: "pending", RetryOf: next.ID}); err != nil {
				t.Fatalf("retry refused: %v", err)
			}
		})
	}
}

// TestReplicaUnreadableWorkersAreFailedWorkers (#511 final wave, item 4;
// Astra I4): a generation whose worker declaration could not be read
// registered nothing, and its switch proof answers workers failed, never
// a clean proof. A declaration read successfully with no worker in it
// proves clean.
func TestReplicaUnreadableWorkersAreFailedWorkers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failed bool
		set    func(*replicaSetRig)
	}{
		{"unreadable", true, func(r *replicaSetRig) { r.b.procErr["v1"] = errors.New("processes.json: unexpected end of JSON input") }},
		{"invalid", true, func(r *replicaSetRig) {
			r.b.procs["v1"] = map[string]release.Process{"jobs": {Command: []string{"jobs"}}}
		}},
		{"empty", false, func(r *replicaSetRig) {
			r.b.procs["v1"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReplicaSetRig(t, "b", replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, ActiveBox: "a", Permit: 4}))
			workers := &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}
			r.a.backend = &statelessWakeBackend{r.b, workers}
			r.awake(t)
			r.b.rmu.Lock()
			tc.set(r)
			r.b.rmu.Unlock()
			r.a.mu.Lock()
			e := r.a.entries[r.rt.Host]
			g, rt := e.gen, e.route
			r.a.mu.Unlock()
			// The registration a wake or an overlap handover runs.
			r.a.registerRootfsWorkers(e, rt, g, func() bool { return true })
			proven, failed := r.a.replicaSwitchProof(r.rt.Host, g)
			if !proven || failed != tc.failed {
				t.Fatalf("proof: proven %t, workers failed %t; want failed %t", proven, failed, tc.failed)
			}
		})
	}
}
