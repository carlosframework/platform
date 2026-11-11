package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aws/smithy-go"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/termfence"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type scanReader struct {
	views map[string]hafresh.View
	reads int
	err   error
}

func (r *scanReader) ReadLock(ctx context.Context, bucket, prefix string) (hafresh.View, error) {
	r.reads++
	if r.err != nil {
		return hafresh.View{}, r.err
	}
	v, ok := r.views[prefix]
	if !ok {
		return hafresh.View{Absent: true}, nil
	}
	return v, nil
}

type scanRig struct {
	c       *Controller
	r       *registry.Registry
	inv     provision.InventorySnapshot
	locks   *scanReader
	now     time.Time
	d       registry.HADeparture
	store   *release.DirStore
	imports int
	log     scanLog
}

// scanLog keeps the controller's log lines and prints them only when the
// test fails, so a CI failure says why a pass did not adopt (#733). It is
// written from the consumer's goroutine too, hence the lock.
type scanLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *scanLog) logf(f string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, time.Now().Format("15:04:05.000 ")+fmt.Sprintf(f, args...))
}

func (l *scanLog) dumpOnFailure(t *testing.T) {
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		// One t.Logf per line: the CI gate's summary keeps only lines
		// carrying the test file's prefix.
		t.Logf("controller log (%d lines):", len(l.lines))
		for _, line := range l.lines {
			t.Logf("  %s", line)
		}
	})
}

func newScanRig(t *testing.T, n int) *scanRig {
	t.Helper()
	return newScanRigRef(t, n, groupReferenceOf("111122223333", "i-1123456789abcdef0"))
}

func newScanRigRef(t *testing.T, n int, ref string) *scanRig {
	t.Helper()
	r, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	x := &scanRig{r: r, now: time.Now(), locks: &scanReader{views: map[string]hafresh.View{}}, store: release.NewDirStore(t.TempDir())}
	x.log.dumpOnFailure(t)
	scope := hadeparture.Scope{CloudRegion: "eu-west-1", DataBucket: "data", SecretsKeyFP: "fp"}
	x.d = registry.HADeparture{Departure: hadeparture.Departure{ID: "dead", Box: hadeparture.Box{Ref: ref, InstanceID: "i-1123456789abcdef0", Account: "111122223333", Scope: scope}, ObservedAt: x.now.Add(-time.Hour), EdgesKey: "control/edges/" + ref + ".json"}, ProofKey: "proof", ProofDigest: "digest"}
	edgeBody, _ := json.Marshal(map[string]string{"box": ref})
	x.d.EdgesETag, err = x.store.Put(t.Context(), x.d.EdgesKey, edgeBody, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = r.EnrollDeparture(t.Context(), x.d, ""); err != nil {
		t.Fatal(err)
	}
	x.inv = provision.InventorySnapshot{Generation: "one", Complete: true, WalkStartedAt: x.now, SourceReadStartedAt: x.now}
	for i := 0; i < n; i++ {
		h := provision.DepartureHost{Host: fmt.Sprintf("shop%d.example.com", i), Account: "acct", App: "shop", Kind: "instance", HA: true, Lifetime: "life", Revision: "one"}
		x.inv.Records = append(x.inv.Records, h)
		marker := hafresh.Marker{V: 1, Box: ref, IID: x.d.Box.InstanceID, Lifetime: "life"}
		x.locks.views[h.Host] = hafresh.View{ETag: "old", Lock: hafresh.Lock{Generation: 1, ExpiresAt: time.Unix(0, 0), Owner: hafresh.MarkerOwner(marker), Release: &marker}}
	}
	x.c = &Controller{cfg: DepartureConfig{Registry: r, Self: hadeparture.Box{Ref: "self", InstanceID: "i-0123456789abcdef0", Account: "111122223333", Scope: scope}, Inventory: func() provision.InventorySnapshot { return x.inv }, Policy: func() LocalPolicy { return LocalPolicy{Scope: scope} }, Now: func() time.Time { return x.now }, Logf: x.log.logf, OpenStore: func(context.Context) (release.Store, error) { return x.store, nil }, NewReader: func(context.Context, string) (DepartureLockReader, error) { return x.locks, nil }, Prefix: func(h string) string { return h }, ValidateSuccessor: func(context.Context, string, string) (bool, error) { return true, nil }}, evidence: map[string]bool{"dead": true}}
	x.c.cfg.Adopt = func(ctx context.Context, h provision.DepartureHost, d registry.HADeparture, v hafresh.View) (activator.AdoptResult, error) {
		x.imports++
		v.ETag = "new"
		v.Lock.Generation++
		if v.Lock.Release == nil {
			v.Lock.Release = &hafresh.Marker{V: 1, Lifetime: h.Lifetime}
			v.Lock.ExpiresAt = time.Unix(0, 0)
		}
		v.Lock.Release.Box = x.c.cfg.Self.Ref
		v.Lock.Release.IID = x.c.cfg.Self.InstanceID
		v.Lock.Owner = hafresh.MarkerOwner(*v.Lock.Release)
		x.locks.views[h.Host] = v
		return activator.Adopted, nil
	}
	return x
}
func (x *scanRig) pass(t *testing.T) {
	t.Helper()
	worked, err := x.c.ScanPass(t.Context())
	x.log.logf("test: %s ScanPass at %s: worked=%v err=%v", x.c.cfg.Self.Ref, x.now.Format(time.RFC3339), worked, err)
	if err != nil {
		t.Fatal(err)
	}
	x.now = x.now.Add(301 * time.Second)
}
func TestDepartureCompletionRescan(t *testing.T) {
	x := newScanRig(t, 33)
	x.pass(t)
	if x.locks.reads != 32 || x.imports != 32 {
		t.Fatal(x.locks.reads, x.imports)
	}
	x.pass(t)
	if x.imports != 33 {
		t.Fatal(x.imports)
	}
	if _, _, err := x.store.Get(t.Context(), x.d.EdgesKey); err != nil {
		t.Fatal("early delete", err)
	}
	x.pass(t)
	if x.locks.reads != 65 {
		t.Fatal(x.locks.reads)
	}
	x.pass(t)
	if x.locks.reads != 66 {
		t.Fatal(x.locks.reads)
	}
	d, err := x.r.Departure(t.Context(), x.d.ID)
	if err != nil || d.Phase != "complete" {
		t.Fatal(d, err)
	}
}
func TestDepartureNoEarlyDelete(t *testing.T) {
	x := newScanRig(t, 1)
	x.c.cfg.Adopt = func(context.Context, provision.DepartureHost, registry.HADeparture, hafresh.View) (activator.AdoptResult, error) {
		return activator.Adopted, nil
	}
	for range 4 {
		x.pass(t)
	}
	d, err := x.r.Departure(t.Context(), x.d.ID)
	if err != nil || d.Phase == "complete" {
		t.Fatal(d, err)
	}
	if _, _, err = x.store.Get(t.Context(), x.d.EdgesKey); err != nil {
		t.Fatal(err)
	}
}

func TestDepartureWaitsExpiry(t *testing.T) {
	x := newScanRig(t, 1)
	h := x.inv.Records[0]
	v := x.locks.views[h.Host]
	v.Lock.Release = nil
	v.Lock.Owner = hafresh.OwnerFor(hafresh.Self{Ref: x.d.Box.Ref, IID: x.d.Box.InstanceID}, 1, true)
	v.Lock.ExpiresAt = x.now.Add(time.Hour)
	x.locks.views[h.Host] = v
	x.pass(t)
	x.pass(t)
	if x.imports != 0 || x.locks.reads != 1 {
		t.Fatal(x.imports, x.locks.reads)
	}
	x.now = v.Lock.ExpiresAt.Add(time.Second)
	x.pass(t)
	if x.imports != 1 {
		t.Fatal(x.imports)
	}
}
func TestDepartureScanOwnersAndReleasers(t *testing.T) {
	x := newScanRig(t, 3)
	h := x.inv.Records[0]
	v := x.locks.views[h.Host]
	v.Lock.Release = nil
	v.Lock.ExpiresAt = x.now.Add(-time.Hour)
	v.Lock.Owner = hafresh.OwnerFor(hafresh.Self{Ref: x.d.Box.Ref, IID: x.d.Box.InstanceID}, 1, true)
	x.locks.views[h.Host] = v
	x.inv.Records[2].Kind = "sidecar"
	x.inv.Records[2].HA = false
	x.pass(t)
	if x.imports != 2 {
		t.Fatal(x.imports)
	}
	d, e := x.r.Departure(t.Context(), x.d.ID)
	if e != nil || d.Phase == "complete" {
		t.Fatal(d, e)
	}
}
func TestDepartureRescanInvalidation(t *testing.T) {
	for _, mode := range []string{"dead remains", "absence", "malformed", "unbound successor", "new record", "incomplete"} {
		t.Run(mode, func(t *testing.T) {
			x := newScanRig(t, 1)
			h := x.inv.Records[0]
			original := x.locks.views[h.Host]
			original.Lock.Release = nil
			original.Lock.Owner = hafresh.OwnerFor(hafresh.Self{Ref: x.d.Box.Ref, IID: x.d.Box.InstanceID}, 1, true)
			original.Lock.ExpiresAt = x.now.Add(-time.Hour)
			x.pass(t)
			switch mode {
			case "dead remains":
				x.locks.views[h.Host] = original
			case "absence":
				delete(x.locks.views, h.Host)
			case "malformed":
				x.locks.views[h.Host] = hafresh.View{ETag: "bad"}
			case "unbound successor":
				x.c.cfg.ValidateSuccessor = func(context.Context, string, string) (bool, error) { return false, nil }
			case "new record":
				h.Host = "new.example.com"
				h.Pool = "other"
				x.inv.Records = append(x.inv.Records, h)
				x.locks.views[h.Host] = original
			case "incomplete":
				x.inv.Complete = false
			}
			x.pass(t)
			d, e := x.r.Departure(t.Context(), x.d.ID)
			if e != nil || d.Phase == "complete" {
				t.Fatal(d, e)
			}
		})
	}
}

type completionStore struct {
	release.Store
	raw                   release.IndexedDeleter
	deletes, indexes      int
	deny, lost, indexFail bool
	indexDenied           bool
	deleteErr             error
}

func (s *completionStore) DeleteRevision(ctx context.Context, k, e string) error {
	s.deletes++
	if s.deleteErr != nil {
		return s.deleteErr
	}
	if s.deny {
		return &smithy.GenericAPIError{Code: "AccessDenied"}
	}
	err := s.raw.DeleteRevision(ctx, k, e)
	if err == nil && s.lost {
		s.lost = false
		return errors.New("lost_response")
	}
	return err
}
func (s *completionStore) IndexDeletion(ctx context.Context, k string) error {
	s.indexes++
	if s.indexDenied {
		return &smithy.GenericAPIError{Code: "AccessDenied"}
	}
	if s.indexFail {
		return errors.New("index_offline")
	}
	return s.raw.IndexDeletion(ctx, k)
}
func TestDepartureDeleteDenied(t *testing.T) {
	x := newScanRig(t, 1)
	store := &completionStore{Store: x.store, raw: x.store, deny: true}
	x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return store, nil }
	pages := 0
	notices := 0
	x.c.cfg.Logf = func(f string, _ ...any) {
		if strings.Contains(f, "ha_departure_permission_fault") {
			notices++
		}
	}
	x.c.cfg.Page = func(context.Context, registry.HADeparture, []provision.DepartureHost) error { pages++; return nil }
	x.pass(t)
	_, err := x.c.ScanPass(t.Context())
	if err == nil {
		t.Fatal("denial swallowed")
	}
	for range 3 {
		_ = x.c.Complete(t.Context(), x.d.ID)
	}
	if pages != 0 || notices != 1 || store.indexes != 0 || x.imports != 1 {
		t.Fatal(pages, store.indexes, x.imports)
	}
	store.deny = false
	if err = x.c.Complete(t.Context(), x.d.ID); err != nil {
		t.Fatal(err)
	}
	if x.imports != 1 {
		t.Fatal("reimported")
	}
}
func TestDepartureDeletionRace(t *testing.T) {
	for _, mode := range []string{"lost", "index", "replacement"} {
		t.Run(mode, func(t *testing.T) {
			x := newScanRig(t, 1)
			store := &completionStore{Store: x.store, raw: x.store}
			x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return store, nil }
			x.pass(t)
			switch mode {
			case "lost":
				store.lost = true
			case "index":
				store.indexFail = true
			case "replacement":
				raw, _ := json.Marshal(edgesfile.PlacementView{V: 1, Box: x.d.Box.Ref, BoxID: x.d.Box.Ref, Region: x.d.Box.Scope.CloudRegion, DataBucket: x.d.Box.Scope.DataBucket, SecretsKeyFP: x.d.Box.Scope.SecretsKeyFP})
				_, err := x.store.Put(t.Context(), x.d.EdgesKey, raw, x.d.EdgesETag)
				if err != nil {
					t.Fatal(err)
				}
			}
			_, err := x.c.ScanPass(t.Context())
			if err == nil {
				t.Fatal("failure swallowed")
			}
			d, e := x.r.Departure(t.Context(), x.d.ID)
			if e != nil || d.Phase == "complete" {
				t.Fatal(d, e)
			}
			store.indexFail = false
			err = x.c.Complete(t.Context(), x.d.ID)
			if mode == "replacement" {
				if err == nil {
					t.Fatal("replacement accepted")
				}
				if _, _, e = x.store.Get(t.Context(), x.d.EdgesKey); e != nil {
					t.Fatal(e)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if store.deletes != 1 || x.imports != 1 {
					t.Fatal(store.deletes, x.imports)
				}
			}
		})
	}
}
func TestDepartureRequestBudget(t *testing.T) {
	for _, listed := range []bool{false, true} {
		t.Run(fmt.Sprintf("listed=%v", listed), func(t *testing.T) {
			limit := 32
			if listed {
				limit = 128
			}
			n := 2*limit + 1
			x := newScanRig(t, n)
			var reader DepartureLockReader = x.locks
			if listed {
				reader = listedRig(x, "instances")
			}
			constructs := 0
			x.c.cfg.NewReader = func(context.Context, string) (DepartureLockReader, error) { constructs++; return reader, nil }
			for range 6 {
				before := x.locks.reads
				x.pass(t)
				if x.locks.reads-before > limit {
					t.Fatal("page exceeded", x.locks.reads-before, limit)
				}
			}
			if x.locks.reads != 2*n || constructs != 6 || x.imports != n {
				t.Fatal(x.locks.reads, constructs, x.imports)
			}
			x.pass(t)
			if constructs != 6 {
				t.Fatal("idle opened reader")
			}
		})
	}
}
func TestDepartureFairScheduling(t *testing.T) {
	x := newScanRig(t, 65)
	d := x.d
	d.ID = "other"
	d.Box.Ref = "other"
	d.Box.InstanceID = "i-2123456789abcdef0"
	d.EdgesKey = "control/edges/other.json"
	d.EdgesETag = "other"
	if err := x.r.EnrollDeparture(t.Context(), d, ""); err != nil {
		t.Fatal(err)
	}
	x.c.evidence[d.ID] = true
	for range 4 {
		x.pass(t)
	}
	a, err := x.r.DepartureScan(t.Context(), x.d.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := x.r.DepartureScan(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if a.Cursor != 0 || b.Cursor != 0 || len(a.Visited) != 64 || len(b.Visited) != 64 {
		t.Fatal(a.Cursor, b.Cursor, len(a.Visited), len(b.Visited))
	}
}

type scanQueue struct {
	received atomic.Int32
	deleted  atomic.Int32
	receipt  string
}

func (q *scanQueue) Receive(ctx context.Context, _ time.Duration) ([]hadeparture.Message, error) {
	if q.received.Add(1) == 1 {
		return []hadeparture.Message{{ID: "event", Receipt: q.receipt, Body: []byte(`{"version":"0","id":"event","source":"aws.ec2","detail-type":"EC2 Instance State-change Notification","account":"111122223333","region":"eu-west-1","detail":{"instance-id":"i-1123456789abcdef0","state":"terminated"}}`)}}, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (q *scanQueue) Delete(_ context.Context, receipt string) error {
	if receipt != q.receipt {
		return errors.New("stale_receipt")
	}
	q.deleted.Add(1)
	return nil
}
func (x *scanRig) start(t *testing.T, receipt string) *scanQueue {
	t.Helper()
	q := &scanQueue{receipt: receipt}
	x.c.cfg.Self.Account = x.d.Box.Account
	x.c.consumer = hadeparture.NewConsumer(func(context.Context) error { return nil }, x.c.record, nil)
	life, err := x.c.Start(t.Context(), func(context.Context) (hadeparture.Queue, error) { return q, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = life.Stop(context.Background()) })
	select {
	case <-life.Started():
	case <-time.After(time.Second):
		t.Fatal("consumer failed to start")
	}
	return q
}
func TestDeparturePoolCoverage(t *testing.T) {
	b := newScanRig(t, 2)
	c := newScanRig(t, 2)
	b.c.cfg.Self.Ref = "receiver-b"
	b.c.cfg.Self.InstanceID = "i-2123456789abcdef0"
	c.c.cfg.Self.Ref = "receiver-c"
	c.c.cfg.Self.InstanceID = "i-3123456789abcdef0"
	installScanSuccessorValidator(t, b, b.c.cfg.Self, c.c.cfg.Self)
	installScanSuccessorValidator(t, c, b.c.cfg.Self, c.c.cfg.Self)
	b.inv.Records[1].Pool = "hapair"
	c.inv = b.inv
	c.locks = b.locks
	c.store = b.store
	c.c.cfg.Policy = func() LocalPolicy { return LocalPolicy{Scope: c.d.Box.Scope, Pools: []string{"", "hapair"}} }
	qb := b.start(t, "queue-b-current")
	qc := c.start(t, "queue-c-current")
	adoptC := c.c.cfg.Adopt
	c.c.cfg.Adopt = func(context.Context, provision.DepartureHost, registry.HADeparture, hafresh.View) (activator.AdoptResult, error) {
		return activator.Deferred, nil
	}
	c.pass(t)
	c.c.cfg.Adopt = adoptC
	b.pass(t)
	if b.imports != 1 || qb.deleted.Load() != 0 {
		t.Fatal(b.imports, qb.deleted.Load())
	}
	b.pass(t)
	b.pass(t)
	if qb.deleted.Load() != 0 {
		t.Fatal("B completed while hapair still named D")
	}
	c.pass(t)
	if c.imports != 1 {
		t.Fatal(c.imports)
	}
	c.pass(t)
	b.pass(t)
	b.pass(t)
	if qb.deleted.Load() != 1 || qc.deleted.Load() != 1 {
		t.Fatal(qb.deleted.Load(), qc.deleted.Load())
	}
	if qb.received.Load() == 0 || qc.received.Load() == 0 {
		t.Fatal("coverage gated receive")
	}
}
func TestDepartureCoverageIsolationIntegrated(t *testing.T) {
	x := newScanRig(t, 2)
	x.inv.Records[1].Pool = "hapair"
	q := x.start(t, "current")
	x.pass(t)
	if x.imports != 1 {
		t.Fatal(x.imports)
	}
	// Both asleep and awake legacy sidecars remain in the pre-filter census.
	for _, state := range []string{"asleep", "awake"} {
		h := provision.DepartureHost{Host: "worker.example.com", Kind: "sidecar", Lifetime: "side-life", Revision: state}
		x.inv.Records = append(x.inv.Records[:2], h)
		x.pass(t)
		d, e := x.r.Departure(t.Context(), x.d.ID)
		if e != nil || d.Phase == "complete" || q.deleted.Load() != 0 {
			t.Fatal(d, e, q.deleted.Load())
		}
	}
	x.c.cfg.Policy = func() LocalPolicy { return LocalPolicy{Scope: x.d.Box.Scope, Pools: []string{"", "hapair"}} }
	x.pass(t)
	if x.imports != 2 {
		t.Fatal("policy correction required restart", x.imports)
	}
	x.inv.Records = x.inv.Records[:2]
	x.inv.Generation = "retired-sidecar"
	x.pass(t)
	x.pass(t)
	if q.deleted.Load() != 1 {
		t.Fatal("did not finish after authoritative retirement")
	}
}
func TestDepartureScannerDeath(t *testing.T) {
	x := newScanRig(t, 2)
	oldQueue := x.start(t, "old-receipt")
	ctx, cancel := context.WithCancel(t.Context())
	adopt := x.c.cfg.Adopt
	x.c.cfg.Adopt = func(ctx context.Context, h provision.DepartureHost, d registry.HADeparture, v hafresh.View) (activator.AdoptResult, error) {
		result, err := adopt(ctx, h, d, v)
		cancel()
		return result, err
	}
	_, _ = x.c.ScanPass(ctx)
	if x.imports != 1 {
		t.Fatal(x.imports)
	}
	y := newScanRig(t, 2)
	y.locks = x.locks
	y.store = x.store
	y.inv = x.inv
	newQueue := y.start(t, "redelivered-current-receipt")
	y.pass(t)
	y.pass(t)
	if oldQueue.deleted.Load() != 0 || newQueue.deleted.Load() != 1 {
		t.Fatal(oldQueue.deleted.Load(), newQueue.deleted.Load())
	}
	if y.imports != 1 {
		t.Fatal("successor reimported or remaining lost", y.imports)
	}
	d, err := y.r.Departure(t.Context(), y.d.ID)
	if err != nil || d.Phase != "complete" {
		t.Fatal(d, err)
	}
}

func TestDepartureNoEarlyDeleteCommitFailure(t *testing.T) {
	for _, phase := range []string{"authority_complete", "edges_deleted_or_absent", "indexed", "complete"} {
		t.Run(phase, func(t *testing.T) {
			x := newScanRig(t, 1)
			x.pass(t)
			db, err := sql.Open("sqlite", x.r.Path())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			_, err = db.Exec(`CREATE TRIGGER fail_departure_phase BEFORE UPDATE OF phase ON ha_departures WHEN NEW.phase='` + phase + `' BEGIN SELECT RAISE(ABORT,'injected_commit'); END`)
			if err != nil {
				t.Fatal(err)
			}
			_, err = x.c.ScanPass(t.Context())
			if err == nil {
				t.Fatal("commit failure ignored")
			}
			d, err := x.r.Departure(t.Context(), x.d.ID)
			if err != nil || d.Phase == "complete" {
				t.Fatal(d, err)
			}
			if phase == "authority_complete" {
				if _, _, err = x.store.Get(t.Context(), x.d.EdgesKey); err != nil {
					t.Fatal("early delete", err)
				}
			}
			if _, err = db.Exec(`DROP TRIGGER fail_departure_phase`); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				x.pass(t)
			}
			d, err = x.r.Departure(t.Context(), x.d.ID)
			if err != nil || d.Phase != "complete" {
				t.Fatal(d, err)
			}
			if x.imports != 1 {
				t.Fatal("commit replay imported again", x.imports)
			}
		})
	}
}
func TestDepartureProductionImporter(t *testing.T) {
	t.Cleanup(lease.ProcessStateForTest())
	fx := locktest.NewLockFixture(t)
	a, _, _ := departureArmFixture(t)
	a.Self.Scope.DataBucket = fx.Bucket
	a.ProofStore = nil
	a.Backend.Cfg.Bucket = fx.Bucket
	a.Backend.Registry = a.Registry
	a.Backend.DataDir = filepath.Join(t.TempDir(), "data")
	a.Backend.RunDirOverride = filepath.Join(t.TempDir(), "run")
	a.Backend.Control = instancectl.NewClient("/unused/control.sock")
	a.Backend.Cfg.Record = func(context.Context, registry.Route) (activator.RecordFacts, error) {
		return activator.RecordFacts{LifetimeEntry: provision.LifetimeEntry{ID: "life", HA: true}}, nil
	}
	files, err := lease.NewFilesStore(t.Context(), fx.Bucket, "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	a.Backend.FilesStore = files
	rt := registry.Route{Host: "shop.example.com", Kind: "instance", Account: "bab", App: "shop", Status: "ready", HA: true, Provisioned: true, Hibernate: true, DBPath: provision.NestedDBPath(a.Backend.DataDir, "shop.example.com"), Socket: filepath.Join(a.Backend.RunDirOverride, "instances", provision.InstanceID("shop.example.com"), "app.sock")}
	if err := a.Registry.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	a.Service = activator.New(a.Backend.Cfg, a.Backend, a.Registry)
	a.Service.DutyStore = a.Registry
	lease.SetSelf(hafresh.Self{Ref: a.Self.Ref, IID: a.Self.InstanceID, Account: a.Self.Account, Region: a.Self.Scope.CloudRegion})
	if err := lease.SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	p, err := hostfiles.Open(t.Context(), a.Backend.FilesStore, "instances/shop.example.com/files/0/")
	if err != nil {
		t.Fatal(err)
	}
	if err = hostfiles.StageWake(t.Context(), p, hostfiles.WakeState{V: 1, Host: rt.Host, NextDue: 9999999999, Timers: []hostfiles.WakeTimer{{Name: "reminder", Kind: "once", Spec: "at 9999999999", Path: "/remind", NextAt: 9999999999, Registration: "original"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	body, _ := hafresh.MarkerBody(5, hafresh.Marker{V: 1, Box: "dead", IID: "i-1123456789abcdef0", Lifetime: "life"})
	fx.PutLock("instances/shop.example.com", body)
	records := []provision.DepartureHost{{Host: rt.Host, Account: rt.Account, App: rt.App, Kind: "instance", HA: true, Lifetime: "life", Revision: "one"}}
	for i := 1; i < 33; i++ {
		other := rt
		other.Host = fmt.Sprintf("shop%d.example.com", i)
		other.DBPath = provision.NestedDBPath(a.Backend.DataDir, other.Host)
		other.Socket = filepath.Join(a.Backend.RunDirOverride, "instances", provision.InstanceID(other.Host), "app.sock")
		if err = a.Registry.Upsert(other); err != nil {
			t.Fatal(err)
		}
		pub, e := hostfiles.Open(t.Context(), files, "instances/"+other.Host+"/files/0/")
		if e != nil {
			t.Fatal(e)
		}
		if e = hostfiles.StageWake(t.Context(), pub, hostfiles.WakeState{V: 1, Host: other.Host, NextDue: 9999999999}); e != nil {
			t.Fatal(e)
		}
		if _, e = pub.Commit(t.Context()); e != nil {
			t.Fatal(e)
		}
		fx.PutLock("instances/"+other.Host, body)
		records = append(records, provision.DepartureHost{Host: other.Host, Account: other.Account, App: other.App, Kind: "instance", HA: true, Lifetime: "life", Revision: "one"})
	}

	c, life, err := armHADepartures(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	if err = life.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	obs, err := c.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "dead", Scope: a.Self.Scope}, EdgesKey: "control/edges/dead.json", EdgesETag: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Enqueue(t.Context(), obs); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	inv := provision.InventorySnapshot{Generation: "fresh", Complete: true, WalkStartedAt: now.Add(time.Second), SourceReadStartedAt: now.Add(time.Second), Records: records}
	c.cfg.Now = func() time.Time { return now }
	c.cfg.Inventory = func() provision.InventorySnapshot { return inv }
	// The adopter's own cloud binding is already established at arm time.
	c.cfg.ValidateSuccessor = func(ctx context.Context, ref, iid string) (bool, error) {
		return ref == a.Self.Ref && iid == a.Self.InstanceID, nil
	}

	c.cfg.Cache = &termfence.ProofCache{}
	a.Backend.TerminationProofs.Cache = c.cfg.Cache
	constructors := 0
	reader := c.cfg.NewReader
	c.cfg.NewReader = func(ctx context.Context, region string) (DepartureLockReader, error) {
		constructors++
		return reader(ctx, region)
	}
	for page, want := range []struct{ gets, puts, lists int }{{199, 66, 1}, {33, 0, 1}} {
		before := len(fx.Requests())
		if _, err = c.ScanPass(t.Context()); err != nil {
			t.Fatal(err)
		}
		gets, puts, lists := 0, 0, 0
		for _, request := range fx.Requests()[before:] {
			if strings.HasPrefix(request, "GET ") {
				gets++
			} else if strings.HasPrefix(request, "PUT ") {
				puts++
			} else if request == "LIST instances/" {
				lists++
			} else {
				t.Fatal("unexpected request", request)
			}
		}
		if gets != want.gets || puts != want.puts || lists != want.lists {
			t.Fatalf("page %d: GET=%d PUT=%d LIST=%d want %+v", page, gets, puts, lists, want)
		}
		now = now.Add(31 * time.Second)
	}
	if constructors != 2 {
		t.Fatal("scan reader clients", constructors)
	}

	duty, ok, err := a.Registry.HADuty(rt.Host, "life")
	if err != nil || !ok || duty.Basis != "adopted" {
		t.Fatal(duty, ok, err)
	}
	timers, err := a.Registry.TimersFor(rt.Host)
	if err != nil || len(timers) != 1 || timers[0].Registration != "original" {
		t.Fatal(timers, err)
	}
	var lock hafresh.Lock
	if err = json.Unmarshal(fx.LockBody("instances/shop.example.com"), &lock); err != nil || lock.Release == nil || lock.Release.Box != a.Self.Ref || lock.Release.Clean {
		t.Fatal(lock, err)
	}

	d, err := a.Registry.Departure(t.Context(), departureID(c.cfg.DeploymentBucket, obs.Box))
	if err != nil || d.Phase != "complete" {
		t.Fatal(d, err)
	}
}

func TestDepartureRestartCannotReuseAuthorityCheckpoint(t *testing.T) {
	x := newScanRig(t, 1)
	s := &completionStore{Store: x.store, raw: x.store, deny: true}
	x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return s, nil }
	x.pass(t)
	_, _ = x.c.ScanPass(t.Context())
	before := s.deletes
	x.c.evidence = nil
	s.deny = false
	if err := x.c.Complete(t.Context(), x.d.ID); err == nil {
		t.Fatal("restart reused authority checkpoint")
	}
	if s.deletes != before {
		t.Fatal("restart deleted before fresh evidence and rescan")
	}
}

func TestDepartureMovedPlacementRemainsInCensus(t *testing.T) {
	x := newScanRig(t, 1)
	x.inv.Records[0].Placement = "other"
	for range 2 {
		x.pass(t)
	}
	d, err := x.r.Departure(t.Context(), x.d.ID)
	if err != nil || d.Phase == "complete" || x.locks.reads != 2 || x.imports != 0 {
		t.Fatal(d.Phase, x.locks.reads, x.imports, err)
	}
}

func TestDepartureBlockedDepartureDoesNotStopAnother(t *testing.T) {
	x := newScanRig(t, 2)
	x.inv.Records[0].Pool = "hapair"
	other := x.d
	other.ID = "other"
	other.Box.InstanceID = "i-2123456789abcdef0"
	other.Box.Ref = groupReferenceOf(other.Box.Account, other.Box.InstanceID)
	other.EdgesKey = "control/edges/" + other.Box.Ref + ".json"
	var err error
	other.EdgesETag, err = x.store.Put(t.Context(), other.EdgesKey, []byte("other"), "")
	if err != nil {
		t.Fatal(err)
	}
	if err = x.r.EnrollDeparture(t.Context(), other, ""); err != nil {
		t.Fatal(err)
	}
	x.c.evidence[other.ID] = true
	h := x.inv.Records[1]
	v := x.locks.views[h.Host]
	v.Lock.Release.Box = other.Box.Ref
	v.Lock.Release.IID = other.Box.InstanceID
	v.Lock.Owner = hafresh.MarkerOwner(*v.Lock.Release)
	x.locks.views[h.Host] = v
	for range 6 {
		x.pass(t)
	}
	dead, err := x.r.Departure(t.Context(), x.d.ID)
	if err != nil || dead.Phase == "complete" {
		t.Fatal(dead, err)
	}
	done, err := x.r.Departure(t.Context(), other.ID)
	if err != nil || done.Phase != "complete" || x.imports != 1 {
		t.Fatal(done, x.imports, err)
	}
}

func TestDepartureStableInventoryRefreshPreservesProgress(t *testing.T) {
	x := newScanRig(t, 33)
	x.pass(t)
	x.inv.Generation = "new-walk"
	x.inv.WalkStartedAt = x.now
	x.inv.SourceReadStartedAt = x.now
	x.pass(t)
	if x.imports != 33 || x.locks.reads != 33 {
		t.Fatal("unchanged records reset progress", x.imports, x.locks.reads)
	}
	x.pass(t)
	x.inv.Generation = "another-walk"
	x.inv.WalkStartedAt = x.now
	x.inv.SourceReadStartedAt = x.now
	x.pass(t)
	d, err := x.r.Departure(t.Context(), x.d.ID)
	if err != nil || d.Phase != "complete" || x.locks.reads != 66 {
		t.Fatal(d.Phase, x.locks.reads, err)
	}
}
