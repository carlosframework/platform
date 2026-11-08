package host

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/awsterminations"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type departureSQSTransport struct {
	mu                       sync.Mutex
	queue, body              string
	attrs, receives, deletes int
	ready                    chan struct{}
	redeliver                bool
	// extra receipts accepted by DeleteMessage, and deletes per receipt.
	extra   map[string]bool
	deleted map[string]int
}

func (q *departureSQSTransport) Do(r *http.Request) (*http.Response, error) {
	var in map[string]any
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	body := "{}"
	switch r.Header.Get("X-Amz-Target") {
	case "AmazonSQS.GetQueueAttributes":
		q.attrs++
		body = fmt.Sprintf(`{"Attributes":{"QueueArn":"arn:aws:sqs:eu-west-1:111122223333:%s"}}`, q.queue)
	case "AmazonSQS.ReceiveMessage":
		if in["WaitTimeSeconds"] != float64(20) || in["VisibilityTimeout"] != float64(120) || in["MaxNumberOfMessages"] != float64(1) {
			return nil, fmt.Errorf("queue_contract")
		}
		q.receives++
		if q.receives == 1 || q.redeliver {
			q.redeliver = false
			if q.body != "" {
				raw, _ := json.Marshal(map[string]any{"Messages": []map[string]string{{"MessageId": "event", "ReceiptHandle": q.queue, "Body": q.body}}})
				body = string(raw)
			}
		} else {
			q.mu.Unlock()
			<-r.Context().Done()
			q.mu.Lock()
			return nil, r.Context().Err()
		}
	case "AmazonSQS.DeleteMessage":
		handle, _ := in["ReceiptHandle"].(string)
		if handle != q.queue && !q.extra[handle] {
			return nil, fmt.Errorf("wrong_queue_receipt")
		}
		q.deletes++
		if q.deleted == nil {
			q.deleted = map[string]int{}
		}
		q.deleted[handle]++
	default:
		return nil, fmt.Errorf("unexpected_queue_request")
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/x-amz-json-1.0"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}
func (q *departureSQSTransport) counts() (int, int, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.attrs, q.receives, q.deletes
}
func (q *departureSQSTransport) open(ctx context.Context, self boxid.Cloud) (hadeparture.Queue, error) {
	return awsterminations.New(ctx, aws.Config{Region: self.Region, Credentials: credentials.NewStaticCredentialsProvider("test", "test", ""), HTTPClient: q}, "https://sqs.eu-west-1.amazonaws.com/111122223333/"+q.queue, self)
}

func TestHADepartureProductionWiring(t *testing.T) {
	t.Run("startup", func(t *testing.T) {
		a, _, _ := departureArmFixture(t)
		entered := make(chan struct{})
		a.MakeQueue = func(ctx context.Context) (hadeparture.Queue, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		_, life, err := armHADepartures(t.Context(), a)
		if err != nil {
			t.Fatal(err)
		}
		<-entered
		select {
		case <-life.Started():
			t.Error("Started before client initialization or successful receive")
		default:
		}
		if err = life.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		select {
		case <-life.Started():
			t.Error("cancelled startup reported success")
		default:
		}
	})
	t.Run("import_and_rescan", testDepartureWiringImport)
	t.Run("two_fixed_receivers", testDepartureTwoQueueImporters)
}

func testDepartureWiringImport(t *testing.T) { testDepartureWiringImportMode(t, false) }
func testDepartureWiringImportMode(t *testing.T, group bool) {
	t.Cleanup(lease.ProcessStateForTest())
	previous := metricsDepartures.Load()
	t.Cleanup(func() { metricsDepartures.Store(previous) })
	fx := locktest.NewLockFixture(t)
	a, _, _ := departureArmFixture(t)
	a.Self.Scope.DataBucket = fx.Bucket
	a.Backend.Cfg.Bucket = fx.Bucket
	a.ProofStore = nil
	a.Backend.Registry = a.Registry
	a.Backend.DataDir = filepath.Join(t.TempDir(), "data")
	a.Backend.RunDirOverride = filepath.Join(t.TempDir(), "run")
	a.Backend.Control = instancectl.NewClient("/unused/control.sock")
	store, err := a.OpenStore(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	signer := boxidtest.NewSigner(t)
	a.Verifier = boxid.Verifier{Account: a.Self.Account, Certs: signer.Certs()}
	for _, b := range []hadeparture.Box{a.Self, {Ref: "dead", InstanceID: "i-1123456789abcdef0"}} {
		_, raw := signer.Record(t, b.Ref, a.Self.Account, a.Self.Scope.CloudRegion, b.InstanceID)
		key := boxid.Key(b.Ref)
		_, tag, e := store.Get(t.Context(), key)
		if e != nil {
			tag = ""
		}
		if _, e = store.Put(t.Context(), key, raw, tag); e != nil {
			t.Fatal(e)
		}
	}
	rec := provision.Record{Schema: 1, Account: "bab", App: "shop", Host: "shop.example.com", Channel: "stable", HA: true, CreatedAt: time.Now().Add(-time.Hour).UTC()}
	raw, _ := json.Marshal(rec)
	if _, err = store.Put(t.Context(), provision.RecordKey(rec.Account, rec.App, rec.Host), raw, ""); err != nil {
		t.Fatal(err)
	}
	entry, err := provision.LifetimeEntryOf(rec)
	if err != nil {
		t.Fatal(err)
	}
	a.Backend.Cfg.Record = func(ctx context.Context, rt registry.Route) (activator.RecordFacts, error) {
		r, _, e := provision.FindRecordByHost(ctx, store, rt.Host)
		if e != nil {
			return activator.RecordFacts{}, e
		}
		return activator.RecordFactsOf(*r)
	}
	rt := registry.Route{Host: rec.Host, Kind: "instance", Account: rec.Account, App: rec.App, Channel: rec.Channel, Status: "ready", HA: true, Provisioned: true, Hibernate: true, DBPath: provision.NestedDBPath(a.Backend.DataDir, rec.Host), Socket: filepath.Join(a.Backend.RunDirOverride, "instances", provision.InstanceID(rec.Host), "app.sock")}
	if err = a.Registry.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	files, err := lease.NewFilesStore(t.Context(), fx.Bucket, "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	a.Backend.FilesStore = files
	a.Service = activator.New(a.Backend.Cfg, a.Backend, a.Registry)
	a.Service.DutyStore = a.Registry
	lease.SetSelf(hafresh.Self{Ref: a.Self.Ref, IID: a.Self.InstanceID, Account: a.Self.Account, Region: a.Self.Scope.CloudRegion})
	if err = lease.SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	pub, err := hostfiles.Open(t.Context(), files, "instances/"+rt.Host+"/files/0/")
	if err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(48 * time.Hour).Unix()
	if err = hostfiles.StageWake(t.Context(), pub, hostfiles.WakeState{V: 1, Host: rt.Host, NextDue: due, Timers: []hostfiles.WakeTimer{{Name: "reminder", Kind: "once", Spec: fmt.Sprintf("at %d", due), Path: "/remind", NextAt: due, DueAt: due, Registration: "original"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err = pub.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	marker, _ := hafresh.MarkerBody(5, hafresh.Marker{V: 1, Box: "dead", IID: "i-1123456789abcdef0", Lifetime: entry.ID})
	fx.PutLock("instances/"+rt.Host, marker)
	q := &departureSQSTransport{queue: "receiver-self", body: string(terminationHint("i-1123456789abcdef0"))}
	a.MakeQueue = func(ctx context.Context) (hadeparture.Queue, error) { return q.open(ctx, departureCloud(a.Self)) }
	var admission *fixedAdmission
	if group {
		// B receives the shared receipt first, but may only journal it.
		b, _, _ := departureArmFixture(t)
		bGate := readyGroupAdmission(t)
		b.Admitted = bGate.startAllowed
		b.BeginWork = bGate.beginDepartureWork
		b.MakeQueue = func(ctx context.Context) (hadeparture.Queue, error) { return q.open(ctx, departureCloud(b.Self)) }
		bc, bl, e := armHADepartures(t.Context(), b)
		if e != nil {
			t.Fatal(e)
		}
		select {
		case <-bl.Started():
		case <-time.After(3 * time.Second):
			t.Fatal("closed B did not journal")
		}
		if _, e = bc.ScanPass(t.Context()); e != nil {
			t.Fatal(e)
		}
		if _, e = bc.cfg.Adopt(t.Context(), provision.DepartureHost{Host: rt.Host}, registry.HADeparture{}, hafresh.View{}); e == nil {
			t.Fatal("closed B imported")
		}
		_, _, deleted := q.counts()
		if deleted != 0 {
			t.Fatal("closed B acknowledged")
		}
		pending, e := b.Registry.PendingTerminations(t.Context(), time.Now().Add(time.Hour), 10)
		if e != nil || len(pending) != 1 {
			t.Fatal("B lost durable hint", pending, e)
		}
		// Failed B stops without importing or acknowledging. Visibility expiry
		// makes the SAME shared queue message available to C.
		bGate.Close()
		if e = bl.Stop(t.Context()); e != nil {
			t.Fatal(e)
		}
		q.mu.Lock()
		q.redeliver = true
		q.mu.Unlock()
		admission = readyGroupAdmission(t)
		a.Admitted = admission.startAllowed
		a.BeginWork = admission.beginDepartureWork
	}
	c, life, err := armHADepartures(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-life.Started():
	case <-time.After(3 * time.Second):
		t.Fatal("real queue adapter failed startup")
	}
	if group {
		_, _, deleted := q.counts()
		if deleted != 0 {
			t.Fatal("closed C acknowledged")
		}
		admission.setLifecycle(life)
		admission.tick(t.Context())
		if !admission.startAllowed() {
			t.Fatal("C not admitted")
		}
	}
	if err = life.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = c.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: a.Self, EdgesKey: "control/edges/self.json", EdgesETag: "self"}); err != nil {
		t.Fatal(err)
	}
	obs, err := c.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "dead", Scope: a.Self.Scope}, EdgesKey: "control/edges/dead.json", EdgesETag: "retired"})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Enqueue(t.Context(), obs); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	c.cfg.Now = func() time.Time { return now }
	pass := a.Inventory.Begin("fresh", now, now, true)
	cfg := provision.ReconcileConfig{DataDir: a.Backend.DataDir, Departures: pass, Layout: func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil }}
	if err = provision.Reconcile(t.Context(), store, a.Registry, cfg); err != nil {
		t.Fatal(err)
	}
	if err = provision.ReconcileSidecars(t.Context(), store, a.Registry, cfg); err != nil {
		t.Fatal(err)
	}
	if inv := a.Inventory.Snapshot(); !inv.Complete || len(inv.Records) != 1 {
		t.Fatalf("full inventory %+v", inv)
	}
	// Replaying cached records after confirmation must not count as a fresh source.
	stale := a.Inventory.Snapshot()
	stale.SourceReadStartedAt = obs.PublishedAt
	c.cfg.Inventory = func() provision.InventorySnapshot { return stale }
	before := len(fx.Requests())
	_, err = c.ScanPass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(fx.Requests()) != before {
		t.Fatal("stale source started a lock scan")
	}
	c.cfg.Inventory = a.Inventory.Snapshot
	now = now.Add(31 * time.Second)
	cfg.Departures = a.Inventory.Begin("post-evidence", now, now, true)
	if err = provision.Reconcile(t.Context(), store, a.Registry, cfg); err != nil {
		t.Fatal(err)
	}
	if err = provision.ReconcileSidecars(t.Context(), store, a.Registry, cfg); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err = c.ScanPass(t.Context()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(31 * time.Second)
	}
	timer, err := a.Registry.GetTimer(rt.Host, "reminder")
	if err != nil || timer == nil || timer.Registration != "original" {
		t.Fatalf("imported timer %+v %v", timer, err)
	}
	lock, err := lease.ReadLock(t.Context(), fx.Bucket, "instances/"+rt.Host, "eu-west-1")
	if err != nil || lock.Lock.Release == nil || lock.Lock.Release.Box != a.Self.Ref || lock.Lock.Release.Clean {
		t.Fatalf("actual finalizer marker %+v %v", lock, err)
	}
	_, receives, deletes := q.counts()
	if receives < 1 || deletes != 1 {
		t.Fatalf("queue counts %d %d", receives, deletes)
	}
	// Execute the assembled runner at current time: +48h work must remain asleep.
	sd := newScheduleDeps(a.Registry, store, a.Service, nil, a.Backend.DataDir)
	sd.runner.Tick(t.Context())
	timer, err = a.Registry.GetTimer(rt.Host, "reminder")
	if err != nil || timer.NextAt != due || a.Service.Owns(rt.Host) {
		t.Fatal("future work started early", timer, err)
	}
	if _, err = a.Registry.MarkTimerFired(rt.Host, "reminder", "original", due, "ok", 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if group {
		admission.Close()
	}
	if err = c.record(t.Context(), hadeparture.Message{ID: "duplicate", Receipt: q.queue, Body: terminationHint(obs.Box.InstanceID)}); err != nil {
		t.Fatal(err)
	}
	if group {
		_, _, deleted := q.counts()
		if deleted != 1 {
			t.Fatal("closed completed replay acknowledged")
		}
	}
	timer, err = a.Registry.GetTimer(rt.Host, "reminder")
	if err != nil || timer.NextAt != 0 {
		t.Fatal("redelivery overwrote completed timer", timer, err)
	}
}

func testDepartureTwoQueueImporters(t *testing.T) {
	t.Cleanup(lease.ProcessStateForTest())
	fx := locktest.NewLockFixture(t)
	fx.Bucket = "data"
	b, c := newScanRig(t, 2), newScanRig(t, 2)
	b.c.cfg.Self.Ref, b.c.cfg.Self.InstanceID = "receiver-b", "i-2123456789abcdef0"
	c.c.cfg.Self.Ref, c.c.cfg.Self.InstanceID = "receiver-c", "i-3123456789abcdef0"
	b.inv.Records[1].Pool = "hapair"
	c.inv = b.inv
	installScanSuccessorValidator(t, b, b.c.cfg.Self, c.c.cfg.Self)
	installScanSuccessorValidator(t, c, b.c.cfg.Self, c.c.cfg.Self)
	c.store = b.store
	files, err := lease.NewFilesStore(t.Context(), "data", "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range b.inv.Records {
		pub, e := hostfiles.Open(t.Context(), files, "instances/"+h.Host+"/files/0/")
		if e != nil {
			t.Fatal(e)
		}
		if e = hostfiles.StageWake(t.Context(), pub, hostfiles.WakeState{V: 1, Host: h.Host, NextDue: 9999999999, Timers: []hostfiles.WakeTimer{{Name: "reminder", Kind: "once", Spec: "at 9999999999", Path: "/remind", NextAt: 9999999999, Registration: h.Host}}}); e != nil {
			t.Fatal(e)
		}
		if _, e = pub.Commit(t.Context()); e != nil {
			t.Fatal(e)
		}
		raw, e := hafresh.MarkerBody(5, hafresh.Marker{V: 1, Box: b.d.Box.Ref, IID: b.d.Box.InstanceID, Lifetime: h.Lifetime})
		if e != nil {
			t.Fatal(e)
		}
		fx.PutLock("instances/"+h.Host, raw)
	}
	queues := map[*scanRig]*departureSQSTransport{}
	for _, x := range []*scanRig{b, c} {
		cfg := activator.Config{Bucket: "data", Region: "eu-west-1", Prefix: "instances", Record: func(context.Context, registry.Route) (activator.RecordFacts, error) {
			return activator.RecordFacts{LifetimeEntry: provision.LifetimeEntry{ID: "life", HA: true}}, nil
		}}
		pools := []string{""}
		if x == c {
			pools = append(pools, "hapair")
		}
		eb := &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{Pools: pools}).ServedPools, Cfg: cfg, Registry: x.r, DataDir: filepath.Join(t.TempDir(), "data"), RunDirOverride: filepath.Join(t.TempDir(), "run"), FilesStore: files, Control: instancectl.NewClient("/unused/control.sock")}
		svc := activator.New(cfg, eb, x.r)
		svc.DutyStore = x.r
		if err = lease.SetObligationDir(t.TempDir()); err != nil {
			t.Fatal(err)
		}
		for i, h := range x.inv.Records {
			if x == b && i == 1 {
				continue
			}
			rt := registry.Route{Host: h.Host, Account: h.Account, App: h.App, Pool: h.Pool, Kind: "instance", Status: "ready", HA: true, Provisioned: true, Hibernate: true, DBPath: provision.NestedDBPath(eb.DataDir, h.Host), Socket: filepath.Join(eb.RunDirOverride, "instances", provision.InstanceID(h.Host), "app.sock")}
			if err = x.r.Upsert(rt); err != nil {
				t.Fatal(err)
			}
		}
		x.c.cfg.NewReader = defaultDepartureReader
		x.c.cfg.Prefix = func(host string) string { return "instances/" + host }
		x.c.cfg.Adopt = func(ctx context.Context, h provision.DepartureHost, d registry.HADeparture, v hafresh.View) (activator.AdoptResult, error) {
			lease.SetSelf(hafresh.Self{Ref: x.c.cfg.Self.Ref, IID: x.c.cfg.Self.InstanceID, Account: x.c.cfg.Self.Account, Region: "eu-west-1"})
			rt, e := x.r.Get(h.Host)
			if e != nil {
				return activator.Deferred, e
			}
			if rt == nil {
				return activator.Deferred, registry.ErrHAChanged
			}
			duty, ok, e := x.r.HADuty(h.Host, h.Lifetime)
			if e != nil {
				return activator.Deferred, e
			}
			pair := registry.Pair{Incarnation: rt.Incarnation, ServingSeq: rt.ServingSeq}
			if !ok {
				if _, e = x.r.BindHADuty(ctx, h.Host, pair, h.Lifetime, duty.Revision); e != nil {
					return activator.Deferred, e
				}
				duty, e = x.r.LoadDuty(ctx, h.Host, h.Lifetime)
				if e != nil {
					return activator.Deferred, e
				}
			}
			result, e := svc.AdoptHost(ctx, *rt, activator.Adoption{Departure: d.ID, Ref: d.Box.Ref, IID: d.Box.InstanceID, Lifetime: h.Lifetime, Pair: pair, Revision: duty.Revision, Observed: v, ScanObservation: true})
			if e == nil && result == activator.Adopted {
				x.imports++
			}
			return result, e
		}
		q := &departureSQSTransport{queue: x.c.cfg.Self.Ref, body: string(terminationHint(x.d.Box.InstanceID))}
		queues[x] = q
		x.c.consumer = hadeparture.NewConsumer(func(context.Context) error { return nil }, x.c.record, nil)
		life, e := x.c.Start(t.Context(), func(ctx context.Context) (hadeparture.Queue, error) { return q.open(ctx, departureCloud(x.c.cfg.Self)) })
		if e != nil {
			t.Fatal(e)
		}
		select {
		case <-life.Started():
		case <-time.After(3 * time.Second):
			t.Fatal("receiver startup")
		}
		t.Cleanup(func() { _ = life.Stop(context.Background()) })
	}
	c.c.cfg.Policy = func() LocalPolicy { return LocalPolicy{Scope: c.d.Box.Scope, Pools: []string{"", "hapair"}} }
	b.pass(t)
	if b.imports != 1 {
		t.Fatal("shared receiver did not import its subset", b.imports)
	}
	_, _, acks := queues[b].counts()
	if acks != 0 {
		t.Fatal("foreign-pool dead marker acknowledged")
	}
	c.pass(t)
	c.pass(t)
	b.pass(t)
	b.pass(t)
	for _, x := range []*scanRig{b, c} {
		_, _, acks = queues[x].counts()
		if acks != 1 {
			t.Fatalf("receiver %s did not independently complete: %d", x.c.cfg.Self.Ref, acks)
		}
	}
	if c.imports != 1 {
		t.Fatal("peer did not import only the remaining hapair host", c.imports)
	}
	if row, e := b.r.Get(b.inv.Records[1].Host); e != nil || row != nil {
		t.Fatal("shared receiver widened pool scope", row, e)
	}
}
