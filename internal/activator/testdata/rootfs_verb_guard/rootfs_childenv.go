// childEnv in a rootfs launch: the agent's own environment would reach the
// tenant's process.
package activator

import (
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func (b *ExecBackend) verbGuardChildEnv(rt registry.Route, vars map[string]string) error {
	p := b.pathsFor(rt)
	return b.writeRootfsLaunchFor(p, instancectl.RoleRun, 7, rt.Host, release.ProcessWeb, childEnv(vars))
}
