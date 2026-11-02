package rollout

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type unavailableSelectionStore struct{ release.Store }

func (unavailableSelectionStore) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", errors.New("store unavailable")
}

func TestStatelessSelectionPreservesStatefulRolloutFallback(t *testing.T) {
	for _, unreadable := range []bool{false, true} {
		h := newHarness(t, "a")
		h.stage("v2")
		h.install("v2", "a")
		var store release.Store = release.NewDirStore(t.TempDir())
		if unreadable {
			store = unavailableSelectionStore{store}
		}
		h.m.d.Selection = func(ctx context.Context, rt registry.Route, version, path string) (release.RuntimeSelection, error) {
			return release.CanonicalRuntimeSelection(ctx, store, rt.Account, rt.App, version, path, rt.Stateless)
		}
		rt := h.rows.get("a")
		plan := h.m.Plan(context.Background(), rt)
		if plan.Refuse != "" || plan.Boot.Version != "v2" || plan.Mode != activator.ModeHold || len(plan.Declarations) != 1 || plan.Declarations[0].Stateless {
			t.Fatalf("wake plan: %+v", plan)
		}
		d := dispatch{ID: Identity{Host: "a", Build: "v2", Cause: activator.CauseRelease}}
		attempt, err := h.m.resolve(context.Background(), d, rt)
		if err != nil || attempt.Mode != activator.ModeHold || attempt.Build != "v2" || attempt.Digest == "" {
			t.Fatalf("rollout: %+v %v", attempt, err)
		}
		rt.Stateless = true
		if _, err := h.m.resolve(context.Background(), d, rt); err == nil {
			t.Fatal("stateless-projected rollout accepted missing declaration")
		}
	}
}
