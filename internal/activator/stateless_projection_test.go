package activator

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type servingModeRoutes struct {
	*routeRows
	mu      sync.Mutex
	calls   int
	version string
	mode    bool
}

func (r *servingModeRoutes) SetServingMode(_ string, version string, mode bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.version, r.mode = version, mode
	return nil
}

func TestStatelessServingProjectionOnlyWhenNeeded(t *testing.T) {
	for _, tc := range []struct {
		name            string
		projected, mode bool
		want            int
	}{
		{"stateful", false, false, 0},
		{"stateless", true, true, 1},
		{"transition", true, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWakeRelRig(t)
			wireStatelessRig(r)
			r.b.procs["v2"] = nil
			r.rt.Stateless = tc.projected
			r.routes.set(r.rt)
			routes := &servingModeRoutes{routeRows: r.routes}
			r.a.Routes = routes
			r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
				return tc.mode, "manifest", nil
			}
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			routes.mu.Lock()
			defer routes.mu.Unlock()
			if routes.calls != tc.want || (routes.calls > 0 && (routes.version != "v2" || routes.mode != tc.mode)) {
				t.Fatalf("calls=%d version=%q mode=%v", routes.calls, routes.version, routes.mode)
			}
		})
	}
}

func TestStatelessServingProjectionSkipsWorkerAndEmptyVersion(t *testing.T) {
	for _, worker := range []bool{false, true} {
		a, b, _, _ := testActivator(t, time.Hour)
		rt := testRoute("shop.example.com")
		if worker {
			rt = testWorkerRoute("worker.example.com")
			b.workerSpawnVer = "v1"
		}
		routes := &servingModeRoutes{routeRows: &routeRows{rows: map[string]registry.Route{rt.Host: rt}}}
		a.Routes = routes
		if worker {
			if err := a.WakeWorker(rt); err != nil {
				t.Fatal(err)
			}
		} else {
			done, err := a.beginRequest(context.Background(), rt)
			if err != nil {
				t.Fatal(err)
			}
			done()
		}
		routes.mu.Lock()
		calls := routes.calls
		routes.mu.Unlock()
		if calls != 0 {
			t.Fatalf("worker=%v calls=%d", worker, calls)
		}
	}
}
