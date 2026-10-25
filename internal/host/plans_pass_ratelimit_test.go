package host

// Serial: it writes the package-level plans cache.

import (
	"testing"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
)

func TestPlanRateCeilingForOffIsZero(t *testing.T) {
	t.Cleanup(func() { planLimits.Store(nil) })
	rt := registry.Route{Host: "a.example", Kind: "instance", Account: "bab", App: "web"}
	planLimits.Store(nil)
	if c := planRateCeilingFor(rt); c != (ratelimit.Ceiling{}) {
		t.Fatalf("plans off: %+v, want the zero Ceiling", c)
	}
	planLimits.Store(&planLimitsSnapshot{byAccount: map[string]plans.Limits{"bab": {RatePerSecond: 400}}})
	if c := planRateCeilingFor(rt); c != (ratelimit.Ceiling{Rate: 400}) {
		t.Fatalf("bab: %+v, want Rate 400 only", c)
	}
	other := rt
	other.Account = "bdk"
	if c := planRateCeilingFor(other); c != (ratelimit.Ceiling{}) {
		t.Fatalf("account with no record: %+v, want the zero Ceiling", c)
	}
}
