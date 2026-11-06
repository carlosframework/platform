package host

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/schedule"
)

type admissionBackend struct {
	activator.Backend
	svc                        *activator.Service
	acquires, starts, restores atomic.Int32
}

func (b *admissionBackend) Acquire(context.Context, registry.Route) (activator.Lease, error) {
	b.acquires.Add(1)
	return plannedLease{}, nil
}
func (b *admissionBackend) Restore(context.Context, registry.Route) (bool, error) {
	b.restores.Add(1)
	return false, nil
}
func (b *admissionBackend) StartWorker(_ context.Context, rt registry.Route, _ map[string]string) (activator.Proc, string, error) {
	b.starts.Add(1)
	b.svc.NoteWorkerReady(rt.Host, "v1")
	return &plannedProc{}, "v1", nil
}
func (b *admissionBackend) StartWorkerStaged(ctx context.Context, rt registry.Route, env map[string]string, _ *release.StagedIdentity) (activator.Proc, release.StagedIdentity, error) {
	p, v, e := b.StartWorker(ctx, rt, env)
	return p, release.StagedIdentity{Version: v}, e
}
func admissionWorkerFixture(t *testing.T) (*registry.Registry, *activator.Service, *admissionBackend, registry.Route) {
	t.Helper()
	reg := edgesTestRegistry(t)
	rt := registry.Route{Host: "worker.example.com", Kind: "sidecar", Status: "ready", Args: `["worker"]`, DBPath: filepath.Join(t.TempDir(), "worker.db")}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	b := &admissionBackend{Backend: &plannedBackend{}}
	svc := activator.New(activator.Config{Idle: time.Hour}, b, reg)
	b.svc = svc
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		svc.Shutdown(ctx)
	})
	return reg, svc, b, rt
}
func openAdmission(t *testing.T, a *fixedAdmission) {
	t.Helper()
	if err := a.applyRole(boxroles.Serve, true); err != nil {
		t.Fatal(err)
	}
	a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true})
	a.tick(t.Context())
	if !a.TenantAdmitted() {
		t.Fatal("admission did not open")
	}
}
func TestPreAdmissionAgentWiring(t *testing.T)      { testPreAdmissionAgentWiring(t, false) }
func TestGroupPreAdmissionAgentWiring(t *testing.T) { testPreAdmissionAgentWiring(t, true) }
func testPreAdmissionAgentWiring(t *testing.T, group bool) {
	_, svc, b, rt := admissionWorkerFixture(t)
	a := newFixedAdmission(admissionEnv, admissionHealth())
	if group {
		a = readyGroupAdmission(t)
		a.completer = groupCompleteFunc(func(context.Context, groupadmission.Launch) error {
			t.Error("completion with facts withheld")
			return nil
		})
		a.tick(t.Context())
	}
	eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, ConfigGate: func(context.Context, registry.Route) error { return errors.New("unexpected backend work") }}
	opt := wireAgentAdmission(a, svc, eb, func() hadeparture.Lifecycle {
		if svc.TenantAdmitted() {
			t.Error("consumer armed before service gate")
		}
		return admissionLife{make(chan struct{})}
	})
	if opt == nil {
		t.Fatal("edge option missing")
	}
	if err := svc.WakeWorker(rt); !errors.Is(err, activator.ErrTenantAdmission) {
		t.Fatalf("worker: %v", err)
	}
	if _, err := svc.RunCmd(t.Context(), rt, activator.CmdSpec{}); !errors.Is(err, activator.ErrTenantAdmission) {
		t.Fatalf("run/session: %v", err)
	}
	if _, err := eb.Acquire(t.Context(), rt); !errors.Is(err, activator.ErrTenantAdmission) {
		t.Fatalf("backend acquire: %v", err)
	}
	if _, err := eb.StartCmd(t.Context(), rt, activator.CmdSpec{}); !errors.Is(err, activator.ErrTenantAdmission) {
		t.Fatalf("backend run/session: %v", err)
	}
	rt.Kind = "instance"
	rt.Hibernate = true
	rt.Socket = "unused.sock"
	w := httptest.NewRecorder()
	svc.ServeScheduled(w, httptest.NewRequest("POST", "http://"+rt.Host+"/job", nil), rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("schedule delivered") }))
	if w.Code != 503 {
		t.Fatal("schedule", w.Code)
	}
	if b.acquires.Load() != 0 || b.restores.Load() != 0 || b.starts.Load() != 0 {
		t.Fatal("pre-admission work", b.acquires.Load(), b.starts.Load())
	}
}
func TestPreAdmissionAgentRetainedRespawn(t *testing.T) {
	_, svc, b, rt := admissionWorkerFixture(t)
	if err := svc.WakeWorker(rt); err != nil {
		t.Fatal(err)
	}
	a := newFixedAdmission(admissionEnv, admissionHealth())
	wireAgentAdmission(a, svc, &activator.ExecBackend{ServedPools: testSharedPoolEvidence}, nil)
	result := svc.ReplaceWorker(t.Context(), activator.Attempt{Host: rt.Host, Cause: activator.CauseRelease, Build: "v2", Mode: activator.ModeOverlap, SchedRev: 1}, nil, func(string) uint64 { return 1 })
	if result.Executed || b.starts.Load() != 1 || !strings.Contains(result.Reason, activator.ErrTenantAdmission.Error()) {
		t.Fatalf("closed retained-lease respawn: %+v, starts=%d", result, b.starts.Load())
	}
}
func TestAdmissionAgentWorkerRestart(t *testing.T) {
	reg, svc, b, rt := admissionWorkerFixture(t)
	a := newFixedAdmission(admissionEnv, admissionHealth())
	wireAgentAdmission(a, svc, &activator.ExecBackend{ServedPools: testSharedPoolEvidence}, nil)
	done := make(chan struct{})
	go func() { defer close(done); runWorkerBootPassAfterAdmission(t.Context(), a, reg.List, svc.WakeWorker) }()
	select {
	case <-done:
		t.Fatal("boot pass returned before admission")
	case <-time.After(30 * time.Millisecond):
	}
	// A refused manual wake must not consume the boot pass.
	if err := svc.WakeWorker(rt); !errors.Is(err, activator.ErrTenantAdmission) {
		t.Fatal(err)
	}
	// The first reconcile may finish after the boot goroutine starts.
	another := rt
	another.Host = "late.example.com"
	if err := reg.Upsert(another); err != nil {
		t.Fatal(err)
	}
	openAdmission(t, a)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker boot did not finish")
	}
	if !svc.HoldsAwake(rt.Host) || !svc.HoldsAwake("late.example.com") || b.starts.Load() != 2 {
		t.Fatalf("always-on worker down after admission: awake=%v starts=%d", svc.HoldsAwake(rt.Host), b.starts.Load())
	}
	a.tick(t.Context())
	if b.starts.Load() != 2 {
		t.Fatal("boot repeated")
	}
}
func TestAdmissionAgentScheduleDeferred(t *testing.T) {
	const host = "shop.example.com"
	reg, inst, svc, dd := wakeFixture(t, host, time.Hour, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	a := newFixedAdmission(admissionEnv, admissionHealth())
	wireAgentAdmission(a, svc, &activator.ExecBackend{ServedPools: testSharedPoolEvidence}, nil)
	sd := armSchedule(reg, nil, errors.New("local only"), svc, nil, dd)
	now := time.Now().UTC()
	due := now.Unix() - 1
	sd.runner.Now = func() time.Time { return now }
	for _, kind := range []string{schedule.KindOnce, schedule.KindSchedule} {
		spec := "every 6h0m0s"
		if kind == schedule.KindOnce {
			spec = "at " + strconv.FormatInt(due, 10)
		}
		if err := reg.UpsertTimer(registry.Timer{Host: host, Name: kind, Kind: kind, Spec: spec, Path: "/job", NextAt: due, DueAt: due}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < schedule.MaxAttempts+1; i++ {
		sd.runner.Tick(t.Context())
		waitForCond(t, "schedule idle", func() bool { return !sd.runner.Busy(host) })
		now = now.Add(time.Hour)
	}
	for _, kind := range []string{schedule.KindOnce, schedule.KindSchedule} {
		row, err := reg.GetTimer(host, kind)
		if err != nil {
			t.Fatal(err)
		}
		if row.NextAt != due || row.Attempts != 0 || row.LastAt != 0 {
			t.Fatalf("closed schedule consumed: %+v", row)
		}
	}
	if inst.startCount() != 0 {
		t.Fatal("started before admission")
	}
	if _, err := os.Stat(filepath.Join(dd, host+".env")); !os.IsNotExist(err) {
		t.Fatal("token minted before admission", err)
	}
	openAdmission(t, a)
	sd.runner.Tick(t.Context())
	waitForCond(t, "schedule delivered", func() bool { return !sd.runner.Busy(host) })
	if len(inst.served()) != 2 || inst.startCount() != 1 {
		t.Fatalf("due deliveries=%d starts=%d", len(inst.served()), inst.startCount())
	}
}
func TestAdmissionAgentResponsePhase(t *testing.T) {
	reg, svc, _, rt := admissionWorkerFixture(t)
	rt.Kind = "instance"
	rt.Hibernate = true
	rt.Socket = "unused.sock"
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	a := newFixedAdmission(admissionEnv, admissionHealth())
	opt := wireAgentAdmission(a, svc, &activator.ExecBackend{ServedPools: testSharedPoolEvidence}, nil)
	e, err := edge.New(reg, svc)
	if err != nil {
		t.Fatal(err)
	}
	opt(e)
	for _, phase := range []string{"startup", "drain", "shutdown"} {
		if phase == "drain" {
			openAdmission(t, a)
			_ = a.applyRole(boxroles.Drain, true)
		}
		if phase == "shutdown" {
			a.Close()
		}
		for _, serve := range []func(http.ResponseWriter, *http.Request){e.ServeHTTP, func(w http.ResponseWriter, r *http.Request) {
			svc.ServeHTTP(w, r, rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("proxied") }))
		}} {
			w := httptest.NewRecorder()
			serve(w, httptest.NewRequest("GET", "https://"+rt.Host+"/", nil))
			want := "This service is unavailable. Try again later.\n"
			if phase == "startup" {
				want = "This service is starting. Try again later.\n"
			}
			if w.Code != 503 || w.Body.String() != want || w.Header().Get("Retry-After") == "" || w.Header().Get("X-Carlos-Holder") != "" {
				t.Fatalf("%s: %d %q %v", phase, w.Code, w.Body.String(), w.Header())
			}
		}
	}
}
func TestAdmissionWaitingLogThrottled(t *testing.T) {
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(old)
	a := newFixedAdmission(admissionEnv, admissionHealth())
	a.tick(t.Context())
	a.tick(t.Context())
	if strings.Count(out.String(), "tenant admission is still closed. waiting for:") != 1 {
		t.Fatalf("waiting logs: %q", out.String())
	}
	for _, fact := range []string{"EnvLoaded", "Reconciled", "RolePublished", "TerminationStarted"} {
		if !strings.Contains(out.String(), fact) {
			t.Fatal("missing fact", fact, out.String())
		}
	}
	out.Reset()
	a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true})
	a.mu.Lock()
	a.logWaitingLocked(a.waitingAt.Add(time.Minute))
	a.mu.Unlock()
	if !strings.Contains(out.String(), "TerminationStarted") || strings.Contains(out.String(), "EnvLoaded") || strings.Contains(out.String(), "Reconciled") || strings.Contains(out.String(), "RolePublished") {
		t.Fatal("stale waiting facts", out.String())
	}
}

func TestAdmissionBootCancellationAndSwitchOff(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(strconv.FormatBool(enabled), func(t *testing.T) {
			var a *fixedAdmission
			if enabled {
				a = newFixedAdmission(admissionEnv, admissionHealth())
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			listed := false
			done := make(chan struct{})
			go func() {
				defer close(done)
				runWorkerBootPassAfterAdmission(ctx, a, func() ([]registry.Route, error) { listed = true; return nil, nil }, nil)
			}()
			if enabled {
				cancel()
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("boot pass stuck")
			}
			if listed == enabled {
				t.Fatalf("enabled=%v listed=%v", enabled, listed)
			}
		})
	}
}
