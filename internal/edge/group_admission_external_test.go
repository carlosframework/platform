package edge_test

import (
	"context"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"sync/atomic"
	"testing"
)

type admissionBackend struct {
	activator.Backend
	acquires atomic.Int32
}

func (b *admissionBackend) Acquire(context.Context, registry.Route) (activator.Lease, error) {
	b.acquires.Add(1)
	return nil, activator.ErrTenantAdmission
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
