package edge

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/pageindex"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The home box's page cache at the LRU point (edge page cache design §5,
// §6.2; plan 1 Task 7). ServeHTTP asks servePage after the plan throttle and
// before the LRU: an eligible, readable request is answered from the page
// index when it holds a page rendered from the route's current inputs. Every
// other request goes on to the app as before, and a storable one has its
// marked response recorded into the index (pagerecord.go).
//
// Three rules hold whatever else happens:
//   - a page is stored only from a GET with no Cookie and no Authorization,
//     and served only to a request whose every cookie the page ignores;
//   - a page is served only while the route's current inputs (build and
//     config) are the ones it was rendered from, and stored only when the
//     answering process was started from those inputs, at the start and at
//     the end of the response;
//   - an opted-in instance never uses the LRU (ServeHTTP's cacheable).

// EnablePageCache arms the page cache over x, the page index over this box's
// asset store, and puts x.Sweep on the asset sweep's tick (assetSweepLoop).
// Pages are eligible only while the asset cache is armed too: its policy
// answers which paths the serving build declares as assets. nil disarms:
// no page is served or stored, and the diagnostics still run.
//
// Arming registers applyPageRoutes to run after every Reload, and reloads
// once, as EnableStatic does, so a mark x loaded for an instance that left
// the box while the edge was down is cleared now rather than at the next
// route change (which might be that instance's return). A failed reload is
// logged; the next one applies the rule. Reload takes reloadMu, so never
// call this from a reload hook.
func (e *Edge) EnablePageCache(x *pageindex.Index) {
	e.PublishPageIndex(x)
	if x != nil {
		e.ReloadAfterPageArm()
	}
}

// PublishPageIndex is EnablePageCache's in-memory half: it stores x,
// registers the reload hook and ends the opening state
// (SetPageCacheOpening), in that order, so no request sees neither the
// index nor the opening state. No I/O: the agent runs it under
// ArmUnlessStopping, then ReloadAfterPageArm outside it.
func (e *Edge) PublishPageIndex(x *pageindex.Index) {
	e.pages.Store(x)
	e.pageHookOnce.Do(func() { e.OnReload(e.applyPageRoutes) })
	e.pageOpening.Store(false)
}

// ReloadAfterPageArm is EnablePageCache's reload: a failure is logged and
// the next reload applies the routes.
func (e *Edge) ReloadAfterPageArm() {
	if err := e.Reload(); err != nil {
		e.logThrottled("page-arm", fmt.Sprintf("page cache: the reload on arming failed, the next reload applies the routes: %v", err))
	}
}

// applyPageRoutes brings every scope the page index holds into line with
// the rows the last Reload read (pageRoutes, before any filtering), under
// reloadMu (design P1-5, R3-3):
//   - the instance has left the box: no row has its host, or the row now
//     names another account or app. Its pages are reset and its opt-in mark
//     cleared;
//   - the page switch is off (PagesOff): the same;
//   - the row is there but is not one the page cache serves, for any other
//     reason (HA, a forward row, a gate, an import gate, a sidecar, a status
//     that is not ready, or a live entry that is served over a tunnel, has
//     path rows or is missing): its pages are reset and the mark stays, so
//     the LRU stays off for the instance. Absence from the live table alone
//     is this case, never a departure. The test is pageServedHere over the
//     table this reload published, the one a request's eligibility asks
//     too, so the pages of an instance another box served for a while (a
//     tunnel move and back, with unchanged inputs) never come back.
//
// A release or a config change is not handled here: a page is served and
// stored only from the route's current inputs (servePage, stillCurrent).
//
// When nothing changed it does no I/O: an eligible row is left alone, a
// reset of a scope with no pages touches only memory, and a mark is cleared
// only while the index still holds it. A departure's reset and mark clear
// are one step (ResetAndClearOptIn), so a recording that passed
// stillCurrent before the reload cannot write the mark back after it, and
// it retires the scope, so the index keeps no state for departed
// instances. A mark that cannot be removed is logged and stays, so the next
// reload tries again; the reload goes on. Every reload also drops the
// inputs state of hosts with no row (Cache.RetainInputs).
func (e *Edge) applyPageRoutes() {
	if !e.pageRoutesRead {
		return
	}
	rows := make(map[string]registry.Route, len(e.pageRoutes))
	for _, rt := range e.pageRoutes {
		rows[rt.Host] = rt
	}
	// The inputs state of a host with no row goes with it, so it is bounded
	// by the instances on the box (Cache.RetainInputs).
	e.cache.RetainInputs(func(h string) bool { _, ok := rows[h]; return ok })
	x := e.pages.Load()
	if x == nil {
		return
	}
	scopes := x.Scopes()
	if len(scopes) == 0 {
		return
	}
	m := e.current()
	for _, s := range scopes {
		rt, ok := rows[s.Instance]
		switch {
		case !ok || routeScope(rt) != s || rt.PagesOff:
			// One step against an in-flight recording's mark
			// (MarkOptInFor), and no I/O once the mark is gone.
			if err := x.ResetAndClearOptIn(s); err != nil {
				e.logThrottled("page-unmark "+s.Instance, fmt.Sprintf(
					"page cache: could not clear the opt-in of %s (account %s, app %s), retrying at the next reload: %v", s.Instance, s.Account, s.App, err))
			}
		case !pageServedHere(m, rt):
			x.Reset(s)
		}
	}
}

// pageScopeOf is the scope up's pages live in: the route's account (as the
// asset cache names it), its app, and its primary hostname. An alias of the
// route shares the scope; the key keeps the hostname asked for.
func pageScopeOf(up upstream) pageindex.Scope {
	return pageindex.Scope{Account: release.RouteAccount(up.route), App: up.route.App, Instance: up.route.Host}
}

// routeScope is the page scope of rt's instance.
func routeScope(rt registry.Route) pageindex.Scope { return pageScopeOf(upstream{route: rt}) }

// sameInstance reports whether a and b are one instance: the same primary
// host, app and account, which is to say the same page scope.
func sameInstance(a, b registry.Route) bool { return routeScope(a) == routeScope(b) }

// clearPages applies c to the pages of owner's instance (purgeBridge). The
// scope is owner's own, never one looked up by host, so a hostname that has
// moved to another instance since owner was authorized cannot carry the
// clear there. A clear with targets is a per-host clear, of host alone; a
// clear with none (the "all" target) clears every host of the scope.
// Nothing happens on an unarmed box.
//
// Only the purge channels call it: the Carlos-Purge header
// (applyPurgeTargets) and the control socket. A process start purges the
// LRU through Cache.PurgeHost, which never reaches here, so a wake never
// clears a page.
func (e *Edge) clearPages(owner registry.Route, host string, c pageindex.Clear) {
	x := e.pages.Load()
	if x == nil || owner.Host == "" {
		return
	}
	switch {
	case c.Targets == nil:
		c.Hosts = nil
	case len(c.Targets) == 0:
		return // names nothing
	default:
		c.Hosts = []string{host}
	}
	x.Clear(routeScope(owner), c)
}

// instanceHosts is instanceHostsIn over one snapshot of the live table
// (purgeBridge).
func (e *Edge) instanceHosts(owner registry.Route, cached []string) []string {
	return instanceHostsIn(e.current(), owner, cached)
}

// ownsHost is purgeOwns over one snapshot of the live table (purgeBridge).
func (e *Edge) ownsHost(owner registry.Route, host string) bool {
	return purgeOwns(e.current(), owner, host)
}

// instanceHostsIn is every host m serves as owner's instance, sorted: each
// key whose entry is that instance (the primary and every alias), and each
// host in cached that m resolves (lookupIn) to that instance. The second
// half finds the names served through a wildcard alias, which the LRU keys
// by the name asked for and m cannot list; lookupIn lets an exact key win
// over the wildcard, so a name another instance's route takes is never
// among them. A wildcard key itself is a routing pattern, not a name
// anything is cached under, and is left out. Nil when owner has no host.
func instanceHostsIn(m map[string]upstream, owner registry.Route, cached []string) []string {
	if owner.Host == "" {
		return nil
	}
	set := map[string]bool{}
	for h, up := range m {
		if !strings.HasPrefix(h, "*") && sameInstance(up.route, owner) {
			set[h] = true
		}
	}
	for _, h := range cached {
		if up, ok := lookupIn(m, h); ok && sameInstance(up.route, owner) {
			set[h] = true
		}
	}
	out := make([]string, 0, len(set))
	for h := range set {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

// pagesOptedIn reports whether up's instance holds a durable opt-in mark on
// this box: then the LRU is off for it (ServeHTTP), whatever the request,
// the route's eligibility or its inputs. While the page cache is opening
// (SetPageCacheOpening) the marks are not read yet, so every instance
// counts as opted in.
func (e *Edge) pagesOptedIn(up upstream) bool {
	if up.route.Kind != "instance" {
		return false
	}
	if e.pageOpening.Load() {
		return true
	}
	x := e.pages.Load()
	return x != nil && x.OptedIn(pageScopeOf(up))
}

// pageRouteEligible is the route half of the page rule for a request to host
// for path served by up. It returns the route's current inputs, and false
// whenever any of these fails:
//   - the box is armed (EnablePageCache);
//   - the route is a ready instance this box runs: not a forward row, not
//     HA, not a sidecar, not unit-backed, not served over a tunnel, with no
//     password gate, no import gate and the page switch on (pageServedHere,
//     which the reload hook asks too, and the request's own entry is not a
//     tunnel's);
//   - no plan throttle is active for the account, as the installed hook
//     says, whether or not this request was let through (R3-9);
//   - neither host's own entry nor the route's primary has path rows, and
//     the request was not dispatched by path to another route (P1-6),
//     here or for a front this box does not serve (#186 case 3, up.front);
//   - the serving app's build's asset declarations are known and path is
//     not under one of them (P2-9): those paths are the asset cache's. The
//     app is the route's own account and app (pageScopeOf), so a policy
//     snapshot that lags an owner change is never asked about the old one;
//   - the route's current inputs are known.
func (e *Edge) pageRouteEligible(host, path string, up upstream) (inputs string, ok bool) {
	if e.pages.Load() == nil {
		return "", false
	}
	rt := up.route
	m := e.current()
	if !pageServedHere(m, rt) || up.viaTunnel || up.front != nil {
		return "", false
	}
	if f := e.planThrottle.Load(); f != nil {
		if _, on := (*f)(rt); on {
			return "", false
		}
	}
	own, ok := lookupIn(m, host)
	if !ok || own.paths != nil || own.route.Host != rt.Host {
		return "", false
	}
	st := e.assets.Load()
	if st == nil || st.store == nil {
		return "", false
	}
	d, ok := st.local.(assetDeclarations)
	if !ok {
		return "", false
	}
	s := pageScopeOf(up)
	if declared, known := d.DeclaresPrefix(s.Account, s.App, rt.Version, path); !known || declared {
		return "", false
	}
	in, ok := e.cache.CurrentInputs(rt)
	if !ok || in == "" {
		return "", false
	}
	return in, true
}

// pageServedHere is the routing half of the page rule over one snapshot m
// of the live table: rt passes pageRowEligible, and m's entry for rt's
// primary host is rt's own instance, served by this box (not over a
// tunnel) with no path rows. The request rule (pageRouteEligible) and the
// reload hook (applyPageRoutes) both ask it, so a reload resets an
// instance's pages exactly when its requests would stop being served them.
func pageServedHere(m map[string]upstream, rt registry.Route) bool {
	if !pageRowEligible(rt) {
		return false
	}
	primary, ok := m[rt.Host]
	return ok && sameInstance(primary.route, rt) && !primary.viaTunnel && primary.paths == nil
}

// pageRowEligible is the row half of pageServedHere: a ready instance this
// box runs, not a forward row, not HA, not a sidecar, not unit-backed, with
// no gate of either kind (Route.Gated), no import gate and the page switch
// on.
func pageRowEligible(rt registry.Route) bool {
	return rt.Kind == "instance" && !rt.IsForward() && !rt.HA && !rt.IsSidecar() && rt.Backing != registry.BackingUnit &&
		rt.Status == "ready" && !rt.Gated() && rt.ImportGate == "" && !rt.PagesOff
}

// pageReadable is the request half of the rule for reading the page cache:
// GET or HEAD, no Range, not an upgrade, not a door call (here or
// backhauled), not a held-stream request, no Authorization, a canonical
// path, and a Cookie header (if any) whose every pair has a name. It returns
// the request's cookie names, which the page found must all ignore.
func pageReadable(r *http.Request) (cookieNames []string, ok bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return nil, false
	}
	if _, ranged := r.Header["Range"]; ranged {
		return nil, false
	}
	if isUpgradeRequest(r) || markedRequest(r) {
		return nil, false
	}
	if _, door := doorCallerFrom(r.Context()); door || hopDoorFrom(r.Context()) {
		return nil, false
	}
	if _, auth := r.Header["Authorization"]; auth {
		return nil, false
	}
	if !canonicalAssetPath(r.URL) {
		return nil, false
	}
	return pageCookieNames(r.Header)
}

// pageCookieNames lists the names in h's Cookie lines. A pair with no "=" or
// an empty name is not a cookie this edge can match against an ignore list,
// so the request is not readable (false).
func pageCookieNames(h http.Header) ([]string, bool) {
	var names []string
	for _, line := range h.Values("Cookie") {
		for _, pair := range strings.Split(line, ";") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			name, _, ok := strings.Cut(pair, "=")
			name = strings.TrimSpace(name)
			if !ok || name == "" {
				return nil, false
			}
			names = append(names, name)
		}
	}
	return names, true
}

// pageStorable is the request half of the rule for storing a page: a
// readable GET carrying no Cookie and no Authorization header at all. A HEAD
// is answered from a stored GET and is never stored itself, and a request
// with ignorable cookies may hit a page but never creates one.
func pageStorable(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if _, c := r.Header["Cookie"]; c {
		return false
	}
	if _, auth := r.Header["Authorization"]; auth {
		return false
	}
	_, ok := pageReadable(r)
	return ok
}

// pageAdmit is the header-time rule for keeping a response (design §5.2):
// the app's well-formed marker, status 200, no Set-Cookie (a header, or a
// trailer announced or already present), a positive lifetime (s-maxage,
// else max-age, capped at a year; private, no-store and no-cache refuse),
// no no-transform, Vary absent or only Accept-Encoding, no Content-Range,
// and Content-Encoding absent or identity. Any Content-Type is kept. The
// body-time rules (size, a late Set-Cookie trailer, a short body, the
// inputs at the end) are the recorder's.
func pageAdmit(status int, h http.Header, mark *pageMark) (lifetime time.Duration, ok bool) {
	if mark == nil || !mark.Marked || status != http.StatusOK {
		return 0, false
	}
	if len(h.Values("Set-Cookie")) > 0 || hasTrailerSetCookie(h) || announcesTrailer(h, "Set-Cookie") {
		return 0, false
	}
	cc := joinHeader(h, "Cache-Control")
	if hasCCDirective(cc, "no-transform") {
		return 0, false
	}
	lifetime, ok = parseMaxAge(cc)
	if !ok || lifetime <= 0 {
		return 0, false
	}
	lifetime = min(lifetime, maxAssetLifetime)
	if !assetVaryOK(h) || len(h.Values("Content-Range")) > 0 {
		return 0, false
	}
	for _, v := range h.Values("Content-Encoding") {
		for _, tok := range strings.Split(v, ",") {
			if tok = strings.TrimSpace(tok); tok != "" && !strings.EqualFold(tok, "identity") {
				return 0, false
			}
		}
	}
	return lifetime, true
}

// announcesTrailer reports whether h's Trailer header names name.
func announcesTrailer(h http.Header, name string) bool {
	for _, v := range h.Values("Trailer") {
		for _, n := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(n), name) {
				return true
			}
		}
	}
	return false
}

// pageAfterLookup, when set, runs between a page hit's Lookup and its
// delivery. Tests only: it lets one evict the entry in that window (P1-8).
var pageAfterLookup func(*assetcache.Entry)

// pageServe is one request's page cache state, from the LRU point to the end
// of its proxied response. It exists for every request to an instance route,
// armed or not, because the diagnostics do.
type pageServe struct {
	e    *Edge
	r    *http.Request
	host string
	up   upstream

	x       *pageindex.Index // nil on an unarmed box
	scope   pageindex.Scope
	optedIn bool // the instance held its mark when the request arrived

	// Set when the request is recorded (step 3): eligible, storable, and
	// answered by a process started from inputs.
	storing bool
	inputs  string
	key     pageindex.Key
	ticket  pageindex.Ticket

	rec *pageRecorder // set by wrap
}

// servePage is the page cache at the LRU point. It answers a hit itself
// (served true). Otherwise it returns the request's state, which ServeHTTP
// wraps the response in (wrap) and settles once the proxy has returned
// (end); nil for a route that is not an instance.
//
// A hit needs an eligible route and a readable request whose Host names no
// port, and a page rendered from the route's current inputs whose ignore
// list covers every cookie the request carries. A hit whose body cannot be opened (the entry was evicted
// since the lookup) goes on down the miss path (P1-8). A miss is recorded
// when the request is storable and the process that will answer it was
// started from the current inputs.
func (e *Edge) servePage(w http.ResponseWriter, r *http.Request, host string, up upstream) (ps *pageServe, served bool) {
	ps = e.pageDiagnostics(r, host, up)
	if ps == nil || ps.x == nil {
		return ps, false
	}
	x := ps.x
	inputs, ok := e.pageRouteEligible(host, r.URL.Path, up)
	if !ok || r.Host != host {
		return ps, false
	}
	// The key is what the app is sent: the proxy passes the Host header on
	// as normalized at ingress, and host is that header with any port
	// stripped, so a request that named a port (r.Host != host, above) is
	// neither read nor stored. Keyed by host, a page rendered for
	// app.test:444, whose links the app may build from that Host, answered
	// app.test (hunt H5-M16, O4 round 1). The path is canonical
	// (pageReadable), so it and the query are as sent too. The LRU keeps
	// such requests apart instead (CacheKey.Authority); a page key does not
	// grow an authority, so purges and the index stay as they are.
	key := pageindex.Key{Host: host, Path: r.URL.Path, RawQuery: r.URL.RawQuery}
	if cookies, ok := pageReadable(r); ok {
		if ent, miss := x.Lookup(ps.scope, key, inputs, cookies); miss == pageindex.MissNone {
			if pageAfterLookup != nil {
				pageAfterLookup(ent)
			}
			if serveAssetEntry(w, r, ent, e.pageClock(), "hit") == nil {
				return ps, true
			}
		}
	}
	if pageStorable(r) {
		if pin, ok := e.cache.ProcessInputs(up.route.Host); ok && pin == inputs {
			ps.storing, ps.inputs, ps.key = true, inputs, key
			ps.ticket = x.Begin(ps.scope, inputs)
		}
	}
	return ps, false
}

// pageDiagnostics is the page state of a request to up that records nothing:
// whether the instance is opted in, and the request's mark holder, which is
// all the diagnostic writer (wrap) needs. ServeHTTP wraps the branches that
// proxy before the LRU point with it (the hold branch and the upgrade
// branch), so their responses carry Carlos-Cache by the same rule, whatever
// the request's eligibility. servePage starts from it too. Nil for a route
// that is not an instance.
func (e *Edge) pageDiagnostics(r *http.Request, host string, up upstream) *pageServe {
	if up.route.Kind != "instance" {
		return nil
	}
	ps := &pageServe{e: e, r: r, host: host, up: up}
	if x := e.pages.Load(); x != nil {
		ps.x, ps.scope = x, pageScopeOf(up)
		ps.optedIn = x.OptedIn(ps.scope)
	}
	return ps
}

// pageClock is the clock pages are aged and expired by: the asset store's.
func (e *Edge) pageClock() time.Time {
	if st := e.assets.Load(); st != nil {
		return st.clock()
	}
	return time.Now()
}

// wrap returns w wrapped in the request's page recorder: the diagnostic
// writer for every proxied response of an instance route, and the recorder
// when the request is being recorded. A nil ps (not an instance) returns w.
func (ps *pageServe) wrap(w http.ResponseWriter) http.ResponseWriter {
	if ps == nil {
		return w
	}
	ps.rec = &pageRecorder{ResponseWriter: w, ps: ps, cl: -1}
	return ps.rec
}

// end settles a recording once ServeHTTP's proxy has returned: it publishes
// the page or abandons it (pageRecorder.finish). Deferred, so a proxy that
// panics (httputil.ReverseProxy's ErrAbortHandler for a body that broke off)
// abandons the recording and the panic goes on unchanged.
func (ps *pageServe) end() {
	if ps == nil || ps.rec == nil || ps.rec.pend == nil {
		return
	}
	if p := recover(); p != nil {
		ps.rec.abort()
		panic(p)
	}
	ps.rec.finish()
}

// stillCurrent reports whether the page recorded for ps may still be
// published: host and path still resolve to the same instance, with the same
// scope, the route is still eligible, and its current inputs and its
// process's published inputs both still equal the inputs the recording
// began with. It reads the route afresh, so a reload that changed the build
// or the row while the response was written is seen.
func (ps *pageServe) stillCurrent() bool {
	e := ps.e
	cur, ok := e.selectUpstream(ps.r, ps.host, ps.r.URL.Path).sameBox()
	if !ok {
		return false
	}
	if cur.route.Host != ps.up.route.Host || pageScopeOf(cur) != ps.scope {
		return false
	}
	in, ok := e.pageRouteEligible(ps.host, ps.r.URL.Path, cur)
	if !ok || in != ps.inputs {
		return false
	}
	pin, ok := e.cache.ProcessInputs(cur.route.Host)
	return ok && pin == ps.inputs
}
