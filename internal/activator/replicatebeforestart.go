package activator

import (
	"context"
	"fmt"

	"github.com/carlosframework/platform/internal/registry"
)

// startProtector is a lease that protects its database before anything
// that can write it starts (lease.ProtectStart; spec
// 2026-11-19-replicate-before-start.md). A lease without it (a unit
// tenant's, replicated by the box-wide unit; a demo's local lease) starts
// as before.
type startProtector interface {
	ProtectStart(dbPath string) error
}

// protectBeforeStart is doWakeOnce's step 2c (discussion #1290): nothing
// that can write the database (the seed, a release command, the process)
// starts before it is protected. A database exactly as its last clean
// close left it is pinned, so every frame the start writes stays in the
// WAL until Replicate's litestream reads it; any other is given a full
// image by Replicate before the wake serves. A lease that cannot protect
// refuses the start: the lease goes back and nothing runs.
func (a *Service) protectBeforeStart(ctx context.Context, rt registry.Route, lease Lease, w *wokenInstance) error {
	p, ok := lease.(startProtector)
	if !ok {
		return nil
	}
	if err := p.ProtectStart(rt.DBPath); err != nil {
		w.stopOutcome.leaseReleased = a.giveBack(ctx, rt.Host, lease)
		return fmt.Errorf("protect %s: %w", rt.Host, err)
	}
	w.steps.mark(a.now(), "protect")
	return nil
}
