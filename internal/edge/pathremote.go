package edge

// Path routes across boxes (#186, spec §5.2): the routing snapshot Reload
// publishes, and the remote path map in it.
//
// Every box derives route_paths rows for every path-routed host, served here
// or not (domains, Task 3). Rows whose host this box serves fold into that
// host's own prefix map, as they always have. Rows whose host it does not
// serve become the remote map: prefix -> target for a claim's own host, so
// this box can make the selection the host's home box would make. Both
// halves are published as one value, so a reader never pairs one Reload's
// hosts with another's remote map.

import (
	"log"
	"maps"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// remotePathMap is one unserved host's prefix map.
type remotePathMap struct {
	prefixes     map[string]string // prefix -> target host
	account, app string            // the claim's, from the rows
}

// routeTable is the one atomically published routing snapshot.
type routeTable struct {
	hosts  map[string]upstream
	remote map[string]remotePathMap
	// rules is every app's compiled edge rules by edgeRulesKey, as the
	// reload that built hosts loaded them, for apps served without a route
	// here (the far asset catch, deferredDeliveryAllowed). Nil when unarmed.
	rules map[string]loadedRules
}

// table is the whole published snapshot; nil before the first Reload.
func (e *Edge) table() *routeTable {
	return e.upstreams.Load()
}

// pathRowCache is the route_paths rows Reload last read and the generation
// it read before them (registry.PathsGeneration). Only Reload touches it,
// under reloadMu.
//
// Reading 100,000 rows is most of a Reload at the cost budget's scale (spec
// §6), and the rows change far less often than routes do. While the
// generation is unchanged Reload reuses the rows; everything it makes from
// them (each host's paths, the remote map) is rebuilt on every Reload,
// because those also depend on the routes, aliases, regional rows and demo
// settings the same Reload reads.
type pathRowCache struct {
	gen  registry.PathsGen // the counter and the registry file's epoch
	rows []registry.RoutePath
	ok   bool // gen and rows are a pair this cache may reuse
	// reads counts the reads load made: the test seam that shows a reuse.
	reads int
}

// load answers the route_paths rows, from the cache while the generation
// equals the one read with them, else from read. The generation is read
// before the rows: a write between the two leaves newer rows under an older
// generation, which the next load reads again; the other order could keep
// older rows under a newer generation for good. A generation that cannot be
// read or trusted (a registry no read-write open has migrated, a missing
// trigger: registry.ErrPathsGenerationUnavailable) is never reused. The
// generation carries the registry file's epoch, so rows read from one file
// are never reused for another whose counter happens to match.
func (c *pathRowCache) load(generation func() (registry.PathsGen, error), read func() ([]registry.RoutePath, error)) ([]registry.RoutePath, error) {
	gen, genErr := generation()
	if genErr == nil && c.ok && gen == c.gen {
		return c.rows, nil
	}
	c.reads++
	rows, err := read()
	if err != nil {
		c.ok = false
		return nil, err
	}
	c.gen, c.rows, c.ok = gen, rows, genErr == nil
	return rows, nil
}

// attachPaths folds rows into the prefix maps of the hosts m already holds.
// Targets are recorded as hostnames, not resolved: every route is in m by
// now, but resolving would freeze a copy of the target's entry, and the
// target's own row may still be rewritten by the alias fold. A target this
// box does not serve stays in the map, so the host's own box can send that
// prefix on (spec §5.3, case 2). A row whose host is not in m is not
// attached: it is a host another box serves, and goes to the remote map
// (buildRemotePaths), built after every fold.
//
// A fleet forward host keeps its map here too (#1722, Paul 2026-12-06,
// lifting the fleet public routes spec's §4.4 non-goal): a prefix whose
// target is an ungated, same-account route served on this box selects it
// (pathMatch's same-box case, held to fleetFrontTarget), and every other
// path stays the forward row's, so the fleet edge routes inside it as
// before. A forward row is never a front across boxes (registry.PathFront),
// so nothing here reaches a third box. Its login POST is never read here
// (edge.go, loginPost): no target under it has a gate here, so every login
// goes down the tunnel whole. A link-placed forward row (ArmLink) has no map here: its contract
// sends every request home (linked deployments spec §6.2).
//
// The edge's own segment (domains.ReservedPathPrefix) is never folded, on
// any host (#1722, Paul 2026-12-06): the console refuses it at publish and
// the reconcile pass derives no row for it, and this holds the same rule
// for a row stored before either, which a box keeps until its next pass.
//
// Each host's map is new on every call: filterDemoRoutes deletes from it,
// and rows may be a cache another Reload reuses.
func attachPaths(m map[string]upstream, rows []registry.RoutePath) {
	for _, p := range rows {
		up, ok := m[p.Host]
		if !ok || (up.route.IsForward() && !fleetForwardEntry(up)) || p.Prefix == domains.ReservedPathPrefix {
			continue
		}
		if up.paths == nil {
			up.paths = make(map[string]string)
		}
		up.paths[p.Prefix] = p.Target
		m[p.Host] = up
	}
}

// attachAliasPaths gives an attached hostname whose claim publishes its own
// prefix map that map, in place of the one it inherited from its primary in
// the attached-hostname fold (#1722, Paul 2026-12-06: Tito's ti.to is one of
// thirteen names attached to one route, and its map must not spread to the
// other twelve). An attached hostname with no rows of its own keeps
// inheriting its primary's map, as before.
//
// Runs after the attached-hostname fold, so an entry m holds under an alias
// row's name is that alias's. A row counts only when it is the alias row's
// own claim: the same account and app as the alias row (both come from the
// one claim), never the reserved segment (attachPaths' rule). Everything
// downstream treats the entry as before: an alias never selects across boxes
// (isFrontRoute), and sameBoxTarget's same-box rules, fleet fronts included,
// still decide what a prefix may select.
func attachAliasPaths(m map[string]upstream, aliases []registry.RouteAlias, rows []registry.RoutePath) {
	own := make(map[string]registry.RouteAlias, len(aliases))
	for _, a := range aliases {
		own[a.Alias] = a
	}
	maps := map[string]map[string]string{}
	for _, p := range rows {
		a, ok := own[p.Host]
		if !ok || p.Account != a.Account || p.App != a.App || p.Prefix == domains.ReservedPathPrefix {
			continue
		}
		up, served := m[p.Host]
		if !served || !up.alias || up.platformAlias || up.route.Host == p.Host {
			continue
		}
		// The entry is the primary's as of THIS reload, and a stale alias
		// row can outlive a primary that changed hands: the map is the
		// alias's only while the primary it resolves to is still the alias
		// claim's own account and app (Task 7 review P1-1). And never under
		// a link-forwarded primary, whose contract sends every request home
		// (attachPaths' rule, review P1-2).
		if release.RouteAccount(up.route) != a.Account || up.route.App != a.App ||
			(up.route.IsForward() && !fleetForwardEntry(up)) {
			continue
		}
		if maps[p.Host] == nil {
			maps[p.Host] = map[string]string{}
		}
		maps[p.Host][p.Prefix] = p.Target
	}
	for host, pm := range maps {
		up := m[host]
		up.paths = pm
		m[host] = up
	}
}

// fleetForwardEntry reports whether up is an admitted fleet forward row,
// served through its fleet (ArmForward) or its live replicas (ArmReplica):
// the one kind of forward entry that keeps a path map here (#1722), so
// scaling a fleet app onto replicas keeps its map. A link-placed forward
// row (ArmLink) never does.
func fleetForwardEntry(up upstream) bool {
	return up.route.IsForward() && (up.tenancy.Arm == ArmForward || up.tenancy.Arm == ArmReplica)
}

// forwardHostsOf is the hosts of the forward rows in routes, ready or not.
func forwardHostsOf(routes []registry.Route) map[string]bool {
	out := map[string]bool{}
	for _, rt := range routes {
		if rt.IsForward() {
			out[rt.Host] = true
		}
	}
	return out
}

// foldedNames is every name m holds after the folds and before the filters
// (filterDemoRoutes, refusedHosts), and of those the names the regional fold
// put in m, serve or deny.
func foldedNames(m map[string]upstream) (all, regional map[string]bool) {
	all, regional = make(map[string]bool, len(m)), map[string]bool{}
	for host, up := range m {
		all[host] = true
		if up.regional != regionalNone {
			regional[host] = true
		}
	}
	return all, regional
}

// heldNames is the names this Reload holds out of its map on purpose, which
// no remote map may serve either: every host the fleet arm refused (held
// out through every fold, FleetVerdict.Refused), every route the demo rules
// refuse (demoRouteOK: the loop builds no entry for it), every demo
// identity (demoNames), and every name of folded that the filters then took
// out of m.
func (e *Edge) heldNames(routes []registry.Route, refused map[string]string, demoNames, folded map[string]bool, m map[string]upstream) map[string]bool {
	out := maps.Clone(demoNames)
	if out == nil {
		out = map[string]bool{}
	}
	for host := range refused {
		out[host] = true
	}
	for _, rt := range routes {
		if !e.demoRouteOK(rt.Host, rt) {
			out[rt.Host] = true
		}
	}
	for host := range folded {
		if _, kept := m[host]; !kept {
			out[host] = true
		}
	}
	return out
}

// buildRemotePaths is the remote map (spec §5.2): from rows, the prefix
// maps of the hosts m does not hold, with the same filters as the local
// fold. A row is skipped when its host is in m (it folded locally), is a
// forward host, is a regional name on this box (Review Focus 3: no
// cross-box selection for it), is held out of m on purpose (held:
// heldNames), or when its host or target is demo-reserved (filterDemoRoutes'
// rules), or its prefix is the edge's own segment (attachPaths). Only a
// claim's own host is keyed: the rows are keyed by it. An attached name's
// own rows are keyed by that name, but a name this box serves is skipped
// above (its map is attachAliasPaths'), and a name it does not serve is
// never a front across boxes (case 3 needs a front route); catch-alls
// have none.
//
// One host's rows come from one claim. A host whose rows name two owners is
// dropped, and logged, rather than routed for either.
func buildRemotePaths(m map[string]upstream, rows []registry.RoutePath, forwardHosts, regional, held map[string]bool, demoReserved func(string) bool) map[string]remotePathMap {
	out := map[string]remotePathMap{}
	split := map[string]bool{}
	for _, p := range rows {
		if _, served := m[p.Host]; served || forwardHosts[p.Host] || regional[p.Host] || held[p.Host] || split[p.Host] ||
			demoReserved(p.Host) || demoReserved(p.Target) || p.Prefix == domains.ReservedPathPrefix {
			continue
		}
		rm, ok := out[p.Host]
		if !ok {
			rm = remotePathMap{prefixes: map[string]string{}, account: p.Account, app: p.App}
			out[p.Host] = rm
		} else if rm.account != p.Account || rm.app != p.App {
			split[p.Host] = true
			delete(out, p.Host)
			log.Printf("edge: paths on %s are not routed from this box: its rows name two claims (%s/%s and %s/%s)",
				p.Host, rm.account, rm.app, p.Account, p.App)
			continue
		}
		rm.prefixes[p.Prefix] = p.Target
	}
	return out
}
