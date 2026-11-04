package edge_test

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/registry"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

type admissionBackend struct {
	activator.Backend
	acquires, starts, restores atomic.Int32
}

func (b *admissionBackend) Acquire(context.Context, registry.Route) (activator.Lease, error) {
	b.acquires.Add(1)
	return nil, activator.ErrTenantAdmission
}
func (b *admissionBackend) Start(context.Context, registry.Route) (activator.Proc, string, error) {
	b.starts.Add(1)
	return nil, "", activator.ErrTenantAdmission
}
func (b *admissionBackend) StartWorker(context.Context, registry.Route, map[string]string) (activator.Proc, string, error) {
	b.starts.Add(1)
	return nil, "", activator.ErrTenantAdmission
}
func (b *admissionBackend) Restore(context.Context, registry.Route) (bool, error) {
	b.restores.Add(1)
	return false, activator.ErrTenantAdmission
}
func TestAdmissionAllUnhealthyNLB(t *testing.T) {
	b := &admissionBackend{}
	a := activator.New(activator.Config{}, b, nil)
	a.TenantAdmittedFunc = func() bool { return false }
	a.TenantStartAllowed = func() bool { return false }
	edge.AdmissionIngressWitness(t, a)
	if b.acquires.Load() != 0 {
		t.Fatal("acquired")
	}
}
func TestAdmissionFixedRouteScopeHTTP(t *testing.T) {
	a := activator.New(activator.Config{}, &admissionBackend{}, nil)
	a.TenantAdmittedFunc = func() bool { return false }
	a.TenantStartAllowed = func() bool { return false }
	a.TenantExempt = func(rt registry.Route) bool {
		return rt.Platform || rt.Unit != "" || rt.Backing == registry.BackingUnit
	}
	edge.AdmissionFixedHTTPWitness(t, a)
}
func TestAdmissionShutdownOrder(t *testing.T) {
	a := activator.New(activator.Config{}, &admissionBackend{}, nil)
	var closed atomic.Bool
	a.TenantAdmissionClose = func() { closed.Store(true) }
	edge.AdmissionShutdownWitness(t, a, closed.Load)
	closed.Store(false)
	a.Shutdown(t.Context())
	if !closed.Load() {
		t.Fatal("activator shutdown did not close")
	}
}

type groupCompletionFunc func(context.Context, groupadmission.Launch) error

func (f groupCompletionFunc) Complete(ctx context.Context, l groupadmission.Launch) error {
	return f(ctx, l)
}
func TestGroupAdmissionAllIngress(t *testing.T) {
	for _, missing := range []string{"env", "reconcile", "publication", "consumer"} {
		t.Run(missing, func(t *testing.T) {
			var state groupadmission.State
			facts := groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true}
			switch missing {
			case "env":
				facts.EnvLoaded = false
			case "reconcile":
				facts.Reconciled = false
			case "publication":
				facts.RolePublished = false
			case "consumer":
				facts.TerminationStarted = false
			}
			state.Observe(facts)
			launch := &groupadmission.Launch{Group: "group", Hook: "initial", Instance: "i-0123456789abcdef0"}
			complete := groupCompletionFunc(func(context.Context, groupadmission.Launch) error {
				t.Error("completion with facts withheld")
				return nil
			})
			if err := state.Admit(t.Context(), launch, complete, func() bool { return true }); !errors.Is(err, groupadmission.ErrNotReady) {
				t.Fatalf("admit: %v", err)
			}
			b := &admissionBackend{}
			svc := activator.New(activator.Config{}, b, nil)
			svc.TenantAdmittedFunc, svc.TenantStartAllowed = state.Admitted, state.Admitted
			edge.AdmissionIngressWitness(t, svc)
			rt := registry.Route{Host: "worker.example.com", Kind: "sidecar", Status: "ready"}
			if err := svc.WakeWorker(rt); !errors.Is(err, activator.ErrTenantAdmission) {
				t.Fatalf("worker: %v", err)
			}
			rt.Kind, rt.Hibernate, rt.Socket = "instance", true, "unused.sock"
			w := httptest.NewRecorder()
			svc.ServeScheduled(w, httptest.NewRequest("POST", "https://"+rt.Host+"/job", nil), rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("timer delivered") }))
			if w.Code != 503 || b.acquires.Load() != 0 || b.starts.Load() != 0 || b.restores.Load() != 0 {
				t.Fatalf("timer=%d acquires=%d starts=%d restores=%d", w.Code, b.acquires.Load(), b.starts.Load(), b.restores.Load())
			}
		})
	}
}
