package host

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/rollout"
)

// deployStoreWorld is one record assigned to boxes a and b, coordinated by
// a, with deploy-2's release passed, behind the real typed swap writer.
type deployStoreWorld struct {
	t    *testing.T
	s    release.Store
	id   replicas.Identity
	term string
}

// reassign replaces the assignment, as console placement does between permits.
func (w *deployStoreWorld) reassign(next replicas.Assignment) {
	w.t.Helper()
	rec := w.record()
	ctx, err := provision.WithReplicaAssignmentManifest(provision.WithRecordSequence(context.Background()), rec, &release.Manifest{Schema: 1, App: "shop", Version: "v2", Kind: "binary", Stateless: true})
	if err != nil {
		w.t.Fatal(err)
	}
	next.Revision = rec.ReplicaAssignment.Revision
	if _, err := provision.SetRecordReplicaAssignment(ctx, w.s, w.id, replicas.Expect{Incarnation: w.id.Incarnation, Region: rec.Region, RecordSeq: rec.RecordSeq, Revision: rec.ReplicaAssignment.Revision}, next); err != nil {
		w.t.Fatal(err)
	}
}

func newDeployStoreWorld(t *testing.T) *deployStoreWorld {
	t.Helper()
	return newDeployStoreWorldAt(t, "pending", "releasing", "released")
}

// newDeployStoreWorldAt is newDeployStoreWorld with deploy-2 taken
// through phases only.
func newDeployStoreWorldAt(t *testing.T, phases ...string) *deployStoreWorld {
	t.Helper()
	ctx := provision.WithRecordSequence(context.Background())
	s := release.NewDirStore(t.TempDir())
	rec := provision.Record{Schema: 1, Account: "acme", App: "shop", Host: "shop.example.com", Slug: "shop", Channel: "edge", Region: "fleet/pi", Hibernate: new(bool), CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	if err := provision.CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	got, err := provision.GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	inc, _ := provision.Incarnation(got.Account, got.App, got.Host, got.CreatedAt)
	id := replicas.Identity{Account: got.Account, App: got.App, Host: got.Host, Incarnation: inc}
	mctx, err := provision.WithReplicaAssignmentManifest(ctx, *got, &release.Manifest{Schema: 1, App: "shop", Version: "v2", Kind: "binary", Stateless: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provision.SetRecordReplicaAssignment(mctx, s, id, replicas.Expect{Incarnation: inc, Region: got.Region, RecordSeq: got.RecordSeq}, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}}); err != nil {
		t.Fatal(err)
	}
	r, err := provision.SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "a", BootID: "boot"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w := &deployStoreWorld{t: t, s: s, id: id, term: r.Coordinator.Term}
	var revision uint64
	for _, phase := range phases {
		r, err = provision.SetRecordReplicaRelease(ctx, s, id, revision, replicas.Deploy{ID: "deploy-2", Incarnation: inc, Term: w.term, Target: replicas.Build{Version: "v2", Digest: "canonical-2"}, Phase: phase})
		if err != nil {
			t.Fatal(err)
		}
		revision = r.ReplicaDeploy.Revision
	}
	return w
}

func (w *deployStoreWorld) record() provision.Record {
	w.t.Helper()
	rec, err := provision.GetRecord(context.Background(), w.s, w.id.Account, w.id.App, w.id.Host)
	if err != nil {
		w.t.Fatal(err)
	}
	return *rec
}

// deployStoreClient stands in for the console's /deploy: it orders the
// assigned boxes and writes through the typed writer. lose drops the reply
// of the next committed transition.
type deployStoreClient struct {
	w     *deployStoreWorld
	mu    sync.Mutex
	calls []replicas.DeployChange
	lose  bool
}

func (c *deployStoreClient) Transition(ctx context.Context, id replicas.Identity, change replicas.DeployChange) (replicas.Deploy, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, change)
	if change.Op == "order" {
		change.Order = slices.Clone(c.w.record().ReplicaAssignment.Boxes)
	}
	rec, err := provision.SetRecordReplicaDeploy(ctx, c.w.s, id, change.Revision, change, time.Now())
	if err != nil {
		return replicas.Deploy{}, err
	}
	if c.lose {
		c.lose = false
		return replicas.Deploy{}, replicas.ErrConsoleUnreachable
	}
	return *rec.ReplicaDeploy, nil
}

type fixedTerm string

func (f fixedTerm) HeldTerm(replicas.Identity) string { return string(f) }

func (w *deployStoreWorld) ack(box string) {
	w.t.Helper()
	d := w.record().ReplicaDeploy
	if _, err := provision.SetRecordReplicaDeploy(context.Background(), w.s, w.id, d.Revision, replicas.DeployChange{Op: "ack", ID: d.ID, Box: box, Target: d.Target, Permit: d.Swap.Permit, Switched: true}, time.Now()); err != nil {
		w.t.Fatal(err)
	}
}

// TestReplicaDeployWorkerOrdersOnePermitAtATime: the coordinator's worker
// orders the copies, grants one permit and waits for its ack before the
// next, closes the deploy, and after a lost reply rereads the record rather
// than repeating a step.
func TestReplicaDeployWorkerOrdersOnePermitAtATime(t *testing.T) {
	w := newDeployStoreWorld(t)
	client := &deployStoreClient{w: w}
	worker := newReplicaDeployWorker(client, "a", nil)
	worker.terms = fixedTerm(w.term)
	clock := time.Now()
	worker.now = func() time.Time { return clock }
	pass := func() {
		worker.Note(w.record())
		worker.Pass(context.Background())
	}
	pass()
	if d := w.record().ReplicaDeploy; !slices.Equal(d.Swap.Order, []string{"a", "b"}) {
		t.Fatalf("order: %+v", d.Swap)
	}
	// The coordinator is itself first in label order; its permit goes out.
	client.lose = true
	pass()
	if d := w.record().ReplicaDeploy; d.Swap.ActiveBox != "a" {
		t.Fatalf("permit: %+v", d.Swap)
	}
	// The lost reply is reconciled by the record, not by a second request.
	calls := len(client.calls)
	clock = clock.Add(time.Hour)
	pass()
	pass()
	if len(client.calls) != calls {
		t.Fatalf("a step repeated while its permit was open: %+v", client.calls[calls:])
	}
	w.ack("a")
	pass()
	if d := w.record().ReplicaDeploy; d.Swap.ActiveBox != "b" || !slices.Equal(d.Swap.Completed, []string{"a"}) {
		t.Fatalf("second permit: %+v", d.Swap)
	}
	pass()
	if d := w.record().ReplicaDeploy; d.Swap.ActiveBox != "b" {
		t.Fatal("a second permit was granted before the ack")
	}
	w.ack("b")
	pass()
	if d := w.record().ReplicaDeploy; d.Phase != "done" {
		t.Fatalf("done: %+v", d)
	}
	calls = len(client.calls)
	pass()
	if len(client.calls) != calls {
		t.Fatal("a closed deploy kept moving")
	}
	// A box without the term moves nothing.
	other := newReplicaDeployWorker(client, "b", nil)
	other.terms = fixedTerm("")
	other.Note(w.record())
	other.Pass(context.Background())
	if len(client.calls) != calls {
		t.Fatal("a box without the term sent a transition")
	}
}

// TestReplicaDeployPermitReachesWorkerThroughReconcile (R7): a permit that
// lands while no launch attempt runs reaches the permit's box through the
// production reconcile observation and the fast tick; the placement worker
// keeps its own observation of the same record.
func TestReplicaDeployPermitReachesWorkerThroughReconcile(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	acct := domains.Sqid(4242)
	manifest, _ := json.Marshal(map[string]any{"id": 4242, "sqid": acct, "name": "shop", "created_at": time.Now().UTC()})
	if _, err := s.Put(ctx, domains.AccountManifestKey(acct), manifest, ""); err != nil {
		t.Fatal(err)
	}
	rec := provision.Record{Schema: 1, Account: acct, App: "shop", Host: "shop.example.com", Slug: "shop", Channel: "edge", Region: "fleet/pi", CreatedAt: time.Now().UTC(), RecordSeq: 3, Hibernate: new(bool),
		ReplicaAssignment: &replicas.Assignment{Revision: 1, Desired: 2, Boxes: []string{"a", "b"}}}
	inc, _ := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	rec.ReplicaDeploy = &replicas.Deploy{ID: "deploy-2", Incarnation: inc, Target: replicas.Build{Version: "v2", Digest: "canonical-2"}, Phase: "released", Swap: replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 7}, Revision: 7}
	raw, _ := json.Marshal(rec)
	if _, err := s.Put(ctx, provision.RecordKey(acct, rec.App, rec.Host), raw, ""); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	dd := t.TempDir()
	getenv := func(k string) string {
		switch k {
		case "CARLOS_REGION":
			return "fleet/pi"
		case "CARLOS_FLEET":
			return "pi"
		case "CARLOS_FLEET_BOX":
			return "b"
		case "CARLOS_DATA_DIR":
			return dd
		}
		return ""
	}
	permits := make(chan provision.Record, 4)
	worker := newReplicaDeployWorker(&deployStoreClient{}, "b", nil)
	worker.step = func(r provision.Record) (rollout.ReplicaAnswer, bool) {
		select {
		case permits <- r:
		default:
		}
		return rollout.ReplicaAnswer{}, false
	}
	pctx, pcancel := context.WithCancel(ctx)
	placement := &replicaPlacementWorker{box: "b", ctx: pctx, cancel: pcancel, reg: reg}
	armedReplicaDeploy.Store(worker)
	armedReplicaPlacement.Store(placement)
	defer func() {
		armedReplicaDeploy.Store(nil)
		armedReplicaPlacement.Store(nil)
		worker.close()
		placement.close()
	}()
	cfg := BoxProvisionConfig(reg, getenv, nil, nil)
	cfg.Layout = flatLayout
	if cfg.ReplicaObserved == nil {
		t.Fatal("the reconcile pass does not report replica records")
	}
	if err := reconcileSerializedWith(ctx, s, reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	placement.mu.Lock()
	_, placed := placement.pending[rec.Host]
	placement.mu.Unlock()
	if !placed {
		t.Fatal("placement worker lost its observation")
	}
	d := &fastDeps{reg: reg, store: s, fullPass: func(context.Context) {}}
	fastTick(ctx, d, time.Now())
	select {
	case got := <-permits:
		if got.ReplicaDeploy.Swap.ActiveBox != "b" || got.ReplicaDeploy.Swap.Permit != 7 {
			t.Fatalf("permit: %+v", got.ReplicaDeploy)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the permit never reached the box's worker")
	}
}

// TestReplicaDeployWorkerHaltsOnRemovedBox: a box placement removes
// between an ack and the next permit is never asked for; the coordinator
// persists a halt and stops there, leaving the attempt to an explicit retry.
func TestReplicaDeployWorkerHaltsOnRemovedBox(t *testing.T) {
	w := newDeployStoreWorld(t)
	client := &deployStoreClient{w: w}
	worker := newReplicaDeployWorker(client, "a", nil)
	worker.terms = fixedTerm(w.term)
	pass := func() {
		worker.Note(w.record())
		worker.Pass(context.Background())
	}
	pass() // order
	pass() // permit a
	w.ack("a")
	// Placement removes b between a's ack and b's permit.
	w.reassign(replicas.Assignment{Desired: 1, Boxes: []string{"a"}, Retiring: []string{"b"}})
	pass()
	d := w.record().ReplicaDeploy
	if !d.Swap.Halted || d.Swap.ActiveBox != "" || d.Phase != "released" || !slices.Equal(d.Swap.Completed, []string{"a"}) || !replicas.Retryable(d) {
		t.Fatalf("removed box did not halt the deploy: %+v", d)
	}
	calls := len(client.calls)
	pass()
	if len(client.calls) != calls {
		t.Fatal("a halted deploy kept moving")
	}
	for _, c := range client.calls {
		if c.Op == "permit" && c.Grant == "b" {
			t.Fatal("a permit was asked for a removed box")
		}
	}
}
