// Method values of the binary verbs: Control.CmdStatus, and GenControl's
// StopGen reached through genControl.
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) verbGuardMethodValue(ctx context.Context, rt registry.Route) error {
	poll := b.Control.CmdStatus
	if _, err := poll(ctx, rt.Host, "inv"); err != nil {
		return err
	}
	gc, err := b.genControl()
	if err != nil {
		return err
	}
	stop := gc.StopGen
	return stop(ctx, rt.Host, 7, true)
}
