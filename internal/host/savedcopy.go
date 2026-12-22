package host

import (
	"context"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// startCopyLoops starts the loops that look after copies, each until ctx
// ends: of what this box's instances keep in the store, the escrow's
// (escrow_loop.go) and the saved copy sweep's; and of the certificates in
// acmeDir, the one that hands an app its own (apptls.go).
func startCopyLoops(ctx context.Context, reg *registry.Registry, svc *activator.Service, acmeDir string) {
	go escrowLoop(ctx, reg, svc)
	go savedCopyLoop(ctx, reg.List, svc, activator.SavedCopyEvery)
	go appTLSLoop(ctx, reg, acmeDir)
}

// savedCopyLoop runs the activator's saved copy sweep (#1969) at once and
// then every `every`, until ctx ends. The book is in memory, so the first
// pass goes on until it has asked about every instance: a box that has just
// restarted would otherwise report none, and the console would warn about
// instances that are fine. A box that is not on a customer fleet asks
// nothing.
func savedCopyLoop(ctx context.Context, list func() ([]registry.Route, error), svc *activator.Service, every time.Duration) {
	if svc == nil || svc.Fleet.Mode != activator.FleetWakeCheck {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	sweep := svc.SavedCopyFirstPass
	for {
		rows, err := list()
		if err != nil {
			log.Printf("agent: saved copies: list the routes: %v", err)
		} else {
			sweep(ctx, rows)
			sweep = func(ctx context.Context, rows []registry.Route) { svc.SavedCopySweep(ctx, rows) }
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// savedCopyProbe fills p with svc's saved copy reports, nothing on a box
// with no activator.
func savedCopyProbe(p *status.Probes, svc *activator.Service) {
	if svc == nil {
		return
	}
	refused, total := svc.StartRefusals()
	for _, r := range refused {
		p.StartRefusals = append(p.StartRefusals, status.StartRefusal{Host: r.Host, Account: r.Account, App: r.App,
			CreatedAt: r.CreatedAt, Assignment: r.Assigned, Reason: r.Reason, Since: r.Since, Last: r.Last})
	}
	p.StartRefusalsTotal = total
	copies, store := svc.SavedCopies()
	p.ReplicaStore = store
	if len(copies) > 0 {
		p.SavedCopies = make(map[string]status.SavedCopy, len(copies))
	}
	for host, c := range copies {
		p.SavedCopies[host] = status.SavedCopy{CreatedAt: c.CreatedAt, CheckedAt: c.CheckedAt}
	}
}
