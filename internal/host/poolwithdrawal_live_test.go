package host

import (
	"context"
	"log"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type withdrawalProofLog struct {
	done    chan string
	starts  atomic.Int32
	cgroups atomic.Int32
}

func (l *withdrawalProofLog) Write(p []byte) (int, error) {
	line := string(p)
	if strings.Contains(line, "ha_pool_withdrawal_proof_start") {
		l.starts.Add(1)
	}
	if strings.Contains(line, "ha_pool_withdrawal_pending code=cgroup host=") {
		l.cgroups.Add(1)
	}
	if strings.Contains(line, "ha_pool_withdrawal_proof_finish") {
		l.done <- line
	}
	return len(p), nil
}

func TestPoolWithdrawalLiveAgentTicks(t *testing.T) {
	for _, during := range []bool{false, true} {
		t.Run(map[bool]string{false: "refresh-after-proof", true: "refresh-during-proof"}[during], func(t *testing.T) {
			testPoolWithdrawalLiveAgentTicks(t, during, false)
		})
	}
}

func TestPoolWithdrawalFailedProofBackoff(t *testing.T) {
	testPoolWithdrawalLiveAgentTicks(t, false, true)
}

type withdrawalReadStore struct {
	release.Store
	reads atomic.Int32
}

func (s *withdrawalReadStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.reads.Add(1)
	return s.Store.Get(ctx, key)
}

func testPoolWithdrawalLiveAgentTicks(t *testing.T, during, failing bool) {
	t.Cleanup(lease.ProcessStateForTest())
	fx := locktest.NewLockFixture(t)
	reg := edgesTestRegistry(t)
	store := &withdrawalReadStore{Store: release.NewDirStore(t.TempDir())}
	pcfg := provision.ReconcileConfig{Region: "ie", Pools: []string{"other"}, DataDir: t.TempDir()}
	rec := provision.Record{Schema: 1, Host: "shop.example.com", Account: "bbw", App: "shop", Pool: "ha", Region: "ie", Channel: "stable", HA: true, CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(t.Context(), store, rec); err != nil {
		t.Fatal(err)
	}
	b := armableBackend(t)
	b.Cfg = activator.Config{Bucket: fx.Bucket, Region: "eu-west-1", Prefix: "instances", Idle: time.Hour, Record: haRecordFacts(func(context.Context) (release.Store, error) { return store, nil }, nil)}
	b.Registry, b.DataDir, b.RunDirOverride = reg, pcfg.DataDir, t.TempDir()
	b.CgroupRoot = t.TempDir()
	b.ServedPools = pcfg.ServedPools
	b.NestedOK = func() error { return nil }
	var swept atomic.Bool
	b.StartupSwept = swept.Load
	inspecting, resume := make(chan struct{}), make(chan struct{})
	if during {
		b.CgroupEvents = func(string, string) (bool, bool, error) {
			close(inspecting)
			<-resume
			return false, false, nil
		}
	}
	if failing {
		b.CgroupEvents = func(string, string) (bool, bool, error) { return true, true, nil }
	}
	if err := lease.SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	rt := registry.Route{Host: rec.Host, Account: rec.Account, App: rec.App, Kind: "instance", Status: "ready", Provisioned: true, Hibernate: true, HA: true, Pool: rec.Pool, Region: rec.Region, DBPath: provision.NestedDBPath(b.DataDir, rec.Host), Socket: filepath.Join(b.RunDirOverride, "instances", provision.InstanceID(rec.Host), "app.sock")}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	pcfg.Now = func() time.Time { return clock }
	pcfg.WithdrawalBackoff = &provision.PoolWithdrawalBackoff{}
	bs := &buildStates{hibBucket: fx.Bucket, prefix: func(h string) string { return "instances/" + h }, storeFor: storesOf(map[string]release.Store{fx.Bucket: release.NewDirStore(t.TempDir())}), reg: reg, optDir: t.TempDir(), bakeDir: t.TempDir(), now: func() time.Time { return clock }}
	bs.refreshAll(t.Context())
	svc := activator.New(b.Cfg, &activator.SplitBackend{Exec: b, Unit: &activator.UnitBackend{}}, reg)
	svc.Routes, svc.DutyStore = reg, reg
	svc.GenerationsFile = filepath.Join(t.TempDir(), "generations.json")
	old := armedPoolWithdrawal.Swap(svc)
	defer armedPoolWithdrawal.Store(old)
	startActivator(t.Context(), func(context.Context) error { return nil }, func(_ context.Context, ok bool) { swept.Store(ok) }, svc.Start)
	defer svc.Shutdown(context.Background())
	if _, err := edge.New(reg, svc); err != nil {
		t.Fatal(err)
	}
	logs := &withdrawalProofLog{done: make(chan string, 20)}
	prior := log.Writer()
	log.SetOutput(logs)
	defer log.SetOutput(prior)
	tick := func() {
		t.Helper()
		if err := reconcileSerializedAuth(t.Context(), store, reg, pcfg, nil, newAssetAuthority(nil)); err != nil {
			t.Fatal(err)
		}
	}
	tick()
	if row, err := reg.Get(rt.Host); err != nil || row == nil {
		t.Fatalf("first tick removed unproven row: %v", err)
	}
	if !svc.Fenced(rt.Host) {
		t.Fatal("withdrawal did not fence the edge's service")
	}
	if during {
		select {
		case <-inspecting:
		case <-time.After(5 * time.Second):
			close(resume)
			t.Fatal("proof did not reach cgroup inspection")
		}
		clock = clock.Add(5 * time.Second)
		bs.refreshAll(t.Context())
		close(resume)
	}
	select {
	case line := <-logs.done:
		if (!failing && !strings.Contains(line, "result=success")) || (failing && !strings.Contains(line, "code=cgroup")) {
			t.Fatal(line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("proof did not complete")
	}
	if !during {
		clock = clock.Add(5 * time.Second)
		bs.refreshAll(t.Context())
	}
	if failing {
		time.Sleep(1100 * time.Millisecond)
		tick()
		if logs.cgroups.Load() != 1 {
			t.Errorf("next tick did not consume terminal cgroup failure: pending=%d starts=%d", logs.cgroups.Load(), logs.starts.Load())
		}
		reads := store.reads.Load()
		if reads == 0 {
			t.Fatal("no record reads observed before backoff")
		}
		for range 4 {
			clock = clock.Add(time.Minute)
			bs.refreshAll(t.Context())
			tick()
			if got := store.reads.Load(); got != reads {
				t.Fatalf("backoff read the store: before=%d after=%d starts=%d", reads, got, logs.starts.Load())
			}
			if row, err := reg.Get(rt.Host); err != nil || row == nil || !svc.Fenced(rt.Host) {
				t.Fatalf("failed proof lost row or fence: row=%+v err=%v", row, err)
			}
		}
		if logs.starts.Load() != 1 {
			t.Fatalf("backoff restarted proof: starts=%d", logs.starts.Load())
		}
		clock = clock.Add(time.Minute)
		tick()
		select {
		case line := <-logs.done:
			if !strings.Contains(line, "code=cgroup") {
				t.Fatal(line)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("reported failure prevented retry after backoff")
		}
		if logs.starts.Load() != 2 || logs.cgroups.Load() != 1 {
			t.Fatalf("expiry did not start one new proof: starts=%d pending=%d", logs.starts.Load(), logs.cgroups.Load())
		}
		time.Sleep(1100 * time.Millisecond)
		tick()
		if logs.cgroups.Load() != 2 {
			t.Fatalf("next tick did not consume retry failure: pending=%d", logs.cgroups.Load())
		}
		reads = store.reads.Load()
		clock = clock.Add(time.Minute)
		tick()
		if store.reads.Load() != reads || logs.starts.Load() != 2 {
			t.Fatalf("retry failure did not back off: before=%d after=%d starts=%d", reads, store.reads.Load(), logs.starts.Load())
		}
		return
	}
	tick()
	if row, err := reg.Get(rt.Host); err != nil || row != nil {
		t.Fatalf("completed proof did not remove row on next tick: row=%+v err=%v starts=%d", row, err, logs.starts.Load())
	}
	if logs.starts.Load() != 1 {
		t.Fatalf("proof restarted %d times", logs.starts.Load())
	}
	if svc.Fenced(rt.Host) {
		t.Fatal("deletion retained the withdrawal fence")
	}
	tick()
	if row, err := reg.Get(rt.Host); err != nil || row != nil || logs.starts.Load() != 1 {
		t.Fatalf("third tick recreated row or proof: row=%+v err=%v starts=%d", row, err, logs.starts.Load())
	}
}
