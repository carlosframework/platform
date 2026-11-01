package host

import (
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
)

// escrowLoop is the escrow's change detection (durability 3a, plan choice
// 8): every activator.EscrowEvery it runs the activator's escrow sweep over
// the registry's rows. A host whose escrowed files are unchanged costs no
// read and no request; a changed one is escrowed within one period plus
// the sweep's own time. It logs the hosts that fail, when that set
// changes, and a sweep that deferred hosts past its cap. A box with no
// activator has nothing to escrow, and the loop does not run.
func escrowLoop(ctx context.Context, reg *registry.Registry, svc *activator.Service) {
	if reg == nil || svc == nil {
		return
	}
	t := time.NewTicker(activator.EscrowEvery)
	defer t.Stop()
	var failing []string
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		rows, err := reg.List()
		if err != nil {
			log.Printf("agent: escrow: list the routes: %v", err)
			continue
		}
		rep := svc.EscrowSweep(ctx, rows)
		if rep.Deferred > 0 {
			log.Printf("agent: escrow: %d published, %d deferred to the next sweep (at most 256 a sweep)", rep.Published, rep.Deferred)
		}
		if !slices.Equal(rep.Failing, failing) {
			if len(rep.Failing) == 0 {
				log.Printf("agent: escrow: every host's escrow is current again")
			} else {
				log.Printf("agent: escrow: failing for %s (retried every %v)", strings.Join(rep.Failing, ", "), activator.EscrowEvery)
			}
			failing = rep.Failing
		}
	}
}
