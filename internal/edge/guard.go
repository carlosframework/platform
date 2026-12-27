package edge

import (
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
)

// guardMode is what the edge does with a request that matches a hard or
// probe rule (internal/edgeguard). It is read once, in New, from
// CARLOS_EDGE_PROTECT.
type guardMode uint8

const (
	// guardCatalogue, the default, does what each rule's own mode says. From
	// catalogue version 2 the hard tier blocks; the probe tier watches and
	// its burst-mode rules count, so their matches are recorded with the
	// app's answer. The probe-burst rule (edgeguard.BurstRule) blocks since
	// its calibration review (#491): a cooling client is refused.
	guardCatalogue guardMode = iota
	// guardOff runs no check at all.
	guardOff
	// guardWatch records every match and blocks none, whatever the catalogue
	// says.
	guardWatch
	// guardBlock blocks every match except a burst rule's, which is a page a
	// real visitor may ask for once. It is for dev boxes, to see the block
	// page and its code end to end.
	guardBlock
)

// guardModeFromEnv reads CARLOS_EDGE_PROTECT. An unknown value is logged and
// read as the default, so a typo never turns protection off.
func guardModeFromEnv(getenv func(string) string) guardMode {
	v := getenv("CARLOS_EDGE_PROTECT")
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off":
		return guardOff
	case "watch":
		return guardWatch
	case "block":
		return guardBlock
	case "":
		return guardCatalogue
	}
	log.Printf("edge: CARLOS_EDGE_PROTECT=%q is not off, watch or block; using the catalogue's modes", v)
	return guardCatalogue
}

// blocks reports whether a match on rule is answered with the block page
// rather than forwarded.
func (m guardMode) blocks(rule *edgeguard.Rule) bool {
	switch m {
	case guardBlock:
		return rule.Mode != edgeguard.ModeBurst
	case guardCatalogue:
		return rule.Mode == edgeguard.ModeBlock
	}
	return false
}

// guardVerdict is what the guard decided about a request that matched a
// rule. frag has already passed through reqrec.Fragment, and is "" when it
// may not be kept; ref is the code on the block page, set only for a block.
// until and from are set only for the burst rule: when the client's
// cool-down ends and where it started (reqrec.CooldownFromThisApp or
// reqrec.CooldownFromOtherApp).
type guardVerdict struct {
	rule  *edgeguard.Rule
	frag  string
	block bool
	ref   string
	until time.Time
	from  string
}

// guardState rides a request's outcome when the guard runs for it. ServeHTTP
// sets it, and the observer defer reads the verdict to file one Match in
// place of the plain Response. mint is the edge's mintRef, carried here so
// guardDecide needs no *Edge: the static handler, which has none, decides
// the probe tier for its own routes.
//
// burst, acct and app are what the static handler needs to ask whether the
// client is in a probe-burst cool-down (cooling): the edge's limiter and the
// route's owner, which ServeHTTP fills in once it knows the route.
//
// switches is the app's protection switches, read once so that the whole
// request is judged by one configuration. With RecordOnly nothing blocks,
// whatever the mode, and every match is still recorded.
type guardState struct {
	mode      guardMode
	mint      func(reqrec.Tier, string) string
	verdict   *guardVerdict
	switches  ProtectionSwitches
	burst     *burstLimiter
	acct, app string
}

// newGuardState is the guard's state for one request to rt's app. It costs
// the struct and nothing else: the mint function was bound in New, and the
// switch lookup's key is built on the stack. An Edge built without New has
// none bound and pays for the method value instead, so a block never calls a
// nil func.
func (e *Edge) newGuardState(rt registry.Route) *guardState {
	mint := e.guardMint
	if mint == nil {
		mint = e.mintRef
	}
	return &guardState{mode: e.guard, mint: mint, burst: e.burst, switches: e.protectionSwitches(rt)}
}

// ProtectionSwitches is one app's two protection switches. RecordOnly records
// what protection would have refused and refuses nothing (probe-burst spec
// §5a). BlockProbes refuses a match on a watching probe rule, on the owner's
// word that the app has no such page (§5b), but for the addresses in
// ProbesExcept, a list as edgeguard.ParseExceptions writes it (§5c).
type ProtectionSwitches struct {
	RecordOnly, BlockProbes bool
	ProbesExcept            string
}

// SetProtectionSwitches replaces every app's switches, keyed sqid+"/"+app. The
// host's telemetry pass pushes them with the analytics switches. Both of an
// app's switches are in the one map, so a request never sees one from before
// a change and one from after it. The map is copied before it is stored, as
// SetAnalyticsOn's is, for the same reason: every serving goroutine reads the
// stored copy without a lock.
func (e *Edge) SetProtectionSwitches(m map[string]ProtectionSwitches) {
	if len(m) == 0 {
		e.protectSwitches.Store(nil)
		return
	}
	cp := maps.Clone(m)
	e.protectSwitches.Store(&cp)
}

// protectionSwitches is rt's app's switches, both off when it has none.
func (e *Edge) protectionSwitches(rt registry.Route) ProtectionSwitches {
	m := e.protectSwitches.Load()
	if m == nil {
		return ProtectionSwitches{}
	}
	return (*m)[release.RouteAccount(rt)+"/"+rt.App]
}

// blocks reports whether a match on rule is answered here rather than
// forwarded: the app's record-only switch is off, and either the mode says
// so or the app refuses probes and rule is a probe rule that watches. The
// probe rules in burst mode are admin pages, which real visitors open, so
// that switch leaves them alone; and it only adds to the catalogue's modes,
// so a box set to watch still blocks nothing.
func (st *guardState) blocks(rule *edgeguard.Rule) bool {
	if st.switches.RecordOnly {
		return false
	}
	return st.mode.blocks(rule) ||
		st.switches.BlockProbes && st.mode == guardCatalogue && rule.Tier == reqrec.TierProbe && rule.Mode == edgeguard.ModeWatch
}

// excepted reports whether r is at an address the app's owner excepted from
// block probes, when that switch is the only thing that would refuse it on
// rule. An image resize is at its source's address, which is what the rules
// matched. The list is read only here, once a rule has matched.
func (st *guardState) excepted(r *http.Request, rule *edgeguard.Rule) bool {
	if st.switches.ProbesExcept == "" || st.mode.blocks(rule) {
		return false
	}
	path := r.URL.Path
	if source, ok := imageSourcePath(path); ok {
		path = source
	}
	return edgeguard.Excepted(path, st.switches.ProbesExcept)
}

// cooling reports whether r's client is in a probe-burst cool-down, when it
// ends, and where it started as a record says it. It takes the limiter's
// lock, so callers ask only once a catalogue rule has matched.
func (st *guardState) cooling(r *http.Request) (until time.Time, from string, ok bool) {
	if st.burst == nil {
		return time.Time{}, "", false
	}
	client, ok := ratelimit.ClientKey(clientIP(r))
	if !ok {
		return time.Time{}, "", false
	}
	until, app, ok := st.burst.cooling(client)
	if !ok {
		return time.Time{}, "", false
	}
	from = reqrec.CooldownFromOtherApp
	if app != "" && app == burstAppKeyOf(st.acct, st.app) {
		from = reqrec.CooldownFromThisApp
	}
	return until, from, true
}

// observeGuardCount counts one request the guard ran for into the usage
// meter, with its verdict's rule and block, or with no rule when nothing
// matched. It is called once per guard state, from the same place, and under
// the same "this box answered it" condition, as the observeRecords call that
// may file the request's Match, so the counts follow the records: the
// observer defer in ServeHTTP and serveAssetFar's defer. Unlike the records
// it does not depend on a recorder being enabled.
func (e *Edge) observeGuardCount(rt registry.Route, out *outcome) {
	m := e.usageMeter.Load()
	if m == nil || out == nil || out.guard == nil {
		return
	}
	var rule *edgeguard.Rule
	var blocked bool
	if v := out.guard.verdict; v != nil {
		rule, blocked = v.rule, v.block
	}
	m.RecordGuard(rt, rule, blocked)
}

// decideVerdict is the one rule for which of a request's candidate verdicts
// stands. A request has one verdict, but one that does not block gives way
// to a later candidate that does, so a burst watch, a fleet app's exemption
// or a record-only app's never weakens a hard or probe block; a block is
// never replaced; and among candidates that do not block the first stands.
// It reports whether v is now the verdict.
func decideVerdict(st *guardState, v *guardVerdict) (applied bool) {
	if !verdictWouldStand(st, v.block) {
		return false
	}
	st.verdict = v
	return true
}

// verdictWouldStand is decideVerdict's rule on its own, so a caller can skip
// building a verdict that would not stand.
func verdictWouldStand(st *guardState, block bool) bool {
	cur := st.verdict
	return cur == nil || (!cur.block && block)
}

// guardDecide offers hit as r's verdict and, when it stands and blocks,
// answers r with the block page and reports true: the caller must then stop
// serving. It does nothing when the guard is not running for r, or when
// decideVerdict keeps the verdict already noted, so however many places
// check a request, it is decided by one rule.
func guardDecide(w http.ResponseWriter, r *http.Request, hit edgeguard.Hit) (served bool) {
	out := outcomeFrom(r)
	if out == nil || out.guard == nil || hit.Rule == nil {
		return false
	}
	st := out.guard
	block := st.blocks(hit.Rule) && !st.excepted(r, hit.Rule)
	if !verdictWouldStand(st, block) {
		return false
	}
	v := &guardVerdict{rule: hit.Rule, block: block}
	if hit.FromQuery {
		v.frag, _ = reqrec.Fragment(reqrec.SourceQuery, hit.QueryName, hit.Fragment)
	} else {
		v.frag, _ = reqrec.Fragment(reqrec.SourcePath, "", hit.Fragment)
	}
	if !decideVerdict(st, v) || !block {
		return false
	}
	v.ref = st.mint(hit.Rule.Tier, hit.Rule.ID)
	writeGuardBlock(w, v.ref)
	return true
}

// guardServed is the hard and probe checks, the cool-down included, of a
// request the guard runs for (st): the URL's own path, then the source's when
// the URL is an image resize (imageSourcePath). It reports whether it
// answered r. staticHere is a static site this box serves, whose handler
// decides the probe tier itself. A source is checked by itself because a rule
// anchored at the root, such as /wp-admin, cannot see it inside the URL. The
// box in front of a tunnelled app checks it there, so this does not ask
// whether this box resizes.
func guardServed(w http.ResponseWriter, r *http.Request, up upstream, st *guardState, staticHere bool) bool {
	if guardServedPath(w, r, up, st, staticHere, r.URL.Path) {
		return true
	}
	source, ok := imageSourcePath(r.URL.Path)
	return ok && guardServedPath(w, r, up, st, staticHere, source)
}

func guardServedPath(w http.ResponseWriter, r *http.Request, up upstream, st *guardState, staticHere bool, path string) bool {
	var hit edgeguard.Hit
	var matched bool
	if staticHere {
		hit, matched = edgeguard.CheckTier(path, r.URL.RawQuery, reqrec.TierHard)
	} else {
		hit, matched = edgeguard.Check(path, r.URL.RawQuery)
	}
	if !matched {
		return false
	}
	if !staticHere {
		fleet := up.viaTunnel || up.route.IsForward()
		if until, from, cooling := st.cooling(r); cooling && burstDecide(w, r, until, from, fleet) {
			return true
		}
	}
	return guardDecide(w, r, hit)
}

// burstDecide offers the burst rule as r's verdict for a catalogue request
// from a client cooling until until, from naming where the cool-down started.
// When it stands and blocks it answers r with the refusal and reports true.
// It blocks only when the mode blocks the burst rule, the app is not record
// only, and the app is not a fleet's: the hub cannot see what a fleet box
// serves, so it cannot tell a real fleet page from a missing one, and only
// records it.
func burstDecide(w http.ResponseWriter, r *http.Request, until time.Time, from string, fleet bool) (served bool) {
	out := outcomeFrom(r)
	if out == nil || out.guard == nil {
		return false
	}
	st := out.guard
	rule := edgeguard.BurstRule
	v := &guardVerdict{rule: rule, block: !fleet && st.blocks(rule), until: until, from: from}
	if !decideVerdict(st, v) || !v.block {
		return false
	}
	v.ref = st.mint(rule.Tier, rule.ID)
	now := time.Now
	if st.burst != nil {
		now = st.burst.now
	}
	writeBurstRefusal(w, v.ref, until.Sub(now()))
	return true
}

// burstAppKey is the probe-burst limiter's key for rt's app: counting is per
// app, and a cool-down remembers the app that tripped it so a record can say
// whether it was this one.
func burstAppKey(rt registry.Route) string {
	return burstAppKeyOf(release.RouteAccount(rt), rt.App)
}

func burstAppKeyOf(acct, app string) string { return acct + "/" + app }

// burstNotFound reports whether a response counts toward the probe-burst
// limit: a 404, or a hard or probe match whatever the answer. A match on a
// burst-mode rule (an admin page) counts only as a 404, since real admins
// open those pages.
func burstNotFound(status int, v *guardVerdict) bool {
	if status == http.StatusNotFound {
		return true
	}
	if v == nil || v.rule.Mode == edgeguard.ModeBurst {
		return false
	}
	return v.rule.Tier == reqrec.TierHard || v.rule.Tier == reqrec.TierProbe
}

// burstIconPath reports whether path names a site icon that link-preview
// fetchers, monitors and home-screen shortcuts ask for on their own:
// favicon.ico or favicon.png/.svg, favicon-*.png, and apple-touch-icon*.png,
// in any directory, any case. A miss on one never counts toward a trip
// (Paul, #491 calibration, 2026-11-14): on 2026-11-13 a fetcher tripped four
// times on one app collecting nothing but missing icons. A scanner gains
// nothing from it, since an icon is never a catalogue path.
func burstIconPath(path string) bool {
	name := strings.ToLower(path[strings.LastIndexByte(path, '/')+1:])
	switch name {
	case "favicon.ico", "favicon.png", "favicon.svg":
		return true
	}
	if strings.HasPrefix(name, "favicon-") && strings.HasSuffix(name, ".png") {
		return true
	}
	return strings.HasPrefix(name, "apple-touch-icon") && strings.HasSuffix(name, ".png")
}

// noteBurst counts one answered request toward the probe-burst limit, from
// the observer defer of the box that saw the visitor's own headers: a
// request the guard ran for, that no browser sent (every current browser
// sends Sec-Fetch-Mode on every request, scanners do not), and that is a
// not-found by burstNotFound, and not a missing site icon (burstIconPath).
// A far edge's asset fill this box acknowledged
// is the far edge's to count. On a trip it mints the trip's code once,
// files the trip record and tells the other edges.
func (e *Edge) noteBurst(rt registry.Route, r *http.Request, status int, out *outcome) {
	if e.burst == nil || out == nil || out.guard == nil || out.assetFill {
		return
	}
	if status == 0 {
		status = http.StatusOK // nothing written: net/http answers 200
	}
	if !burstNotFound(status, out.guard.verdict) {
		return
	}
	if out.guard.verdict == nil && burstIconPath(r.URL.Path) {
		return
	}
	if _, browser := r.Header["Sec-Fetch-Mode"]; browser {
		return
	}
	client, ok := ratelimit.ClientKey(clientIP(r))
	if !ok {
		return
	}
	tripped, until := e.burst.note(burstAppKey(rt), client)
	if !tripped {
		return
	}
	ref := e.mintRef(reqrec.TierBurst, edgeguard.BurstRule.ID)
	if rec := e.requestRecords.Load(); rec != nil && !e.demoUnrecorded(rt, r) {
		rec.Trip(reqrec.Trip{Response: requestResponse(rt, r, status), Until: until, Ref: ref})
	}
	e.sendBurstNotices(client, until, ref)
}

// writeGuardBlock writes the block page: a plain 404 that says no more than
// a missing page would, with the reference code in a header and in the
// body, so the visitor can pass it to the site's owner. It is never cached:
// a code names one request.
func writeGuardBlock(w http.ResponseWriter, code string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Carlos-Ref", code)
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprintf(w, "Not found.\n\nIf you expected a page here, send this reference to the site's owner: %s", code)
	io.WriteString(w, "\n")
}
