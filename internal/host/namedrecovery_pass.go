package host

import (
	"context"
	"log"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func (n namedUnitRecovery) passOption(reg *registry.Registry, checks rootRestartChecks, getenv func(string) string) release.PassOption {
	remainingNamed := false
	return release.WithRecovery(func(ctx context.Context, rt registry.Route) (bool, error) {
		if n.refusedByGate(rt) {
			return true, nil
		}
		done, err := n.recover(ctx, rt.Host, checks, getenv, reg)
		if err != nil {
			log.Printf("adopt: %v", err)
			return true, nil
		}
		if !done && (release.Adoptable(rt) || release.SidecarAdoptable(rt)) && rt.Unit != "" && rt.Unit != activator.UnitName(rt.Host) {
			remainingNamed = true
		}
		return done, nil
	}, func() (bool, error) {
		named := remainingNamed
		remainingNamed = false
		if !named {
			return true, nil
		}
		return checks.allowLegacy()
	})
}

// refusedByGate is the managed-box gate before any recovery work: while
// root has not admitted the box the route is recovered by nothing (logged,
// reported handled so the pass moves on). nil gate: never refused.
func (n namedUnitRecovery) refusedByGate(rt registry.Route) bool {
	if n.gate == nil {
		return false
	}
	if err := n.gate(); err != nil {
		log.Printf("adopt: named-unit recovery %s: %v", rt.Host, err)
		return true
	}
	return false
}
