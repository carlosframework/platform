// A seam's SplitBackend forwarder, named like nothing rootfs: the guard
// reads every method named like a method of a seam interface
// (verbGuardFixtureSeam stands in for Plan 3's rootfs seams), so
// verbGuardForward's KillHost is refused, while verbGuardOther, no seam's
// method, is out of scope (its EmptyHost is not reported).
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/registry"
)

type verbGuardFixtureSeam interface {
	verbGuardForward(ctx context.Context, rt registry.Route) error
}

var _ verbGuardFixtureSeam = (*SplitBackend)(nil)

func (b *SplitBackend) verbGuardForward(ctx context.Context, rt registry.Route) error {
	return b.KillHost(ctx, rt)
}

func (b *SplitBackend) verbGuardOther(ctx context.Context, rt registry.Route) error {
	return b.EmptyHost(ctx, rt)
}
