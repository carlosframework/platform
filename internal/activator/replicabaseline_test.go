package activator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// haltedRetryDeploys drives one record through the real typed writers
// (#511 final wave, item 1) and returns its deploy after each of phases of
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

// TestReplicaRetryKeepsPerBoxBaseline (#511 final wave, item 1; Astra C1,
// Fable I2): v2's release passed, a's switch failed and a kept v1, so the
// deploy halted; then a retry began. While the retry's release runs, after
// it passes with no permit yet, and after it fails, box b may not
// cold-start v2: the record the real writer left names v1 as its baseline,
// so the planned wake (with its fallback), the final launch gate and the
// policy all refuse v2, and b's baseline wake starts v1. When a switched
// and b failed, a's baseline is v2 and b's stays v1.
func TestReplicaRetryKeepsPerBoxBaseline(t *testing.T) {
	phases := []string{"pending", "releasing", "released"}
	for _, firstSwitched := range []bool{false, true} {
		for i, d := range haltedRetryDeploys(t, "a", "b", firstSwitched, phases...) {
			name := phases[i]
			if firstSwitched {
				name += "/a switched"
			}
			t.Run(name, func(t *testing.T) {
				state := func(inc string) *replicas.Deploy {
					c := d.Clone()
					c.Incarnation = inc
					return &c
				}
				if d.Baseline("b") != replicaGood || d.Allows("b", d.Incarnation, replicaTarget.Digest) || d.Want("b") != replicaGood {
					t.Fatalf("b may run v2 without a permit: %+v", d)
				}
				if firstSwitched != d.Allows("a", d.Incarnation, replicaTarget.Digest) {
					t.Fatalf("a's baseline: %+v", d)
				}
				t.Run("planned first wake", func(t *testing.T) {
					r := newReplicaSetRig(t, "b", state)
					r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, FirstWake: true, Fallback: &r.good, Token: 1})
					waitErr(t, r.wake(r.a))
					if r.started("v2") {
						t.Fatalf("b cold-started v2 without a permit: %v", r.b.events())
					}
				})
				t.Run("final launch gate", func(t *testing.T) {
					r := newReplicaSetRig(t, "b", state)
					facts, err := r.a.cfg.ReplicaRecord(context.Background(), r.rt)
					if err != nil {
						t.Fatal(err)
					}
					if facts.ReplicaDeploy.Allows("b", r.inc, replicaTarget.Digest) || !facts.ReplicaDeploy.Allows("b", r.inc, replicaGood.Digest) {
						t.Fatalf("final gate on the record: %+v", facts.ReplicaDeploy)
					}
					if r.a.replicaPolicyAllows(r.rt, replicaTarget.Digest) {
						t.Fatal("the observed policy allows v2 on b")
					}
				})
				t.Run("baseline wake", func(t *testing.T) {
					r := newReplicaSetRig(t, "b", state)
					r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap, Token: 1})
					if err := waitErr(t, r.wake(r.a)); err != nil || !r.started("v1") {
						t.Fatalf("b's baseline wake: %v %v", err, r.b.events())
					}
				})
				if firstSwitched {
					t.Run("a keeps v2", func(t *testing.T) {
						r := newReplicaSetRig(t, "a", state)
						r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, FirstWake: true, Token: 1})
						if err := waitErr(t, r.wake(r.a)); err != nil || !r.started("v2") {
							t.Fatalf("a's baseline wake on v2: %v %v", err, r.b.events())
						}
					})
				}
			})
		}
	}
	// After the retry's release fails, b still may not run v2.
	failed := haltedRetryDeploys(t, "a", "b", false, "pending", "failed")[1]
	if failed.Allows("b", failed.Incarnation, replicaTarget.Digest) || failed.Want("b") != replicaGood || failed.Want("a") != replicaGood {
		t.Fatalf("failed retry: %+v", failed)
	}
	r := newReplicaSetRig(t, "b", func(inc string) *replicas.Deploy {
		c := failed.Clone()
		c.Incarnation = inc
		return &c
	})
	r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, FirstWake: true, Fallback: &r.good, Token: 1})
	waitErr(t, r.wake(r.a))
	if r.started("v2") {
		t.Fatalf("b cold-started v2 after the retry failed: %v", r.b.events())
	}
}

// TestReplicaReleaseDrivesWithoutSwap (#511 final wave, item 2): the
// coordinator's release-only drive runs the one release path with no
// process swap. A retry requested after a's workers failed is consumed by
// a new attempt whose release runs once while a keeps serving v2 on the
// same generation; a pending attempt whose driver is gone runs its release
// once while a keeps v1; a releasing one is closed as unknown and runs
// nothing.
func TestReplicaReleaseDrivesWithoutSwap(t *testing.T) {
	drive := func(t *testing.T, r *replicaSetRig) error {
		t.Helper()
		return r.a.ReplicaRelease(context.Background(), Attempt{Host: r.rt.Host, Cause: CauseRelease, Build: "v2", StagedPath: r.next.StagedPath, Digest: r.next.Digest})
	}
	generation := func(r *replicaSetRig) Gen {
		r.a.mu.Lock()
		defer r.a.mu.Unlock()
		return r.a.entries[r.rt.Host].gen
	}
	t.Run("retry while serving the target", func(t *testing.T) {
		r := newReplicaSetRig(t, "a", func(inc string) *replicas.Deploy {
			d := replicaAttempt("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, Halted: true, WorkersFailed: "a"})(inc)
			d.RetryOf = d.ID
			return d
		})
		r.a.ReplicaDeployID = func(_ replicas.Identity, target replicas.Build, old *replicas.Deploy) (string, error) {
			if replicas.RetryRequested(old) {
				return old.ID + "-retry", nil
			}
			return "deploy-" + target.Version, nil
		}
		r.awakeOn(t, r.next)
		before, starts := generation(r), len(r.b.started())
		if err := drive(t, r); err != nil {
			t.Fatal(err)
		}
		d := r.store.snapshot()
		if d.ID != "deploy-v2-retry" || d.Phase != "released" || d.Revision != 5+2 {
			t.Fatalf("retry not consumed once (begin, released: a binary row has no release command): %+v", d)
		}
		if after := generation(r); after.N != before.N || after.Build != "v2" || len(r.b.started()) != starts {
			t.Fatalf("the drive swapped: %+v -> %+v, %v", before, after, r.b.events())
		}
		// Driving again finds the passed attempt: no second release.
		if err := drive(t, r); err != nil || r.store.snapshot().Revision != d.Revision {
			t.Fatalf("second drive: %v, %+v", err, r.store.snapshot())
		}
	})
	t.Run("pending whose driver is gone", func(t *testing.T) {
		r := newReplicaSetRig(t, "a", replicaAttempt("pending", replicas.Swap{}))
		r.awake(t)
		before := generation(r)
		if err := drive(t, r); err != nil {
			t.Fatal(err)
		}
		if d := r.store.snapshot(); d.ID != "deploy-v2" || d.Phase != "released" || d.Revision != 5+1 {
			t.Fatalf("pending not run once (its begin replayed, released): %+v", d)
		}
		if after := generation(r); after.N != before.N || after.Build != "v1" || r.started("v2") {
			t.Fatalf("the drive swapped: %+v -> %+v", before, after)
		}
	})
	t.Run("releasing whose driver is gone", func(t *testing.T) {
		r := newReplicaSetRig(t, "a", replicaAttempt("releasing", replicas.Swap{}))
		r.awake(t)
		err := drive(t, r)
		if d := r.store.snapshot(); d.Phase != "unknown" || d.Revision != 5+1 || !errors.Is(err, ErrReplicaReleaseUnknown) {
			t.Fatalf("releasing not closed as unknown: %+v, %v", d, err)
		}
	})
}
