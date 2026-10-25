package instancectl

import "testing"

// The run unit's cgroup, relative to the cgroup root. The offline move
// round finds a host's slice from it (claims cleanup R1 renamed it from
// ClaimUnitControlGroup, which the claim code still calls).
func TestRunUnitControlGroupGolden(t *testing.T) {
	host := "alpha.shop.example.com"
	const want = "carlos.slice/carlos-instances.slice/carlos-instances-alpha.shop.example.com.slice/carlos-instance@alpha.shop.example.com.service"
	if got := RunUnitControlGroup(host); got != want || got != ClaimUnitControlGroup(host) {
		t.Fatalf("RunUnitControlGroup = %q, ClaimUnitControlGroup = %q, want %q", got, ClaimUnitControlGroup(host), want)
	}
}
