package host

import (
	"os"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// armPolicyCache builds the process's policy cache over the armed change
// watch. RunAgent calls it once, after armChangeIndex.
func armPolicyCache() {
	armedPolicyCache.Store(provision.NewPolicyCache(armedChangeWatch.Load()).WithBackstop(policyBackstop(os.Getenv)))
}

// policyBackstop is the period armPolicyCache sets on the policy cache: on a
// fleet box, which has no change index, the exact FleetPolicyBackstop
// (#1717); on any other box zero, which keeps the change index's backstop
// with its upward jitter (30 to 33 minutes).
func policyBackstop(getenv func(string) string) time.Duration {
	if shouldSkipPublisherElection(getenv) {
		return provision.FleetPolicyBackstop
	}
	return 0
}
