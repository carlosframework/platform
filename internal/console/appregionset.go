package console

// Changing an existing app's region (Paul, 2026-10-26): `carlos apps region`
// and the Region control on the app's Settings > General page. The stored
// region (apps.region) is ONLY the default for the app's new instances:
// nothing reads it to place an instance that exists, so a change moves
// nothing. Its readers: the instance create door (apiinstances.go, a create
// naming no region), the app_default answer on /regions that deploy
// --region and canary --region compare against (regiondefault.go), the
// region labels (regionfacts.go) and the placement discrepancy log
// (regiondrift.go, which reads region_set_at).
//
// Who may: an owner of the account, or a deployment operator (an owner of
// the ops account, or an address on CARLOS_SYSTEM_OPERATORS:
// platformOperator), who need not be a member. A member is refused, and a
// service credential never reaches the door (svcrole.Set{}). Every refusal
// comes before the write, and the write is SQLite only: no bucket object
// and no serial bump, because no box reads apps.region.
//
// The switch: the write is allowed with CONSOLE_APP_REGIONS off. The create
// door honours the stored region with the switch off (apiinstances.go), and
// Paul accepted writing it with the switch off for member moves (member
// moves design §18, Q5), so the value is used either way.

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
)

// appRegionSetCopy is every string this file adds (deck
// docs/superpowers/notes/copy-app-region-set.md; approved by delegation,
// Luna pass 2026-10-26, docs/superpowers/specs/LUNA-COPY-RESULT-APP-REGION-SET.md).
type appRegionSetCopyStrings struct {
	NotOwner       string // AR-1
	InTrash        string // AR-2: app
	OnFleet        string // AR-3: app, fleet name
	Pooled         string // AR-4: app
	NoRegion       string // AR-5
	NotOffered     string // AR-6: code, list
	NotOfferedNone string // AR-6b: code
	NotAllowed     string // AR-7: code, list
	NotAllowedNone string // AR-7b: code
	ClaimOff       string // AR-21
	NoHome         string // AR-22
	Unavailable    string // AR-19: code, reason text (R-*)
	Unconfirmed    string // AR-20: code
	Changed        string // AR-8
	PolicyUnread   string // AR-9
	OptionsUnread  string // AR-9b
	WriteFailed    string // AR-10
	AuditChanged   string // AR-11: app, old label, new label
	SourceChanged  string // AR-12
	FlashChanged   string // AR-13: new label
	FlashSame      string // AR-14: label
	ControlLabel   string // AR-15
	ControlButton  string // AR-16
	ControlNote    string // AR-17
}

var appRegionSetCopy = appRegionSetCopyStrings{
	NotOwner:       "only an account owner or a deployment operator can change an app's region",
	InTrash:        "%s is in the Trash. restore it before you change its region",
	OnFleet:        "%s runs on your fleet %s, which decides where its instances run. use carlos apps place to change that",
	Pooled:         "%s starts its instances in a pool, so an app region would not be used. nothing was changed",
	NoRegion:       "name the region to set, for example --set uk",
	NotOffered:     "region %s is not offered by this platform. choose from: %s",
	NotOfferedNone: "region %s is not offered by this platform right now",
	NotAllowed:     "region %s cannot be used by this app's instances. allowed: %s",
	NotAllowedNone: "region %s cannot be used by this app's instances, and none of the regions this app can use is offered right now",
	ClaimOff:       "changing an app's region is not supported on a console with host claims on",
	NoHome:         "this console names no home region (CONSOLE_HOME_REGION is unset), so an app's region cannot be changed",
	Unavailable:    "region %s can't start new instances right now (%s), so the app's region was not changed",
	Unconfirmed:    "could not confirm that region %s can start new instances, so the app's region was not changed. try again",
	Changed:        "this app's region changed while this ran. run it again",
	PolicyUnread:   "could not read this app's instance policy, so its region was not changed. try again",
	OptionsUnread:  "could not read the regions this platform offers, so the app's region was not changed. try again",
	WriteFailed:    "could not change this app's region. nothing was changed. try again",
	AuditChanged:   "changed %s's region from %s to %s",
	SourceChanged:  "Changed after the app was created.",
	FlashChanged:   "New instances now start in %s. Existing instances stay where they are.",
	FlashSame:      "This app's region is already %s.",
	ControlLabel:   "Region for new instances",
	ControlButton:  "Change region",
	ControlNote:    "Changing the region moves nothing. Only instances created after the change start in the new region.",
}

// appRegionView is the door's answer. region is the display code (the
// home's name for the home), label its region label.
type appRegionView struct {
	App           string `json:"app"`
	Region        string `json:"region"`
	Label         string `json:"label"`
	Source        string `json:"source,omitempty"`
	Fleet         string `json:"fleet,omitempty"`
	Previous      string `json:"previous,omitempty"`
	PreviousLabel string `json:"previous_label,omitempty"`
	Changed       bool   `json:"changed"`
}

// appRegionCaller resolves the account a person may read or change an app's
// region in. A deployment operator reaches any account by an exact sqid
// (?exact=sqid, which the CLI always sends); anyone else, and any other
// reference, goes through apiPrincipalAccount, so a name is only ever
// matched against the caller's own memberships and a sqid can never take
// over a name (apicli.go's symmetric resolution), so an unknown account and someone
// else's are the family's byte-identical 404. write adds the owner rule
// (apiOwnerAccountFor's: a member gets a 403, since membership is already
// proved). A service principal never gets here (the route allows no role);
// it is refused again here all the same.
func (s *Server) appRegionCaller(w http.ResponseWriter, r *http.Request, write bool) (addr string, acct *Account, ok bool) {
	p, pok := principalFrom(r.Context())
	if !pok || p.Kind != PrincipalUser {
		http.NotFound(w, r)
		return "", nil, false
	}
	if s.principalPlatformOperator(p) && exactSqidAsked(r) {
		a, err := s.store.AccountBySqid(r.PathValue("account"))
		if err != nil {
			log.Printf("console: app region: account: %v", err)
			jsonError(w, http.StatusInternalServerError, "could not load accounts")
			return "", nil, false
		}
		if a != nil {
			return p.Address, a, true
		}
		// No such account: the member path answers the family's 404.
	}
	p, acct, ok = s.apiPrincipalAccount(w, r)
	if !ok {
		return "", nil, false
	}
	if write && acct.Role != RoleOwner && !s.principalPlatformOperator(p) {
		jsonError(w, http.StatusForbidden, appRegionSetCopy.NotOwner)
		return "", nil, false
	}
	return p.Address, acct, true
}

// exactSqidAsked is the ?exact=sqid switch (--account-id, and every
// reference the CLI has resolved), read as apiPrincipalAccount reads it.
func exactSqidAsked(r *http.Request) bool {
	v, _ := url.ParseQuery(r.URL.RawQuery)
	return v.Get("exact") == "sqid"
}

// appRegionApp is the {app} half: a live app and the incarnation the
// request found, or the Trash refusal for a trashed one (the caller may
// already see the Trash), else the bare 404.
func (s *Server) appRegionApp(w http.ResponseWriter, r *http.Request, acct *Account) (string, AppIncarnation, bool) {
	app := r.PathValue("app")
	inc, live, err := s.store.AppIncarnationContext(r.Context(), acct.ID, app)
	if err != nil {
		log.Printf("console: app region %s/%s: has app: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusInternalServerError, msgAppRegionUnreadable)
		return "", AppIncarnation{}, false
	}
	if live {
		if s.refuseLinkedJSON(w, r, acct, app) {
			return "", AppIncarnation{}, false
		}
		return app, inc, true
	}
	trashed, err := s.store.HasTrashedAppIn(acct.ID, app)
	if err != nil {
		log.Printf("console: app region %s/%s: has trashed app: %v", acct.Sqid, app, err)
	}
	if err == nil && trashed {
		jsonError(w, http.StatusConflict, fmt.Sprintf(appRegionSetCopy.InTrash, app))
		return "", AppIncarnation{}, false
	}
	http.NotFound(w, r)
	return "", AppIncarnation{}, false
}

// handleAPIAppRegionGet is GET /api/cli/apps/{account}/{app}/region: the
// stored region and its label, or the fleet that governs. SQLite and the
// registry only.
func (s *Server) handleAPIAppRegionGet(w http.ResponseWriter, r *http.Request) {
	_, acct, ok := s.appRegionCaller(w, r, false)
	if !ok {
		return
	}
	app, _, ok := s.appRegionApp(w, r, acct)
	if !ok {
		return
	}
	// The same placement the change door refuses on (appPolicy's
	// appPlacement: the stored column, else the registry's legacy rows).
	placed := ""
	reg, err := openRegistry(s.cfg.Registry)
	if err == nil {
		placed, err = s.appPlacement(reg, acct, app)
	}
	if err != nil {
		log.Printf("console: app region %s/%s: placement: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, msgAppRegionUnreadable)
		return
	}
	if name, ok := registry.FleetPlacement(placed); ok {
		l := regionlabel.ForCode(placed, s.regionHome(), s.regionNames())
		writeJSON(w, http.StatusOK, appRegionView{App: app, Region: l.Code, Label: l.Text, Fleet: name})
		return
	}
	region, source, err := s.appRegion(r.Context(), acct.ID, app)
	if err != nil {
		log.Printf("console: app region %s/%s: read: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, msgAppRegionUnreadable)
		return
	}
	l := regionlabel.ForCode(region, s.regionHome(), s.regionNames())
	writeJSON(w, http.StatusOK, appRegionView{App: app, Region: l.Code, Label: l.Text, Source: source})
}

// handleAPIAppRegionSet is PUT /api/cli/apps/{account}/{app}/region with
// {"region": "<code>"}.
func (s *Server) handleAPIAppRegionSet(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.appRegionCaller(w, r, true)
	if !ok {
		return
	}
	app, inc, ok := s.appRegionApp(w, r, acct)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. Wait a minute and try again")
		return
	}
	var req struct {
		Region string `json:"region"`
	}
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	v, ref := s.setAppRegion(ctx, acct, app, inc, req.Region, addr, "cli")
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// setAppRegion is both doors' mechanism. Every refusal is checked before
// the write. found is the incarnation the request resolved: the write holds
// the app lock (which a rename, purge, trash or create also takes), checks
// that the name still names that incarnation, and lands on it and the
// region it read, or not at all. via is appended to the audit line ("cli"
// or "" for the browser).
func (s *Server) setAppRegion(ctx context.Context, acct *Account, app string, found AppIncarnation, raw, addr, via string) (appRegionView, *doorRefusal) {
	if ref := s.demoMutationRefusal(ctx, acct, app); ref != nil {
		return appRegionView{}, ref
	}
	// A born-HA app's region is its pool's region (G6 Task 4), decided from
	// the ROW: before its enable it has no manifest, which appPolicy reads
	// as unrestricted. This is the early, clear answer; a name recreated as
	// HA after it is caught by the incarnation check under the app lock
	// below and by Store.SetAppRegion's ha_pool = '' condition.
	switch pool, _, err := s.store.AppHAPool(ctx, acct.ID, app); {
	case err != nil:
		log.Printf("console: app region %s/%s: HA pool: %v", acct.Sqid, app, err)
		return appRegionView{}, &doorRefusal{Status: http.StatusBadGateway, Msg: msgAppRegionUnreadable}
	case pool != "":
		return appRegionView{}, &doorRefusal{Status: http.StatusConflict, Msg: haCopyRegionLocked}
	}
	// A host-claim console gates every app-row write through a claim
	// operation, and this one has none: refused before anything is read
	// (host claims are shelved; claimRenameUnsupportedMsg is the precedent).
	if s.cfg.HostClaim {
		return appRegionView{}, &doorRefusal{Status: http.StatusConflict, Msg: appRegionSetCopy.ClaimOff}
	}
	// With no home named, the home has no code to choose, so a change away
	// from it could never be undone here.
	if s.regionHome() == "" {
		return appRegionView{}, &doorRefusal{Status: http.StatusConflict, Msg: appRegionSetCopy.NoHome}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return appRegionView{}, &doorRefusal{Status: http.StatusBadRequest, Msg: appRegionSetCopy.NoRegion}
	}
	// Until the start-up check passes, regionCands cannot say which regions
	// the history covers, so a region stored now could be one it refuses.
	if _, pending := s.appRegionsNow(ctx); pending {
		return appRegionView{}, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgAppRegionsPending}
	}
	code := s.homeRegionIn(raw)
	choices, ref := s.appRegionChoices(ctx)
	if ref != nil {
		return appRegionView{}, ref
	}
	if (code != "" && !provision.ValidRegion(code)) || !slices.Contains(choices, s.homeRegionOut(code)) {
		if len(choices) == 0 {
			return appRegionView{}, &doorRefusal{Status: http.StatusBadRequest, Msg: fmt.Sprintf(appRegionSetCopy.NotOfferedNone, raw)}
		}
		return appRegionView{}, &doorRefusal{Status: http.StatusBadRequest, Msg: fmt.Sprintf(appRegionSetCopy.NotOffered, raw, strings.Join(choices, ", "))}
	}
	// The region must also be able to take an instance now, by the same
	// positive test the create door puts an app-derived region to
	// (apiinstances.go): otherwise every create naming no region would be
	// refused after the change. The home needs no evidence.
	if code != "" {
		snap, err := s.liveEdges(ctx)
		if err != nil || !snap.EvidenceComplete() {
			if err != nil {
				log.Printf("console: app region %s/%s: read edges: %v", acct.Sqid, app, err)
			}
			return appRegionView{}, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: fmt.Sprintf(appRegionSetCopy.Unconfirmed, raw)}
		}
		reason := "absent"
		if c, ok := findCandidate(s.regionCands(snap), code); ok {
			reason = c.unavailableReason()
		}
		if reason != "" {
			return appRegionView{}, &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(appRegionSetCopy.Unavailable, raw, reasonText(reason))}
		}
	}
	pol := s.appPolicy(ctx, acct, app)
	switch {
	case pol.State == policyUnreadable:
		return appRegionView{}, &doorRefusal{Status: http.StatusBadGateway, Msg: appRegionSetCopy.PolicyUnread}
	case pol.Placed != "":
		name, _ := strings.CutPrefix(pol.Placed, "fleet/")
		return appRegionView{}, &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(appRegionSetCopy.OnFleet, app, name)}
	case pol.pooled():
		return appRegionView{}, &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(appRegionSetCopy.Pooled, app)}
	case !pol.allows(code):
		var allowed []string
		for _, c := range choices {
			if pol.allows(s.homeRegionIn(c)) {
				allowed = append(allowed, c)
			}
		}
		if len(allowed) == 0 {
			return appRegionView{}, &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(appRegionSetCopy.NotAllowedNone, raw)}
		}
		return appRegionView{}, &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(appRegionSetCopy.NotAllowed, raw, strings.Join(allowed, ", "))}
	}

	if appRegionAdmitted != nil {
		appRegionAdmitted(acct.Sqid, app)
	}
	defer s.lockApp(acct.Sqid, app)()
	inc, live, err := s.store.AppIncarnationContext(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: app region %s/%s: incarnation: %v", acct.Sqid, app, err)
		return appRegionView{}, &doorRefusal{Status: http.StatusInternalServerError, Msg: appRegionSetCopy.WriteFailed}
	}
	if !live || inc != found {
		return appRegionView{}, &doorRefusal{Status: http.StatusConflict, Msg: appRegionSetCopy.Changed}
	}
	from, fromSource, err := s.store.AppRegion(acct.ID, app)
	if err != nil {
		log.Printf("console: app region %s/%s: read: %v", acct.Sqid, app, err)
		return appRegionView{}, &doorRefusal{Status: http.StatusBadGateway, Msg: msgAppRegionUnreadable}
	}
	home, names := s.regionHome(), s.regionNames()
	newLabel := regionlabel.ForCode(code, home, names)
	v := appRegionView{App: app, Region: s.homeRegionOut(code), Label: newLabel.Text, Source: "changed"}
	if from == code {
		v.Source = fromSource
		return v, nil
	}
	oldLabel := regionlabel.ForCode(from, home, names)
	ok, err := s.store.SetAppRegion(ctx, acct.ID, app, inc, from, code, time.Now())
	if err != nil {
		log.Printf("console: app region %s/%s: write: %v", acct.Sqid, app, err)
		return appRegionView{}, &doorRefusal{Status: http.StatusInternalServerError, Msg: appRegionSetCopy.WriteFailed}
	}
	if !ok {
		return appRegionView{}, &doorRefusal{Status: http.StatusConflict, Msg: appRegionSetCopy.Changed}
	}
	detail := fmt.Sprintf(appRegionSetCopy.AuditChanged, app, oldLabel.Text, newLabel.Text)
	if via != "" {
		detail += " (" + via + ")"
	}
	s.audit(acct, app, addr, "region", detail)
	v.Previous, v.PreviousLabel, v.Changed = s.homeRegionOut(from), oldLabel.Text, true
	return v, nil
}

// appRegionChoices is the regions an app's region may be set to, as display
// codes, sorted: exactly the list the create door's explicit --region
// accepts (explicitChoices: the home, and every published region that is
// armed, hosting and not without the secrets key). One read of the edges
// files, per change; never on a page view.
func (s *Server) appRegionChoices(ctx context.Context) ([]string, *doorRefusal) {
	if s.cfg.Releases == nil {
		return nil, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: appRegionSetCopy.OptionsUnread}
	}
	return s.explicitChoices(s.readExplicitGate(ctx)), nil
}

// appRegionPageChoices is the Region control's options: the home and every
// code the console's region name map knows (regionnames.go), held in memory,
// so a page view reads no store. The door checks the choice when it is sent.
func (s *Server) appRegionPageChoices() []regionOption {
	home, names := s.regionHome(), s.regionNames()
	set := map[string]bool{}
	if home != "" {
		set[home] = true
	}
	for _, c := range names.Codes() {
		set[c] = true
	}
	out := make([]regionOption, 0, len(set))
	for c := range set {
		out = append(out, regionOption{Value: c, Label: regionlabel.ForCode(s.homeRegionIn(c), home, names).Text})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Value < out[j].Value })
	return out
}

// AppRegionSetCopy hands the Region control its strings.
func (p page) AppRegionSetCopy() appRegionSetCopyStrings { return appRegionSetCopy }

// canSetAppRegion is the browser's form of the rule: an owner, or a
// deployment operator. The browser reaches only accounts the person is a
// member of (accountApp), so an operator who is no member uses the CLI.
func (s *Server) canSetAppRegion(addr, role string) bool {
	return role == RoleOwner || s.platformOperator(addr)
}

// handleAppRegionSet is POST /a/{sqid}/apps/{app}/region, the Settings >
// General control: session, CSRF, then the owner-or-operator rule, whose
// refusal is the same 404 a non-member gets.
func (s *Server) handleAppRegionSet(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, app, found, ok := s.accountAppIncarnation(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if !s.canSetAppRegion(addr, role) {
		http.NotFound(w, r)
		return
	}
	if s.cfg.HostClaim {
		s.renderMessage(w, r, http.StatusConflict, "Not available", appRegionSetCopy.ClaimOff)
		return
	}
	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		http.Redirect(w, r, appSettingsURL(acct.Sqid, app, "general"), http.StatusSeeOther)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	v, ref := s.setAppRegion(ctx, acct, app, found, r.FormValue("region"), addr, "")
	if ref != nil {
		back("err", sentenceCase(ref.Msg))
		return
	}
	if !v.Changed {
		back("ok", fmt.Sprintf(appRegionSetCopy.FlashSame, v.Label))
		return
	}
	back("ok", fmt.Sprintf(appRegionSetCopy.FlashChanged, v.Label))
}

// accountAppIncarnation is accountApp whose existence check IS the
// incarnation read: the app the browser door resolves, before it reads the
// form body, is the one setAppRegion must find again under its locks.
// Every answer is accountApp's, byte for byte.
func (s *Server) accountAppIncarnation(w http.ResponseWriter, r *http.Request) (addr, raw string, acct *Account, role, app string, inc AppIncarnation, ok bool) {
	addr, raw, acct, role, ok = s.account(w, r)
	if !ok {
		return "", "", nil, "", "", AppIncarnation{}, false
	}
	app = r.PathValue("app")
	inc, live, err := s.store.AppIncarnationContext(r.Context(), acct.ID, app)
	if err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not read your apps. Please try again.")
		return "", "", nil, "", "", AppIncarnation{}, false
	}
	if !live {
		s.renderMessage(w, r, http.StatusNotFound, "Not found", "No such app here.")
		return "", "", nil, "", "", AppIncarnation{}, false
	}
	if s.refuseLinkedPage(w, r, acct, app) {
		return "", "", nil, "", "", AppIncarnation{}, false
	}
	return addr, raw, acct, role, app, inc, true
}

// sentenceCase capitalizes a door message's first letter for a flash.
func sentenceCase(msg string) string {
	if msg == "" || msg[0] < 'a' || msg[0] > 'z' {
		return msg
	}
	return strings.ToUpper(msg[:1]) + msg[1:]
}

// appRegionAdmitted, when set (tests only; nil in production), runs in
// setAppRegion after every check against the admitted app and before the
// app lock, so a test can change the name under a request that holds no
// lock (the backfillPlacementLocked precedent, sealkey.go).
var appRegionAdmitted func(sqid, app string)
