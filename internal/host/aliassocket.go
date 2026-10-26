package host

import (
	"log"
	"os"
	"sync"

	"github.com/carlosframework/platform/internal/registry"
)

// The platform alias repair (#338, #392).
//
// A platform alias (the domains pass's apex mint) copied its source
// instance's socket once, and before #338 nothing moved it when the layout
// pass nested the source. Those aliases still name the flat
// /run/carlos/<host>.sock, which no longer exists, and answer 502. The
// registry now carries aliases with every socket move; this pass repairs
// the ones left behind, on every box, every domains tick.
//
// An alias is repaired only when all of these hold:
//   - its socket does not exist;
//   - exactly one route of its own tenant (effective account and app) has
//     the alias's socket as its socket in the other layout
//     (registry.LayoutSibling), so the alias was that route's copy;
//   - that route's socket exists now (an instance asleep is left for a
//     later tick).
//
// registry.RepointPlatformSocket re-checks the tenant and the sibling in
// the same transaction as the write, so a route of another account or app
// is never the target, whatever this pass reads. Idempotent: a repaired
// alias names a live socket and is skipped from then on.

// aliasSocketNoted remembers, per alias host, the stale socket this
// process has already logged it could not repair, so a standing condition
// logs once rather than every tick.
var aliasSocketNoted sync.Map

// liveSocket reports whether path exists and is a unix socket.
func liveSocket(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode()&os.ModeSocket != 0
}

// repairPlatformAliases is one pass of the repair over reg, with live as
// the socket check. It returns how many aliases it repointed.
func repairPlatformAliases(reg *registry.Registry, live func(string) bool) int {
	routes, err := reg.List()
	if err != nil {
		log.Printf("agent: platform alias repair: %v", err)
		return 0
	}
	fixed := 0
	for _, a := range routes {
		if !a.Platform || a.Socket == "" || live(a.Socket) {
			continue
		}
		var sources []registry.Route
		for _, s := range routes {
			if s.Platform || s.IsSidecar() || s.App == "" || s.Socket == "" || s.App != a.App ||
				registry.EffectiveAccount(s.Account) != registry.EffectiveAccount(a.Account) {
				continue
			}
			if registry.LayoutSibling(s.Host, s.Socket) == a.Socket {
				sources = append(sources, s)
			}
		}
		why := ""
		switch {
		case len(sources) == 0:
			why = "no route of the same account and app on this box has it as its other-layout socket"
		case len(sources) > 1:
			why = "more than one route of the same account and app could own it"
		case !live(sources[0].Socket):
			why = "its source " + sources[0].Host + " has no live socket yet (asleep?); retried every tick"
		}
		if why != "" {
			if prev, ok := aliasSocketNoted.Load(a.Host); !ok || prev != a.Socket {
				aliasSocketNoted.Store(a.Host, a.Socket)
				log.Printf("agent: platform alias %s names %s, which does not exist; left as is: %s", a.Host, a.Socket, why)
			}
			continue
		}
		changed, err := reg.RepointPlatformSocket(a.Host, sources[0].Host)
		if err != nil {
			log.Printf("agent: platform alias %s: repair onto %s refused: %v", a.Host, sources[0].Host, err)
			continue
		}
		if changed {
			fixed++
			aliasSocketNoted.Delete(a.Host)
			log.Printf("agent: platform alias %s repaired: %s did not exist, now %s (the socket of %s)", a.Host, a.Socket, sources[0].Socket, sources[0].Host)
		}
	}
	return fixed
}
