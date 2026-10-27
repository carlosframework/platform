// Outside the rootfs files the guard reads each function whose name, or
// whose receiver's type name, matches rootfs: verbGuardRestartRootfs and
// the method of verbGuardRootfsState are refused, while
// verbGuardBinaryHelper, a binary helper, is out of scope (its Seed is not
// reported).
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) verbGuardRestartRootfs(ctx context.Context, rt registry.Route) error {
	return b.Control.Stop(ctx, rt.Host, instancectl.RoleRun)
}

type verbGuardRootfsState struct{ b *ExecBackend }

func (s verbGuardRootfsState) verbGuardRun(ctx context.Context, rt registry.Route) error {
	_, err := s.b.Control.Cmd(ctx, rt.Host, 0)
	return err
}

func (b *ExecBackend) verbGuardBinaryHelper(ctx context.Context, rt registry.Route) error {
	_, err := b.Control.Seed(ctx, rt.Host, 0)
	return err
}
