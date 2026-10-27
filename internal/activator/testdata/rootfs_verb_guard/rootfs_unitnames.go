// The binary unit-name builders, instancectl's and this package's, and
// the host cgroup's child open: each names a unit or a group a rootfs row
// never runs in.
package activator

import (
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) verbGuardUnitNames(rt registry.Route) error {
	_ = instancectl.UnitName(instancectl.RoleRun, rt.Host)
	_ = instancectl.GenUnitName(rt.Host, 7)
	if _, err := unitName(instancectl.RoleRun, rt.Host, 7); err != nil {
		return err
	}
	_ = runUnitName(rt.Host, 7)
	_, err := b.Cgroups.OpenCleanupChild(rt.Host, "g7")
	return err
}
