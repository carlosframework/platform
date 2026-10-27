// Funnels whose "refusal" does not refuse the row being launched (Astra N1
// round 2, P2 3): the condition inverted, another route checked, and the
// error swallowed.
package activator

import (
	"os/exec"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) zzLaunchFunnelInverted(rt registry.Route, build func() *exec.Cmd) (*exec.Cmd, error) {
	if err := refuseRuntimeBinaryLaunch(rt); err == nil {
		return nil, err
	}
	return b.Cgroups.StartGated(rt.Host, cgroup.Limit{}, build, nil)
}

func (b *ExecBackend) zzLaunchFunnelWrongRoute(rt registry.Route, build func() *exec.Cmd) (*exec.Cmd, error) {
	if err := refuseRuntimeBinaryLaunch(registry.Route{}); err != nil {
		return nil, err
	}
	return b.Cgroups.StartGated(rt.Host, cgroup.Limit{}, build, nil)
}

func (b *ExecBackend) zzLaunchFunnelSwallowed(rt registry.Route, build func() *exec.Cmd) (*exec.Cmd, error) {
	if err := refuseRuntimeBinaryLaunch(rt); err != nil {
		return nil, nil
	}
	return b.Cgroups.StartGated(rt.Host, cgroup.Limit{}, build, nil)
}
