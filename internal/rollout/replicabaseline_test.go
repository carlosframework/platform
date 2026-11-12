package rollout

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// haltedRetryDeploys drives one record through the real typed writers
// (#511 final wave, item 1; the activator test has its twin) and returns its deploy after each of phases of
// the retry attempt: deploy-v1 done on first and second; deploy-v2's
// release passed and its swap halted (first kept v1, or, with
// firstSwitched, first switched and second kept v1); an explicit retry of
// deploy-v2 requested; and the retry's attempt, deploy-v2-retry, taken
// through phases.
func haltedRetryDeploys(t *testing.T, first, second string, firstSwitched bool, phases ...string) []*replicas.Deploy {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	ctx := provision.WithRecordSequence(context.Background())
	rec := provision.Record{Schema: 1, Account: "acme", App: "shop", Host: "shop.example.com", Slug: "shop", Channel: "edge", Region: "fleet/pi", Hibernate: new(bool), CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	if err := provision.CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	got, err := provision.GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	inc, err := provision.Incarnation(got.Account, got.App, got.Host, got.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: got.Account, App: got.App, Host: got.Host, Incarnation: inc}
	ctx, err = provision.WithReplicaAssignmentManifest(ctx, *got, &release.Manifest{Schema: 1, App: "shop", Version: "v1", Kind: "binary", Stateless: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provision.SetRecordReplicaAssignment(ctx, s, id, replicas.Expect{Incarnation: inc, Region: got.Region, RecordSeq: got.RecordSeq}, replicas.Assignment{Desired: 2, Boxes: []string{first, second}}); err != nil {
		t.Fatal(err)
	}
	cur, err := provision.SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: first, BootID: "boot"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	term := cur.Coordinator.Term
	revision := func() uint64 {
		if cur.ReplicaDeploy == nil {
			return 0
		}
		return cur.ReplicaDeploy.Revision
	}
	rel := func(deployID string, b replicas.Build, retryOf string, phases ...string) {
		t.Helper()
		for _, phase := range phases {
			d := replicas.Deploy{ID: deployID, Incarnation: inc, Term: term, Target: b, Phase: phase}
			if phase == "pending" {
				d.RetryOf = retryOf
			}
			if cur, err = provision.SetRecordReplicaRelease(ctx, s, id, revision(), d); err != nil {
				t.Fatalf("%s %s: %v", deployID, phase, err)
			}
		}
	}
	swap := func(c replicas.DeployChange) {
		t.Helper()
		d := cur.ReplicaDeploy
		c.ID, c.Target = d.ID, d.Target
		if c.Op == "ack" {
			c.Permit = d.Swap.Permit
		} else {
			c.Term, c.Box = term, first
		}
		if cur, err = provision.SetRecordReplicaDeploy(ctx, s, id, revision(), c, time.Now()); err != nil {
			t.Fatalf("%s: %v", c.Op, err)
		}
	}
	v1 := replicas.Build{Version: "v1", Digest: "canonical-v1"}
	v2 := replicas.Build{Version: "v2", Digest: "canonical-v2"}
	rel("deploy-v1", v1, "", "pending", "releasing", "released")
	swap(replicas.DeployChange{Op: "order", Order: []string{first, second}})
	for _, box := range []string{first, second} {
		swap(replicas.DeployChange{Op: "permit", Grant: box})
		swap(replicas.DeployChange{Op: "ack", Box: box, Switched: true})
	}
	swap(replicas.DeployChange{Op: "done"})
	rel("deploy-v2", v2, "", "pending", "releasing", "released")
	swap(replicas.DeployChange{Op: "order", Order: []string{first, second}})
	swap(replicas.DeployChange{Op: "permit", Grant: first})
	swap(replicas.DeployChange{Op: "ack", Box: first, Switched: firstSwitched})
	if firstSwitched {
		swap(replicas.DeployChange{Op: "permit", Grant: second})
		swap(replicas.DeployChange{Op: "ack", Box: second})
	}
	if d := cur.ReplicaDeploy; !d.Swap.Halted || d.PermitOutstanding() {
		t.Fatalf("deploy-v2 not halted: %+v", d)
	}
	if cur, err = provision.RequestRecordReplicaRetry(ctx, s, id, "deploy-v2", "retry-1"); err != nil {
		t.Fatal(err)
	}
	var out []*replicas.Deploy
	for _, phase := range phases {
		rel("deploy-v2-retry", v2, "deploy-v2", phase)
		d := cur.ReplicaDeploy.Clone()
		out = append(out, &d)
	}
	return out
}

// TestReplicaRetryPlanKeepsPerBoxBaseline (#511 final wave, item 1): the
// wake planner on box-1 plans its copy from the record the real writer
// left after a halted deploy and a retry. While the retry's release runs,
// after it passes with no permit yet, and after it fails, box-1 boots v1,
// the build it was authorised to run, never v2. When box-0 switched before
// the halt, box-0's baseline is v2 and box-1's stays v1.
func TestReplicaRetryPlanKeepsPerBoxBaseline(t *testing.T) {
	for _, firstSwitched := range []bool{false, true} {
		for _, phases := range [][]string{{"pending"}, {"pending", "releasing"}, {"pending", "releasing", "released"}, {"pending", "failed"}} {
			deploys := haltedRetryDeploys(t, "box-0", "box-1", firstSwitched, phases...)
			d := deploys[len(deploys)-1]
			name := phases[len(phases)-1]
			if firstSwitched {
				name += "/box-0 switched"
			}
			t.Run(name, func(t *testing.T) {
				h, _ := newReplicaHarness(t)
				h.act.mu.Lock()
				delete(h.act.gens, replicaHost)
				h.act.mu.Unlock()
				h.install("v2", replicaHost)
				noteReplica(h, d)
				plan := h.m.Plan(context.Background(), h.rows.get(replicaHost))
				if plan.Refuse != "" || plan.Boot.Version != "v1" || plan.Fallback != nil {
					t.Fatalf("box-1 planned %+v; want v1, its baseline", plan)
				}
				if want := d.Want("box-0"); (want.Version == "v2") != firstSwitched {
					t.Fatalf("box-0's baseline: %+v", want)
				}
			})
		}
	}
}

// TestReplicaSleepingPermitHolderSteps (#511 final wave, item 3): a copy
// that holds this box's permit while asleep (its switched generation
// exited and its cold recovery failed) still runs its step, which swaps
// nothing; a proven "switched, failed" answer from it is the box's answer
// to the permit. No swap event is emitted for it.
func TestReplicaSleepingPermitHolderSteps(t *testing.T) {
	h, ra := newReplicaHarness(t)
	h.act.mu.Lock()
	delete(h.act.gens, replicaHost)
	h.act.mu.Unlock()
	ra.mu.Lock()
	ra.result = func(activator.Attempt) activator.SwapResult {
		return activator.SwapResult{Outcome: activator.SwapAbandoned, Proven: true, WebFailed: true}
	}
	ra.mu.Unlock()
	d := deployOf("v2", "v1", "released", replicas.Swap{Order: []string{"box-0", "box-1"}, Completed: []string{"box-0"}, ActiveBox: "box-1", Permit: 8})
	noteReplica(h, d)
	h.pass()
	settle(h)
	if ra.stepCount() == 0 {
		t.Fatal("the sleeping permit holder never stepped")
	}
	answer, ok := h.m.ReplicaOutcome(replicaHost, d.ID, d.Swap.Permit)
	if !ok || !answer.Switched || !answer.WebFailed {
		t.Fatalf("answer %+v %t", answer, ok)
	}
	if plainSwaps(h, "v2") != 0 {
		t.Fatal("a sleeping copy was swapped")
	}
}

// TestReplicaProofOnlyStepReadsNoArtifact (#511 micro-fix, cost; Astra
// concern (a)): a sleeping permit holder's step is proof only, so it reads
// and hashes no artifact: the demand read (the artifact and manifest read
// and hash, release.CanonicalRuntimeSelection in production) runs zero
// times however often it steps. Its attempt carries the staged path for
// the activator's "staged here" evidence (a stat), no digest, and
// ProofOnly. An awake permit holder, which can execute, still verifies.
func TestReplicaProofOnlyStepReadsNoArtifact(t *testing.T) {
	var reads atomic.Int64
	count := func(h *harness) {
		h.mu.Lock()
		h.demandHook = func(string) { reads.Add(1) }
		h.mu.Unlock()
	}
	permit := replicas.Swap{Order: []string{"box-0", "box-1"}, Completed: []string{"box-0"}, ActiveBox: "box-1", Permit: 8}
	t.Run("asleep", func(t *testing.T) {
		reads.Store(0)
		h, ra := newReplicaHarness(t)
		count(h)
		h.act.mu.Lock()
		delete(h.act.gens, replicaHost)
		h.act.mu.Unlock()
		ra.mu.Lock()
		ra.result = func(activator.Attempt) activator.SwapResult {
			return activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "not awake"}
		}
		ra.mu.Unlock()
		noteReplica(h, deployOf("v2", "v1", "released", permit))
		h.pass()
		settle(h)
		settle(h)
		if ra.stepCount() < 2 {
			t.Fatalf("the sleeping holder stepped %d times", ra.stepCount())
		}
		if n := reads.Load(); n != 0 {
			t.Fatalf("a proof-only step read or hashed the artifact %d times", n)
		}
		at := ra.lastStep()
		if !at.ProofOnly || at.Digest != "" || at.StagedPath != release.VersionPath(h.opt, "bab", "v2", "blog") {
			t.Fatalf("proof-only attempt: %+v", at)
		}
	})
	t.Run("awake", func(t *testing.T) {
		reads.Store(0)
		h, ra := newReplicaHarness(t)
		count(h)
		noteReplica(h, deployOf("v2", "v1", "released", permit))
		h.pass()
		waitFor(t, "the permitted step", func() bool { return ra.stepCount() == 1 })
		if at := ra.lastStep(); at.ProofOnly || at.Digest == "" || reads.Load() == 0 {
			t.Fatalf("an executable step was not verified: %+v, %d reads", at, reads.Load())
		}
	})
}
