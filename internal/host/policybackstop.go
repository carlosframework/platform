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

// policyRevNoter is the fast loop's policyRev (#1357): on a fleet box, which
// has no change index, it hands each serial read's app-policy token to the
// armed policy cache (NoteRevision), so an announced policy change is listed
// by the full pass that same serial move runs. On any other box it is nil:
// the change index already moves an app's generation on a policy write.
func policyRevNoter(getenv func(string) string) func(string) {
	if !shouldSkipPublisherElection(getenv) {
		return nil
	}
	return func(rev string) {
		if c := armedPolicyCache.Load(); c != nil {
			c.NoteRevision(rev)
		}
	}
}
