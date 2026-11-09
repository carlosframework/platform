// A binary verb held in a func-typed field, a local variable and a
// parameter: refused by the verb's signature wherever the value came from.
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

type verbGuardStopper struct {
	stopFn func(ctx context.Context, host string, role instancectl.Role) error
}

func verbGuardFuncField(ctx context.Context, rt registry.Route, s verbGuardStopper,
	start func(context.Context, string, uint64, int64, instancectl.StagedExe) (instancectl.StartResponse, error)) error {
	if err := s.stopFn(ctx, rt.Host, instancectl.RoleRun); err != nil {
		return err
	}
	stop := s.stopFn
	if err := stop(ctx, rt.Host, instancectl.RoleRun); err != nil {
		return err
	}
	_, err := start(ctx, rt.Host, 7, 0, instancectl.StagedExe{})
	return err
}
