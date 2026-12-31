package edge

import (
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
)

// Platform aliases (#338 follow-up; static rows #1760; proxied rows without
// a socket below).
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
//   - anything else (one owner not ready, two owners, or no owner of its
//     own): the alias is not served at all (refused), as a static alias
//     with no owner is not (below). It never falls back to a direct proxy
//     that would skip the owner's readiness, fence or tenancy.
//
// A minted row of any other kind without a socket (proxiedAlias: it copied a
// network address, or a fleet placement whose socket is on the fleet's box)
// has no socket to name its owners by. They are the non-platform,
// non-sidecar, non-static routes of its effective account and app, whatever
// their status, that list its address, or for a row with no address those
// with none either and the same placement:
//   - no owner: refused, as a socket alias with none is. The row keeps the
//     address it was minted with, so one whose owner stops listing that
//     address is refused until it is minted again;
//   - no owner gated: neither. The row stays its own entry;
//   - exactly one owner, ready: it resolves to it (sources), and is served
//     with that route's entry and gate;
//   - anything else (one not ready, or two and one of them gated): refused.
//
// A row with no address can't say which of several routes on one placement
// it was minted from, so it is refused as soon as one of them is gated, and
// stays its own entry when none is. That entry goes to the fleet's box,
// whose edge applies this same rule to its own rows.
//
// A minted static row (Kind static, no socket: the static arm serves it)
// copies its app's account, app and channel and no gate, so served as its
// own entry it answered a gated site's bytes to anyone who asked by its
// platform name, and so did every name derived to it (the account-name
// address) (#1760). The invariant, Paul's ruling (option A):
//
//	A minted static platform name is served only when its gate status is
//	affirmatively established; otherwise it is refused (fail closed).
//
// Over O, the non-platform, non-sidecar static routes of the row's
// effective account and app (any channel, any status, bound or not):
//   - O empty: refused. The owner is gone (the domains pass mints an apex
//     only for an app with a real route), so nothing establishes its gate;
//   - no route in O gated: neither. The row stays its own static entry,
//     exactly as it always was;
//   - any route in O gated: refused when the row is bound (below), never
//     swapped for a local handler and never served open; refused when it
//     is a canary (Canary, or a canary/ channel: a gated canary on its
//     platform name is not supported, and folding it would serve the
//     owner's build); otherwise it resolves (sources) to the one route of
//     O that is ready, unbound and gated, whatever its channel, so it is
//     served with that route's entry and gate. Not exactly one such route,
//     or any ready, unbound, ungated route in O beside it: refused.
//
// A row is bound when it carries anything DispatchArm takes ahead of the
// static arm, or a backend of its own: a socket, a tunnel, TCP upstreams,
// a backing, a fleet's copies, or a fleet or link placement (staticBound).
//
// A refused row that no route of its app owns, and any refused row without
// a socket, is held out by every reader as any refused row is
// (FleetArmVerdict carries it, aliasHeldOut): it was minted, so no
// catch-all or regional name takes it. A socket row refused beside an owner
// (not ready, or two of them) is only not served. A name attached to it is
// skipped by the attached-hostname fold and is then an unrouted name,
// exactly as main treats any: a catch-all that answers it serves the
// catch-all's own content, never the gated app's. A folded row without a
// socket keeps its identity as the minted row for the regional fold
// (upstream.staticApex), so a regional name colliding with it is denied as
// it was before the fold.

// platformAliasKey is a socket as one tenant holds it.
type platformAliasKey struct{ account, app, socket string }

// tenantAppKey is an app as one tenant holds it, on every channel.
type tenantAppKey struct{ account, app string }

// staticBound reports whether rt carries a dispatch binding or a backend of
// its own that DispatchArm takes ahead of, or beside, the static arm.
func staticBound(rt registry.Route) bool {
	if rt.Socket != "" || rt.Tunnel != "" || rt.Addr != "" || len(rt.AddrList()) > 0 ||
		rt.Backing != "" || rt.FleetBoxes != "" || rt.IsForward() {
		return true
	}
	if _, ok := registry.FleetPlacement(rt.Region); ok {
		return true
	}
	_, ok := registry.LinkPlacement(rt.Region)
	return ok
}

// isStaticPlatform reports whether rt is a static platform row the static
// rule judges: Kind static, no socket (a socket row is judged by its
// socket), with an app.
func isStaticPlatform(rt registry.Route) bool {
	return rt.Platform && rt.Kind == "static" && rt.Socket == "" && rt.App != ""
}

// proxiedAlias reports whether rt is a platform row the proxied rule judges:
// any kind but static, no socket, with an app. The domains pass mints no row
// without an app (candidateApps), and one has no owner to be judged by.
func proxiedAlias(rt registry.Route) bool {
	return rt.Platform && rt.Kind != "static" && rt.Socket == "" && rt.App != ""
}

// proxiedAliasRefusal is the log fragment for a proxied platform row
// PlatformAliasFold refuses.
const proxiedAliasRefusal = "platform name with no route of its app at its address here, or no single ready one"

// ownerlessAliasRefusal is the log fragment for a socket platform row
// refused because no route of its app holds its socket.
const ownerlessAliasRefusal = "platform name of an app with no route here on its socket"

// aliasHeldOut reports whether a, a platform row PlatformAliasFold refuses
// over routes, is held out of every later fold as well, and why: any row
// without a socket, and a socket row no route of its own app holds.
func aliasHeldOut(a registry.Route, routes []registry.Route) (why string, held bool) {
	switch {
	case proxiedAlias(a):
		return proxiedAliasRefusal, true
	case a.Socket == "":
		return platformAliasRefusal, true
	}
	owned := slices.ContainsFunc(routes, func(s registry.Route) bool {
		return !s.Platform && !s.IsSidecar() && s.App != "" && s.App == a.App && s.Socket == a.Socket &&
			registry.EffectiveAccount(s.Account) == registry.EffectiveAccount(a.Account)
	})
	return ownerlessAliasRefusal, !owned
}

// proxiedFold is the proxied rule for one ready platform row a over the
// proxied routes of its app: source is the host it resolves to, refuse
// whether it is refused; neither leaves it untouched.
func proxiedFold(a registry.Route, routes []registry.Route) (source string, refuse bool) {
	var own []registry.Route
	for _, o := range routes {
		addrs := o.AddrList()
		if slices.Contains(addrs, a.Addr) || a.Addr == "" && len(addrs) == 0 && o.Region == a.Region {
			own = append(own, o)
		}
	}
	switch {
	case len(own) == 0:
		return "", true
	case !slices.ContainsFunc(own, registry.Route.Gated):
		return "", false
	case len(own) == 1 && own[0].Status == "ready":
		return own[0].Host, false
	}
	return "", true
}

// platformAliasRefusal is the log fragment for a static platform row
// PlatformAliasFold refuses.
const platformAliasRefusal = "platform name of a static app whose gate is not established: its app has no static route here, or a gated app's name is bound to a backend of its own, is a canary, or has no single ready local gated route alone"

// staticOwners is what the static rule reads of O for one app.
type staticOwners struct {
	any, gated bool
	// local is the ready, unbound routes of O, gated and not.
	localGated []string
	localOpen  bool
}

// staticFold is the static rule for one ready static platform row a:
// source is the host it resolves to, refuse whether it is refused; neither
// leaves it untouched.
func staticFold(a registry.Route, o staticOwners) (source string, refuse bool) {
	switch {
	case !o.any:
		return "", true
	case !o.gated:
		return "", false
	case staticBound(a), a.Canary, strings.HasPrefix(a.Channel, "canary/"):
		return "", true
	case len(o.localGated) == 1 && !o.localOpen:
		return o.localGated[0], false
	}
	return "", true
}

// platformAliasEntry is the entry Reload gives a resolved platform alias
// (foldPlatformAliases' take): its source's own entry, with the alias's own
// prefix map (none for a minted apex; never the source's, Astra r2 P1) and
// the alias marks. A folded row without a socket keeps its identity as a
// real route for the regional fold (staticApex); a static one (#1760) also
// routes no prefix at all, its own stored path rows included (Astra R4): a prefix would select
// its target's entry and gate ahead of the owner's, so every request to a
// gated app's apex goes to the owner under the owner's gate.
func platformAliasEntry(own, up upstream) upstream {
	up.paths = own.paths
	up.alias, up.platformAlias = true, true
	up.staticApex = isStaticPlatform(own.route) || proxiedAlias(own.route)
	if isStaticPlatform(own.route) {
		up.paths = nil
	}
	return up
}

// PlatformAliasFold applies the rule above to one registry listing. It
// judges only ready platform rows; the caller serves nothing that is not
// ready anyway.
func PlatformAliasFold(routes []registry.Route) (sources map[string]string, refused map[string]bool) {
	owners := map[platformAliasKey][]registry.Route{}
	proxied := map[tenantAppKey][]registry.Route{}
	statics := map[tenantAppKey]*staticOwners{}
	for _, s := range routes {
		if s.Platform || s.IsSidecar() || s.App == "" {
			continue
		}
		if s.Kind == "static" {
			k := tenantAppKey{registry.EffectiveAccount(s.Account), s.App}
			o := statics[k]
			if o == nil {
				o = &staticOwners{}
				statics[k] = o
			}
			o.any = true
			o.gated = o.gated || s.Gated()
			if s.Status == "ready" && !staticBound(s) {
				if s.Gated() {
					o.localGated = append(o.localGated, s.Host)
				} else {
					o.localOpen = true
				}
			}
		} else {
			k := tenantAppKey{registry.EffectiveAccount(s.Account), s.App}
			proxied[k] = append(proxied[k], s)
		}
		if s.Socket == "" {
			continue
		}
		k := platformAliasKey{registry.EffectiveAccount(s.Account), s.App, s.Socket}
		owners[k] = append(owners[k], s)
	}
	sources, refused = map[string]string{}, map[string]bool{}
	for _, a := range routes {
		if !a.Platform || a.Status != "ready" {
			continue
		}
		if isStaticPlatform(a) {
			var o staticOwners
			if p := statics[tenantAppKey{registry.EffectiveAccount(a.Account), a.App}]; p != nil {
				o = *p
			}
			switch src, refuse := staticFold(a, o); {
			case refuse:
				refused[a.Host] = true
			case src != "":
				sources[a.Host] = src
			}
			continue
		}
		if proxiedAlias(a) {
			switch src, refuse := proxiedFold(a, proxied[tenantAppKey{registry.EffectiveAccount(a.Account), a.App}]); {
			case refuse:
				refused[a.Host] = true
			case src != "":
				sources[a.Host] = src
			}
			continue
		}
		if a.Socket == "" {
			continue // no app: never minted
		}
		own := owners[platformAliasKey{registry.EffectiveAccount(a.Account), a.App, a.Socket}]
		if len(own) == 1 && own[0].Status == "ready" {
			sources[a.Host] = own[0].Host
		} else {
			refused[a.Host] = true
		}
	}
	return sources, refused
}
