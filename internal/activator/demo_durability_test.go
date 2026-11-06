//go:build linux

package activator

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3fake"
)

func demoDataRoute(t *testing.T, b *ExecBackend) registry.Route {
	t.Helper()
	host := "bright-otter-42.example.com"
	return registry.Route{Host: host, Account: "bab", App: "tmp-demo-bright-otter-42", Kind: "instance", Hibernate: true, Provisioned: true,
		Socket: provision.NestedSocket(host), DBPath: provision.NestedDBPath(b.DataDir, host), Region: "fleet/demo", Assigned: assignA,
		DemoID: "AAAAAAAAAAAAAAAAAAAAAA", DemoHost: host, DemoLifetime: "life-1", DemoExpiresAt: time.Now().Add(time.Hour).Unix()}
}

// Every data request is counted, including an unexpected restore or snapshot.
type demoDataSpy struct {
	release.Store
	gets, puts, snapshots atomic.Int64
}

func (s *demoDataSpy) Get(ctx context.Context, key string) ([]byte, string, error) {
	if !strings.Contains(key, "/demo-initialized/") {
		s.gets.Add(1)
	}
	return s.Store.Get(ctx, key)
}
func (s *demoDataSpy) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	if !strings.Contains(key, "/demo-initialized/") {
		s.puts.Add(1)
	}
	if strings.Contains(key, "snapshot") || strings.Contains(key, "/files/") {
		s.snapshots.Add(1)
	}
	return s.Store.Put(ctx, key, body, match)
}

func TestDemoDatabaseSurvivesLocalRestart(t *testing.T) {
	ctx := context.Background()
	b := testExecBackend(t)
	spy := &demoDataSpy{Store: release.NewDirStore(t.TempDir())}
	b.FilesStore = spy
	rt := demoDataRoute(t, b)
	var replicaGETs atomic.Int64
	old := restoreReplica
	restoreReplica = func(context.Context, string, string, string, string) (bool, error) {
		replicaGETs.Add(1)
		return false, nil
	}
	t.Cleanup(func() { restoreReplica = old })
	fresh, err := b.Restore(ctx, rt)
	if err != nil || !fresh {
		t.Fatalf("new instance: fresh=%v err=%v", fresh, err)
	}
	db, err := sql.Open("sqlite", rt.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE saved (value TEXT); INSERT INTO saved VALUES ('previous SQLite value')"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	// Separate backends model sleep/wake, an agent restart and a binary update.
	for i := 0; i < 3; i++ {
		next := &ExecBackend{ServedPools: eligibleSharedPools, Cfg: b.Cfg, DataDir: b.DataDir, OptDir: b.OptDir, FilesStore: spy}
		rt.Version = "v2"
		if fresh, err = next.Restore(ctx, rt); err != nil || fresh {
			t.Fatalf("restart %d: fresh=%v err=%v", i, fresh, err)
		}
		db, err = sql.Open("sqlite", rt.DBPath)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		err = db.QueryRow("SELECT value FROM saved").Scan(&got)
		db.Close()
		if err != nil || got != "previous SQLite value" {
			t.Fatalf("restart %d: %q %v", i, got, err)
		}
	}
	if err = os.Remove(rt.DBPath); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if fresh, err = b.Restore(ctx, rt); err == nil || fresh {
			t.Errorf("established instance booted empty: fresh=%v err=%v", fresh, err)
		}
	}
	// Losing the entire local directory and registry must not reset first boot.
	replacement := testExecBackend(t)
	replacement.FilesStore = spy
	lost := demoDataRoute(t, replacement)
	if fresh, err = replacement.Restore(ctx, lost); err == nil || fresh {
		t.Errorf("replacement booted empty: fresh=%v err=%v", fresh, err)
	}
	if n := replicaGETs.Load(); n != 0 {
		t.Errorf("replica restore GETs=%d", n)
	}
	if g, p, s := spy.gets.Load(), spy.puts.Load(), spy.snapshots.Load(); g+p+s != 0 {
		t.Errorf("data GETs=%d PUTs=%d snapshots=%d", g, p, s)
	}
}

func TestDemoLeaseWithoutReplication(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	fake := s3fake.New(store)
	var renewals, replicaGETs, replicaPUTs, snapshots atomic.Int64
	var failRenew, releasedWhileRunning atomic.Bool
	var running atomic.Pointer[fakeProc]
	fake.OnRequest(func(r *http.Request) (int, <-chan struct{}) {
		if strings.HasSuffix(r.URL.Path, "/lock.json") {
			if r.Method == http.MethodDelete {
				if p := running.Load(); p != nil && !p.isStopped() {
					releasedWhileRunning.Store(true)
				}
			}
			if r.Method == http.MethodPut && r.Header.Get("If-Match") != "" {
				renewals.Add(1)
				if failRenew.Load() {
					return http.StatusPreconditionFailed, nil
				}
			}
		} else {
			if r.Method == http.MethodGet {
				replicaGETs.Add(1)
			}
			if r.Method == http.MethodPut {
				replicaPUTs.Add(1)
			}
			if strings.Contains(r.URL.Path, "snapshot") || strings.Contains(r.URL.Path, "/0000/") {
				snapshots.Add(1)
			}
		}
		return 0, nil
	})
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	held, err := lease.AcquireTTL(ctx, "data", "instances/demo", "test-region", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Release(ctx) })
	l := &execLease{held: held, defaultDB: filepath.Join(t.TempDir(), "missing.db")}
	local, ok := any(l).(interface {
		KeepLocal(context.Context) (Rep, error)
	})
	if !ok {
		t.Fatal("execLease lacks KeepLocal; demos still require a replicator")
	}
	a, backend, _, reg := testActivator(t, time.Hour)
	t.Cleanup(func() { a.Shutdown(ctx); reg.Close() })
	rt := demoDataRoute(t, testExecBackend(t))
	backend.setIdentity("v1")
	backend.leaseWrap = func(*fakeLease) Lease { return l }
	a.BeforeExec = func(context.Context, string, string) error { return nil }
	a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "demo", Label: "demo-1", Record: func(context.Context, registry.Route) (*provision.Record, error) {
		return &provision.Record{Host: rt.Host, Account: rt.Account, App: rt.App, Region: rt.Region, FleetBox: "demo-1", FleetBoxAt: rt.Assigned, Demo: &demo.Descriptor{ID: rt.DemoID, Host: rt.Host, Lifetime: rt.DemoLifetime, ExpiresAt: rt.DemoExpiresAt}}, nil
	}}
	if err := wakeOnce(a, rt); err != nil {
		t.Fatal(err)
	}
	proc := backend.lastProc()
	running.Store(proc)
	a.mu.Lock()
	rep := a.entries[rt.Host].rep
	a.mu.Unlock()
	if _, err := local.KeepLocal(ctx); err == nil {
		t.Fatal("local lease handed out twice")
	}
	if _, err := l.Replicate(ctx, l.defaultDB, 0); err == nil {
		t.Fatal("local lease allowed a later replicator")
	}
	if peer, err := lease.AcquireTTL(ctx, "data", "instances/demo", "test-region", 3*time.Second); err == nil {
		peer.Release(ctx)
		t.Fatal("concurrentWriters > 1")
	}
	waitFor(t, "lease renewal", func() bool { return renewals.Load() > 0 })
	if rep.Err() != nil {
		t.Fatalf("renewing lease: %v", rep.Err())
	}
	failRenew.Store(true)
	waitFor(t, "lease loss", func() bool { return rep.Err() != nil })
	a.sweepOnce()
	waitFor(t, "lost lease stops app", func() bool { return proc.isStopped() && a.entryCount() == 0 })
	if releasedWhileRunning.Load() {
		t.Fatal("lease released before app stopped")
	}
	if g, p, s := replicaGETs.Load(), replicaPUTs.Load(), snapshots.Load(); g+p+s != 0 {
		t.Fatalf("replica GETs=%d PUTs=%d snapshots=%d", g, p, s)
	}
}

type demoTestLease struct {
	*fakeLease
	local *atomic.Int64
}

func (l *demoTestLease) KeepLocal(context.Context) (Rep, error) { l.local.Add(1); return l.rep, nil }

func TestDemoLeaseServiceStopsBeforeRelease(t *testing.T) {
	a, b, _, reg := testActivator(t, time.Hour)
	t.Cleanup(func() { a.Shutdown(context.Background()); reg.Close() })
	eb := testExecBackend(t)
	rt := demoDataRoute(t, eb)
	b.setIdentity("v1")
	var local, verified atomic.Int64
	b.leaseWrap = func(l *fakeLease) Lease { return &demoTestLease{l, &local} }
	a.BeforeExec = func(context.Context, string, string) error { verified.Add(1); return nil }
	a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "demo", Label: "demo-1", Record: func(context.Context, registry.Route) (*provision.Record, error) {
		return &provision.Record{Host: rt.Host, Account: rt.Account, App: rt.App, Region: rt.Region, FleetBox: "demo-1", FleetBoxAt: rt.Assigned, Demo: &demo.Descriptor{ID: rt.DemoID, Host: rt.Host, Lifetime: rt.DemoLifetime, ExpiresAt: rt.DemoExpiresAt}}, nil
	}}
	if err := wakeOnce(a, rt); err != nil {
		t.Fatal(err)
	}
	proc, rep := b.lastProc(), b.lastRep()
	var releasedWhileRunning atomic.Bool
	rep.setOnClose(func() {
		if !proc.isStopped() {
			releasedWhileRunning.Store(true)
		}
	})
	rep.setErr(lease.ErrLost)
	a.sweepOnce()
	waitFor(t, "lost lease stops app", func() bool { return proc.isStopped() && rep.isClosed() })
	if releasedWhileRunning.Load() {
		t.Fatal("lease released before app stopped")
	}
	if local.Load() != 1 || verified.Load() == 0 {
		t.Fatalf("KeepLocal=%d policy checks=%d", local.Load(), verified.Load())
	}
	b.mu.Lock()
	calls := len(b.syncIntervals)
	b.mu.Unlock()
	if calls != 0 {
		t.Fatalf("Replicate called %d times", calls)
	}
}

func TestDemoDatabaseRejectsOtherDurabilityPaths(t *testing.T) {
	ctx := context.Background()
	b := testExecBackend(t)
	rt := demoDataRoute(t, b)
	spy := &demoDataSpy{Store: release.NewDirStore(t.TempDir())}
	b.FilesStore = spy
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b.EscrowKey = key
	var haReads atomic.Int64
	b.Cfg.Record = func(context.Context, registry.Route) (RecordFacts, error) {
		haReads.Add(1)
		return RecordFacts{LifetimeEntry: provision.LifetimeEntry{HA: true}}, nil
	}
	if ha, err := b.IsHA(ctx, rt); ha || err != nil {
		t.Errorf("demo classified HA: %v %v", ha, err)
	}
	if _, err := b.mintGuardFor(ctx, rt); err != nil {
		t.Errorf("local secret mint: %v", err)
	}
	if haReads.Load() != 0 {
		t.Errorf("demo queried HA state %d times", haReads.Load())
	}
	if b.escrowEligible(rt) {
		t.Error("demo eligible for escrow")
	}
	if err := b.Seed(ctx, rt); err == nil {
		t.Error("demo seed permitted")
	}
	if err := b.SeedExe(ctx, rt, release.StagedIdentity{}); err == nil {
		t.Error("demo seed exe permitted")
	}
	if _, err := b.openHostFiles(ctx, rt); err == nil {
		t.Error("demo HA publisher opened")
	}
	if err := os.MkdirAll(filepath.Dir(rt.DBPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := b.ensureAdminTokenFor(ctx, rt, b.pathsFor(rt)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.launchEnvLayer(ctx, rt); err != nil {
		t.Fatal(err)
	}
	_ = b.EscrowSweep(ctx, []registry.Route{rt})
	for name, mut := range map[string]func(*registry.Route){
		"partial":    func(r *registry.Route) { r.DemoLifetime = "" },
		"seed":       func(r *registry.Route) { r.Seed = `["seed"]` },
		"import":     func(r *registry.Route) { r.SeedSource = `{}` },
		"HA":         func(r *registry.Route) { r.HA = true },
		"replica":    func(r *registry.Route) { r.Replica = true },
		"stateless":  func(r *registry.Route) { r.Stateless = true },
		"moved":      func(r *registry.Route) { r.Moved = true },
		"unassigned": func(r *registry.Route) { r.Assigned = "" },
		"expired":    func(r *registry.Route) { r.DemoExpiresAt = time.Now().Add(-time.Second).Unix() },
	} {
		t.Run(name, func(t *testing.T) {
			bad := rt
			mut(&bad)
			if fresh, err := b.Restore(ctx, bad); err == nil || fresh {
				t.Errorf("unsafe restore fresh=%v err=%v", fresh, err)
			}
		})
	}
	if g, p, s := spy.gets.Load(), spy.puts.Load(), spy.snapshots.Load(); g+p+s != 0 {
		t.Errorf("data GETs=%d PUTs=%d snapshots=%d", g, p, s)
	}
}

func TestDemoLeaseRefusesUnverifiedOrUnsupportedWake(t *testing.T) {
	for _, kind := range []string{"unverified", "no-hook", "no-local-lease", "wrong-box", "claims"} {
		t.Run(kind, func(t *testing.T) {
			a, b, _, reg := testActivator(t, time.Hour)
			t.Cleanup(func() { a.Shutdown(context.Background()); reg.Close() })
			rt := demoDataRoute(t, testExecBackend(t))
			b.setIdentity("v1")
			var local atomic.Int64
			b.leaseWrap = func(l *fakeLease) Lease { return &demoTestLease{l, &local} }
			a.BeforeExec = func(context.Context, string, string) error { return nil }
			a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "demo", Label: "demo-1", Record: func(context.Context, registry.Route) (*provision.Record, error) {
				return &provision.Record{Host: rt.Host, Account: rt.Account, App: rt.App, Region: rt.Region, FleetBox: "demo-1", FleetBoxAt: rt.Assigned, Demo: &demo.Descriptor{ID: rt.DemoID, Host: rt.Host, Lifetime: rt.DemoLifetime, ExpiresAt: rt.DemoExpiresAt}}, nil
			}}
			switch kind {
			case "unverified":
				a.BeforeExec = func(context.Context, string, string) error { return demo.ErrPolicy }
			case "no-hook":
				a.BeforeExec = nil
			case "no-local-lease":
				b.leaseWrap = nil
			case "wrong-box":
				a.Fleet.Label = "demo-2"
			case "claims":
				a.cfg.HostWrites.Enabled = true
			}
			if err := wakeOnce(a, rt); err == nil {
				t.Fatal("unsafe wake accepted")
			}
			if b.startCount() != 0 || local.Load() != 0 {
				t.Fatalf("starts=%d local leases=%d", b.startCount(), local.Load())
			}
			b.mu.Lock()
			calls := len(b.syncIntervals)
			b.mu.Unlock()
			if calls != 0 {
				t.Errorf("Replicate called %d times", calls)
			}
		})
	}
}

type demoRestoreBackend struct {
	*fakeBackend
	disk *ExecBackend
}

func (b *demoRestoreBackend) Restore(ctx context.Context, rt registry.Route) (bool, error) {
	return b.disk.Restore(ctx, rt)
}

func TestDemoDatabaseServiceSleepWakeAndAdoption(t *testing.T) {
	ctx := context.Background()
	disk := testExecBackend(t)
	rt := demoDataRoute(t, disk)
	spy := &demoDataSpy{Store: release.NewDirStore(t.TempDir())}
	disk.FilesStore = spy
	old := restoreReplica
	var restores atomic.Int64
	restoreReplica = func(context.Context, string, string, string, string) (bool, error) {
		restores.Add(1)
		return false, nil
	}
	t.Cleanup(func() { restoreReplica = old })
	a, b, _, reg := testActivator(t, time.Hour)
	t.Cleanup(func() { a.Shutdown(ctx); reg.Close() })
	a.backend = &demoRestoreBackend{fakeBackend: b, disk: disk}
	b.setIdentity("v1")
	var keeps atomic.Int64
	b.leaseWrap = func(l *fakeLease) Lease { return &demoTestLease{l, &keeps} }
	a.BeforeExec = func(context.Context, string, string) error { return nil }
	a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "demo", Label: "demo-1", Record: func(context.Context, registry.Route) (*provision.Record, error) {
		return &provision.Record{Host: rt.Host, Account: rt.Account, App: rt.App, Region: rt.Region, FleetBox: "demo-1", FleetBoxAt: rt.Assigned, Demo: &demo.Descriptor{ID: rt.DemoID, Host: rt.Host, Lifetime: rt.DemoLifetime, ExpiresAt: rt.DemoExpiresAt}}, nil
	}}
	if err := wakeOnce(a, rt); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", rt.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE saved (n INTEGER); INSERT INTO saved VALUES (42)"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	sleepEntry(t, a, rt.Host)
	if err = wakeOnce(a, rt); err != nil {
		t.Fatal(err)
	}
	b.setLive("v2")
	if !a.ConvergeAdopted(rt.Host, "v2") {
		t.Fatal("adoption did not cycle demo")
	}
	waitFor(t, "adoption stop", func() bool { return a.entryCount() == 0 })
	if err = wakeOnce(a, rt); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", rt.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	var got int
	err = db.QueryRow("SELECT n FROM saved").Scan(&got)
	db.Close()
	if err != nil || got != 42 {
		t.Fatalf("value after sleep, wake and adoption=%d err=%v", got, err)
	}
	sleepEntry(t, a, rt.Host)
	b.mu.Lock()
	replicate := len(b.syncIntervals)
	syncs := 0
	for _, r := range b.reps {
		syncs += r.syncs
	}
	b.mu.Unlock()
	if keeps.Load() != 3 || replicate != 0 || syncs != 0 || restores.Load() != 0 {
		t.Errorf("keeps=%d replication=%d snapshots=%d restores=%d", keeps.Load(), replicate, syncs, restores.Load())
	}
	if g, p, s := spy.gets.Load(), spy.puts.Load(), spy.snapshots.Load(); g+p+s != 0 {
		t.Errorf("data GETs=%d PUTs=%d snapshots=%d", g, p, s)
	}
}

func TestDemoDatabaseInitializationFailuresRefuse(t *testing.T) {
	for _, fault := range []string{"read", "write", "interrupted", "symlink", "empty"} {
		t.Run(fault, func(t *testing.T) {
			ctx := context.Background()
			b := testExecBackend(t)
			rt := demoDataRoute(t, b)
			bucket := &faultyBucket{Store: release.NewDirStore(t.TempDir())}
			b.FilesStore = bucket
			switch fault {
			case "read":
				bucket.set(errors.New("unavailable"), nil)
			case "write":
				bucket.set(nil, errors.New("unavailable"))
			case "interrupted":
				_, err := bucket.Store.Put(ctx, b.Cfg.hibernatePrefix(rt.Host)+"/demo-initialized/"+rt.DemoID+".json", []byte(`{"initialized":true}`), "")
				if err != nil {
					t.Fatal(err)
				}
			case "symlink", "empty":
				if err := os.MkdirAll(filepath.Dir(rt.DBPath), 0700); err != nil {
					t.Fatal(err)
				}
				if fault == "symlink" {
					if err := os.Symlink(filepath.Join(t.TempDir(), "absent.db"), rt.DBPath); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.WriteFile(rt.DBPath, nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if fresh, err := b.Restore(ctx, rt); err == nil || fresh {
				t.Fatalf("%s: fresh=%v err=%v", fault, fresh, err)
			}
		})
	}
}

func TestDemoDatabaseStatelessDeclarationRefused(t *testing.T) {
	a := &Service{}
	rt := demoDataRoute(t, testExecBackend(t))
	id := stagedID(t, t.TempDir(), "v1")
	a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
		return true, "manifest-digest", nil
	}
	if mode, _, err := a.storageMode(context.Background(), rt, id); mode || !errors.Is(err, errDemoData) {
		t.Fatalf("demo stateless mode=%v err=%v", mode, err)
	}
	rt.DemoID, rt.DemoHost, rt.DemoLifetime, rt.DemoExpiresAt = "", "", "", 0
	if mode, _, err := a.storageMode(context.Background(), rt, id); !mode || err != nil {
		t.Fatalf("ordinary stateless mode=%v err=%v", mode, err)
	}
}

func TestDemoRecordCannotWakeOrdinaryRow(t *testing.T) {
	a, b, _, reg := testActivator(t, time.Hour)
	t.Cleanup(func() { a.Shutdown(context.Background()); reg.Close() })
	rt := demoDataRoute(t, testExecBackend(t))
	descriptor := &demo.Descriptor{ID: rt.DemoID, Host: rt.DemoHost, Lifetime: rt.DemoLifetime, ExpiresAt: rt.DemoExpiresAt}
	rt.DemoID, rt.DemoHost, rt.DemoLifetime, rt.DemoExpiresAt = "", "", "", 0
	b.setIdentity("v1")
	a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "demo", Label: "demo-1", Record: func(context.Context, registry.Route) (*provision.Record, error) {
		return &provision.Record{Host: rt.Host, Account: rt.Account, App: rt.App, Region: rt.Region, FleetBox: "demo-1", FleetBoxAt: rt.Assigned, Demo: descriptor}, nil
	}}
	if err := wakeOnce(a, rt); !errors.Is(err, errDemoData) {
		t.Errorf("ordinary row with demo record: %v", err)
	}
	_, restores, starts := b.counts()
	b.mu.Lock()
	replicates := len(b.syncIntervals)
	b.mu.Unlock()
	if restores != 0 || replicates != 0 || starts != 0 {
		t.Errorf("Restore=%d Replicate=%d starts=%d; want none", restores, replicates, starts)
	}
}

func TestDemoLeaseRouteDescriptorChangesRefuse(t *testing.T) {
	rt := demoDataRoute(t, testExecBackend(t))
	for name, change := range map[string]func(*registry.Route){
		"id":       func(r *registry.Route) { r.DemoID = "BBBBBBBBBBBBBBBBBBBBBA" },
		"host":     func(r *registry.Route) { r.DemoHost = "shop.example.com" },
		"lifetime": func(r *registry.Route) { r.DemoLifetime = "life-2" },
		"expiry":   func(r *registry.Route) { r.DemoExpiresAt++ },
		"removed":  func(r *registry.Route) { r.DemoID, r.DemoHost, r.DemoLifetime, r.DemoExpiresAt = "", "", "", 0 },
	} {
		t.Run(name, func(t *testing.T) {
			now := rt
			change(&now)
			for _, pair := range [][2]registry.Route{{rt, now}, {now, rt}} {
				if err := leaseRouteChanged(pair[0], &pair[1], false); !errors.Is(err, errRouteChangedUnderLease) {
					t.Errorf("descriptor change accepted: %v", err)
				}
			}
		})
	}
	if err := leaseRouteChanged(rt, &rt, false); err != nil {
		t.Fatalf("unchanged descriptor refused: %v", err)
	}
}

type demoInitFaultStore struct {
	release.Store
	fault string
	gets  int
}

func (s *demoInitFaultStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets++
	if s.fault == "read-back" && s.gets == 2 || s.fault == "initial-read" && s.gets == 1 {
		return nil, "", errors.New("injected GET failure")
	}
	return s.Store.Get(ctx, key)
}

func (s *demoInitFaultStore) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	etag, err := s.Store.Put(ctx, key, body, match)
	if err == nil && s.fault == "PUT committed then error" {
		s.fault = ""
		return "", errors.New("injected error after committed PUT")
	}
	return etag, err
}

func TestDemoDatabaseInitializationRetry(t *testing.T) {
	for _, fault := range []string{"PUT committed then error", "read-back", "assignment-sync", "database-sync"} {
		t.Run(fault, func(t *testing.T) {
			ctx := context.Background()
			b := testExecBackend(t)
			rt := demoDataRoute(t, b)
			store := &demoInitFaultStore{Store: release.NewDirStore(t.TempDir()), fault: fault}
			b.FilesStore = store
			originalSync := durableSync
			t.Cleanup(func() { durableSync = originalSync })
			durableSync = func(dir string) error {
				_, dbErr := os.Stat(rt.DBPath)
				_, markerErr := os.Stat(rt.DBPath + AssignedMarkerSuffix)
				if dir == filepath.Dir(rt.DBPath) && (fault == "assignment-sync" && markerErr == nil || fault == "database-sync" && dbErr == nil) {
					return errors.New("injected directory sync failure")
				}
				return originalSync(dir)
			}
			if fresh, err := b.Restore(ctx, rt); err == nil || fresh {
				t.Fatalf("first attempt: fresh=%v err=%v", fresh, err)
			}
			durableSync = originalSync
			if _, err := os.Stat(rt.DBPath + ".demo-init-pending"); err != nil {
				t.Errorf("pending initialization lost: %v", err)
			}
			// A new backend has no attempt-local memory from the failed boot.
			next := &ExecBackend{ServedPools: eligibleSharedPools, Cfg: b.Cfg, DataDir: b.DataDir, OptDir: b.OptDir, FilesStore: store}
			fresh, err := next.Restore(ctx, rt)
			if err != nil || !fresh {
				t.Fatalf("retry: fresh=%v err=%v", fresh, err)
			}
			if _, err := os.Stat(rt.DBPath + ".demo-init-pending"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pending file survived successful initialization: %v", err)
			}
			db, err := sql.Open("sqlite", rt.DBPath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var tables int
			if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table'").Scan(&tables); err != nil || tables != 0 {
				t.Fatalf("retry database: tables=%d err=%v", tables, err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(rt.DBPath); err != nil {
				t.Fatal(err)
			}
			if fresh, err := next.Restore(ctx, rt); err == nil || fresh {
				t.Fatalf("completed retry later reseeded lost data: fresh=%v err=%v", fresh, err)
			}
		})
	}
}

func TestDemoDatabaseLostDiskCannotGainPendingProof(t *testing.T) {
	for _, fault := range []string{"", "initial-read"} {
		t.Run(fault, func(t *testing.T) {
			ctx := context.Background()
			b := testExecBackend(t)
			rt := demoDataRoute(t, b)
			store := &demoInitFaultStore{Store: release.NewDirStore(t.TempDir()), fault: fault}
			b.FilesStore = store
			key := b.Cfg.hibernatePrefix(rt.Host) + "/demo-initialized/" + rt.DemoID + ".json"
			if _, err := store.Store.Put(ctx, key, []byte(`{"initialized":true}`), ""); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 3; i++ {
				if fresh, err := b.Restore(ctx, rt); err == nil || fresh {
					t.Fatalf("lost disk retry %d: fresh=%v err=%v", i, fresh, err)
				}
			}
		})
	}
}
