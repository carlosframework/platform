package hostactors

import (
	"context"
	"time"
)

// BindForTest is writeBound for a membership read anchored at observedAt,
// for the external test that drives the console's production store.
func BindForTest(ctx context.Context, d Directory, observedAt time.Time, now func() time.Time) (Directory, context.Context, context.CancelFunc) {
	return writeBound(ctx, d, membershipConfirmation{observedAt: observedAt}, now)
}
