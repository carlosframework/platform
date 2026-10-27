// A rootfs file's own verbs, which the guard accepts: a *unitProc's Stop
// (resolution is by type, so it is not the binary Control's), its method
// value, RootfsControl's verbs, rootfsLaunchEnv and the rootfs unit's
// cgroup proof.
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) verbGuardClean(ctx context.Context, rt registry.Route, up *unitProc) error {
	if err := up.Stop(ctx); err != nil {
		return err
	}
	stop := up.Stop
	_ = stop
	rc, err := b.rootfsControl()
	if err != nil {
		return err
	}
	_ = rootfsLaunchEnv(map[string]string{"SHOP_MODE": "live"})
	if _, err := rc.CmdStatusRootfs(ctx, rt.Host, "inv"); err != nil {
		return err
	}
	if err := rc.StopRootfs(ctx, rt.Host, instancectl.RoleRun, 7, "", false); err != nil {
		return err
	}
	return b.waitUnitCgroupEmpty(ctx, rt, unitNameFor(rt, instancectl.RoleRun, 7))
}
