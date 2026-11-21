package host

// Fleet box restart (plan 2026-11-21-fleet-restart-wake, Task 2): a
// restarted agent's lifetime index is empty until its first reconcile
// scan. A stateless launch's record observation (replicaRecordFacts) reads
// the record live on an index miss instead of refusing, never writes the
// index, and the exec gate's fresh record read (R1) still decides.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// countedFacts counts the live record reads a replicaRecordFacts makes.
func countedFacts(n *atomic.Int64, read func(context.Context, registry.Route) (activator.RecordFacts, error)) func(context.Context, registry.Route) (activator.RecordFacts, error) {
	return func(ctx context.Context, rt registry.Route) (activator.RecordFacts, error) {
		n.Add(1)
		return read(ctx, rt)
	}
}

// The observation: an index hit answers with no read; a miss reads the
// record once, as Record does, and leaves the index as it was; an absent
// record, another instance's record and a sidecar keep the refusal; a
// failed read is the store's own error, not a refusal (review round 1
// P2-1), so an always-on instance backs off as for any store outage.
func TestReplicaRecordFactsReadsLiveOnIndexMiss(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	rec := provision.Record{Schema: 1, Account: "bab", App: "shop", Host: "shop.example.com", Channel: "edge", Runtime: registry.RuntimeRootfsV1, CreatedAt: time.Unix(1700000000, 0).UTC()}
	if err := provision.CreateRecord(ctx, store, rec); err != nil {
		t.Fatal(err)
	}
	open := func(context.Context) (release.Store, error) { return store, nil }
	var reads atomic.Int64
	index := &provision.LifetimeIndex{}
	read := replicaRecordFacts(index, countedFacts(&reads, haRecordFacts(open, nil)))
	rt := registry.Route{Account: rec.Account, App: rec.App, Host: rec.Host, Kind: "instance"}

	stored, err := provision.GetRecord(ctx, store, rec.Account, rec.App, rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	want, err := activator.RecordFactsOf(*stored)
	if err != nil {
		t.Fatal(err)
	}
	got, err := read(ctx, rt)
	if err != nil || got.Identity != want.Identity || got.ID != want.ID {
		t.Fatalf("index miss: %+v %v, want the record's facts %+v", got, err, want)
	}
	if reads.Load() != 1 {
		t.Fatalf("index miss: %d live reads, want 1", reads.Load())
	}
	if _, ok := index.ReplicaRecord(rec.Host); ok {
		t.Fatal("the live read wrote the index")
	}
	if _, ok := index.Lookup(rec.Host); ok {
		t.Fatal("the live read wrote a lifetime entry")
	}

	index.Merge(map[string]provision.Record{rec.Host: *stored})
	if got, err := read(ctx, rt); err != nil || got.Identity != want.Identity {
		t.Fatalf("index hit: %+v %v", got, err)
	}
	other := rt
	other.App = "other"
	if _, err := read(ctx, other); !errors.Is(err, replicas.ErrFenced) {
		t.Fatalf("index hit for another app: %v, want replicas.ErrFenced", err)
	}
	if reads.Load() != 1 {
		t.Fatalf("an index hit read the record: %d live reads", reads.Load())
	}

	absent := rt
	absent.Host = "blog.example.com"
	if _, err := read(ctx, absent); !errors.Is(err, replicas.ErrFenced) {
		t.Fatalf("absent record: %v, want replicas.ErrFenced", err)
	}
	if _, ok := index.ReplicaRecord(absent.Host); ok {
		t.Fatal("an absent record's read wrote the index")
	}
	unreachable := errors.New("store unreachable")
	failing := replicaRecordFacts(&provision.LifetimeIndex{}, func(context.Context, registry.Route) (activator.RecordFacts, error) {
		return activator.RecordFacts{}, unreachable
	})
	if _, err := failing(ctx, rt); !errors.Is(err, unreachable) || errors.Is(err, replicas.ErrFenced) {
		t.Fatalf("failed read: %v, want the store's error and no refusal", err)
	}
	foreign := replicaRecordFacts(&provision.LifetimeIndex{}, func(context.Context, registry.Route) (activator.RecordFacts, error) {
		f := want
		f.Identity.Account = "other"
		return f, nil
	})
	if _, err := foreign(ctx, rt); !errors.Is(err, replicas.ErrFenced) {
		t.Fatalf("another instance's record: %v, want replicas.ErrFenced", err)
	}
	var sidecarReads atomic.Int64
	sidecar := registry.Route{Account: rec.Account, App: rec.App, Host: "mail.shop.bab.example.com", Kind: "sidecar"}
	if _, err := replicaRecordFacts(&provision.LifetimeIndex{}, countedFacts(&sidecarReads, haRecordFacts(open, nil)))(ctx, sidecar); !errors.Is(err, replicas.ErrFenced) || sidecarReads.Load() != 0 {
		t.Fatalf("sidecar: %v after %d reads, want replicas.ErrFenced with none", err, sidecarReads.Load())
	}
}

// A record that stays absent is read at most once per replicaMissPace for
// its host, however many wakes (resident ticks and requests alike, which
// share the closure) ask meanwhile; another host is not held by it; an
// index answer clears the memo, and a store error is never memoised.
func TestReplicaRecordMissIsPacedPerHost(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	memo := &replicaMissMemo{now: func() time.Time { return now }}
	index := &provision.LifetimeIndex{}
	var reads atomic.Int64
	var storeDown atomic.Bool
	live := func(_ context.Context, rt registry.Route) (activator.RecordFacts, error) {
		reads.Add(1)
		if storeDown.Load() {
			return activator.RecordFacts{}, errors.New("store unreachable")
		}
		return activator.RecordFacts{}, fmt.Errorf("dirstore: %s: %w", rt.Host, os.ErrNotExist)
	}
	rt := registry.Route{Account: "bab", App: "shop", Host: "shop.example.com", Kind: "instance"}
	// 15 ticks 2 s apart (30 s), each with a request wake beside it.
	for i := 0; i < 15; i++ {
		for j := 0; j < 2; j++ {
			if _, err := replicaRecordObservation(ctx, index, live, memo, rt); !errors.Is(err, replicas.ErrFenced) {
				t.Fatalf("tick %d: %v, want the refusal", i, err)
			}
		}
		if i < 14 {
			now = now.Add(2 * time.Second)
		}
	}
	if reads.Load() != 1 {
		t.Fatalf("an absent record read %d times in one window, want 1", reads.Load())
	}
	other := rt
	other.Host = "blog.example.com"
	replicaRecordObservation(ctx, index, live, memo, other)
	if reads.Load() != 2 {
		t.Fatalf("another host held by this one's memo: %d reads", reads.Load())
	}
	now = now.Add(2 * time.Second) // 30 s since the first read
	replicaRecordObservation(ctx, index, live, memo, rt)
	if reads.Load() != 3 {
		t.Fatalf("no read once the window passed: %d reads", reads.Load())
	}
	rec := provision.Record{Account: rt.Account, App: rt.App, Host: rt.Host, CreatedAt: now}
	index.Merge(map[string]provision.Record{rt.Host: rec})
	if _, err := replicaRecordObservation(ctx, index, live, memo, rt); err != nil {
		t.Fatalf("index hit: %v", err)
	}
	if memo.held(rt.Host) {
		t.Fatal("an index answer left the host memoised")
	}
	index.Replace(nil)
	storeDown.Store(true)
	for i := 0; i < 3; i++ {
		if _, err := replicaRecordObservation(ctx, index, live, memo, rt); err == nil || errors.Is(err, replicas.ErrFenced) {
			t.Fatalf("store error %d: %v, want the error, not a refusal", i, err)
		}
	}
	if reads.Load() != 6 || memo.held(rt.Host) {
		t.Fatalf("a store error was memoised: %d reads, held %v", reads.Load(), memo.held(rt.Host))
	}
}

// barrierStore holds every call of the reconcile pass it serves until
// release closes or the call's context ends. entered closes on the first.
type barrierStore struct {
	release.Store
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (s *barrierStore) wait(ctx context.Context) error {
	s.once.Do(func() { close(s.entered) })
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *barrierStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := s.wait(ctx); err != nil {
		return nil, "", err
	}
	return s.Store.Get(ctx, key)
}

func (s *barrierStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if err := s.wait(ctx); err != nil {
		return "", err
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *barrierStore) List(ctx context.Context, prefix string) ([]string, error) {
	if err := s.wait(ctx); err != nil {
		return nil, err
	}
	return s.Store.List(ctx, prefix)
}

func (s *barrierStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	if err := s.wait(ctx); err != nil {
		return nil, err
	}
	return s.Store.ListDirs(ctx, prefix)
}

func (s *barrierStore) Delete(ctx context.Context, key string) error {
	if err := s.wait(ctx); err != nil {
		return err
	}
	return s.Store.Delete(ctx, key)
}

// restartBackend is failedReleaseBackend that runs beforeExec just before
// a generation's exec seam (the gate StartStaged asks) and says on started
// each build whose generation started.
type restartBackend struct {
	*failedReleaseBackend
	beforeExec func()
	started    chan string
}

func (b *restartBackend) StartStaged(ctx context.Context, rt registry.Route, g activator.Gen) (activator.Gen, activator.Proc, error) {
	if b.beforeExec != nil {
		b.beforeExec()
	}
	g, p, err := b.failedReleaseBackend.StartStaged(ctx, rt, g)
	if err == nil {
		b.started <- g.Build
	}
	return g, p, err
}

func (b *restartBackend) StartGenExe(ctx context.Context, rt registry.Route, n uint64, stateless bool, id release.StagedIdentity) (activator.Proc, activator.Gen, error) {
	g, p, err := b.StartStaged(ctx, rt, activator.Gen{N: n, Build: id.Version, StagedPath: id.StagedPath, Digest: id.Digest})
	return p, g, err
}

// restartRig is a single-copy, always-on, stateless rootfs instance
// assigned to box "box" of fleet "pi", on that box, wired as the agent
// wires it (agent.go): Record is haRecordFacts, ReplicaRecord is
// replicaRecordFacts over the box's lifetime index with Record as its live
// read, Fleet is fleetWakeFor's for a valid identity (so the exec gate
// reads the record through Fleet.Record and checks its box label), the
// ExecBackend's instance-control and rootfs gates are ready, and the
// rollout is armed (it gives the activator its release book). Stand-ins:
// the processes are fakes, and the coordinator client is one for the
// whole test, kept across the restart (newRestartRig says why).
type restartRig struct {
	t      *testing.T
	ctx    context.Context
	dir    string
	store  release.Store
	rec    provision.Record
	rt     registry.Route
	reg    *registry.Registry
	facts  func(context.Context, registry.Route) (activator.RecordFacts, error)
	eb     *activator.ExecBackend
	be     *restartBackend
	coord  *activator.CoordinationClient
	pub    string
	events *failedReleaseEvents
	open   func(context.Context) (release.Store, error)
	// gateRead, when set, is told of every Fleet.Record read (the exec
	// gate's fresh record read on a fleet box).
	gateRead func()
	// liveErr, when set before runtime, is what every Record call answers
	// (a deployment store that cannot be read).
	liveErr error
}

// rigFleet and rigLabel are the fleet and the box the rig's instance is
// assigned to, and rigAssigned the assignment its record and row carry.
const (
	rigFleet    = "pi"
	rigLabel    = "box"
	rigAssigned = "assignment-1"
)

func newRestartRig(t *testing.T) *restartRig {
	prev := activator.GenerationsEnabled()
	activator.SetGenerations(true)
	t.Cleanup(func() { activator.SetGenerations(prev) })
	resetRollout(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	r := &restartRig{t: t, ctx: ctx, dir: t.TempDir()}
	opt := filepath.Join(r.dir, "opt")
	t.Setenv("CARLOS_OPT_DIR", opt)
	reg, err := registry.Open(filepath.Join(r.dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	r.reg = reg
	r.store = release.NewDirStore(filepath.Join(r.dir, "store"))
	hibernate := false
	r.rec = provision.Record{Hibernate: &hibernate, Schema: 1, Account: "bab", App: "shop", Host: "shop.example.com", Channel: "edge", Runtime: registry.RuntimeRootfsV1, CreatedAt: time.Now().UTC(),
		FleetBox: rigLabel, FleetBoxAt: rigAssigned}
	if err := provision.CreateRecord(ctx, r.store, r.rec); err != nil {
		t.Fatal(err)
	}
	r.open = func(context.Context) (release.Store, error) { return r.store, nil }
	r.facts = haRecordFacts(r.open, nil)
	r.eb = &activator.ExecBackend{ServedPools: testSharedPoolEvidence, DataDir: r.dir, OptDir: opt, RunDirOverride: filepath.Join(r.dir, "run"), Control: &rootfsWireControl{}, NestedOK: func() error { return nil }, RootfsOK: func(context.Context) error { return nil }, RootfsPlacement: func(context.Context, registry.Route) error { return nil }}
	r.be = &restartBackend{failedReleaseBackend: &failedReleaseBackend{plannedBackend: &plannedBackend{socket: healthySocket(t)}, failedReleaseGates: failedReleaseGates{r.eb}}, started: make(chan string, 16)}
	r.rt = registry.Route{Host: r.rec.Host, Account: r.rec.Account, App: r.rec.App, Kind: "instance", Status: "ready", Channel: r.rec.Channel, Runtime: r.rec.Runtime, CreatedAt: r.rec.CreatedAt.Unix(), Version: "A", Stateless: true, Assigned: rigAssigned, DBPath: provision.NestedDBPath(r.dir, r.rec.Host), Socket: filepath.Join(r.eb.RunDirOverride, "instances", provision.InstanceID(r.rec.Host), "app.sock")}
	data := []byte("rootfs A")
	if err := release.StageArtifact(opt, r.rec.Account, "A", r.rec.App, data); err != nil {
		t.Fatal(err)
	}
	path := release.VersionPath(opt, r.rec.Account, "A", r.rec.App)
	digest, err := release.FileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	manifest := release.Manifest{Schema: 1, App: r.rec.App, Version: "A", Kind: "binary", Stateless: true, Artifacts: map[string]release.Artifact{release.BoxPlatform(): {File: "image.squashfs", SHA256: digest}}}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Put(ctx, release.ManifestKey(r.rec.Account, r.rec.App, "A"), raw, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".manifest.json", raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(r.rt); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(r.rt.Socket), 0755); err != nil {
		t.Fatal(err)
	}
	// The box's coordinator client, renewed by its own worker and shared
	// with the backend's escrow check, as the agent wires it. A stand-in
	// across the restart: one client is kept for both lives, where a real
	// restart makes a fresh one. This witness is about the record
	// observation, and a fresh client would need the files store and the
	// complete sealed copy a real box has to let the escrow check
	// (prepareStatelessEscrow) pass. The first real roll witnesses a fresh
	// client.
	r.coord = newCoordinatorClient(r.store, "", "", rigLabel, "")
	t.Cleanup(func() { closeReplicaCoordinator(r.coord) })
	r.coord.Start(ctx)
	r.eb.Coordination = r.coord
	_, r.pub, err = release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	r.events = &failedReleaseEvents{t: t}
	return r
}

// runtime is one agent life: a Service over index, wired as the agent
// wires it, with its rollout armed. Both are stopped at the test's end.
func (r *restartRig) runtime(index *provision.LifetimeIndex, reads *atomic.Int64) *activator.Service {
	r.t.Helper()
	liveErr := r.liveErr
	record := func(ctx context.Context, rt registry.Route) (activator.RecordFacts, error) {
		if liveErr != nil {
			return activator.RecordFacts{}, liveErr
		}
		return r.facts(ctx, rt)
	}
	cfg := activator.Config{Bucket: "test", Idle: time.Hour, Record: record}
	cfg.ReplicaRecord = replicaRecordFacts(index, countedFacts(reads, cfg.Record))
	r.eb.Cfg = cfg
	svc := activator.New(cfg, r.be, r.reg)
	svc.Routes = r.reg
	fleet := fleetWakeFor(func(string) string { return "" }, FleetIdentity{Fleet: rigFleet, Label: rigLabel}, nil, r.store)
	gate := fleet.Record
	fleet.Record = func(ctx context.Context, rt registry.Route) (*provision.Record, error) {
		if r.gateRead != nil {
			r.gateRead()
		}
		return gate(ctx, rt)
	}
	svc.Fleet = fleet
	svc.MarkRootfsSwept()
	svc.Coordinator = r.coord
	svc.ObserveReplicaRelease = activator.ObservedReplicaRelease
	svc.StorageDeclaration = storageDeclaration(r.open)
	svc.Logs = r.events
	m := armRollout(r.ctx, overlapEnv(r.pub), svc, r.reg, r.dir, r.events, r.open)
	if m == nil {
		r.t.Fatal("rollout did not arm")
	}
	r.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		svc.Shutdown(ctx)
		m.Close(ctx)
	})
	return svc
}

// request is one request to the instance through svc; it answers the
// code and the build that served it.
func (r *restartRig) request(svc *activator.Service) (int, string) {
	row, err := r.reg.Get(r.rt.Host)
	if err != nil || row == nil {
		r.t.Fatalf("route: %v", err)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://"+r.rt.Host+"/", nil).WithContext(r.ctx)
	svc.ServeHTTP(w, req, *row, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		builds := r.be.builds()
		if len(builds) == 0 {
			http.Error(w, "no serving process", http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, builds[len(builds)-1])
	}))
	return w.Code, w.Body.String()
}

// awaitStart waits for the next generation start, or fails after bound.
func (r *restartRig) awaitStart(what string, bound time.Duration) string {
	r.t.Helper()
	select {
	case build := <-r.be.started:
		return build
	case <-time.After(bound):
		r.t.Fatalf("%s: no start within %s; builds=%v", what, bound, r.be.builds())
		return ""
	}
}

// firstLife runs the agent before its restart: its index holds the record
// (an earlier scan), a request wakes A, and the agent then stops.
func (r *restartRig) firstLife() {
	r.t.Helper()
	index := &provision.LifetimeIndex{}
	cur, err := provision.GetRecord(r.ctx, r.store, r.rec.Account, r.rec.App, r.rec.Host)
	if err != nil {
		r.t.Fatal(err)
	}
	index.Replace(map[string]provision.Record{r.rec.Host: *cur})
	var reads atomic.Int64
	svc := r.runtime(index, &reads)
	if code, body := r.request(svc); code != 200 || body != "A" {
		r.t.Fatalf("first life: %d %s", code, body)
	}
	r.awaitStart("first life", time.Second)
	if reads.Load() != 0 {
		r.t.Fatalf("first life: %d live reads with the index filled", reads.Load())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	svc.Shutdown(ctx)
}

// TestRestartedAgentStartsAlwaysOnBeforeFirstScan is the 2026-11-21
// restart: the agent restarts with an empty lifetime index, and its first
// reconcile pass is held at a barrier inside its record scan for the whole
// test. The always-on single-copy instance is started by the first
// resident tick all the same, from one live record read, and the index is
// still empty when it runs: the scan was not waited for, and the live read
// wrote nothing into it.
func TestRestartedAgentStartsAlwaysOnBeforeFirstScan(t *testing.T) {
	r := newRestartRig(t)
	r.firstLife()

	index := &provision.LifetimeIndex{}
	barrier := &barrierStore{Store: r.store, entered: make(chan struct{}), release: make(chan struct{})}
	scanCtx, stopScan := context.WithCancel(r.ctx)
	scanDone := make(chan error, 1)
	go func() {
		scanDone <- provision.Reconcile(scanCtx, barrier, r.reg, provision.ReconcileConfig{DataDir: t.TempDir(), Lifetimes: index})
	}()
	t.Cleanup(func() {
		stopScan()
		<-scanDone
	})
	select {
	case <-barrier.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the first reconcile pass never reached the store")
	}

	var reads atomic.Int64
	svc := r.runtime(index, &reads)
	svc.Start()
	// The first resident tick is residentPoll (2 s) after Start.
	if build := r.awaitStart("restarted agent", 15*time.Second); build != "A" {
		t.Fatalf("started %s, want A", build)
	}
	select {
	case err := <-scanDone:
		t.Fatalf("the first scan finished before the start: %v", err)
	default:
	}
	if _, ok := index.ReplicaRecord(r.rec.Host); ok {
		t.Fatal("the index holds the record: the start waited for, or wrote, the scan's observation")
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("live record reads = %d, want 1 (one per wake attempt)", n)
	}
	if code, body := r.request(svc); code != 200 || body != "A" {
		t.Fatalf("request after the start: %d %s", code, body)
	}
}

// notBackingOff fails the test if a request now is answered with the
// resident backoff: the wake just refused counted as a failure.
func (r *restartRig) notBackingOff(svc *activator.Service, what string) {
	r.t.Helper()
	if code, body := r.request(svc); code == http.StatusServiceUnavailable && strings.Contains(body, "instance is restarting") {
		r.t.Fatalf("%s: the next request meets the resident backoff: the refusal counted as a failure", what)
	}
}

// R1 after the live read, on a fleet box: between the restarted agent's
// live record read and its exec gate, the record changes under it. The
// gate's own fresh read (through Fleet.Record) refuses the launch and
// nothing starts (review round 1 P2-3).
//
// The refusal's class (P2-4): a recreated record is the stateless final
// check's ErrFenced, a refusal, so the next request meets no backoff. A
// record labelled for another box is currentWakeRoute's
// errRouteChangedUnderLease, which residentFailure counts as a failure on
// main as before this branch (refusal false below); that classification
// is not this change's, and is reported to the controller.
func TestRestartedAgentLiveReadStillMeetsTheExecGate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refusal bool
		change  func(r *restartRig) error
	}{
		{"recreated", true, func(r *restartRig) error {
			// Deleted and created again: a new lifetime, still this box's.
			if err := provision.DeleteRecord(r.ctx, r.store, r.rec.Account, r.rec.App, r.rec.Host); err != nil {
				return err
			}
			again := r.rec
			again.CreatedAt = r.rec.CreatedAt.Add(time.Minute)
			return provision.CreateRecord(r.ctx, r.store, again)
		}},
		{"moved to another box", false, func(r *restartRig) error {
			cur, etag, err := provision.GetRecordETag(r.ctx, r.store, r.rec.Account, r.rec.App, r.rec.Host)
			if err != nil {
				return err
			}
			cur.FleetBox, cur.FleetBoxAt = "other-box", "assignment-2"
			return provision.UpdateRecord(r.ctx, r.store, *cur, etag)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRestartRig(t)
			r.firstLife()
			var changed atomic.Bool
			r.be.beforeExec = func() {
				if !changed.CompareAndSwap(false, true) {
					return
				}
				if err := tc.change(r); err != nil {
					t.Error(err)
				}
			}
			var after atomic.Int64
			r.gateRead = func() {
				if changed.Load() {
					after.Add(1)
				}
			}
			var reads atomic.Int64
			svc := r.runtime(&provision.LifetimeIndex{}, &reads)
			if code, _ := r.request(svc); code != http.StatusServiceUnavailable {
				t.Fatalf("request across the change: %d, want 503", code)
			}
			if !changed.Load() {
				t.Fatal("the wake never reached its exec seam")
			}
			if reads.Load() != 1 {
				t.Fatalf("live record reads = %d, want 1", reads.Load())
			}
			if after.Load() == 0 {
				t.Fatal("no Fleet.Record read after the change: the exec gate did not decide")
			}
			select {
			case build := <-r.be.started:
				t.Fatalf("%s started across the change", build)
			default:
			}
			if tc.refusal {
				r.notBackingOff(svc, tc.name)
			}
		})
	}
}

// A restarted agent whose instance record is absent (an index miss the
// live read cannot fill) is refused with one live read for many request
// wakes, with no backoff; one whose deployment store cannot be read backs
// off: the next request meets the resident backoff, and no read is made
// for it (review round 1 P2-1).
func TestRestartedAgentLiveReadMissPacedStoreErrorBacksOff(t *testing.T) {
	t.Run("absent record", func(t *testing.T) {
		r := newRestartRig(t)
		r.firstLife()
		if err := provision.DeleteRecord(r.ctx, r.store, r.rec.Account, r.rec.App, r.rec.Host); err != nil {
			t.Fatal(err)
		}
		var reads atomic.Int64
		svc := r.runtime(&provision.LifetimeIndex{}, &reads)
		for i := 0; i < 5; i++ {
			code, body := r.request(svc)
			if code != http.StatusServiceUnavailable || strings.Contains(body, "instance is restarting") {
				t.Fatalf("request %d: %d %q, want the fence's 503", i+1, code, body)
			}
		}
		if reads.Load() != 1 {
			t.Fatalf("live record reads = %d for five wakes, want 1", reads.Load())
		}
	})
	t.Run("store error", func(t *testing.T) {
		r := newRestartRig(t)
		r.firstLife()
		r.liveErr = errors.New("deployment store: unreachable")
		var reads atomic.Int64
		svc := r.runtime(&provision.LifetimeIndex{}, &reads)
		if code, _ := r.request(svc); code != http.StatusServiceUnavailable {
			t.Fatalf("first request: %d, want 503", code)
		}
		code, body := r.request(svc)
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "instance is restarting") {
			t.Fatalf("second request: %d %q, want the resident backoff", code, body)
		}
		if reads.Load() != 1 {
			t.Fatalf("live record reads = %d, want 1 (none inside the backoff)", reads.Load())
		}
	})
}

// The memo holds only hosts missed in the last window: many hosts miss
// once (rows the reconcile pass later removes), the window passes, and one
// more miss leaves that one entry alone (fix check P2).
func TestReplicaMissMemoForgetsExpiredHosts(t *testing.T) {
	now := time.Unix(1700000000, 0)
	memo := &replicaMissMemo{now: func() time.Time { return now }}
	for i := 0; i < 100; i++ {
		memo.miss(fmt.Sprintf("host-%d.example.com", i))
	}
	if memo.size() != 100 {
		t.Fatalf("memo holds %d hosts, want 100", memo.size())
	}
	now = now.Add(replicaMissPace)
	memo.miss("shop.example.com")
	if memo.size() != 1 || !memo.held("shop.example.com") {
		t.Fatalf("memo holds %d hosts after the window, want only the live entry", memo.size())
	}
}
