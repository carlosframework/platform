// A direct call of the binary Control's Stop.
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) verbGuardDirect(ctx context.Context, rt registry.Route) error {
	return b.Control.Stop(ctx, rt.Host, instancectl.RoleRun)
}
