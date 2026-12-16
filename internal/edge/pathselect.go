package edge

// Path routes across boxes (#186, spec §5.3): the one selection entry point.
// selectUpstream is the only function that chooses a request's upstream
// (TestSelectUpstreamIsTheOnlySite). It runs, in order:
//
//   - the link pin, when there is one: the pinned entry or nothing;
//   - case 1, pathMatch: the host and its prefix map on this box, today's
//     answer with one tenancy guard on the target;
//   - cases 2 and 3, selectAcross: a prefix whose target route is on another
//     box (the front here), and a front this box does not serve whose prefix
//     names a target here or elsewhere.
//
// Two eligibility rules, never mixed. Same-box (case 1) keeps every route
// kind and platform-alias targets, refusing only an attached alias or a
// target in another account. Across boxes (cases 2 and 3) the front must be
// a route's own exact name satisfying registry.PathFront and the target a
// route satisfying registry.PathTarget, both judged against the home map's
// exact rows, and every account must be the claim's.

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// frontMark names the front route a case 3 target was checked against: a
// front this box does not serve, as the home map's exact row published it.
// Set on the selected upstream only then (upstream.front).
type frontMark struct {
	Host, Account, App string
	Stamp              int64
	Incarnation        uint64
}

// remoteTarget is a selection that belongs to a route on another box.
type remoteTarget struct {
	Target string        // the target route's host
	Route  pathRouteInfo // its published row: Dial, Box, Owner
}

// requestSelection is everything a request's dispatch reads from selection.
type requestSelection struct {
	Up     upstream // dispatch this through the normal stages when OK
	OK     bool
	Remote *remoteTarget // non-nil: hop to the target instead; Up/OK then hold nothing
	Prefix string        // the matched prefix, whenever one matched
	Target string        // the matched target host, whenever one matched
	// FrontAccount: set only when the front passed the front-route test
	// (isFrontRoute for case 1 and case 2, the home map's row in
	// selectForUnservedFront for case 3) and Prefix is that front's match:
	// the prefix map's account. Empty for every front that may never send
	// a prefix across (an alias, a platform alias, a regional name, a
	// catch-all, a non-PathFront route), except an exact fleet forward
	// front's case 1 selection (isFleetForwardFront, #1722: it never
	// selects across boxes, but its target's HA checks apply, so the
	// target's identity is used), and for a door call's cases 2 and 3
	// (a door call never selects across boxes). Kept on a verified hop's
	// fallback. The login refusal and the HA identity (haRouteName) read it.
	FrontAccount string
	// LocalTarget: Up is the matched target's own entry, served here (case 1
	// or case 3). The ONLY signal downstream consumers (HA identity, login)
	// use for "a target was selected"; never compare Target with Up.route.Host,
	// which differ for a platform-alias target.
	LocalTarget bool
	// Front/FrontOK: the request Host's own entry on this box as pathMatch's
	// host lookup found it (exactly, or through an attached alias or a
	// catch-all), before any prefix selected. The ownership check judges the
	// NAME by it (nameOwnerVerdict), never by a selected target's entry,
	// which drops the front's alias class. FrontOK is false when the Host is
	// not served here (case 3's front).
	Front   upstream
	FrontOK bool

	// sameBoxUp/sameBoxOK are pathMatch's own up/ok on the same snapshot:
	// the front's entry (or a same-box target), or nothing when the front is
	// not served here. sameBox reads them.
	sameBoxUp upstream
	sameBoxOK bool
}

// sameBox is the selection for a caller that never dispatches across boxes:
// Up/OK, except that a Remote selection or a case 3 target (a front this box
// does not serve, Up.front set) answers the front's own entry as before
// path routes crossed boxes: its route when served here, else nothing.
func (s requestSelection) sameBox() (upstream, bool) {
	if s.Remote != nil || s.Up.front != nil {
		return s.sameBoxUp, s.sameBoxOK
	}
	return s.Up, s.OK
}

// haRouteName is the name whose route every region HA decision for this
// request is judged under (spec §5.7; routeHAIngress): the selected target's
// route host when a front route's prefix selected a local target (case 1 or
// case 3, FrontAccount set; a platform-alias target was resolved to its
// instance's own entry by selectedEntry), else host, the request's own name,
// exactly as before path routes crossed boxes. A front that is not a front
// route (a catch-all, an attached alias inheriting a prefix map) keeps
// host: ServeHTTP runs HA dispatch before the ownership block, so judging
// it under the target would let the target's HA answer (a refusal, a front
// forward) for another account's exact name that the ownership block sends
// to its own box (whole-branch review R1 P1-2). A Remote selection never
// reaches HA dispatch here (servePathRemote answers it first).
func (s requestSelection) haRouteName(host string) string {
	if s.LocalTarget && s.FrontAccount != "" {
		return s.Up.route.Host
	}
	return host
}

// selectUpstream is THE selection: pinned branch first and unchanged; then
// pathMatch on the local map; then selectAcross for cases 2 and 3. The
// arrived-hop rule is settled here: on a verified hop a remote answer never
// leaves Remote set; it becomes the front's own entry when this box serves the
// front (spec §5.4), else OK=false (the caller's existing stale-hop refusal).
//
// With a link pin, host and urlPath are not read: the answer is the pinned
// upstream (pinnedUpstream) or nothing, with no prefix and no remote.
func (e *Edge) selectUpstream(r *http.Request, host, urlPath string) requestSelection {
	ctx := r.Context()
	if want, pinned := linkPinFrom(ctx); pinned {
		up, ok := e.pinnedUpstream(want)
		if !ok {
			return requestSelection{}
		}
		return requestSelection{Up: *up, OK: true, Front: *up, FrontOK: true, sameBoxUp: *up, sameBoxOK: true}
	}
	t := e.table()
	if t == nil {
		return requestSelection{}
	}
	up, ok, prefix, target, local, front := e.pathMatch(t.hosts, host, urlPath)
	// shadowed: host is served here only through a catch-all, while a
	// claim's remote map names it exactly. A front is matched exactly, never
	// through a wildcard key (spec §5.3), so the front is not served here
	// and case 3 runs for it ahead of the catch-all's own answer, which
	// stays the answer whenever case 3 selects nothing.
	_, exact := t.hosts[host]
	_, mapped := t.remote[host]
	shadowed := ok && !exact && mapped
	if local && !shadowed {
		sel := requestSelection{Up: up, OK: true, Prefix: prefix, Target: target, LocalTarget: true, Front: front, FrontOK: true, sameBoxUp: up, sameBoxOK: true}
		if isFrontRoute(t, host, front) || isFleetForwardFront(t, host, front) {
			sel.FrontAccount = release.RouteAccount(front.route)
		}
		return sel
	}
	_, door := doorCallerFrom(ctx)
	sel := e.selectAcross(t, host, urlPath, pathHit{up: up, ok: ok, prefix: prefix, target: target, local: local, shadowed: shadowed}, door, hopDoorFrom(ctx))
	sel.sameBoxUp, sel.sameBoxOK = up, ok
	sel.Front, sel.FrontOK = front, ok
	if sel.Remote != nil && hopVerified(ctx) {
		// One hop, ever: the front's own entry when served here (pathMatch
		// answered it), else nothing. A catch-all is not the front: a
		// shadowed front's hop is refused like an unserved one.
		sel.Remote = nil
		sel.Up, sel.OK = up, ok && !shadowed
		if shadowed {
			sel.Up = upstream{}
		}
	}
	return sel
}

// pathHit is pathMatch's answer on the local map, as selectAcross reads it.
// shadowed: host resolved only through a catch-all and has a remote map
// (selectUpstream).
type pathHit struct {
	up              upstream
	ok              bool
	prefix, target  string
	local, shadowed bool
}

// matchPrefix is the 09-02 matcher: cleaned first segment, then raw; cleaned wins.
//
// BOTH FORMS, cleaned first. The prefix map is consulted for the
// path.Clean'd first segment and then, if that missed and the two differ,
// for the raw one. When both name a prefix, the cleaned one wins.
//
// Neither form alone is safe, and they fail in OPPOSITE directions. The
// invariant being protected is one-way: during a reversible dual-run
// migration, the app an account was flipped AWAY from must never answer
// for that account. Serving a not-yet-flipped account from the NEW app is
// the benign direction — at worst a 404 while the migration runs.
//
//   - RAW alone misses "//paulca/foo". Rails and most other backends
//     collapse that to "/paulca/foo" and serve it, so the request falls
//     through to the legacy app, which then answers for a flipped
//     account. One character, silent.
//   - CLEANED alone misses "/paulca/../bob", which resolves to "bob". A
//     backend that does NOT collapse ".." — or that routes on the first
//     segment with a glob like "/:account/*rest" — then serves paulca's
//     page from the legacy app. The same bypass, reached the other way.
//
// Taking a hit from either form closes both: "//paulca/foo" hits on the
// cleaned form, "/paulca/../bob" hits on the raw one, and a flipped
// account reaches its new app whatever the backend does with the odd
// shape. The cost is that "/paulca/../bob" reaches the NEW app carrying
// "/paulca/../bob", which a normalising target resolves to "/bob" and
// 404s — an account it was not given. Benign direction, and deliberate.
//
// Residue, measured rather than assumed. None of it crosses the
// invariant above, and it is written down so nobody has to re-derive it:
//
//   - "/%2e%2e/bob": r.URL.Path is already percent-DECODED, so this
//     cleans to "/bob" and matches "bob". The upstream receives the raw
//     "/%2e%2e/bob" and will most likely 404 it. Harmless.
//   - "/paulca%2ffoo": decodes to "/paulca/foo", so both forms match
//     "paulca" and the request reaches paulca's new app — while a strict
//     backend treats the upstream path as the SINGLE segment
//     "paulca/foo". A mis-flip toward the NEW app: the safe direction.
//   - A prefix literally named "." or ".." cannot exist: validPathPrefix
//     (internal/domains/claims.go) refuses both, so the raw form of
//     "/../bob" ("..") can never match anything.
//
// Do not collapse this back to a single form. Whichever one you keep,
// you reopen the bypass the other one closes.
//
// The scope of the guarantee, stated so it is not over-read: the two
// forms model percent-decoding and dot-segment removal, and the
// invariant holds across every combination of a backend doing or not
// doing those two. It is NOT a claim that no normalisation exists. A
// backend that folds case ("/PAULCA/foo"), strips servlet-style path
// parameters ("/paulca;jsessionid=x/foo"), accepts backslash
// separators, strips trailing dots, or double-decodes could resolve a
// path neither form matches into a flipped account's subtree. Rails
// does none of these — Rack keeps ";" in PATH_INFO and routing is
// case-sensitive — so Tito is not exposed, but a future consumer with
// different normalisation would need this reasoning redone rather than
// inherited.
//
// No guard is needed for the empty segment ("/", "//", ""): validPathPrefix
// refuses an empty prefix, so no row can be keyed on one and both lookups
// below simply miss, falling through to the host's own route.
//
// One implementation, shared by the local map (pathMatch) and the remote
// map (selectAcross, case 3), so the box a request arrives on selects as the
// front's home box does.
func matchPrefix(prefixes map[string]string, urlPath string) (prefix, target string, ok bool) {
	seg := firstSegmentClean(urlPath)
	if target, ok := prefixes[seg]; ok {
		return seg, target, true
	}
	if raw := firstSegment(urlPath); raw != seg {
		if target, ok := prefixes[raw]; ok {
			return raw, target, true
		}
	}
	return "", "", false
}

// pathMatch is the pre-#186 lookupUpstreamPath over one map, plus case 1's
// guard, reporting what it matched: up/ok are exactly what that lookup returned
// (the target's entry on a valid local hit, else the front's), prefix/target
// are set whenever a prefix matched, local says the TARGET's entry was answered
// (true for a platform-alias target too, whose route.Host is its instance's),
// and front is the host's own entry, whatever the prefix selected.
// A method: the host half is e.lookupDemoAware, exactly as today, so demo
// namespace rules hold (demo_test.go's reserved-apex witness stays green).
//
// The hostname resolves exactly as lookupUpstream does, then — only for a
// hostname carrying a prefix map — the first path segment. Both lookups read
// m, ONE snapshot: a reload landing between them cannot resolve a prefix
// against a different table than the host came from.
//
// Every miss falls through to the hostname's own route rather than failing:
// an unlisted prefix, a target not on this box, a refused target, a request
// for "/". A prefix map is a migration in progress, and the un-migrated
// answer is always the safe one.
//
// ATTRIBUTION: a path hit returns the TARGET's upstream entry wholesale, so
// everything downstream that reads up.route reads the target's row, not the
// requested hostname's. Four consequences, named here because this is where a
// reader will look for them:
//
//  1. Usage metering bills the TARGET's route, account and app (the
//     UsageMeter wrap in ServeHTTP keys on up.route.Host). Correct: the
//     target's backend did the work and burned the bytes. Pinned by
//     TestPathRoutedRequestMetersAgainstTheTarget — a later "fix" that
//     attributes to the requested hostname would double-count nothing and
//     bill the wrong app.
//  2. The X-Carlos-Version response header reports the TARGET's release.
//     Correct: it names the code that produced the response.
//  3. Purge tenancy is the TARGET's app and account (purgeModifier is built
//     from up.route), while the response CACHE keys on the REQUESTED host.
//     Those two disagree, and closing that is what the path-routing branch
//     in purgeHostInTenancy exists for — see below.
//  4. Activator keying and hibernation are the TARGET's (up.hibernating and
//     up.route come from the same entry), so a request for a flipped prefix
//     wakes the target instance, not the requested hostname's. Correct: the
//     target is the process that has to be awake to answer.
//
// How (3) is closed, and what an app must do. The cache keys on the requested
// host (CacheKey{Host: host} in ServeHTTP) while purgeModifier is built from
// the target's route, so a path-routed app emitting a bare Carlos-Purge still
// purges under go.tito.io while its entry is stored under ti.to, and drops
// nothing. The fix is the documented escape hatch: name the hostname the
// request arrived on, Carlos-Purge-Host: ti.to. The override check used to
// refuse that — it required the override to name a host in the SAME app, and
// path routing exists precisely to cross an app boundary — and now allows it
// when a prefix on the named host selects this route. Account is still
// required. Aliases never hit any of this: an alias key maps to the primary's
// own route, so the app comparison passes trivially.
//
// So an app can emit Carlos-Purge-Host set to the Host header it received,
// unconditionally, from shared code. The inbound Host is preserved end to end,
// so on an ordinary request that equals rt.Host and takes resolvePurgeHosts'
// own-host branch; on a path-routed one it names the front hostname and takes
// the path-routing branch. Nothing in the app has to know which it is.
func (e *Edge) pathMatch(m map[string]upstream, host, urlPath string) (up upstream, ok bool, prefix, target string, local bool, front upstream) {
	up, ok = e.lookupDemoAware(m, host)
	front = up
	// A regional entry (#447) never selects by path: regionalGate decides
	// on the request's Host, before any path is selected.
	if !ok || up.paths == nil || up.regional != regionalNone {
		return up, ok, "", "", false, front
	}
	prefix, target, hit := matchPrefix(up.paths, urlPath)
	if !hit {
		return up, true, "", "", false, front
	}
	tu, local := sameBoxTarget(m, up, target)
	if !local {
		return up, true, prefix, target, false, front
	}
	// ONE HOP, deliberately: if tu itself carries a prefix map, it is NOT
	// re-resolved against this request's path. A prefix selects a route, and
	// the selected route's own map belongs to ITS hostname's traffic, not to
	// this one's. Do not add recursion here — chaining buys nothing the
	// publisher cannot express by pointing the prefix at the final target
	// directly, and it would introduce a cycle to detect.
	return tu, true, prefix, target, true, front
}

// sameBoxTarget is the same-box selection rule (case 1): the entry front's
// prefix naming target selects on m, and whether it selects one. It is the
// ONE rule dispatch (pathMatch) and cross-app purge authority (pathRoutesTo)
// share (#1722, Paul 2026-12-06), so an app can purge pages under front's
// hostname exactly when a prefix sends that hostname's traffic to it.
//
// m[target], not lookupIn(m, target): the TARGET is resolved exactly,
// while the front's own lookup also accepts a one-label wildcard key. Every
// box derives the rows of every path-routed host (#186), so a target is
// any hostname a claim named in its own account: a route on this box, a
// route on another box (case 2, selectAcross), or nothing at all. A
// target missing from m is not local. A target reachable ONLY through
// "*.parent" misses here too, and is never a target route on another box
// either (exactPathRoute is exact): the safe direction, deliberately.
//
// The guard, the one tenancy check case 1 adds to the 09-02 answer: never
// an attached alias (whoever's route it names; a platform alias is
// resolved to its instance's own entry, selectedEntry), and never a route
// in another account than the front's. Every route kind stays eligible,
// unlike across boxes, except under a fleet forward front, which selects
// only fleetFrontTarget.
func sameBoxTarget(m map[string]upstream, front upstream, target string) (upstream, bool) {
	tu, found := m[target]
	if found {
		tu, found = selectedEntry(m, tu)
	}
	if !found || tu.alias || release.RouteAccount(tu.route) != release.RouteAccount(front.route) {
		return upstream{}, false
	}
	if fleetForwardEntry(front) && !fleetFrontTarget(tu) {
		return upstream{}, false
	}
	return tu, true
}

// selectedEntry is the entry a target selected on m is dispatched under
// (#186 fix round 1, Paul: a platform-alias target IS its instance, decided
// once, here, on every box): tu itself, or, when tu is a platform alias
// (an alias entry carrying its instance's route), the instance's own entry
// m[tu.route.Host]. That entry must be the same instance and must not itself
// be an alias; otherwise ok is false and the target is refused, as any
// ineligible target is. So no selected Up carries platformAlias, and every
// identity read downstream (region HA above all: routeHAIngress's claim
// class and exemptions) sees the instance exactly as a request naming it
// would. Each case still applies its own eligibility to the result.
func selectedEntry(m map[string]upstream, tu upstream) (upstream, bool) {
	if !tu.platformAlias {
		return tu, true
	}
	inst, ok := m[tu.route.Host]
	if !ok || inst.alias || inst.platformAlias || inst.route.Host != tu.route.Host || !sameInstance(inst.route, tu.route) {
		return upstream{}, false
	}
	return inst, true
}

// selectAcross runs cases 2 and 3 over one table; called only by selectUpstream.
// h is pathMatch's answer for host on t.hosts, which did not select a local
// target unless h.shadowed (a catch-all's answer for a host with a remote
// map). door: a door caller, which never selects across boxes. doorHop: a
// door-marked hop, which never takes a remote-map answer (case 3).
//
// Every answer that is not a cross-box selection is pathMatch's own (the
// front's entry, a shadowing catch-all's answer, or nothing when the front
// is not served here): today's answer.
func (e *Edge) selectAcross(t *routeTable, host, urlPath string, h pathHit, door, doorHop bool) requestSelection {
	stay := requestSelection{Up: h.up, OK: h.ok, Prefix: h.prefix, Target: h.target, LocalTarget: h.local}
	if door {
		return stay
	}
	if h.ok && !h.shadowed {
		if h.prefix == "" {
			return stay
		}
		if _, here := t.hosts[h.target]; here {
			// A local target pathMatch refused: same-box rules decided it.
			return stay
		}
		if fleetForwardEntry(h.up) {
			// A fleet forward host's prefix naming a route not on this
			// box (#1722): the fleet edge holds the app's own map and
			// routes it there, so this is not a refusal worth a log line.
			// A forward row is never a front across boxes (PathFront).
			return stay
		}
		return e.selectFromServedFront(t, host, h.up, h.prefix, h.target, stay)
	}
	if doorHop {
		return stay
	}
	rm, ok := t.remote[host]
	if !ok {
		return stay
	}
	return e.selectForUnservedFront(t, host, urlPath, rm, stay)
}

// selectFromServedFront is case 2: the front is served here and its prefix
// names a target this box does not hold. Remote only when the front is a
// route's own exact name satisfying PathFront and the home map's exact row
// for the target satisfies PathTarget in the front route's account.
func (e *Edge) selectFromServedFront(t *routeTable, host string, front upstream, prefix, target string, stay requestSelection) requestSelection {
	if !isFrontRoute(t, host, front) {
		e.pathSkip(servedName(t, host), fmt.Sprintf("prefix %q names %s, which is not on this box, and only a route's own exact name (an instance or static route) sends a prefix to another box; the host's own route answers",
			prefix, target))
		return stay
	}
	account := release.RouteAccount(front.route)
	stay.FrontAccount = account
	info, ok := e.homes.Load().exactPathRoute(target)
	switch {
	case !ok || !info.Target:
		e.pathSkip(host, fmt.Sprintf("prefix %q names %s, which is not a ready instance or static route on any box; the host's own route answers", prefix, target))
		return stay
	case info.Account != account:
		e.pathSkip(host, fmt.Sprintf("prefix %q names %s, a route of account %s, not %s; the host's own route answers", prefix, target, info.Account, account))
		return stay
	}
	return requestSelection{Remote: &remoteTarget{Target: target, Route: info}, Prefix: prefix, Target: target, FrontAccount: account}
}

// isFrontRoute is the front-route test on a box that serves host (spec
// §5.3), for cases 1 and 2: front, pathMatch's entry for host, is host's own
// exact entry (never a catch-all, an alias, a platform alias or a regional
// entry) and its route satisfies registry.PathFront.
func isFrontRoute(t *routeTable, host string, front upstream) bool {
	_, exact := t.hosts[host]
	return exact && !front.alias && !front.platformAlias && front.regional == regionalNone &&
		front.route.Host == host && registry.PathFront(front.route)
}

// isFleetForwardFront is isFrontRoute's shape for an exact, admitted fleet
// forward row (#1722): its prefix selects only hub-local targets (case 1),
// and the selected target's region HA checks apply (haRouteName), as they
// would to a direct request for it. Never a front across boxes.
func isFleetForwardFront(t *routeTable, host string, front upstream) bool {
	_, exact := t.hosts[host]
	return exact && !front.alias && !front.platformAlias && front.regional == regionalNone &&
		front.route.Host == host && fleetForwardEntry(front)
}

// fleetFrontTarget is whether tu may be selected by a fleet forward front's
// prefix (#1722, Paul 2026-12-06): a route served on this box itself (never
// another forward row, a link or anything else that leaves over a reverse
// channel, which would carry the hostname down another fleet's tunnel), and
// one with no gate of either kind (Route.Gated: a password or a sign-in
// gate). A gated target stays the fleet's, so the hub never puts up a login
// form or issues a gate cookie or pass for a fleet hostname: every login on
// one goes down the tunnel whole, as before #1722.
func fleetFrontTarget(tu upstream) bool {
	return !tu.viaTunnel && !tu.route.IsForward() && !tu.route.Gated()
}

// selectForUnservedFront is case 3: this box does not serve host exactly
// (nothing, or only a catch-all, answers it here), and holds its remote map.
// The home map's exact row for host must be a front route of the map's own
// account and app; otherwise the map is ignored. A prefix miss, and every
// refusal, answer stay: nothing (the backhaul to the host's home, as today),
// or a shadowing catch-all's own answer, which the ownership block then
// judges as today.
func (e *Edge) selectForUnservedFront(t *routeTable, host, urlPath string, rm remotePathMap, stay requestSelection) requestSelection {
	homes := e.homes.Load()
	fi, ok := homes.exactPathRoute(host)
	if !ok || !fi.Front || fi.Account != rm.account || fi.App != rm.app {
		e.pathSkip(host, fmt.Sprintf("no box publishes it as a front route of %s/%s, so its prefixes are not routed from this box", rm.account, rm.app))
		return stay
	}
	prefix, target, hit := matchPrefix(rm.prefixes, urlPath)
	if !hit {
		return stay
	}
	if !stay.OK {
		// A shadowing catch-all's answer (stay.OK) is kept whole on a
		// refusal; an unserved front's refusal reports what matched.
		stay.Prefix, stay.Target, stay.FrontAccount = prefix, target, rm.account
	}
	if _, here := t.hosts[target]; here {
		tu, ok := unservedFrontTarget(t.hosts, target, rm.account)
		if !ok {
			e.pathSkip(host, fmt.Sprintf("prefix %q names %s, which this box serves but not as a ready instance or static route of account %s; sent to the host's home", prefix, target, rm.account))
			return stay
		}
		tu.front = &frontMark{Host: host, Account: fi.Account, App: fi.App, Stamp: fi.Stamp, Incarnation: fi.Incarnation}
		return requestSelection{Up: tu, OK: true, Prefix: prefix, Target: target, LocalTarget: true, FrontAccount: rm.account}
	}
	info, ok := homes.exactPathRoute(target)
	if !ok || !info.Target || info.Account != rm.account {
		e.pathSkip(host, fmt.Sprintf("prefix %q names %s, which is not a ready instance or static route of account %s on any box; sent to the host's home", prefix, target, rm.account))
		return stay
	}
	return requestSelection{Remote: &remoteTarget{Target: target, Route: info}, Prefix: prefix, Target: target, FrontAccount: rm.account}
}

// unservedFrontTarget is the entry case 3 dispatches a prefix of an unserved
// front to when its target is served here: the target's own entry, or for a
// platform-alias target its instance's (selectedEntry), so the box holding
// I's lease re-selects I for a hop another box sent under I (spec §5.7.3).
// ok only for a route of account satisfying registry.PathTarget that is not
// an attached alias or a regional entry.
func unservedFrontTarget(hosts map[string]upstream, target, account string) (upstream, bool) {
	tu, here := hosts[target]
	if !here {
		return upstream{}, false
	}
	named := !tu.platformAlias
	tu, ok := selectedEntry(hosts, tu)
	if !ok || tu.alias || tu.regional != regionalNone || (named && tu.route.Host != target) ||
		!registry.PathTarget(tu.route) || release.RouteAccount(tu.route) != account {
		return upstream{}, false
	}
	return tu, true
}

// servedName is the key t.hosts answered host under: host itself, or its
// one-label catch-all. A log key, so it is never the request's own spelling
// of a name only a catch-all serves (logThrottled: never key from remote
// input).
func servedName(t *routeTable, host string) string {
	if _, exact := t.hosts[host]; exact {
		return host
	}
	if i := strings.IndexByte(host, '.'); i > 0 {
		return "*" + host[i:]
	}
	return host
}

// pathSkip logs a cross-box refusal once per name, throttled (spec §5.6):
// the "it still falls through" reasons an operator can act on. name is a
// key of this box's tables, never a request's spelling.
func (e *Edge) pathSkip(name, reason string) {
	e.logThrottled("path-skip "+name, "paths on "+name+": "+reason)
}
