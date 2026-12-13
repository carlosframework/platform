package activator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func haSidecarService(t *testing.T) *haSvc {
	t.Helper()
	s := haService(t, "bot.shop.bac.sidecar.internal")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.a.Shutdown(ctx)
	})
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	if _, err := st.Put(ctx, "accounts/bac/account.json", []byte(`{"id":2,"sqid":"bac","name":"Shop","created_at":"2026-10-26T09:00:00Z"}`), ""); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutSidecarManifest(ctx, st, "bac", "shop", provision.SidecarManifest{Schema: 1, App: "shop", Args: []string{"work"}}); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"schema":1,"account":"bac","app":"shop","name":"bot","host":"bot.shop.bac.sidecar.internal","channel":"stable","created_at":"2026-10-26T09:00:00Z","ha":true}`)
	var rec provision.SidecarRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if err := provision.CreateSidecarRecord(ctx, st, rec); err != nil {
		t.Fatal(err)
	}
	if err := s.b.Registry.Delete(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	s.b.Lifetimes = &provision.LifetimeIndex{}
	if err := provision.ReconcileSidecars(ctx, st, s.b.Registry, provision.ReconcileConfig{DataDir: s.b.DataDir, Lifetimes: s.b.Lifetimes}); err != nil {
		t.Fatal(err)
	}
	rt, err := s.b.Registry.Get(rec.Host)
	if err != nil || rt == nil {
		t.Fatalf("reconcile: %v %v", rt, err)
	}
	s.rt = *rt
	s.ctl.onStart = func() {
		if err := ensureDB(s.b.pathsFor(s.rt).dbPath); err != nil {
			t.Error(err)
		}
		m, ok, err := hostfiles.Load(ctx, s.b.FilesStore, s.b.filesPrefix(s.rt.Host))
		if err != nil || !ok {
			t.Errorf("no manifest before start: %v", err)
		}
		if _, ok := m.Platform[hostfiles.SealedEnvItem]; !ok {
			t.Error("worker started before sealed env publication")
		}
		s.unit.started("inv1")
		s.a.NoteWorkerReady(s.rt.Host, "v1")
	}
	s.a.DutyStore = s.b.Registry
	s.a.SetDutyView(func(_ registry.Route) boxchoice.WakeSnapshot {
		return boxchoice.WakeSnapshot{Usable: true, Serving: []boxchoice.Candidate{{BoxID: lease.CurrentSelf().Ref}}}
	})
	return s
}

func TestSidecarHADutyLifecycle(t *testing.T) {
	s := haSidecarService(t)
	ctx := context.Background()
	if !s.rt.HA || !s.rt.IsSidecar() || s.rt.Socket != "" {
		t.Fatalf("not a born HA worker: %+v", s.rt)
	}
	if err := s.a.WakeWorker(s.rt); err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(time.Hour).Unix()
	req, err := http.NewRequest(http.MethodPost, "http://carlos/v1/next-due", strings.NewReader(fmt.Sprintf(`{"at":%d}`, due)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Carlos-Sidecar-Host", s.rt.Host)
	req.Header.Set("Authorization", "Bearer "+s.a.WorkerToken(s.rt.Host))
	client := socketClient(filepath.Join(s.b.pathsFor(s.rt).runDir, "agent.sock"))
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("worker callback %d", response.StatusCode)
	}
	deadline := time.Now().Add(4 * time.Second)
	synced := false
	for time.Now().Before(deadline) {
		m, _, _ := hostfiles.Load(ctx, s.b.FilesStore, s.b.filesPrefix(s.rt.Host))
		ws, ok, _ := hostfiles.LoadWake(ctx, s.b.FilesStore, s.b.filesPrefix(s.rt.Host), m, nil)
		if ok && ws.NextDue == due {
			synced = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !synced {
		t.Fatal("worker next_due did not sync through real publisher")
	}
	s.a.mu.Lock()
	e := s.a.entries[s.rt.Host]
	s.a.mu.Unlock()
	s.stopForTest(e)
	v, err := lease.ReadLock(ctx, s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
	if err != nil {
		t.Fatal(err)
	}
	if v.Lock.Release == nil || v.Lock.Release.Lifetime == "" {
		t.Fatalf("no sleep marker: %+v", v)
	}
	life := v.Lock.Release.Lifetime
	lease.SetSelf(hafresh.Self{Ref: "b", IID: "i-b", Account: "111122223333", Region: "eu-west-1"})
	s2 := s.peer(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s2.a.Shutdown(ctx)
	})
	s2.a.DutyStore = s.b.Registry
	state, err := s.b.Registry.LoadDuty(ctx, s.rt.Host, life)
	if err != nil {
		t.Fatal(err)
	}
	result, err := s2.a.AdoptHost(ctx, s.rt, Adoption{Departure: "dead-a", Ref: "a", IID: "i-a", Lifetime: life, Observed: v, Revision: state.Revision})
	if err != nil || result != Adopted {
		t.Fatalf("adopt %v %v", result, err)
	}
	v = s2.lockView(t)
	if v.Lock.Release == nil || v.Lock.Release.Box != "b" || v.Lock.Release.Clean {
		t.Fatalf("not unclean self marker: %+v", v)
	}
	s.ctl.onStart = func() {
		if err := ensureDB(s2.b.pathsFor(s2.rt).dbPath); err != nil {
			t.Error(err)
		}
		s.unit.started("inv1")
		s2.a.NoteWorkerReady(s.rt.Host, "v1")
	}
	s2.a.now = func() time.Time { return time.Unix(due+1, 0) }
	s2.a.sweepOnce()
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if s2.a.HoldsAwake(s.rt.Host) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !s2.a.HoldsAwake(s.rt.Host) {
		t.Fatal("adopted sidecar did not due wake")
	}
	row, _ := s2.b.Registry.Get(s.rt.Host)
	if row.NextDue != 0 {
		t.Fatalf("due occurrence not consumed: %d", row.NextDue)
	}
	s2.a.mu.Lock()
	entry := s2.a.entries[s.rt.Host]
	s2.a.mu.Unlock()
	s2.stopForTest(entry)

}

func TestSidecarHARefusals(t *testing.T) {
	for _, mode := range []string{"uncontained", "unknown-lifetime", "no-key", "unstamped-lock"} {
		t.Run(mode, func(t *testing.T) {
			s := haSidecarService(t)
			switch mode {
			case "uncontained":
				s.rt.DBPath = provision.DefaultDBPath(s.b.DataDir, s.rt.Host)
			case "unknown-lifetime":
				s.b.Lifetimes = &provision.LifetimeIndex{}
				s.b.Cfg.Record = nil
			case "no-key":
				s.b.EscrowKeys = appconfig.Keys{}
			case "unstamped-lock":
				s.rt.HA = false
				s.b.Lifetimes = &provision.LifetimeIndex{}
				s.b.Cfg.Record = nil
				putLockFor(t, s.b, s.rt, haAdoptMarker(t, "b", "i-b", haFixOf(s.b).lifetime, 5, false))
			}
			before := len(s.fx.Requests())
			lockBefore := string(s.fx.LockBody(s.b.Cfg.hibernatePrefix(s.rt.Host)))
			l, err := s.b.Acquire(context.Background(), s.rt)
			if err == nil {
				if l != nil {
					_ = l.Release(context.Background())
				}
				t.Fatal("unsupported sidecar acquired")
			}
			if mode == "unstamped-lock" && string(s.fx.LockBody(s.b.Cfg.hibernatePrefix(s.rt.Host))) != lockBefore {
				t.Fatal("unstamped lock changed")
			}
			for _, r := range s.fx.Requests()[before:] {
				if mode != "unstamped-lock" && (strings.HasPrefix(r, "PUT ") || strings.HasPrefix(r, "DELETE ")) {
					t.Fatalf("refusal wrote %s", r)
				}
			}
		})
	}
}

func TestSidecarHADutyLifecycleProducer(t *testing.T) {
	s := haSidecarService(t)
	err := s.a.WithDuty(t.Context(), s.rt, func(context.Context) error {
		if !s.a.HoldsAwake(s.rt.Host) {
			t.Error("producer ran without worker lease")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSidecarHARefusalsEnvironment(t *testing.T) {
	s := haSidecarService(t)
	extra := workerEnv("/unused", s.rt.Host, "token")
	extra["CARLOS_INSTANCE_KEY"] = "override"
	before := len(s.fx.Requests())
	if _, err := s.b.startHAWorker(t.Context(), s.rt, extra, release.StagedIdentity{}, []string{"work"}); err == nil {
		t.Fatal("unpublished secret override accepted")
	}
	if len(s.fx.Requests()) != before {
		t.Fatal("bad environment touched the store")
	}
}

func TestSidecarHADutyLifecycleCrash(t *testing.T) {
	for _, code := range []string{"0", "1"} {
		t.Run(code, func(t *testing.T) {
			s := haSidecarService(t)
			if err := s.a.WakeWorker(s.rt); err != nil {
				t.Fatal(err)
			}
			s.a.mu.Lock()
			e := s.a.entries[s.rt.Host]
			p := e.proc.(*unitProc)
			s.a.mu.Unlock()
			raw, _ := json.Marshal(instancectl.ExitRecord{Invocation: p.invocation, Code: "exited", Status: code})
			if err := os.WriteFile(filepath.Join(p.runDir, p.recordName()), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			s.unit.stopped()
			waitFor(t, "worker exit", p.Exited)
			if got := procCrashed(p); got != (code != "0") {
				t.Fatalf("crashed=%v for exit %s", got, code)
			}
		})
	}
}
