package provision

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// TestReplicaCopiesOneReleaseJoins (#511 drill 1, R18): at copies 1 the
// box that ran the passed release runs its target with no permit, and the
// writer records it (Swap.Completed). When copies are raised the
// coordinator's order is a join: only the box the assignment added gets a
// permit, the serving box keeps its baseline and is never ordered, and
// the join closes as done with no new attempt (no release).
func TestReplicaCopiesOneReleaseJoins(t *testing.T) {
	ctx, s, rec, id, want := assignmentFixture(t)
	if err := SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "a", time.Now()); err != nil {
		t.Fatal(err)
	}
	r, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "a", BootID: "boot"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	term := r.Coordinator.Term
	d1 := replicas.Build{Version: "d1", Digest: "canonical-d1"}
	revision := uint64(0)
	for _, phase := range []string{"pending", "releasing", "released"} {
		r, err = SetRecordReplicaRelease(ctx, s, id, revision, replicas.Deploy{ID: "deploy-d1", Incarnation: id.Incarnation, Term: term, Target: d1, Phase: phase})
		if err != nil {
			t.Fatalf("%s: %v", phase, err)
		}
		revision = r.ReplicaDeploy.Revision
	}
	if d := r.ReplicaDeploy; !slices.Equal(d.Swap.Completed, []string{"a"}) || len(d.Swap.Order) != 0 || d.LastGood != d1 {
		t.Fatalf("copies 1: the passed release did not record the box that runs it: %+v", d)
	}

	// copies 2: placement assigns a (the serving box) and b.
	want.RecordSeq = r.RecordSeq
	if r, err = SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}}); err != nil {
		t.Fatal(err)
	}
	allows := func(step string, a, b bool) {
		t.Helper()
		d := r.ReplicaDeploy
		if d.Allows("a", id.Incarnation, d1.Digest) != a || d.Allows("b", id.Incarnation, d1.Digest) != b {
			t.Fatalf("%s: a may run d1 %t (want %t), b %t (want %t): %+v", step, !a, a, !b, b, d)
		}
	}
	allows("assigned", true, false)
	apply := func(c replicas.DeployChange) error {
		c.ID, c.Target = r.ReplicaDeploy.ID, d1
		if c.Op != "ack" {
			c.Term, c.Box = term, "a"
		}
		next, err := SetRecordReplicaDeploy(ctx, s, id, r.ReplicaDeploy.Revision, c, time.Now())
		if err == nil {
			r = next
		}
		return err
	}
	if err := apply(replicas.DeployChange{Op: "order", Order: []string{"a", "b"}}); err != nil {
		t.Fatal(err)
	}
	if err := apply(replicas.DeployChange{Op: "permit", Grant: "a"}); !errors.Is(err, replicas.ErrInvalid) {
		t.Fatalf("the serving box was ordered a permit: %v", err)
	}
	if err := apply(replicas.DeployChange{Op: "permit", Grant: "b"}); err != nil {
		t.Fatal(err)
	}
	allows("b permitted", true, true)
	if err := apply(replicas.DeployChange{Op: "ack", Box: "b", Permit: r.ReplicaDeploy.Swap.Permit, Switched: true}); err != nil {
		t.Fatal(err)
	}
	if err := apply(replicas.DeployChange{Op: "done"}); err != nil {
		t.Fatal(err)
	}
	if d := r.ReplicaDeploy; d.Phase != "done" || d.ID != "deploy-d1" || d.Target != d1 || d.LastGood != d1 {
		t.Fatalf("the join did not close on the same attempt: %+v", d)
	}
	allows("done", true, true)
}

// TestReplicaBindingAfterConversion (#511 drill 1, F4): the pass that
// converts a serving copies-1 row into a copy assignment publishes the
// stateless binding with the converted row. It handed the binding the row
// as it read it before the conversion, which the publisher refuses
// ("stateless binding <host>: replicas: fenced"): the projection it
// checks was not there yet.
func TestReplicaBindingAfterConversion(t *testing.T) {
	s, rec, cfg := replicaReconcileFixture(t)
	cfg.FleetBox = "a"
	legacy := rec
	legacy.ReplicaAssignment = nil
	reg := regWith(t, RouteFor(legacy, cfg.DataDir, "", false, nil))
	defer reg.Close()
	if err := reg.SetServingMode(rec.Host, "v1", true); err != nil {
		t.Fatal(err)
	}
	var bound []string
	cfg.StatelessBinding = func(_ context.Context, r Record, rt registry.Route) error {
		if r.ReplicaAssignment != nil && (!rt.ValidReplicaProjection() || rt.ReplicaRevision != r.ReplicaAssignment.Revision) {
			bound = append(bound, "fenced")
			return replicas.ErrFenced
		}
		bound = append(bound, rt.FleetBoxes)
		return nil
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(bound, []string{`["a","b"]`}) {
		t.Fatalf("the converting pass bound %q, want the converted row", bound)
	}
}

// TestReplicaCopiesOneRetryConsumed (#511 drill 1, R20): at copies 1 the
// durable retry the instance retry door arms is consumed by the box's next
// begin, as above copies 1: a new attempt that names the failed one runs
// its release once and passes, and the box that ran it is recorded.
func TestReplicaCopiesOneRetryConsumed(t *testing.T) {
	ctx, s, rec, id, _ := assignmentFixture(t)
	if err := SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "a", time.Now()); err != nil {
		t.Fatal(err)
	}
	r, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "a", BootID: "boot"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	term := r.Coordinator.Term
	d1 := replicas.Build{Version: "d1", Digest: "canonical-d1"}
	step := func(id_, retryOf, phase string) {
		t.Helper()
		var revision uint64
		if r.ReplicaDeploy != nil {
			revision = r.ReplicaDeploy.Revision
		}
		next, err := SetRecordReplicaRelease(ctx, s, id, revision, replicas.Deploy{ID: id_, Incarnation: id.Incarnation, Term: term, Target: d1, Phase: phase, RetryOf: retryOf})
		if err != nil {
			t.Fatalf("%s %s: %v", id_, phase, err)
		}
		r = next
	}
	for _, phase := range []string{"pending", "releasing", "failed"} {
		step("deploy-1", "", phase)
	}
	if r, err = RequestRecordReplicaRetry(ctx, s, id, "deploy-1", "retry:x"); err != nil || !replicas.RetryRequested(r.ReplicaDeploy) {
		t.Fatalf("arm: %v %+v", err, r)
	}
	step("deploy-1r", "deploy-1", "pending")
	step("deploy-1r", "", "releasing")
	step("deploy-1r", "", "released")
	if d := r.ReplicaDeploy; d.RetryOf != "deploy-1" || d.RetryRequest != "retry:x" || d.LastGood != d1 || !slices.Equal(d.Swap.Completed, []string{"a"}) {
		t.Fatalf("the retry was not consumed once: %+v", d)
	}
}
