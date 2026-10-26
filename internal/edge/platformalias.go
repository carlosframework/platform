package edge

import (
	"github.com/carlosframework/platform/internal/registry"
)

// Platform aliases (#338 follow-up).
//
// A platform alias is a row the domains pass minted (Route.Platform, the
// <app>.<sqid>.<apps-domain> apex) that copies another route's socket: no
// process of its own, the same instance under a second name. Built as an
// ordinary socket route it was a plain proxy to that socket, so it never
// woke a sleeping instance (502 whenever the instance slept), it bypassed
// the instance's gate and maintenance fence, and under generations it
// dialled a socket the instance no longer listens on.
//
// So the edge resolves such an alias to its instance's OWN entry, exactly as
// an attached hostname (#151) resolves to its primary's: the same proxy, the
// same route row, so the wake, the lease, the fence, the gate, the
// generation socket and usage are all the instance's, and nothing about the
// wake path is new.
//
// The rule, one function for every reader (the edge's table, the edges file
// the box publishes, the asset policy), so what is served, advertised and
// cached never disagree:
//   - the alias's owners are the non-platform, non-sidecar routes of its
//     own tenant (the same effective account and app) on its socket,
//     whatever their status;
//   - exactly one owner, ready: the alias resolves to it (sources);
//   - one owner not ready (moving, failed, creating), two owners, or no
//     owner of its own while another tenant's route holds the socket: the
//     alias is not served at all (refused). It never falls back to a
//     direct proxy that would skip the owner's readiness, fence or tenancy;
//   - nobody's socket (a stale path, a hand-made row): neither. The row
//     stays the plain socket route it always was.

// platformAliasKey is a socket as one tenant holds it.
type platformAliasKey struct{ account, app, socket string }

// PlatformAliasFold applies the rule above to one registry listing. It
// judges only ready platform rows with a socket; the caller serves nothing
// that is not ready anyway.
func PlatformAliasFold(routes []registry.Route) (sources map[string]string, refused map[string]bool) {
	owners := map[platformAliasKey][]registry.Route{}
	held := map[string]bool{}
	for _, s := range routes {
		if s.Platform || s.IsSidecar() || s.App == "" || s.Socket == "" {
			continue
		}
		k := platformAliasKey{registry.EffectiveAccount(s.Account), s.App, s.Socket}
		owners[k] = append(owners[k], s)
		held[s.Socket] = true
	}
	sources, refused = map[string]string{}, map[string]bool{}
	for _, a := range routes {
		if !a.Platform || a.Socket == "" || a.Status != "ready" {
			continue
		}
		own := owners[platformAliasKey{registry.EffectiveAccount(a.Account), a.App, a.Socket}]
		switch {
		case a.App != "" && len(own) == 1 && own[0].Status == "ready":
			sources[a.Host] = own[0].Host
		case len(own) > 0 || held[a.Socket]:
			refused[a.Host] = true
		}
	}
	return sources, refused
}
