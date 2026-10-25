package host

import (
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
)

// The claim launch drop-in is read for a bound claim unit or the host's
// binary run unit only. A rootfs run or generation unit parses as RoleRun
// since rootfs apps plan 2 Task 1, and must stay out: the claim launch
// knows no image.
func TestClaimDropinUnitRefusesRootfsUnits(t *testing.T) {
	t.Parallel()
	host := "shop.example.com"
	for _, unit := range []string{instancectl.UnitName(instancectl.RoleRun, host), instancectl.GenUnitName(host, 3), "console.service"} {
		if !claimDropinUnit(unit) {
			t.Errorf("%s refused", unit)
		}
	}
	for _, unit := range []string{
		instancectl.RootfsUnitName(instancectl.RoleRun, host), instancectl.RootfsGenUnitName(host, 3),
		instancectl.WorkerUnitName(host, "jobs"), instancectl.RootfsUnitName(instancectl.RoleCmd, host),
		instancectl.UnitName(instancectl.RoleSeed, host), instancectl.UnitName(instancectl.RoleCmd, host),
		"carlos-instance@.service", "",
	} {
		if claimDropinUnit(unit) {
			t.Errorf("%q accepted", unit)
		}
	}
}
