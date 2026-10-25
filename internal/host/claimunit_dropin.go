package host

import "github.com/carlosframework/platform/internal/instancectl"

// claimDropinUnit reports whether unit is one whose claim launch drop-in
// (60-claim-launch.conf) the effective-shape check may read: a bound claim
// unit, or the host's ordinary binary run unit (a generation's included).
// A rootfs unit never is: the claim launch knows no image, so no rootfs
// unit is ever a claim unit, and ParseUnitName's admitting them as RoleRun
// (rootfs apps plan 2, Task 1) must not widen this read.
func claimDropinUnit(unit string) bool {
	if instancectl.ValidBoundClaimUnit(unit) {
		return true
	}
	role, _, ordinary := instancectl.ParseUnitName(unit)
	return ordinary && role == instancectl.RoleRun && !instancectl.IsRootfsUnit(unit)
}
