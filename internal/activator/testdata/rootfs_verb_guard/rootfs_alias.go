// The binary verbs through a local variable: ctl := b.Control, then a
// method value of it; and an anonymous interface holding only Cmd, caught
// by the verb's signature.
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

func (b *ExecBackend) verbGuardAlias(ctx context.Context, rt registry.Route) error {
	ctl := b.Control
	f := ctl.Stop
	if err := f(ctx, rt.Host, instancectl.RoleCmd); err != nil {
		return err
	}
	var starter interface {
		Cmd(ctx context.Context, host string, memoryMax int64) (instancectl.StartResponse, error)
	} = b.Control
	_, err := starter.Cmd(ctx, rt.Host, 0)
	return err
}
