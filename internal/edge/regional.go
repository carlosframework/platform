package edge

// Regional custom-domain placements (#447, spec §1, §7.3): a regional name is
// never served from, or backhauled to, another region. The domains pass
// writes one regional_domains row per regional claim on every box, naming
// this box's bound target or none; Reload turns each row into a serve or a
// deny entry; and regionalGate, called straight after selectUpstream in
// ServeHTTP, refuses every hop and every deny before any arm that leaves the
// box (the exact-home backhaul, the far asset catch, the door's Owner dial
// and the miss arm's backhaul).

import (
	"fmt"
	"net/http"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// regionalMode marks an upstream entry built from a regional_domains row.
type regionalMode uint8

const (
	// regionalNone is every entry that did not come from a regional row.
	regionalNone regionalMode = iota
	// regionalServe is a row whose target is a route this box serves and
	// release.RegionalTarget holds for: a copy of the target's entry with
	// no path map.
	regionalServe
	// regionalDeny is every other row: a zero route and a nil proxy, which
	// regionalGate answers 503 before anything reads either.
	regionalDeny
)

// regionalObserve is a test hook: nil in production, an atomic load per call.
// Events: "backhaul" (backhaulTo, before dialling), "forward" (a region HA
// forward, forwardHA, before dialling), "asset-fill"
// (serveAssetFar, when the far catch takes a request, before any fill or
// forward), "home" and "exact-home" (Home and ExactHome returning a dial
// target).
var regionalObserve atomic.Pointer[func(event, host string)]

// observeRegional reports one event to the test hook, if one is set.
func observeRegional(event, host string) {
	if fn := regionalObserve.Load(); fn != nil {
		(*fn)(event, host)
	}
}

// regionalGate answers and returns true when the request must stop here.
// Not ok or not regional: false. A star match (!e.servesExactly(host)), not
// hopped and not a door call, for which e.homes.Load().ExactHome(host) names
// another box: false, so the exact-home arm serves that distinct exact name,
// which is never regional (§7.1). A hop: 503, serve or deny. Deny: 503.
// Serve: false, and the request goes on to the target's upstream.
//
// A door caller never takes the exact-home arm (ServeHTTP skips it for
// doors), so the star exemption does not apply to one: a door gets the same
// answer as a visitor whose request this box keeps.
//
// The 503 is staleHopRefusal's answer: Retry-After: 2 and a body that says
// nothing about where the name is served. The log is throttled per
// regionalKey, the row's host, so its keys are bounded by the regional rows.
func (e *Edge) regionalGate(w http.ResponseWriter, r *http.Request, host string, up upstream, ok, hopped bool) bool {
	if !ok || up.regional == regionalNone {
		return false
	}
	if !hopped && !e.servesExactly(host) {
		if _, isDoor := doorCallerFrom(r.Context()); !isDoor {
			if _, _, remote := e.homes.Load().ExactHome(host); remote {
				return false
			}
		}
	}
	if e.regionalHAIngress(w, r, host, up) {
		return true
	}
	if hopped && e.regionalHALocal(host, up) {
		return false
	}
	switch {
	case hopped:
		e.regionalRefuse(w, up, "a hop")
	case up.regional == regionalDeny:
		e.regionalRefuse(w, up, "no bound target on this box")
	default:
		return false
	}
	return true
}

// regionalRefuse writes the gate's 503 and logs it, throttled per row.
func (e *Edge) regionalRefuse(w http.ResponseWriter, up upstream, why string) {
	Unavailable(w, "regional-not-served", "not served here", 2)
	e.logThrottled("regional "+up.regionalKey, fmt.Sprintf(
		"regional name %s refused (%s): it is served only from its own region's instance on its own box", up.regionalKey, why))
}

// foldRegional applies the regional_domains rows to m, the map Reload is
// building, after the alias fold. routes is the slice the same Reload built
// m from, so each target is judged against the routes being served now.
//
// For each row (spec §7.3, ruling 5b):
//  1. m[row.Host] is a real route (present, not an alias, or a minted static
//     row folded onto its owner, upstream.staticApex, #1760): a deny entry,
//     and a throttled log naming the host. The route's registry row is untouched;
//     only its key in the map is taken, for the apex and the star alike.
//  2. Otherwise a serve entry only if the row names a target, that target is
//     a route in routes for which release.RegionalTarget holds, and its own
//     entry in m is a plain route (not an alias, a platform alias or a
//     tunnelled host). The serve entry is a copy of the target's entry with
//     no path map.
//  3. Anything else: a deny entry.
//
// The entry replaces whatever m held at the key, alias or route.
func (e *Edge) foldRegional(m map[string]upstream, routes []registry.Route, rows []registry.RegionalDomain) {
	if len(rows) == 0 {
		return
	}
	byHost := make(map[string]registry.Route, len(routes))
	for _, rt := range routes {
		byHost[rt.Host] = rt
	}
	for _, row := range rows {
		deny := upstream{alias: true, regional: regionalDeny, regionalKey: row.Host, regionalClaim: row}
		if cur, present := m[row.Host]; present && (!cur.alias || cur.platformAlias && cur.staticApex) {
			deny.regionalConflict = true
			e.logThrottled("regional-over-route "+row.Host, fmt.Sprintf(
				"route %s is not served: a regional domain holds that name, so it answers 503 on this box (the route's row is left as it is)", row.Host))
			m[row.Host] = deny
			continue
		}
		if row.Target == "" {
			m[row.Host] = deny
			continue
		}
		rt, found := byHost[row.Target]
		if !found || !release.RegionalTarget(rt, row.Account, row.App, row.Region) {
			m[row.Host] = deny
			continue
		}
		tu, present := m[row.Target]
		if !present || tu.alias || tu.platformAlias || tu.viaTunnel {
			m[row.Host] = deny
			continue
		}
		tu.paths = nil
		tu.alias, tu.platformAlias = true, false
		tu.regional, tu.regionalKey = regionalServe, row.Host
		tu.regionalClaim = row
		m[row.Host] = tu
	}
}

// The existing regional claim selects only this region's primary. The
// projection carries no local upstream; a receiver still needs its own row.
func (e *Edge) regionalHAIngress(w http.ResponseWriter, r *http.Request, host string, up upstream) bool {
	if up.regionalConflict {
		return false
	}
	rt, known := e.ingressRoute(up.regionalKey)
	if (!known || rt.Host == "" || !rt.HA) && e.regionalHALocal(host, up) {
		return false
	}
	if !known {
		return false
	}
	c := up.regionalClaim
	if rt.Host == "" || !rt.HA || rt.Host == host || rt.Account != c.Account || rt.App != c.App || rt.Region != c.Region {
		HAUnavailableResponse(w, r)
		return true
	}
	if e.admissionRefuses(w, r, rt, ArmNone) {
		return true
	}
	if blocked := e.haIngressBlocked.Load(); blocked != nil && ((*blocked)[host] || (*blocked)[rt.Host]) {
		HAUnavailableResponse(w, r)
		return true
	}
	if e.regionalHALocal(host, up) {
		return false
	}
	return e.frontForwardHAIngress(w, r, host, rt)
}

func (e *Edge) regionalHALocal(host string, up upstream) bool {
	if up.regionalConflict || up.regional != regionalServe || !up.route.HA || !e.localPoolEligible(up.route) {
		return false
	}
	rt, ok := e.ingressRoute(up.regionalKey)
	if !ok || rt.Host == "" || !rt.HA {
		return true
	}
	return rt.Host != host && rt.Host == up.route.Host && rt.Account == up.route.Account && rt.App == up.route.App && rt.Region == up.route.Region && rt.Incarnation == up.route.Incarnation && rt.ServingSeq == up.route.ServingSeq && rt.Pool == up.route.Pool && e.localPoolEligible(rt)
}
