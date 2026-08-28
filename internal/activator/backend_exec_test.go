package activator

import (
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

// TestExecBackendTierSeam: a nil Tier means the default tier, and a set
// Tier is consulted with the route. The cgroup manager is nil here (no
// delegation in a test), so this pins the seam's contract, not the write.
func TestExecBackendTierSeam(t *testing.T) {
	var b ExecBackend
	rt := registry.Route{Host: "h.example.com"}
	if got := b.tier(rt); got != cgroup.TierDefault {
		t.Fatalf("nil Tier: %v, want TierDefault", got)
	}
	b.Tier = func(registry.Route) cgroup.Limit { return cgroup.TierChildren }
	if got := b.tier(rt); got != cgroup.TierChildren {
		t.Fatalf("set Tier: %v, want TierChildren", got)
	}
}
