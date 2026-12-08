package host

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/domains"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

type replicaTraceStore struct {
	release.Store
	trace []string
}

func (s *replicaTraceStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.trace = append(s.trace, "GET "+key)
	return s.Store.Get(ctx, key)
}
func (s *replicaTraceStore) Put(ctx context.Context, key string, b []byte, tag string) (string, error) {
	s.trace = append(s.trace, "PUT "+key)
	return s.Store.Put(ctx, key, b, tag)
}
func (s *replicaTraceStore) List(ctx context.Context, key string) ([]string, error) {
	s.trace = append(s.trace, "LIST "+key)
	return s.Store.List(ctx, key)
}
func (s *replicaTraceStore) ListDirs(ctx context.Context, key string) ([]string, error) {
	s.trace = append(s.trace, "DIRS "+key)
	return s.Store.ListDirs(ctx, key)
}

func TestReplicaRequestBudget(t *testing.T) {
	t.Run("routing-and-status", replicaRoutingRequestBudget)
	t.Run("reconcile-versus-1b", replicaReconcileBudget)
	ctx := context.Background()
	var baseline [][]string
	for _, copies := range []int{1, 2, 5} {
		store := &replicaTraceStore{Store: release.NewDirStore(t.TempDir())}
		rec := provision.Record{Account: "bab", App: "shop", Host: "shop.example.com", Region: "fleet/pi", FleetBox: "a", CreatedAt: time.Unix(1, 0), Coordinator: &replicas.Coordinator{Term: "term", Box: "a", BootID: "boot", ExpiresAt: time.Now().Add(time.Hour)}}
		inc, _ := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
		client := activator.NewCoordinatorClient("a", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
			return replicas.CoordinatorReply{Lease: *rec.Coordinator, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
		}, nil)
		defer client.Close(ctx)
		if _, err := client.Acquire(ctx, id); err != nil {
			t.Fatal(err)
		}
		rt := registry.Route{Host: rec.Host, Account: rec.Account, App: rec.App, Kind: "instance", Region: rec.Region, Stateless: true, Provisioned: true, Status: "ready"}
		if copies > 1 {
			rec.ReplicaAssignment = &replicas.Assignment{Revision: 1, Desired: copies, Boxes: []string{"a", "b", "c", "d", "e"}[:copies]}
			rt.FleetBoxes, _ = registry.ReplicaBoxes(*rec.ReplicaAssignment)
			rt.Copies = copies
			rt.ReplicaRevision = 1
			rt.ReplicaIncarnation = inc
		}
		p := &statelessBindingPublisher{store: store, fleet: "pi", box: "a", coordinator: client}
		traces := [][]string{}
		for pass := 0; pass < 3; pass++ {
			store.trace = nil
			if pass == 2 {
				rec.ReplicaDeploy = &replicas.Deploy{ID: "deploy", Phase: "released", Revision: 2}
				if copies > 1 {
					rec.ReplicaAssignment.Revision++
					rt.ReplicaRevision++
				}
			}
			if err := p.publish(ctx, rec, rt); err != nil {
				t.Fatal(err)
			}
			traces = append(traces, append([]string(nil), store.trace...))
		}
		if copies == 1 {
			baseline = traces
		} else if !reflect.DeepEqual(traces, baseline) {
			t.Fatalf("%d copies: %v baseline %v", copies, traces, baseline)
		}
		if len(traces[0]) != 2 || len(traces[1]) != 0 || len(traces[2]) != 2 {
			t.Fatalf("request trace %v", traces)
		}
		store.trace = nil
		p.box = "b"
		if err := p.publish(ctx, rec, rt); err != nil {
			t.Fatal(err)
		}
		fleetBindingHook(store, "pi", "b")(rt)
		reg := testRegistry(t)
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
		publishResidentFleetBindings(store, "pi", "b", reg)
		if len(store.trace) != 0 {
			t.Fatalf("follower/startup/wake I/O: %v", store.trace)
		}
		keys, err := store.Store.List(ctx, "fleets/pi/bindings/")
		if err != nil || len(keys) != 1 || keys[0] != fleetBindingKey("pi", rec.Host) {
			t.Fatalf("bindings: %v %v", keys, err)
		}
	}
}

func TestReplicaRetirementProofAndTickRetry(t *testing.T) {
	ctx := context.Background()
	reg := testRegistry(t)
	rec := provision.Record{Account: "bab", App: "shop", Host: "shop.example.com", Region: "fleet/pi", CreatedAt: time.Unix(1, 0), RecordSeq: 3, ReplicaAssignment: &replicas.Assignment{Revision: 3, Desired: 1, Boxes: []string{"b"}, Retiring: []string{"a"}}}
	quiet, empty := false, false
	calls := []uint64{}
	w := &replicaPlacementWorker{reg: reg, box: "a", quiet: func(string) bool { return quiet }, empty: func(registry.Route) error {
		if !empty {
			return replicas.ErrFenced
		}
		return nil
	}, retired: func(_ context.Context, id replicas.Identity, rev uint64) error {
		calls = append(calls, rev)
		if id.Incarnation == "" {
			t.Fatal("missing lifetime")
		}
		if rev == 3 {
			return errors.New("transient reply loss")
		}
		return nil
	}}
	w.observe(rec)
	now := time.Now()
	w.run(ctx, now)
	if len(calls) != 0 {
		t.Fatal("down process counted as proof")
	}
	quiet = true
	w.run(ctx, now.Add(time.Minute))
	if len(calls) != 0 {
		t.Fatal("unproven cgroup ACKed")
	}
	empty = true
	w.run(ctx, now.Add(2*time.Minute))
	w.run(ctx, now.Add(2*time.Minute))
	if !reflect.DeepEqual(calls, []uint64{3}) {
		t.Fatalf("retry backoff: %v", calls)
	}
	next := *rec.ReplicaAssignment
	next.Revision = 4
	rec.ReplicaAssignment = &next
	rec.RecordSeq++
	w.observe(rec)
	w.run(ctx, now.Add(3*time.Minute))
	w.run(ctx, now.Add(4*time.Minute))
	if !reflect.DeepEqual(calls, []uint64{3, 4}) {
		t.Fatalf("new revision/duplicate ACK: %v", calls)
	}
	if err := reg.Upsert(registry.Route{Host: rec.Host, Kind: "instance"}); err != nil {
		t.Fatal(err)
	}
	w.observe(rec)
	w.run(ctx, now.Add(5*time.Minute))
	if len(calls) != 2 {
		t.Fatal("ACK while local route remains")
	}
	// The committed ACK's reply may be lost before P16 removes the set.
	rec.ReplicaAssignment = nil
	w.observe(rec)
	if len(w.pending) != 0 {
		t.Fatal("legacy observation retained stale ACK")
	}
	w.run(ctx, now.Add(6*time.Minute))
	if len(calls) != 2 {
		t.Fatal("legacy record retried an ACK")
	}
}

func TestReplicaCoordinatorPlacementSettlesUntilRevisionChanges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reg := testRegistry(t)
	store := &replicaTraceStore{Store: release.NewDirStore(t.TempDir())}
	now := time.Now()
	rec := provision.Record{Account: "bab", App: "shop", Host: "shop.example.com", Region: "fleet/pi", FleetBox: "a", CreatedAt: time.Unix(1, 0), Hibernate: new(bool), RecordSeq: 1, ReplicaAssignment: &replicas.Assignment{Revision: 1, Desired: 2, Boxes: []string{"a", "b"}}}
	lease := replicas.Coordinator{Term: "term", Box: "a", BootID: "boot", ExpiresAt: now.Add(time.Hour)}
	client := activator.NewCoordinatorClient("a", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		return replicas.CoordinatorReply{Lease: lease, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, nil)
	defer client.Close(ctx)
	publisher := &statelessBindingPublisher{store: store, fleet: "pi", box: "a", coordinator: client}
	w := &replicaPlacementWorker{reg: reg, box: "a", coordinator: client, publisher: publisher}
	if err := reg.Upsert(provision.RouteFor(rec, t.TempDir(), "", false, nil)); err != nil {
		t.Fatal(err)
	}
	w.observe(rec)
	w.run(ctx, now)
	if w.pending[rec.Host].done || len(store.trace) != 0 {
		t.Fatal("acquisition without an observed coordinator counted as publication")
	}
	rec.Coordinator = &lease
	rec.RecordSeq++
	w.observe(rec)
	w.run(ctx, now.Add(time.Second))
	if !w.pending[rec.Host].done || len(store.trace) != 2 {
		t.Fatalf("successful publication did not settle: %+v, trace %v", w.pending[rec.Host], store.trace)
	}
	settled := w.pending[rec.Host].retry
	store.trace = nil
	for i := 1; i <= 3; i++ {
		rec.RecordSeq++
		w.observe(rec)
		w.run(ctx, now.Add(time.Duration(i)*time.Minute))
		if p := w.pending[rec.Host]; !p.done || p.retry != settled || len(store.trace) != 0 {
			t.Fatalf("unchanged assignment retried: %+v, trace %v", p, store.trace)
		}
	}
	next := *rec.ReplicaAssignment
	next.Revision++
	rec.ReplicaAssignment = &next
	rec.RecordSeq++
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetReplicaAssignment(rec.Host, inc, next, true); err != nil {
		t.Fatal(err)
	}
	w.observe(rec)
	if p := w.pending[rec.Host]; p.done || !p.retry.IsZero() || p.delay != 0 {
		t.Fatalf("revision did not re-arm work: %+v", p)
	}
	w.run(ctx, now.Add(4*time.Minute))
	if !w.pending[rec.Host].done || len(store.trace) != 2 {
		t.Fatalf("revision was not published: %+v, trace %v", w.pending[rec.Host], store.trace)
	}
	raw, _, err := store.Store.Get(ctx, fleetBindingKey("pi", rec.Host))
	if err != nil {
		t.Fatal(err)
	}
	var binding FleetBinding
	if err := json.Unmarshal(raw, &binding); err != nil || binding.AssignmentRevision != next.Revision {
		t.Fatalf("binding revision: %+v, %v", binding, err)
	}
}

func TestReplicaHubBindingReader(t *testing.T) {
	reg := testRegistry(t)
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: "bab"}); err != nil {
		t.Fatal(err)
	}
	for _, box := range []string{"a", "b"} {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "pi", Label: box, TokenHash: strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
	}
	rt := registry.Route{Host: "shop.example.com", Account: "bab", App: "shop", Kind: "instance", Region: "fleet/pi", Status: "ready", Stateless: true, Provisioned: true, FleetBoxes: `["a","b"]`, Copies: 2, ReplicaRevision: 4, ReplicaIncarnation: "life"}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	saved, err := reg.Get(rt.Host)
	if err != nil {
		t.Fatal(err)
	}
	rt = *saved
	valid := FleetBinding{Host: rt.Host, Fleet: "pi", Boxes: []string{"a", "b"}, Incarnation: "life", AssignmentRevision: 4}
	check := func(key string, b FleetBinding, wantErr bool) {
		t.Helper()
		raw, _ := json.Marshal(b)
		_, tag, _ := store.Get(ctx, key)
		if _, err := store.Put(ctx, key, raw, tag); err != nil {
			t.Fatal(err)
		}
		err := ReconcileFleetBindings(ctx, store, reg)
		if errors.Is(err, replicas.ErrFenced) != wantErr {
			t.Fatalf("binding %+v accepted=%v error=%v", b, !wantErr, err)
		}
		if err := store.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
		got, _ := reg.Get(rt.Host)
		if *got != rt {
			t.Fatal("binding changed declarative assignment")
		}
	}
	check(fleetBindingKey("pi", rt.Host), valid, false)
	for _, mut := range []func(*FleetBinding){func(b *FleetBinding) { b.Incarnation = "old" }, func(b *FleetBinding) { b.AssignmentRevision-- }, func(b *FleetBinding) { b.Fleet = "other" }, func(b *FleetBinding) { b.Boxes = []string{"a"} }, func(b *FleetBinding) { b.Box = "a" }} {
		b := valid
		mut(&b)
		check(fleetBindingKey("pi", rt.Host), b, true)
	}
	check(fleetBindingKey("pi", rt.Host), FleetBinding{Host: rt.Host, Fleet: "pi", Box: "a"}, false)
	check(fleetBindingKey("other", rt.Host), valid, true)

	if err := reg.SetFleetBoxStatus("pi", "b", "detached"); err != nil {
		t.Fatal(err)
	}
	check(fleetBindingKey("pi", rt.Host), valid, true)
	if err := reg.SetFleetBoxStatus("pi", "b", "active"); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: "bac"}); err != nil {
		t.Fatal(err)
	}
	check(fleetBindingKey("pi", rt.Host), valid, true)
}

func replicaReconcileBudget(t *testing.T) {
	ctx := context.Background()
	var baseline [][]string
	for _, n := range []int{1, 2, 5} {
		store := &replicaTraceStore{Store: release.NewDirStore(t.TempDir())}
		rec := provision.Record{Schema: 1, Account: "bab", App: "shop", Host: "shop.example.com", Slug: "shop", Channel: "edge", Region: "fleet/pi", FleetBox: "a", CreatedAt: time.Unix(1, 0), Hibernate: new(bool), RecordSeq: 1}
		raw, _ := json.Marshal(map[string]any{"id": 1, "sqid": rec.Account, "name": "shop", "created_at": rec.CreatedAt})
		if _, err := store.Put(ctx, domains.AccountManifestKey(rec.Account), raw, ""); err != nil {
			t.Fatal(err)
		}
		if n > 1 {
			rec.ReplicaAssignment = &replicas.Assignment{Revision: 1, Desired: n, Boxes: []string{"a", "b", "c", "d", "e"}[:n]}
		}
		raw, _ = json.Marshal(rec)
		key := provision.RecordKey(rec.Account, rec.App, rec.Host)
		if _, err := store.Put(ctx, key, raw, ""); err != nil {
			t.Fatal(err)
		}
		reg := testRegistry(t)
		cfg := provision.ReconcileConfig{Region: rec.Region, FleetBox: "a", DataDir: t.TempDir()}
		traces := [][]string{}
		for pass := 0; pass < 3; pass++ {
			if pass == 2 {
				_, tag, _ := store.Get(ctx, key)
				rec.RecordSeq++
				rec.Channel = "stable"
				if n > 1 {
					rec.ReplicaAssignment.Revision++
					rec.ReplicaAssignment.Desired = n - 1
					rec.ReplicaAssignment.Retiring = rec.ReplicaAssignment.Boxes[n-1:]
					rec.ReplicaAssignment.Boxes = rec.ReplicaAssignment.Boxes[:n-1]
				}
				raw, _ = json.Marshal(rec)
				if _, err := store.Put(ctx, key, raw, tag); err != nil {
					t.Fatal(err)
				}
			}
			store.trace = nil
			if err := provision.Reconcile(ctx, store, reg, cfg); err != nil {
				t.Fatal(err)
			}
			trace := slices.Clone(store.trace)
			slices.Sort(trace)
			traces = append(traces, trace)
		}
		if n == 1 {
			baseline = traces
		} else if !reflect.DeepEqual(baseline, traces) {
			t.Fatalf("%d-copy reconcile traces %v; 1b %v", n, traces, baseline)
		}
	}
}

func TestReplicaBlockedACKDoesNotBlockReconcile(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered, releasePost := make(chan struct{}), make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-releasePost:
		case <-ctx.Done():
		case <-r.Context().Done():
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ts.Close()
	defer close(releasePost)
	reg := testRegistry(t)
	api := &replicaCoordinatorAPI{base: ts.URL, fleet: "pi", box: "a", token: "test-token", client: ts.Client()}
	worker := &replicaPlacementWorker{reg: reg, box: "a", quiet: func(string) bool { return true }, empty: func(registry.Route) error { return nil }, retired: api.retired}
	worker.observe(provision.Record{Account: "bab", App: "shop", Host: "shop.example.com", Region: "fleet/pi", CreatedAt: time.Unix(1, 0), ReplicaAssignment: &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"b"}, Retiring: []string{"a"}}})
	done := make(chan struct{}, 1)
	go func() { worker.run(ctx, time.Now()); done <- struct{}{} }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("ACK worker did not stop")
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("ACK did not start")
	}
	reconciled := make(chan error, 1)
	store := release.NewDirStore(t.TempDir())
	cfg := provision.ReconcileConfig{Region: "fleet/pi", FleetBox: "a", DataDir: t.TempDir()}
	go func() { reconciled <- reconcileSerializedAuth(ctx, store, reg, cfg, nil, newAssetAuthority(nil)) }()
	select {
	case err := <-reconciled:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("blocked ACK held reconcileMu")
	}
}

func replicaRoutingRequestBudget(t *testing.T) {
	w := replicaTunnelFixture(t)
	prev := upstreamSource.Load()
	prevReplica := replicaSource.Load()
	setUpstreamSource(w.e.UpstreamStates)
	setReplicaSource(w.e.ReplicaSampled)
	t.Cleanup(func() {
		if prevReplica != nil {
			replicaSource.Store(prevReplica)
		} else {
			setReplicaSource(nil)
		}
		if prev != nil {
			upstreamSource.Store(prev)
		} else {
			setUpstreamSource(nil)
		}
	})
	const cycles, requests = 5, 100
	calls := w.store.count(func() {
		w.ready(t, 2)
		replicaHostWait(t, "five probe cycles per copy", func() bool { return w.probes[0].Load() >= cycles && w.probes[1].Load() >= cycles })
		for i := 0; i < requests; i++ {
			w.get(t)
		}
	})
	if len(calls) != 0 {
		t.Fatalf("bucket calls over %d cycles and %d forwards:%s", cycles, requests, showCalls(calls))
	}
	ctx := context.Background()
	tick := func(with bool) map[string]int {
		return w.store.count(func() {
			p := status.Probes{MachineID: "replica-budget"}
			if with {
				p.Upstreams = upstreamStates()
				p.ReplicaCopies, p.ReplicaCopiesSampledAt, p.ReplicaCopiesComplete = replicaCopies()
			}
			if err := statusTick(ctx, w.store, w.reg, p, false, ""); err != nil {
				t.Fatal(err)
			}
		})
	}
	before, after := tick(false), tick(true)
	if !reflect.DeepEqual(before, after) || len(after) != 2 {
		t.Fatalf("status added bucket calls: before%s after%s", showCalls(before), showCalls(after))
	}
	for call, n := range after {
		if (!strings.HasPrefix(call, "PUT status/boxes/") && !strings.HasPrefix(call, "GET status/boxes/")) || n != 1 {
			t.Fatalf("unexpected heartbeat: %s x%d", call, n)
		}
	}
	if status.SnapshotPeriod != 5*time.Minute {
		t.Fatal("heartbeat cadence changed")
	}
	raw, _, err := w.store.Get(ctx, "status/boxes/"+status.Label("replica-budget")+".json")
	if err != nil {
		t.Fatal(err)
	}
	var box status.Box
	if err = json.Unmarshal(raw, &box); err != nil {
		t.Fatal(err)
	}
	if box.Metrics == nil {
		t.Fatalf("missing private metrics: %s", raw)
	}
	_, upstreamPresent := box.Metrics.Upstreams[w.rt.Host]
	if upstreamPresent || strings.Contains(string(raw), "replica_copy\"") {
		t.Fatalf("copy data reached tenant upstreams: %s", raw)
	}
	copies := box.Metrics.ReplicaCopies[w.rt.Host]
	if !strings.Contains(string(raw), `"replica_copies":`) || len(copies) != 2 || copies[0].Box != "box-a" || copies[1].Box != "box-b" || copies[1].WorkersRunning != 2 {
		t.Fatalf("historical copies missing: %s", raw)
	}
	// Caller-owned maps must not mutate live health.
	states, _, _ := replicaCopies()
	states[w.rt.Host][0].Box = "changed"
	delete(states, w.rt.Host)
	if again, _, _ := replicaCopies(); again[w.rt.Host][0].Box != "box-a" {
		t.Fatal("heartbeat shares live storage")
	}
	snap := w.e.ReplicaSnapshots()
	snap[w.rt.Host].Copies[0].Box = "changed"
	if w.e.ReplicaSnapshots()[w.rt.Host].Copies[0].Box != "box-a" {
		t.Fatal("snapshot shares live storage")
	}
	if _, err := w.reg.DeleteForward(w.rt.Host); err != nil {
		t.Fatal(err)
	}
	if err := w.e.Reload(); err != nil {
		t.Fatal(err)
	}
	tick(true)
	raw, _, err = w.store.Get(ctx, "status/boxes/"+status.Label("replica-budget")+".json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"replica_copies":`) {
		t.Fatalf("retired copies remain: %s", raw)
	}
}

// TestReplicaCopiesCompleteMarker: the heartbeat says whether the hub's copy
// table was sampled and whether it was whole, and says nothing with no
// source at all.
func TestReplicaCopiesCompleteMarker(t *testing.T) {
	prev := replicaSource.Load()
	t.Cleanup(func() {
		if prev != nil {
			replicaSource.Store(prev)
		} else {
			setReplicaSource(nil)
		}
	})
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	heartbeat := func() string {
		t.Helper()
		p := status.Probes{MachineID: "replica-marker"}
		p.ReplicaCopies, p.ReplicaCopiesSampledAt, p.ReplicaCopiesComplete = replicaCopies()
		out, err := json.Marshal(status.CollectBox(nil, p, at))
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	const copiesKey, sampledKey, completeKey = `"replica_copies":`, `"replica_copies_sampled_at":`, `"replica_copies_complete":`

	setReplicaSource(nil)
	if copies, sampledAt, complete := replicaCopies(); copies != nil || sampledAt != nil || complete {
		t.Fatalf("no source answered %v %v %v", copies, sampledAt, complete)
	}
	if out := heartbeat(); strings.Contains(out, copiesKey) || strings.Contains(out, sampledKey) || strings.Contains(out, completeKey) {
		t.Fatalf("no source must write none of the fields: %s", out)
	}

	setReplicaSource(func() edge.ReplicaSample {
		return edge.ReplicaSample{Snapshots: map[string]replicas.Snapshot{}, SampledAt: at, Complete: true}
	})
	out := heartbeat()
	if !strings.Contains(out, `"replica_copies_complete":true`) || !strings.Contains(out, `"replica_copies_sampled_at":"2026-12-07T09:00:00Z"`) || strings.Contains(out, copiesKey) {
		t.Fatalf("a complete, empty source: %s", out)
	}

	setReplicaSource(func() edge.ReplicaSample {
		return edge.ReplicaSample{Snapshots: map[string]replicas.Snapshot{
			"shop.example.com": {Host: "shop.example.com", Copies: []replicas.Copy{{Host: "shop.example.com", Box: "box-a", State: "down"}}},
		}, SampledAt: at}
	})
	out = heartbeat()
	if !strings.Contains(out, `"replica_copies_sampled_at":"2026-12-07T09:00:00Z"`) || strings.Contains(out, completeKey) || !strings.Contains(out, copiesKey) {
		t.Fatalf("an incomplete source: %s", out)
	}
}
