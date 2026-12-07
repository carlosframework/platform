package host

import (
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// #1717: a fleet box (CARLOS_FLEET set) arms its policy cache with the
// five-minute fleet backstop; any other box keeps the change index's.
func TestPolicyBackstopFollowsTheFleetBox(t *testing.T) {
	env := func(fleet string) func(string) string {
		return func(k string) string {
			if k == "CARLOS_FLEET" {
				return fleet
			}
			return ""
		}
	}
	if got := policyBackstop(env("classic")); got != provision.FleetPolicyBackstop {
		t.Fatalf("fleet box: %s, want %s", got, provision.FleetPolicyBackstop)
	}
	if got := policyBackstop(env("")); got != 0 {
		t.Fatalf("platform box: %s, want 0 (the jittered default)", got)
	}
}

// The armed cache itself: armPolicyCache on a fleet box arms the fleet
// backstop. Fails if the wiring drops WithBackstop.
func TestArmPolicyCacheArmsTheFleetBackstopOnAFleetBox(t *testing.T) {
	prev := armedPolicyCache.Load()
	t.Cleanup(func() { armedPolicyCache.Store(prev) })
	t.Setenv("CARLOS_FLEET", "classic")
	armPolicyCache()
	if c := armedPolicyCache.Load(); c.Backstop() != provision.FleetPolicyBackstop || !c.Exact() {
		t.Fatalf("fleet box: the armed cache's backstop is %s (exact %v), want exactly %s", c.Backstop(), c.Exact(), provision.FleetPolicyBackstop)
	}
	t.Setenv("CARLOS_FLEET", "")
	armPolicyCache()
	if c := armedPolicyCache.Load(); c.Backstop() != release.ChangeIndexBackstop || c.Exact() {
		t.Fatalf("platform box: the armed cache's backstop is %s (exact %v), want %s with jitter", c.Backstop(), c.Exact(), release.ChangeIndexBackstop)
	}
}
