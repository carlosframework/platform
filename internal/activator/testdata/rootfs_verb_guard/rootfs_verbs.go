// The rest of the binary unit's verbs: Control's Start, Seed and Reset,
// and GenControl's StartGen, StartGenExe and StartSidecarExe, as calls and
// method expressions.
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) verbGuardVerbs(ctx context.Context, rt registry.Route) error {
	if _, err := b.Control.Start(ctx, rt.Host, instancectl.RoleRun, 0); err != nil {
		return err
	}
	if _, err := b.Control.Seed(ctx, rt.Host, 0); err != nil {
		return err
	}
	if err := b.Control.Reset(ctx, rt.Host, instancectl.RoleRun); err != nil {
		return err
	}
	gc, err := b.genControl()
	if err != nil {
		return err
	}
	if _, err := gc.StartGen(ctx, rt.Host, 7, 0); err != nil {
		return err
	}
	exe := GenControl.StartGenExe
	if _, err := exe(gc, ctx, rt.Host, 7, 0, instancectl.StagedExe{}); err != nil {
		return err
	}
	_, err = gc.StartSidecarExe(ctx, rt.Host, 0, instancectl.StagedExe{})
	return err
}
