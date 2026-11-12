package host

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// newCopiesOneWorld is the drill's instance before copies were raised: one
// copy on box a (its FleetBox and coordinator), whose release of v2 passed
// at copies 1 through the real writer. raise then has placement assign a
// and b, as `carlos apps set --copies 2` leads it to.
func newCopiesOneWorld(t *testing.T) (w *deployStoreWorld, raise func()) {
	t.Helper()
	ctx := provision.WithRecordSequence(context.Background())
	s := release.NewDirStore(t.TempDir())
	rec := provision.Record{Schema: 1, Account: "acme", App: "shop", Host: "shop.example.com", Slug: "shop", Channel: "edge", Region: "fleet/pi", Hibernate: new(bool), CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	if err := provision.CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	if err := provision.SetRecordFleetBox(ctx, s, rec.Account, rec.App, rec.Host, provision.FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "a", time.Now()); err != nil {
		t.Fatal(err)
	}
	inc, _ := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
	r, err := provision.SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "a", BootID: "boot"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w = &deployStoreWorld{t: t, s: s, id: id, term: r.Coordinator.Term}
	var revision uint64
	for _, phase := range []string{"pending", "releasing", "released"} {
		r, err = provision.SetRecordReplicaRelease(ctx, s, id, revision, replicas.Deploy{ID: "deploy-2", Incarnation: inc, Term: w.term, Target: replicas.Build{Version: "v2", Digest: "canonical-2"}, Phase: phase})
		if err != nil {
			t.Fatal(err)
		}
		revision = r.ReplicaDeploy.Revision
	}
	raise = func() {
		t.Helper()
		got := w.record()
		mctx, err := provision.WithReplicaAssignmentManifest(ctx, got, &release.Manifest{Schema: 1, App: "shop", Version: "v2", Kind: "binary", Stateless: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := provision.SetRecordReplicaAssignment(mctx, s, id, replicas.Expect{Incarnation: inc, Region: got.Region, RecordSeq: got.RecordSeq}, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}}); err != nil {
			t.Fatal(err)
		}
	}
	return w, raise
}

// joinBoxes are the two boxes after the raise: a serves v2, the release it
// ran at copies 1; b runs nothing yet.
func joinBoxes(t *testing.T, w *deployStoreWorld, client *e2eClient) (a, b *e2eBox) {
	t.Helper()
	a, b = newE2EBox(t, w, client, "a", true), newE2EBox(t, w, client, "b", false)
	a.act.mu.Lock()
	a.act.serveLocked("v2")
	a.act.mu.Unlock()
	b.act.mu.Lock()
	b.act.gen = activator.Gen{}
	b.act.mu.Unlock()
	return a, b
}

// TestReplicaJoinAfterCopiesRaised (#511 drill 1, R18; F3 and F4): an
// instance serving its passed release at copies 1 is raised to copies 2.
// Through the agent's own wiring (the record fan-out, the scheduler and
// the swap worker on each box) and the real writers, the coordinator runs
// a join on the same attempt: box b, the one the assignment added, gets
// the only permit, starts the target in its permitted step and is
// acknowledged after its proof; box a keeps serving and never holds a
// permit; no release command runs anywhere; the result is 2 of 2.
func TestReplicaJoinAfterCopiesRaised(t *testing.T) {
	w, raise := newCopiesOneWorld(t)
	raise()
	client := &e2eClient{w: w, fresh: []string{"a", "b"}}
	a, b := joinBoxes(t, w, client)
	runUntil(t, w, "done", deployDone, a, b)
	d := w.record().ReplicaDeploy
	if d.ID != "deploy-2" || !slices.Equal(d.Swap.Completed, []string{"a", "b"}) || d.LastGood != d.Target {
		t.Fatalf("the join did not close on the passed attempt: %+v", d)
	}
	if _, steps := a.act.counts(); len(steps) != 0 {
		t.Fatalf("the serving box was given a step: %d", len(steps))
	}
	if _, steps := b.act.counts(); len(steps) == 0 {
		t.Fatal("the joining box was never permitted")
	}
	for _, box := range []*e2eBox{a, b} {
		if box.act.serving() != "v2" || box.act.releases != 0 {
			t.Fatalf("box %s: serving %q, release commands %d", box.label, box.act.serving(), box.act.releases)
		}
	}
	if want := []string{"order:a", "permit:a", "ack:b", "done:a"}; !slices.Equal(client.ops, want) {
		t.Fatalf("transitions %v, want %v", client.ops, want)
	}
}

// TestReplicaJoinWebFailedHalts (#511 drill 1, R18): the joining copy's
// web fails after its start. Its step answers switched with the build
// failed once its stop is proven; the ACK resolves the permit and halts
// the join. Box a keeps serving, and no release command runs.
func TestReplicaJoinWebFailedHalts(t *testing.T) {
	w, raise := newCopiesOneWorld(t)
	raise()
	client := &e2eClient{w: w, fresh: []string{"a", "b"}}
	a, b := joinBoxes(t, w, client)
	b.act.step = func() activator.SwapResult {
		return activator.SwapResult{Outcome: activator.SwapAbandoned, Proven: true, WebFailed: true, Reason: "the new build failed on this copy after it switched"}
	}
	runUntil(t, w, "halted", func(rec provision.Record) bool { return rec.ReplicaDeploy.Swap.Halted }, a, b)
	d := w.record().ReplicaDeploy
	if d.PermitOutstanding() || d.Swap.WebFailed != "b" || d.Phase != "released" || d.ID != "deploy-2" {
		t.Fatalf("the failed join did not halt with its permit resolved: %+v", d)
	}
	for i := 0; i < 5; i++ {
		round(t, w, a, b)
	}
	if got := w.record().ReplicaDeploy; got.Revision != d.Revision {
		t.Fatalf("the halted join moved on: %+v", got)
	}
	if a.act.serving() != "v2" || !d.Allows("a", w.id.Incarnation, d.Target.Digest) || a.act.releases+b.act.releases != 0 {
		t.Fatalf("a serving %q, allowed %t, release commands %d", a.act.serving(), d.Allows("a", w.id.Incarnation, d.Target.Digest), a.act.releases+b.act.releases)
	}
}
