package host

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

func TestHADutyBeforeEveryProducer(t *testing.T) {
	t.Run("schedule before token", func(t *testing.T) {
		reg, err := registry.Open(filepath.Join(t.TempDir(), "r.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer reg.Close()
		rt := registry.Route{Host: "shop.example.com", Kind: "instance", Provisioned: true, HA: true, Hibernate: true, Status: "ready"}
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
		svc, fx := peerHeldDutyService(t, reg, &rt)
		defer svc.Shutdown(context.Background())
		sd := newScheduleDeps(reg, nil, svc, nil, t.TempDir())
		now := time.Now()
		var tokens atomic.Int32
		sd.runner.Token = func(string) (string, error) { tokens.Add(1); return "", nil }
		done := make(chan struct{})
		original := sd.runner.WithDuty
		sd.runner.WithDuty = func(ctx context.Context, rt registry.Route, f func(context.Context) error) error {
			defer close(done)
			return original(ctx, rt, f)
		}
		if err := reg.UpsertTimer(registry.Timer{Host: rt.Host, Name: "tick", Kind: "schedule", Spec: "cron * * * * *", Path: "/job", NextAt: now.Add(-time.Hour).Unix()}); err != nil {
			t.Fatal(err)
		}
		sd.runner.Tick(context.Background())
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("gate not called")
		}

		deadline := time.Now().Add(time.Second)
		for sd.runner.Busy(rt.Host) && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if sd.runner.Busy(rt.Host) {
			t.Fatal("runner did not finish")
		}
		timer, err := reg.GetTimer(rt.Host, "tick")
		if err != nil {
			t.Fatal(err)
		}
		if timer.NextAt <= now.Unix() || timer.Attempts != 0 || timer.LastAt != 0 {
			t.Fatalf("peer-owned old tick: %+v", timer)
		}
		assertPeerDutyRead(t, fx, rt.Host)
		if tokens.Load() != 0 {
			t.Fatal("loser minted token")
		}
	})
	for _, relay := range []bool{false, true} {
		name := "bucket run"
		if relay {
			name = "relay run"
		}
		t.Run(name, func(t *testing.T) {
			store := release.NewDirStore(t.TempDir())
			rec, _ := queueRun(t, store, time.Now().Add(time.Minute))
			var calls execLog
			reg, err := registry.Open(filepath.Join(t.TempDir(), "r.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			rt, _ := runOwnedRoute(runHost)(runHost)
			rt.HA = true
			if err := reg.Upsert(*rt); err != nil {
				t.Fatal(err)
			}
			svc, fx := peerHeldDutyService(t, reg, rt)
			defer svc.Shutdown(context.Background())
			w := testWorker(store, reg.Get, "box-1", "boot-1", &calls)
			w.launch = svc
			if relay {
				w.relay = &runRelay{}
			}
			w.consider(context.Background(), rec)
			assertPeerDutyRead(t, fx, rt.Host)
			if calls.count() != 0 || currentRun(t, store).State != provision.RunQueued {
				t.Fatal("loser picked or launched run")
			}
		})
	}
}

// The relay fixture has no activator; mirror its existing holds seam at the
// new pickup admission boundary instead of weakening production admission.
type runDutyFixture struct {
	runLauncher
	holds func(string) bool
}

func (d runDutyFixture) WithDuty(ctx context.Context, rt registry.Route, work func(context.Context) error) error {
	if rt.HA && !d.holds(rt.Host) {
		return activator.ErrDutyDeferred
	}
	return work(ctx)
}
func (d runDutyFixture) IsHA(_ context.Context, rt registry.Route) (bool, error) { return rt.HA, nil }
func (d runDutyFixture) HoldsAwake(host string) bool                             { return d.holds(host) }

type dutyTrackedSink struct {
	runSink
	closed   bool
	finishes int
}

func (s *dutyTrackedSink) close() { s.closed = true; s.runSink.close() }
func (s *dutyTrackedSink) Finish(ctx context.Context, rec provision.Record, req runs.Request, res runs.Result) error {
	s.finishes++
	return s.runSink.Finish(ctx, rec, req, res)
}

func TestHADutyRunLeaseLossAfterPickup(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	rec, id := queueRun(t, store, time.Now().Add(time.Minute))
	var calls execLog
	route := runOwnedRoute(runHost)
	rt, _ := route(runHost)
	rt.HA = true
	w := testWorker(store, func(string) (*registry.Route, error) { return rt, nil }, "box-1", "boot-1", &calls)
	w.dataDir = t.TempDir()
	held := true
	w.launch = runDutyFixture{holds: func(string) bool { return held }}
	var sink *dutyTrackedSink
	w.start = func(f func()) {
		if currentRun(t, store).State != provision.RunPicked {
			t.Fatal("run not picked before lease loss")
		}
		h := w.active[id]
		sink = &dutyTrackedSink{runSink: h.sink}
		h.sink = sink
		held = false
		f()
	}
	w.consider(context.Background(), rec)
	if sink == nil {
		t.Fatal("never picked")
	}
	defer sink.close()
	if !sink.closed || sink.finishes != 1 || w.active[id] != nil || calls.count() != 0 {
		t.Errorf("closed=%v finishes=%d active=%v execs=%d", sink.closed, sink.finishes, w.active[id] != nil, calls.count())
	}
	result, err := runs.ReadResult(context.Background(), store, rec.Account, rec.App, id)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil {
		t.Fatal("missing refusal result")
	}
	if result.Refused != runs.RefusedIncarnation || currentRun(t, store).State != provision.RunDone {
		t.Fatalf("result=%+v state=%+v", result, currentRun(t, store))
	}
}

type dutyNoControl struct{ activator.Control }

func peerHeldDutyService(t *testing.T, reg *registry.Registry, rt *registry.Route) (*activator.Service, *locktest.LockFixture) {
	t.Helper()
	fx := locktest.NewLockFixture(t)
	t.Cleanup(lease.ProcessStateForTest())
	if err := lease.SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	lease.SetSelf(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"})
	dir := t.TempDir()
	dataDir := t.TempDir()
	rt.DBPath = provision.NestedDBPath(dataDir, rt.Host)
	rt.Socket = filepath.Join(dir, "instances", provision.InstanceID(rt.Host), "app.sock")
	rt.Account, rt.App = "bab", "shop"
	if err := reg.Upsert(*rt); err != nil {
		t.Fatal(err)
	}
	rec := provision.Record{Schema: 1, Host: rt.Host, Account: rt.Account, App: rt.App, HA: true, CreatedAt: time.Now().UTC()}
	index := &provision.LifetimeIndex{}
	if _, err := provision.LifetimeEntryOf(rec); err != nil {
		t.Fatal(err)
	}
	index.Merge(map[string]provision.Record{rt.Host: rec})
	b := &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: activator.Config{Bucket: fx.Bucket}, Registry: reg, Lifetimes: index, DataDir: dataDir, RunDirOverride: dir, Control: dutyNoControl{}, StartupSwept: func() bool { return true }}
	body, err := json.Marshal(hafresh.Lock{Generation: 1, Owner: hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 1, true), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	fx.PutLock(activator.HibernatePrefix("", rt.Host), body)
	return activator.New(activator.Config{Bucket: fx.Bucket}, b, reg), fx
}

func assertPeerDutyRead(t *testing.T, fx *locktest.LockFixture, host string) {
	t.Helper()
	gets := 0
	for _, req := range fx.Requests() {
		if req == "GET "+activator.HibernatePrefix("", host)+"/lock.json" {
			gets++
		}
		if strings.HasPrefix(req, "PUT ") {
			t.Errorf("loser wrote: %s", req)
		}
	}
	if gets != 1 {
		t.Fatalf("peer lock reads=%d requests=%v", gets, fx.Requests())
	}
}
