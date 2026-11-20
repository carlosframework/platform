package activator

import (
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// The fleet rollback (provision.rollbackFleetFileSeed) lists the two
// prefixes a host can be restored from. provision cannot import this
// package, so it spells them itself; this pins its spelling to the one the
// restore and the staging promotion use, for an empty and a set box prefix.
func TestFleetRollbackPrefixesAreTheActivators(t *testing.T) {
	for _, prefix := range []string{"", "instances", "a/b", "a/b/"} {
		for _, host := range []string{"shop.example.com", "a.b.example.co"} {
			if got, want := provision.FleetSeedReplicaPrefix(prefix, host), HibernatePrefix(prefix, host)+"/"; got != want {
				t.Errorf("replica prefix (%q, %q) = %q, the activator restores from %q", prefix, host, got, want)
			}
			if got, want := provision.FleetSeedStagingPrefix(host), MovesPrefix(host); got != want {
				t.Errorf("staging prefix (%q) = %q, the activator promotes from %q", host, got, want)
			}
		}
	}
}
