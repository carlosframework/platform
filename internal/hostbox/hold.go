package hostbox

import (
	"context"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/registry"
)

func RegistryHoldPolicy(reg *registry.Registry) func(context.Context, string) (string, error) {
	return func(ctx context.Context, host string) (string, error) {
		if ctx == nil || reg == nil {
			return "", ErrUnsupported
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		rt, err := reg.Get(host)
		if err != nil {
			return "", err
		}
		if rt == nil {
			return "", nil
		}
		return rt.HoldOp, nil
	}
}

// ChangeHold requires a previously selected phase-authorized action. The
// registry condition retains the observed operation through a guard wait.
func ChangeHold(ctx context.Context, work hostwrite.Work, reg *registry.Registry, rt registry.Route, expected, next string) error {
	if work == nil || reg == nil {
		return ErrUnsupported
	}
	return work.With(ctx, hostwrite.Identity{}, func() error { return reg.SetClaimHold(ctx, rt.Host, rt.ClaimOwnership, expected, next) })
}

func Selected(work hostwrite.Work) (Selection, error) {
	w, ok := work.(selectedWork)
	if !ok {
		return Selection{}, ErrUnsupported
	}
	return w.selection, nil
}
