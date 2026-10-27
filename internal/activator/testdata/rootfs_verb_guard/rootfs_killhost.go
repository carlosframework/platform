// KillHost on a SplitBackend: the binary host cgroup's kill, which proves
// nothing about a rootfs unit.
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/registry"
)

func verbGuardKillHost(ctx context.Context, sb *SplitBackend, rt registry.Route) error {
	return sb.KillHost(ctx, rt)
}
