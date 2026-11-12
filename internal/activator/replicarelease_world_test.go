package activator

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// replicaWorld is one bucket with real typed record writers behind every
// box's coordination client, as the host's store adapter wires them. Its
// clock offset lets a later box see an earlier term as expired.
type replicaWorld struct {
	t      *testing.T
	s      release.Store
	offset atomic.Int64
}

type replicaInstance struct {
	w   *replicaWorld
	id  replicas.Identity
	rec provision.Record
}

var worldTarget = replicas.Build{Version: "v2", Digest: "canonical-2"}

func newReplicaWorld(t *testing.T) *replicaWorld {
	return &replicaWorld{t: t, s: release.NewDirStore(t.TempDir())}
}

func (w *replicaWorld) now() time.Time { return time.Now().Add(time.Duration(w.offset.Load())) }

// instance creates host with copies on boxes a and b.
func (w *replicaWorld) instance(host string) *replicaInstance {
	t := w.t
	t.Helper()
	ctx := provision.WithRecordSequence(context.Background())
	rec := provision.Record{Schema: 1, Account: "acme", App: "shop", Host: host, Slug: "shop", Channel: "edge", Region: "fleet/pi", Hibernate: new(bool), CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	if err := provision.CreateRecord(ctx, w.s, rec); err != nil {
		t.Fatal(err)
	}
	got, err := provision.GetRecord(ctx, w.s, rec.Account, rec.App, rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	inc, err := provision.Incarnation(got.Account, got.App, got.Host, got.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: got.Account, App: got.App, Host: got.Host, Incarnation: inc}
	mctx, err := provision.WithReplicaAssignmentManifest(ctx, *got, &release.Manifest{Schema: 1, App: "shop", Version: "v2", Kind: "binary", Stateless: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provision.SetRecordReplicaAssignment(mctx, w.s, id, replicas.Expect{Incarnation: inc, Region: got.Region, RecordSeq: got.RecordSeq}, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}}); err != nil {
		t.Fatal(err)
	}
	return &replicaInstance{w: w, id: id, rec: *got}
}

func (in *replicaInstance) record() *provision.Record {
	in.w.t.Helper()
	rec, err := provision.GetRecord(context.Background(), in.w.s, in.id.Account, in.id.App, in.id.Host)
	if err != nil {
		in.w.t.Fatal(err)
	}
	return rec
}

func (in *replicaInstance) deploy() *replicas.Deploy { return in.record().ReplicaDeploy }

// retire moves box out of the assignment, as placement does after a loss.
func (in *replicaInstance) retire(box string) {
	t := in.w.t
	t.Helper()
	rec := in.record()
	ctx, err := provision.WithReplicaAssignmentManifest(provision.WithRecordSequence(context.Background()), *rec, &release.Manifest{Schema: 1, App: "shop", Version: "v2", Kind: "binary", Stateless: true})
	if err != nil {
		t.Fatal(err)
	}
	a := rec.ReplicaAssignment
	next := replicas.Assignment{Revision: a.Revision, Desired: a.Desired, Retiring: []string{box}}
	for _, b := range a.Boxes {
		if b != box {
			next.Boxes = append(next.Boxes, b)
		}
	}
	if _, err := provision.SetRecordReplicaAssignment(ctx, in.w.s, in.id, replicas.Expect{Incarnation: in.id.Incarnation, Region: rec.Region, RecordSeq: rec.RecordSeq, Revision: a.Revision}, next); err != nil {
		t.Fatal(err)
	}
}

// replicaBox is one box's activator and its coordination client.
type replicaBox struct {
	r      *releaseRig
	client *CoordinationClient
	mints  int
	book   map[string]string // a populated local book: host -> selected ID
}

// box wires a release rig for in on label through the real record writers.
// Its selector is a book: it adopts the durable attempt for the target, or
// keeps its own selection, and mints only for a requested retry or a new
// target, as rollout.FailureBook.ReplicaDeployID does.
func (in *replicaInstance) box(label, boot string) *replicaBox {
	w := in.w
	r := newReleaseRig(w.t)
	if in.id.Host != r.rt.Host {
		r.a.mu.Lock()
		delete(r.a.entries, r.rt.Host)
		r.rt.Host = in.id.Host
		r.e.host, r.e.route.Host = in.id.Host, in.id.Host
		r.a.entries[in.id.Host] = r.e
		r.a.mu.Unlock()
	}
	exchange := func(ctx context.Context, id replicas.Identity, change replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		rec, err := provision.SetRecordCoordinator(ctx, w.s, id, change, w.now())
		if err != nil {
			return replicas.CoordinatorReply{}, err
		}
		// Remaining is read after the write, as handleReplicaCoordinator
		// does: the writer stamps ExpiresAt from its own later clock, so
		// measuring from before the write overstates it by the write's
		// duration, and a slow write reads past the TTL and fences.
		return replicas.CoordinatorReply{Lease: *rec.Coordinator, RemainingMS: max(0, rec.Coordinator.ExpiresAt.Sub(w.now()).Milliseconds())}, nil
	}
	releaseState := func(ctx context.Context, id replicas.Identity, change replicas.ReleaseChange) (replicas.Deploy, error) {
		current, err := provision.GetRecord(ctx, w.s, id.Account, id.App, id.Host)
		if err != nil {
			return replicas.Deploy{}, err
		}
		next := replicas.Deploy{ID: change.ID, Incarnation: id.Incarnation, Term: change.Term, Target: change.Target, Phase: change.Op, RetryOf: change.RetryOf}
		if next.Phase == "begin" {
			next.Phase = "pending"
		}
		if current.ReplicaDeploy != nil && current.ReplicaDeploy.ID == next.ID {
			next.Previous = current.ReplicaDeploy.Previous
		}
		rec, err := provision.SetRecordReplicaRelease(ctx, w.s, id, change.Revision, next)
		if err != nil {
			return replicas.Deploy{}, err
		}
		return *rec.ReplicaDeploy, nil
	}
	b := &replicaBox{r: r, client: NewCoordinatorClient(label, boot, exchange, releaseState), book: map[string]string{}}
	r.a.Coordinator = b.client
	r.a.ObserveReplicaRelease = func(context.Context, registry.Route) (replicas.Identity, replicas.Build, *replicas.Deploy, error) {
		return in.id, replicas.Build{Version: r.id.Version, Digest: worldTarget.Digest}, in.deploy(), nil
	}
	var mu sync.Mutex
	r.a.ReplicaDeployID = func(id replicas.Identity, target replicas.Build, observed *replicas.Deploy) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if d := replicas.DurableAttempt(observed, id.Incarnation, target); d != nil {
			b.book[id.Host] = d.ID
			return d.ID, nil
		}
		if sel := b.book[id.Host]; sel != "" && (observed == nil || sel != observed.ID) {
			return sel, nil
		}
		b.mints++
		b.book[id.Host] = label + "-" + id.Host + "-mint-" + string(rune('0'+b.mints))
		return b.book[id.Host], nil
	}
	return b
}

// prepare is the production path: prepareStateless's selector call.
func (b *replicaBox) prepare() error {
	_, err := b.r.a.prepareStatelessRelease(context.Background(), b.r.rt, b.r.id, b.r.a.ReplicaDeployID)
	return err
}

// loseTerm makes the client's held authority expire now.
func (b *replicaBox) loseTerm() {
	b.client.mu.Lock()
	b.client.now = func() time.Time { return time.Now().Add(time.Hour) }
	b.client.mu.Unlock()
}

// targetStarts counts swap permits and orders: a copy starts the target
// only on one.
func targetStarts(d *replicas.Deploy) int {
	if d == nil {
		return 0
	}
	return len(d.Swap.Order) + len(d.Swap.Completed)
}

// TestReplicaReleaseCoordinatorDiesBeforeCommit: the coordinator persists
// releasing, runs the migration, then loses its term before the success
// CAS. No copy moves, the phase ends unknown and terminal, no other box
// reruns the command, and only an explicit retry starts another attempt.
func TestReplicaReleaseCoordinatorDiesBeforeCommit(t *testing.T) {
	w := newReplicaWorld(t)
	in := w.instance("shop.example.com")
	a := in.box("a", "boot-a")
	migrations := 0
	a.r.b.onStart = func() {
		if d := in.deploy(); d == nil || d.Phase != "releasing" {
			t.Error("releasing was not durable before the command")
		}
		migrations++
		a.loseTerm()
	}
	a.r.b.unit.done("1", "0", "success")
	if err := a.prepare(); !errors.Is(err, ErrReplicaReleaseUnknown) {
		t.Fatalf("lost term: %v", err)
	}
	first := in.deploy()
	if first.Phase != "releasing" {
		t.Fatalf("success written without a term: %+v", first)
	}
	// Placement moves the dead coordinator out; b takes over after expiry.
	in.retire("a")
	w.offset.Store(int64(replicas.CoordinatorTTL + time.Minute))
	b := in.box("b", "boot-b")
	b.book[in.id.Host] = "b-stale-selection"
	for i := 0; i < 3; i++ {
		if err := b.prepare(); !errors.Is(err, ErrReplicaReleaseUnknown) {
			t.Fatalf("successor %d: %v", i, err)
		}
	}
	d := in.deploy()
	phase, automaticRuns, starts := d.Phase, a.r.b.startCount()+b.r.b.startCount(), targetStarts(d)
	if phase != "unknown" || automaticRuns != 1 || starts != 0 {
		t.Fatal("unknown release was treated as success or retried")
	}
	if d.ID != first.ID || b.mints != 0 || migrations != 1 {
		t.Fatalf("successor replaced the attempt: %+v mints=%d", d, b.mints)
	}
	// The explicit retry is durable; the coordinator mints once and may repeat.
	if _, err := provision.RequestRecordReplicaRetry(context.Background(), w.s, in.id, first.ID, "request-1"); err != nil {
		t.Fatal(err)
	}
	b.r.b.unit.done("1", "0", "success")
	if err := b.prepare(); err != nil {
		t.Fatal(err)
	}
	d = in.deploy()
	if d.Phase != "released" || d.ID == first.ID || d.RetryOf != first.ID || b.r.b.startCount() != 1 || b.mints != 1 {
		t.Fatalf("explicit retry: %+v runs=%d mints=%d", d, b.r.b.startCount(), b.mints)
	}
	if err := b.prepare(); err != nil || b.r.b.startCount() != 1 || b.mints != 1 {
		t.Fatal("released retry reran")
	}
}

// TestReplicaReleaseOncePerInstanceBuild: two instances run independently;
// two copies of one instance run once; a duplicate notification or a
// restarted coordinator runs nothing more; a release-free binary runs no
// command at all.
func TestReplicaReleaseOncePerInstanceBuild(t *testing.T) {
	w := newReplicaWorld(t)
	shop, other := w.instance("shop.example.com"), w.instance("www.example.com")
	shopA, shopB, otherA := shop.box("a", "boot-a"), shop.box("b", "boot-b"), other.box("a", "boot-a2")
	for _, b := range []*replicaBox{shopA, otherA} {
		b.r.b.unit.done("1", "0", "success")
		if err := b.prepare(); err != nil {
			t.Fatal(err)
		}
	}
	if shop.deploy().ID == other.deploy().ID || shop.deploy().Phase != "released" || other.deploy().Phase != "released" {
		t.Fatalf("instances share a run: %+v %+v", shop.deploy(), other.deploy())
	}
	// The second copy adopts the passed release without coordination.
	if err := shopB.prepare(); err != nil {
		t.Fatal(err)
	}
	// Duplicate notifications, and the coordinator after a restart.
	restarted := shop.box("a", "boot-a-restarted")
	for _, b := range []*replicaBox{shopA, shopA, restarted, shopB} {
		if err := b.prepare(); err != nil {
			t.Fatal(err)
		}
	}
	if runs := shopA.r.b.startCount() + shopB.r.b.startCount() + restarted.r.b.startCount(); runs != 1 || otherA.r.b.startCount() != 1 {
		t.Fatalf("runs: shop %d other %d", runs, otherA.r.b.startCount())
	}
	if shopB.mints+restarted.mints != 0 || shopB.client.HeldTerm(shop.id) != "" || restarted.client.HeldTerm(shop.id) != "" {
		t.Fatal("a passed release was coordinated again")
	}
	// A release-free binary records a passed release with zero commands.
	free := w.instance("free.example.com").box("a", "boot-free")
	delete(free.r.b.procs, release.ProcessRelease)
	if err := free.prepare(); err != nil || free.r.b.startCount() != 0 {
		t.Fatalf("release-free: %v runs=%d", err, free.r.b.startCount())
	}
}

// TestReplicaReleaseTakeoverAdoptsDurableAttempt (R9): a coordinator
// takeover by a box whose book holds its own selection adopts the record's
// attempt after failed, unknown and done, runs no command and mints no ID;
// a stale selection over a dead term's pending attempt is refused by the
// writer before any command.
func TestReplicaReleaseTakeoverAdoptsDurableAttempt(t *testing.T) {
	for _, end := range []string{"failed", "unknown", "done", "pending"} {
		t.Run(end, func(t *testing.T) {
			w := newReplicaWorld(t)
			in := w.instance("shop.example.com")
			a := in.box("a", "boot-a")
			switch end {
			case "failed":
				a.r.b.unit.done("1", "7", "exit-code")
			case "unknown":
				a.r.b.unit.done("1", "0", "success")
				a.r.b.onStart = a.loseTerm
			case "done":
				a.r.b.unit.done("1", "0", "success")
			}
			if end == "pending" {
				// Begin persisted; the box dies before command admission.
				if _, err := a.client.Acquire(context.Background(), in.id); err != nil {
					t.Fatal(err)
				}
				if _, err := a.client.ReleaseState(context.Background(), in.id, replicas.ReleaseChange{Op: "begin", ID: "a-attempt", Target: worldTarget}); err != nil {
					t.Fatal(err)
				}
			} else {
				_ = a.prepare()
			}
			if end == "done" {
				assignmentDone(t, w, in)
			}
			attempt := in.deploy()
			runs := a.r.b.startCount()
			in.retire("a")
			w.offset.Store(int64(replicas.CoordinatorTTL + time.Minute))
			b := in.box("b", "boot-b")
			b.book[in.id.Host] = "b-populated-book"
			b.r.b.unit.done("1", "0", "success")
			err := b.prepare()
			d := in.deploy()
			switch end {
			case "failed":
				if !errors.Is(err, errReplicaReleaseFailed) {
					t.Fatalf("takeover: %v", err)
				}
			case "unknown":
				if !errors.Is(err, ErrReplicaReleaseUnknown) || d.Phase != "unknown" {
					t.Fatalf("takeover: %v %+v", err, d)
				}
			case "done":
				if err != nil || d.Phase != "done" {
					t.Fatalf("takeover: %v %+v", err, d)
				}
			case "pending":
				// The successor retakes the same attempt and runs it once.
				if err != nil || d.Phase != "released" || b.r.b.startCount() != 1 {
					t.Fatalf("pending retake: %v %+v", err, d)
				}
			}
			if d.ID != attempt.ID || b.mints != 0 || b.book[in.id.Host] != attempt.ID && end == "pending" {
				t.Fatalf("takeover replaced the attempt: %+v mints=%d book=%v", d, b.mints, b.book)
			}
			if end != "pending" && (b.r.b.startCount() != 0 || a.r.b.startCount() != runs) {
				t.Fatal("takeover reran the command")
			}
		})
	}
}

// assignmentDone closes in's passed release through the swap writer.
func assignmentDone(t *testing.T, w *replicaWorld, in *replicaInstance) {
	t.Helper()
	rec := in.record()
	d, term := rec.ReplicaDeploy, rec.Coordinator.Term
	apply := func(c replicas.DeployChange) {
		c.ID, c.Target = d.ID, d.Target
		rec, err := provision.SetRecordReplicaDeploy(context.Background(), w.s, in.id, d.Revision, c, time.Now())
		if err != nil {
			t.Fatalf("%s: %v", c.Op, err)
		}
		d = rec.ReplicaDeploy
	}
	apply(replicas.DeployChange{Op: "order", Term: term, Box: "a", Order: []string{"a", "b"}})
	for _, box := range []string{"a", "b"} {
		apply(replicas.DeployChange{Op: "permit", Term: term, Box: "a", Grant: box})
		apply(replicas.DeployChange{Op: "ack", Box: box, Permit: d.Swap.Permit, Switched: true})
	}
	apply(replicas.DeployChange{Op: "done", Term: term, Box: "a"})
}

// TestReplicaDeployFailedRelease: on a nonzero exit, a timeout, an
// unreadable result or an unproven stop, the attempt ends failed or
// unknown, no copy is ordered or permitted, the other copy stays on its
// build without running anything, and LastGood keeps the last passed build.
func TestReplicaDeployFailedRelease(t *testing.T) {
	for _, kind := range []string{"exit", "timeout", "unreadable", "unproven"} {
		t.Run(kind, func(t *testing.T) {
			w := newReplicaWorld(t)
			in := w.instance("shop.example.com")
			a := in.box("a", "boot-a")
			switch kind {
			case "exit":
				a.r.b.unit.done("1", "7", "exit-code")
			case "timeout":
				p := a.r.b.procs[release.ProcessRelease]
				p.TimeoutSec = 1
				a.r.b.procs[release.ProcessRelease] = p
			case "unreadable":
				a.r.b.unit.done("", "", "")
			case "unproven":
				a.r.b.unit.settle = func(int) error { return ErrStillRunning }
				a.r.b.unit.done("1", "0", "success")
			}
			if err := a.prepare(); err == nil {
				t.Fatal("failed release reported success")
			}
			d := in.deploy()
			if d.Phase != "failed" && d.Phase != "unknown" && !(kind == "unproven" && d.Phase == "releasing") {
				t.Fatalf("phase %s", d.Phase)
			}
			if targetStarts(d) != 0 || d.LastGood != (replicas.Build{}) {
				t.Fatalf("a copy was allowed onto the target: %+v", d)
			}
			b := in.box("b", "boot-b")
			if err := b.prepare(); err == nil || b.r.b.startCount() != 0 {
				t.Fatalf("other copy moved: %v runs=%d", err, b.r.b.startCount())
			}
			if a.r.b.startCount() != 1 {
				t.Fatalf("runs %d", a.r.b.startCount())
			}
		})
	}
}
