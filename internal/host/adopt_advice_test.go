package host

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// A route claiming exec backing while a carlos-app@<host> unit is ACTIVE
// is exactly the #14 shape (kass): adopt keeps working, but config sync
// silently skips the route. The adopt pass warns so the mismatch is
// visible in the hourly log instead of discovered by absence.
func TestWarnBackingMismatch(t *testing.T) {
	routes := []registry.Route{
		{Host: "mismatch.example.com", Kind: "instance", App: "kass"},                                   // exec-claimed, unit active -> warn
		{Host: "honest-unit.example.com", Kind: "instance", App: "kass", Backing: registry.BackingUnit}, // consistent
		{Host: "honest-exec.example.com", Kind: "instance", App: "kass"},                                // exec, no unit
		{Host: "alias.example.com", Kind: "instance", App: "kass", Platform: true},                      // aliases never warn
	}
	active := map[string]bool{"mismatch.example.com": true, "honest-unit.example.com": true}
	got := warnBackingMismatch(routes, func(h string) bool { return active[h] })
	if len(got) != 1 || got[0] != "mismatch.example.com" {
		t.Fatalf("warned = %v, want exactly [mismatch.example.com]", got)
	}
}
