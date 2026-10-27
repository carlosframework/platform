// An exec.Cmd for a row's executable built outside any funnel's build
// closure, for whoever starts it later.
package activator

import (
	"context"
	"os/exec"
)

func zzLooseCmd(ctx context.Context, exe string) *exec.Cmd {
	return exec.CommandContext(ctx, exe)
}
