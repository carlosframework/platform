package activator

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestPreAdmissionNonHTTP(t *testing.T) {
	b := &fakeBackend{}
	a := newTrackedService(t, Config{}, b, nil)
	a.TenantStartAllowed = func() bool { return false }
	a.TenantAdmittedFunc = func() bool { return false }
	rt := testRoute("shop.example.com")
	if _, err := a.beginRequest(t.Context(), rt); !errors.Is(err, ErrTenantAdmission) {
		t.Fatalf("request %v", err)
	}
	if err := a.WakeWorker(testWorkerRoute(rt.Host)); !errors.Is(err, ErrTenantAdmission) {
		t.Fatalf("worker %v", err)
	}
	if _, err := a.doWakeOnce(t.Context(), &actEntry{route: rt}); !errors.Is(err, ErrTenantAdmission) {
		t.Fatalf("reconcile/timer wake %v", err)
	}
	if _, _, err := a.startGen(t.Context(), rt); !errors.Is(err, ErrTenantAdmission) {
		t.Fatalf("generation %v", err)
	}
	if _, _, _, err := a.startWorker(t.Context(), rt, nil, nil, nil); !errors.Is(err, ErrTenantAdmission) {
		t.Fatalf("respawn %v", err)
	}
	if _, err := a.startSidecar(t.Context(), nil, rt, Gen{}, false); !errors.Is(err, ErrTenantAdmission) {
		t.Fatalf("co-spawn %v", err)
	}
	if _, err := a.RunCmd(t.Context(), rt, CmdSpec{}); !errors.Is(err, ErrTenantAdmission) {
		t.Fatalf("session/run: %v", err)
	}
	w := httptest.NewRecorder()
	a.ServeScheduled(w, httptest.NewRequest("POST", "https://"+rt.Host+"/", nil), rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("scheduled proxy") }))
	if w.Code != 503 {
		t.Fatal("schedule", w.Code)
	}
	if b.acquires != 0 || b.restores != 0 || len(b.events()) != 0 {
		t.Fatalf("work happened: %+v", b.events())
	}
	eb := &ExecBackend{ServedPools: eligibleSharedPools, TenantStartAllowed: func(registry.Route) bool { return false }, ConfigGate: func(context.Context, registry.Route) error { return errors.New("unexpected config access") }}
	if _, err := eb.Acquire(t.Context(), rt); !errors.Is(err, ErrTenantAdmission) {
		t.Fatalf("backend acquire %v", err)
	}
	if _, err := eb.StartCmd(t.Context(), rt, CmdSpec{}); !errors.Is(err, ErrTenantAdmission) {
		t.Fatalf("run/session %v", err)
	}
}
func TestPreAdmissionDirectAndHop(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	rt := testRoute("shop.example.com")
	if err = reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	b := &fakeBackend{}
	a := newTrackedService(t, Config{}, b, nil)
	a.TenantAdmittedFunc = func() bool { return false }
	a.TenantStartAllowed = func() bool { return false }
	e, err := edge.New(reg, a)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GET", "POST"} {
		r := httptest.NewRequest(method, "https://"+rt.Host+"/", nil)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if w.Code != 503 || w.Header().Get("Retry-After") == "" || w.Body.String() != "This service is starting. Try again later.\n" {
			t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body.String())
		}
		if w.Header().Get("X-Carlos-Holder") != "" {
			t.Fatal("holder leaked")
		}
	}
	// The activator must also refuse a verified delivery before holder diagnostics.
	asForwarded(t)
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "https://"+rt.Host+"/", nil), rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("proxied") }))
	if w.Code != 503 || w.Body.String() != "This service is starting. Try again later.\n" {
		t.Fatal(w.Code, w.Body.String())
	}
	if b.acquires != 0 || b.restores != 0 || len(b.events()) != 0 {
		t.Fatal("tenant work")
	}
}
func TestDrainHealthHeldReuse(t *testing.T) {
	a := newTestServiceAwake(t, "shop.example.com")
	a.TenantStartAllowed = func() bool { return false }
	a.TenantAdmittedFunc = func() bool { return true }
	done, err := a.beginRequest(context.Background(), testRoute("shop.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	done()
	a.TenantAdmittedFunc = func() bool { return false }
	if _, err = a.beginRequest(context.Background(), testRoute("shop.example.com")); !errors.Is(err, ErrTenantAdmission) {
		t.Fatal(err)
	}
}

func TestAdmissionLaunchRecheck(t *testing.T) {
	allowed := true
	b := &ExecBackend{ServedPools: eligibleSharedPools, TenantStartAllowed: func(registry.Route) bool { return allowed }}
	rt := testRoute("shop.example.com")
	ctx := withTenantAdmission(t.Context(), func() error { return b.tenantStartRefusal(rt) })
	g := b.launchGate(ctx, rt.Host)
	if g == nil {
		t.Fatal("admission-only context lost the final exec check")
	}
	allowed = false
	if !errors.Is(g(), ErrTenantAdmission) {
		t.Fatal("late close allowed exec")
	}
}

func TestAdmissionClosesBeforeAcquire(t *testing.T) {
	b := &fakeBackend{}
	a := newTrackedService(t, Config{}, b, nil)
	checks := 0
	a.TenantStartAllowed = func() bool { checks++; return checks == 1 }
	rt := testRoute("shop.example.com")
	e := &actEntry{host: rt.Host, route: rt, state: actWaking}
	w, err := a.doWakeOnce(t.Context(), e)
	if !errors.Is(err, ErrTenantAdmission) || b.acquires != 0 || w == nil || !w.stopOutcome.noStart {
		t.Fatalf("err=%v checks=%d acquires=%d wake=%+v", err, checks, b.acquires, w)
	}
}

// TenantStartsClosed refuses every start, exempt routes included: the
// fixed box's ingress drain closes starts from its step 1, because a start
// job for a unit bound to the edge would queue behind the drain unit's
// stop and could cancel the edge's pending stop (W6 final review F4).
func TestTenantStartsClosedRefusesExemptRoutesToo(t *testing.T) {
	a := newTrackedService(t, Config{}, &fakeBackend{}, nil)
	a.TenantExempt = func(rt registry.Route) bool { return rt.Platform }
	platform, tenant := registry.Route{Host: "console.example.com", Platform: true}, testRoute("shop.example.com")
	if a.tenantStartRefusal(platform) != nil || a.tenantStartRefusal(tenant) != nil {
		t.Fatal("refused before the drain")
	}
	closed := true
	a.TenantStartsClosed = func() bool { return closed }
	for _, rt := range []registry.Route{platform, tenant} {
		if err := a.tenantStartRefusal(rt); !errors.Is(err, ErrTenantAdmission) {
			t.Fatalf("%s during the drain: %v", rt.Host, err)
		}
	}
	if _, err := a.doWakeOnce(t.Context(), &actEntry{route: platform}); !errors.Is(err, ErrTenantAdmission) {
		t.Fatalf("platform wake during the drain: %v", err)
	}
}
