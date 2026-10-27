// What the guard accepts: a launch through a funnel, whose build closure
// makes the exec.Cmd; a direct start of systemctl; and a funnel that asks
// refuseRuntimeBinaryLaunch before it names a cgroup start.
package activator

import (
	"context"
	"os/exec"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) zzCleanLaunch(ctx context.Context, rt registry.Route, exe string) error {
	if _, _, err := b.spawnInCgroupAtTier(rt, "role-seed", false, cgroup.Limit{}, func() *exec.Cmd {
		return exec.CommandContext(ctx, exe, "--db", rt.DBPath)
	}, nil); err != nil {
		return err
	}
	_, err := exec.CommandContext(ctx, "systemctl", "show", "x").Output()
	return err
}

func (b *ExecBackend) zzLaunchFunnelGuarded(rt registry.Route, build func() *exec.Cmd) (*exec.Cmd, error) {
	if err := refuseRuntimeBinaryLaunch(rt); err != nil {
		return nil, err
	}
	return b.Cgroups.StartChildGated(rt.Host, "role-x", cgroup.Limit{}, cgroup.Limit{}, build, nil)
}
