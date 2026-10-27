// A child launch straight into the cgroup manager, past every funnel: the
// shape of Astra's N1 round 1 P1.
package activator

import (
	"os/exec"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) zzDirectChild(rt registry.Route, build func() *exec.Cmd) (*exec.Cmd, error) {
	return b.Cgroups.StartChildGated(rt.Host, "role-seed", cgroup.Limit{}, cgroup.Limit{}, build, nil)
}
