// Launches hidden in package-level initializers (Astra N1 round 2, P2 2):
// a function literal that starts a command, and a cgroup start stored as a
// method expression.
package activator

import (
	"os/exec"

	"github.com/carlosframework/platform/internal/cgroup"
)

var zzLaunchVar = func(cmd *exec.Cmd) error { return cmd.Start() }

var zzStartChildValue = (*cgroup.Manager).StartChildGated
