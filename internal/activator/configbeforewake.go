package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/registry"
)

// configBeforeWake is doWakeOnce's step 0.69: the agent's ConfigBeforeWake,
// asked for every wake that reads the instance's config file afresh. A hold
// swap's pinned wake (e.pin) and a fallback's second pass through doWakeOnce
// (wakeFallbackKey) are not asked: the first replaces a generation that was
// already running on a settled file, and the second follows a pass that
// asked moments ago. Called without a.mu held; e.pin is set at the entry's
// construction and never written after (holdWakeLocked).
func (a *Service) configBeforeWake(ctx context.Context, e *actEntry, rt registry.Route) {
	if a.ConfigBeforeWake == nil || e.pin != nil {
		return
	}
	if _, fallback := ctx.Value(wakeFallbackKey{}).(WakePlan); fallback {
		return
	}
	a.ConfigBeforeWake(ctx, rt)
}
