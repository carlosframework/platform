// Funnels that reach a cgroup start before the refusal, or with none.
package activator

import (
	"os/exec"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) zzLaunchFunnelLate(rt registry.Route, build func() *exec.Cmd) (*exec.Cmd, error) {
	cmd, err := b.Cgroups.StartGated(rt.Host, cgroup.Limit{}, build, nil)
	if err := refuseRuntimeBinaryLaunch(rt); err != nil {
		return nil, err
	}
	return cmd, err
}

func (b *ExecBackend) zzLaunchFunnelNone(rt registry.Route, build func() *exec.Cmd) (*exec.Cmd, error) {
	return b.Cgroups.StartGated(rt.Host, cgroup.Limit{}, build, nil)
}
