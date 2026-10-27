// The rest of the refused names: cmdExeStarter's CmdExe, a method
// expression on the concrete client, the host cgroup's own open
// (Cgroups.OpenCleanup and its openHostCleanup seam), EmptyHost and the
// hostEmptier and hostKiller interfaces.
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) verbGuardOthers(ctx context.Context, rt registry.Route, c *instancectl.Client) error {
	if cs, ok := b.Control.(cmdExeStarter); ok {
		if _, err := cs.CmdExe(ctx, rt.Host, 0, instancectl.StagedExe{}); err != nil {
			return err
		}
	}
	stop := (*instancectl.Client).Stop
	if err := stop(c, ctx, rt.Host, instancectl.RoleRun); err != nil {
		return err
	}
	if _, err := b.Cgroups.OpenCleanup(rt.Host); err != nil {
		return err
	}
	open := b.openHostCleanup
	_ = open
	var empty hostEmptier = b
	var kill hostKiller = b
	_ = kill
	return empty.EmptyHost(ctx, rt)
}
