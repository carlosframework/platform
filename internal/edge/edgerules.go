package edge

// App edge rules (#1689, spec 2026-12-04-edge-reserved-rules §3-§4):
// request headers an app reserves for itself, which the edge strips from
// every visitor request, and private paths, which the edge answers 404 for.
//
// The host pass copies each app's rules object into the registry's
// app_edge_rules table; Reload loads the table into every upstream, and
// ServeHTTP's one check (edgeRulesAdmit) enforces the rules of the app that
// serves the request. The check is on only when the host agent arms it
// (EnableEdgeRules). An armed edge never serves an app whose row it has not
// loaded: it answers that route 503 until the row arrives.

import (
	"fmt"
	"io"
	"log"
	"net/http"

	"github.com/carlosframework/platform/internal/edgerules"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// edgeRulesArm is an armed edge's state: missing is the host's hook for an
// app with no row, nil when nobody reads rows on demand.
type edgeRulesArm struct {
	missing func(account, app string)
}

// EnableEdgeRules arms app edge rules, then reloads so the map carries them
// before the first request. missing, when not nil, is called with each app
// a reload finds without a row (once per app per reload, on a goroutine of
// its own, never under an edge lock): the host reads that app's object at
// once and writes the row, and the next reload serves the app. Called once
// from the agent's ready hook; a second call replaces the hook.
//
// From the moment it is armed, a route whose upstream was built before the
// arm answers pending (edgeRulesAdmit), so a failed reload here holds the
// apps rather than serving them unenforced. Recovery relies on Watch: the
// failure marks a reload owed (noteReloadDone), which Watch makes on its
// next tick even when the registry has not changed. An edge running no
// Watch stays pending until something else reloads it.
func (e *Edge) EnableEdgeRules(missing func(account, app string)) {
	// Before the bind (the agent's ready hook) the gate's Reload holds the
	// listeners: a slow one is named on the listeners line (prebind.go).
	defer e.preBind.step("edge rules")()
	e.edgeRules.Store(&edgeRulesArm{missing: missing})
	if err := e.Reload(); err != nil {
		log.Printf("edge: edge rules armed, but the reload failed (apps answer 503 until a reload succeeds; the registry watch retries): %v", err)
	}
}

// noteReloadDone records a reload's outcome for Watch: a failure on an
// armed edge owes a reload, since the map left serving may hold every app
// pending and the fingerprint need not move again; any success pays it.
// Called by Reload, under reloadMu, as it returns.
func (e *Edge) noteReloadDone(err error) {
	switch {
	case err == nil:
		e.reloadOwed.Store(false)
	case e.edgeRules.Load() != nil:
		e.reloadOwed.Store(true)
	}
}

// edgeRulesApply reports whether rt's requests are checked: every route
// with an app. The kind is not consulted: dispatch puts a socket, address
// or tunnel ahead of a status kind, so a status-labelled row with an app
// can proxy to that app's backend (the host pass covers the same routes).
func edgeRulesApply(rt registry.Route) bool {
	return rt.App != ""
}

// edgeRulesKey is the table's key for an app: account/app.
func edgeRulesKey(acct, app string) string { return acct + "/" + app }

// loadedRules is one app's row as a reload loaded it: its compiled rules,
// and whether the row is unconfirmed (registry.EdgeRulesRow.Unconfirmed).
// An unconfirmed row's rules are enforced like any other's, but it is
// never confirmed empty: the optimizations treat it as pending (#1689 R3
// I2).
type loadedRules struct {
	m           *edgerules.Matcher
	unconfirmed bool
}

// loadEdgeRules compiles every row of rows by edgeRulesKey, keeping each
// row's Unconfirmed bit. A row that does not parse counts as no row, logged
// once per call (once per reload).
func loadEdgeRules(rows []registry.EdgeRulesRow) map[string]loadedRules {
	out := make(map[string]loadedRules, len(rows))
	for _, row := range rows {
		rules, err := edgerules.Parse(row.Rules)
		if err != nil {
			// %q: the error holds a stored entry as written, control
			// bytes and all.
			log.Printf("edge: edge rules for %s/%s do not parse, so its routes stay pending: %q", row.Account, row.App, err)
			continue
		}
		out[edgeRulesKey(row.Account, row.App)] = loadedRules{m: edgerules.Compile(rules), unconfirmed: row.Unconfirmed}
	}
	return out
}

// edgeRulesPair is one app a reload found without a row.
type edgeRulesPair struct{ acct, app string }

// edgeRulesFor sets up's rules for rt from compiled, and notes rt's app in
// pending when it has no row. A nil compiled (unarmed) leaves up as it is.
func edgeRulesFor(up *upstream, rt registry.Route, compiled map[string]loadedRules, pending map[edgeRulesPair]bool) {
	if compiled == nil || !edgeRulesApply(rt) {
		return
	}
	acct := release.RouteAccount(rt)
	if l, ok := compiled[edgeRulesKey(acct, rt.App)]; ok {
		up.rules, up.rulesUnconfirmed = l.m, l.unconfirmed
		return
	}
	up.rulesPending = true
	pending[edgeRulesPair{acct, rt.App}] = true
}

// deferredDeliveryAllowed is the one decision (#1689 R3 I1) on whether a
// deferred delivery may serve: a held stream's leg, opened from the request
// admitted at the stream's start, or an entry from the far asset cache,
// which serves another box's app. Each delivery site asks it immediately
// before it serves (deferred_guard_test.go names every site). admitted is
// the route the request was admitted under: the held stream's route, or
// with far set the far catch's owner route (Host, Account, App).
//
// It is true only while that route and app are still what this edge
// publishes for admitted.Host, and the app has nothing to enforce:
//   - held: the published map's entry for the host has the same account,
//     app, kind and backend (sameDeferredRoute); far: the home map's owner
//     of the host is the same account and app;
//   - the edge unarmed, or the app's row loaded, confirmed and empty.
//
// A missing or changed route, a pending app (no row, or a map built before
// the arm) and an app with rules are all false. On false a held stream
// ends and a far request goes to the home, so each comes back through
// ordinary admission.
func (e *Edge) deferredDeliveryAllowed(admitted registry.Route, far bool) bool {
	t := e.table()
	if far {
		st := e.assets.Load()
		if st == nil {
			return false
		}
		a, ok := e.homes.Load().AssetsFor(admitted.Host, st.clock())
		if !ok || a.Account != admitted.Account || a.App != admitted.App {
			return false
		}
	} else if t != nil {
		if u, ok := t.hosts[admitted.Host]; !ok || !sameDeferredRoute(u.route, admitted) {
			return false
		}
	}
	if e.edgeRules.Load() == nil || !edgeRulesApply(admitted) {
		return true
	}
	if t == nil || t.rules == nil {
		return false
	}
	l, ok := t.rules[edgeRulesKey(release.RouteAccount(admitted), admitted.App)]
	return ok && !l.unconfirmed && l.m.Empty()
}

// sameDeferredRoute reports whether cur, the route now published for a
// host, is the one a held stream was admitted under: the same hostname
// lifetime, account, app, kind and backend, so its legs reach the backend
// the stream's proxy dials.
func sameDeferredRoute(cur, admitted registry.Route) bool {
	return cur.Host == admitted.Host && cur.Incarnation == admitted.Incarnation &&
		release.RouteAccount(cur) == release.RouteAccount(admitted) && cur.App == admitted.App &&
		cur.Kind == admitted.Kind && cur.Socket == admitted.Socket && cur.Addr == admitted.Addr && cur.Addrs == admitted.Addrs
}

// edgeRulesSame reports whether a and b, one host's upstream before and
// after a reload, enforce the same edge rules: both pending, or neither and
// equal matchers, confirmed alike. Loaded to pending, pending to loaded,
// unarmed (no matcher) to armed, confirmed to unconfirmed and one rule set
// to another are all changes. Reload closes the host's held streams on a
// change.
func edgeRulesSame(a, b upstream) bool {
	return a.rulesPending == b.rulesPending && a.rulesUnconfirmed == b.rulesUnconfirmed && a.rules.Equal(b.rules)
}

// reportMissing logs each pending app (throttled: a standing condition
// while the store is unreachable) and calls missing once for each, on a
// goroutine of its own: Reload holds reloadMu until it returns, and the
// hook may itself reload.
func (e *Edge) reportMissing(missing func(account, app string), pending map[edgeRulesPair]bool) {
	pairs := make([]edgeRulesPair, 0, len(pending))
	for p := range pending {
		e.logThrottled("edge-rules-pending "+edgeRulesKey(p.acct, p.app),
			fmt.Sprintf("no edge rules loaded for %s/%s yet, so its routes answer 503", p.acct, p.app))
		pairs = append(pairs, p)
	}
	if missing == nil || len(pairs) == 0 {
		return
	}
	go func() {
		for _, p := range pairs {
			missing(p.acct, p.app)
		}
	}()
}

// edgeRulesPendingFor reports whether up's app is pending on this edge:
// no row loaded for it, or (armed) a map built before the arm, whose rules
// were never loaded for this upstream.
func (e *Edge) edgeRulesPendingFor(up upstream) bool {
	return up.rulesPending ||
		(up.rules == nil && edgeRulesApply(up.route) && e.edgeRules.Load() != nil)
}

// holdableRules reports whether up's app may have its marked request held,
// here or by a box past a tunnel or fleet channel (classifyHold, #1689 R3
// I3): the edge unarmed, or the app's row loaded, confirmed and empty.
func (e *Edge) holdableRules(up upstream) bool {
	return !e.edgeRulesPendingFor(up) && !up.rulesUnconfirmed && up.rules.Empty()
}

// edgeRulesAdmit is ServeHTTP's one check, on the final upstream, right
// after planDisabledAdmit: a pending app answers 503, a private path 404,
// and every other request goes on with the app's reserved headers and
// trailers deleted. It returns false when it answered.
func (e *Edge) edgeRulesAdmit(w http.ResponseWriter, r *http.Request, up upstream) bool {
	if e.edgeRulesPendingFor(up) {
		w.Header().Set("Cache-Control", "no-store")
		MarkAnswered(r)
		Unavailable(w, "edge-rules-pending", "temporarily busy", 1)
		return false
	}
	if up.rules == nil {
		return true
	}
	// A resize of a private path is as private.
	source, _ := imageSourcePath(r.URL.Path)
	if up.rules.PrivatePath(r.URL.Path) || (source != "" && up.rules.PrivatePath(source)) {
		w.Header().Set("Cache-Control", "no-store")
		MarkAnswered(r)
		http.Error(w, "404 page not found", http.StatusNotFound)
		return false
	}
	// The app's CDN opt-in (#1791, clientip.go): the pair arrival set
	// aside goes back on the header before the app's reserved headers are
	// stripped, so a reservation still wins.
	if up.rules.KeepsCDNClientIP() {
		releaseCDN(r)
	}
	up.rules.StripHeaders(r.Header)
	up.rules.StripHeaders(r.Trailer)
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = &edgeRulesTrailerBody{ReadCloser: r.Body, request: r, rules: up.rules}
	}
	return true
}

// edgeRulesTrailerBody strips the reserved trailers again at EOF, when
// their values arrive, as devboxTrailerBody does.
type edgeRulesTrailerBody struct {
	io.ReadCloser
	request *http.Request
	rules   *edgerules.Matcher
}

func (b *edgeRulesTrailerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.rules.StripHeaders(b.request.Trailer)
	}
	return n, err
}
