// Strict-group starts outside a funnel, and a funnel that reaches one
// before its refusal (Astra N1 round 2, P2 1).
package activator

import (
	"os/exec"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

func zzStrictOutside(sp strictProc, cmd *exec.Cmd) error {
	return sp.Start(cmd)
}

func zzPreparedOutside(p *cgroup.Prepared, cmd *exec.Cmd) error {
	return p.Start(cmd)
}

func zzLaunchFunnelStrictLate(rt registry.Route, sp strictProc, cmd *exec.Cmd) error {
	if err := sp.Start(cmd); err != nil {
		return err
	}
	if err := refuseRuntimeBinaryLaunch(rt); err != nil {
		return err
	}
	return nil
}
