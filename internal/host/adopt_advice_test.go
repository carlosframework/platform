package host

import (
	"reflect"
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
	got := warnBackingMismatch(routes, func(hosts []string) map[string]bool { return active })
	if len(got) != 1 || got[0] != "mismatch.example.com" {
		t.Fatalf("warned = %v, want exactly [mismatch.example.com]", got)
	}
}

// One probe call carries every candidate — the PR #16 deferred minor this
// rework exists for. A per-host seam would be called len(candidates) times.
func TestWarnBackingMismatchProbesAllCandidatesInOneCall(t *testing.T) {
	routes := []registry.Route{
		{Kind: "instance", Host: "a.example"},
		{Kind: "instance", Host: "b.example"},
		{Kind: "instance", Host: "unit.example", Backing: registry.BackingUnit},
		{Kind: "proxy", Host: "not-instance.example"},
	}
	var calls [][]string
	warnBackingMismatch(routes, func(hosts []string) map[string]bool {
		calls = append(calls, hosts)
		return map[string]bool{"b.example": true}
	})
	if len(calls) != 1 {
		t.Fatalf("probe called %d times, want 1", len(calls))
	}
	want := []string{"a.example", "b.example"}
	if !reflect.DeepEqual(calls[0], want) {
		t.Errorf("candidates = %v, want %v", calls[0], want)
	}
}

// Zero candidates must mean zero probe calls — no systemctl exec at all.
func TestWarnBackingMismatchSkipsProbeWithNoCandidates(t *testing.T) {
	routes := []registry.Route{{Kind: "instance", Host: "u", Backing: registry.BackingUnit}}
	warnBackingMismatch(routes, func(hosts []string) map[string]bool {
		t.Fatal("probe called with no candidates")
		return nil
	})
}

// parseIsActiveBatch maps systemctl is-active output onto hosts positionally.
// A line-count mismatch cannot be attributed positionally — attributing it
// anyway would tell an operator to delete the wrong host's decrypted
// secrets file, so a mismatch must produce an empty map, not a guess.
func TestParseIsActiveBatch(t *testing.T) {
	hosts := []string{"a", "b", "c"}
	cases := []struct {
		name string
		out  string
		want map[string]bool
	}{
		{"exact match", "active\ninactive\nactive\n", map[string]bool{"a": true, "c": true}},
		{"short output", "active\ninactive\n", map[string]bool{}},
		{"extra output", "active\ninactive\nactive\nactive\n", map[string]bool{}},
		{"empty output", "", map[string]bool{}},
		{"reloading counts as active", "reloading\ninactive\nactive\n", map[string]bool{"a": true, "c": true}},
		{"failed does not count", "failed\ninactive\nactive\n", map[string]bool{"c": true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parseIsActiveBatch([]byte(c.out), hosts)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("parseIsActiveBatch(%q) = %v, want %v", c.out, got, c.want)
			}
		})
	}
}
