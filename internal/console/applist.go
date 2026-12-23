package console

import (
	"context"
	"errors"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The account home's app list: personal stars, the temporary apps' expiry
// and the owner's Extend form. Stars are one person's bookmarks in one
// account; they grant nothing and change nothing about the app.

type appListRefusals struct {
	// ExtendExpired: the app's expiry has passed, but the expiry pass has
	// not trashed it yet.
	ExtendExpired string
	// ExtendAtLimit: the expiry is already 30 days from now, so no choice
	// moves it later.
	ExtendAtLimit string
	ExtendSuccess string
	ExtendFailed  string
	StarFailed    string
}

var approvedAppListRefusals = appListRefusals{
	ExtendExpired: "This app has expired and cannot be extended.",
	ExtendAtLimit: "This app is already set to expire 30 days from now.",
	ExtendSuccess: "{app} now expires {date}.",
	ExtendFailed:  "Could not extend this app's expiry. Please try again.",
	StarFailed:    "Could not save this app's star. Please try again.",
}

// extendDays are the Extend form's choices. Anything else is refused.
var extendDays = map[string]int{"1": 1, "7": 7, "30": 30}

// maxAppFilter bounds the q filter: an app name is at most 63 bytes and a
// host at most 253.
const maxAppFilter = 256

func (s *Store) migrateAppStars() error {
	// Keyed by the app row's lifetime, not its name: a rename keeps the star,
	// and a purged app's name taken again by a new app does not inherit it.
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS app_stars (
  account_id INTEGER NOT NULL,
  address    TEXT NOT NULL,
  lifetime   TEXT NOT NULL,
  starred_at INTEGER NOT NULL,
  PRIMARY KEY (account_id, address, lifetime)
);`)
	return err
}

// SetAppStar records the desired state: on stars, off unstars. Repeating
// either is a no-op.
func (s *Store) SetAppStar(accountID int64, address, lifetime string, on bool, now time.Time) error {
	if lifetime == "" {
		return errors.New("console: app has no lifetime id")
	}
	if on {
		_, err := s.db.Exec(`INSERT INTO app_stars (account_id, address, lifetime, starred_at) VALUES (?, ?, ?, ?)
ON CONFLICT (account_id, address, lifetime) DO NOTHING`, accountID, address, lifetime, now.Unix())
		return err
	}
	_, err := s.db.Exec(`DELETE FROM app_stars WHERE account_id = ? AND address = ? AND lifetime = ?`, accountID, address, lifetime)
	return err
}

// StarredLifetimes is the set of app lifetimes address has starred in the
// account.
func (s *Store) StarredLifetimes(ctx context.Context, accountID int64, address string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT lifetime FROM app_stars WHERE account_id = ? AND address = ?`, accountID, address)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return nil, err
		}
		out[l] = true
	}
	return out, rows.Err()
}

// partitionApps splits the rows into the page's four lists. The viewer's
// starred apps come first, in a list of their own whatever their state, so
// a star always pins an app to the top. Of the rest, temporary apps keep
// their own list whatever their state, so the expiry stays in view;
// permanent apps never deployed go to a compact list; the deployed list
// holds the others. Starred and deployed put the apps that need attention
// first; every group keeps its given order.
func partitionApps(rows []appRow) (starred, deployed, temporary, undeployed []appRow) {
	var starAttention, attention []appRow
	for _, r := range rows {
		switch {
		case r.Starred && r.Verdict == "attention":
			starAttention = append(starAttention, r)
		case r.Starred:
			starred = append(starred, r)
		case !r.ExpiresAt.IsZero():
			temporary = append(temporary, r)
		case r.Verdict == "notdeployed":
			undeployed = append(undeployed, r)
		case r.Verdict == "attention":
			attention = append(attention, r)
		default:
			deployed = append(deployed, r)
		}
	}
	return append(starAttention, starred...), append(attention, deployed...), temporary, undeployed
}

// listStates is what the app list knows about its apps beyond their routes.
type listStates struct {
	copyReadings
	pending map[string][]PendingChangeView
	// complete is false when a reading failed or did not arrive in time:
	// nothing then says an app is fine that nobody could look at.
	complete bool
}

// readListStates reads every app's copies in one pass, and the changes
// waiting for approval.
func (s *Server) readListStates(ctx context.Context, acct *Account, views []AppView) listStates {
	read := s.readCopies(ctx, acct, views, appsReadTimeout)
	out := listStates{pending: map[string][]PendingChangeView{}}
	apps, err := s.store.appsWithPendingChanges(ctx, acct.ID, s.now())
	pendingOK := err == nil
	for i := range views {
		v := &views[i]
		if !apps[v.App] {
			continue
		}
		pcs, perr := s.store.PendingChangesForContext(ctx, acct.ID, v.App, s.now())
		if perr != nil {
			err, pendingOK = perr, false
			continue
		}
		out.pending[v.App] = s.pendingChangeViews(ctx, pcs, v.Pipeline, v.Channels)
	}
	if err != nil {
		log.Printf("console: app list %s: pending changes: %v", acct.Sqid, err)
	}
	out.copyReadings = read()
	out.complete = out.swept && pendingOK
	return out
}

// judge gives a row its state from what its copies report. A copy counts as
// down only on somebody's word (tallyCopies), so what the hub or a box says
// stands without the sweep; for the rest a row then keeps what summarize
// could tell from the routes.
func (l listStates) judge(row *appRow, v *AppView, acct, base, viewer string, now time.Time) {
	tallies := tallyCopies(v, acct, l.copyReadings)
	row.Version = runningVersions(tallies, v)
	row.iconSite = iconSiteOf(v, acct, tallies, l.copyReadings, now)
	pending := l.pending[row.App]
	row.Approval = len(pending) > 0
	problems := appProblems(v, acct, tallies, waitingOn(pending, viewer))
	row.Needs = listNeeds(row.App, base, v.liveChannel(), viewer, problems, now)
	row.Unseen = v.blind()
	if row.Verdict == "notdeployed" {
		if v.partial {
			row.Verdict, row.VerdictLabel = "unknown", healthUnknown
		}
		return
	}
	broken, unknown, starting := false, false, false
	for _, p := range problems {
		broken = broken || p.Kind != problemApproval
	}
	for _, t := range tallies {
		unknown = unknown || t.Unknown > 0
		starting = starting || t.Starting > 0
		row.Unseen = row.Unseen || t.Unsampled+t.Starting+t.Unversioned > 0 || t.Asleep > sum(t.Resting)
	}
	row.Unseen = row.Unseen || unknown || v.unreadDomains(acct) > 0
	switch {
	case broken:
		row.Verdict, row.VerdictLabel = "attention", "Needs attention"
	case !l.swept:
	case unknown:
		row.Verdict, row.VerdictLabel = "unknown", "Can't tell right now"
	case starting:
		// Not up yet: summarize's word for it stands.
	default:
		row.Verdict, row.VerdictLabel = "ok", "Deployed"
	}
}

// runningVersions is the versions the live copies serve, or wake on when none
// is awake, or the ones on any channel when nothing is live. "" when nobody
// says.
func runningVersions(tallies map[string]*copyTally, v *AppView) string {
	t := tallies[v.liveChannel()]
	if t == nil {
		for _, name := range slices.Sorted(maps.Keys(tallies)) {
			t = tallies[name]
			break
		}
	}
	if t == nil {
		return ""
	}
	if t.Up == 0 {
		return t.restsOn()
	}
	return hostList(names(t.Versions))
}

// Lamp and State are the row's one status: a lamp's tone and its words.
func (r appRow) Lamp() string {
	switch {
	case r.Verdict == "attention":
		return "bad"
	case r.Verdict == "notdeployed":
		return "off"
	case r.Approval:
		return "wait"
	case r.Verdict == "unknown":
		return "unknown"
	}
	return "ok"
}

func (r appRow) State() string {
	if r.Lamp() == "wait" {
		return stateCopy["lead.approval"]
	}
	return r.VerdictLabel
}

// appsHead is the list's heading and its "needs you" panel. It says all is
// well only when every app was looked at and every one is.
func appsHead(rows []appRow, complete bool) ([]needItem, pageHead) {
	var needs []needItem
	n, apps := map[string]int{}, 0
	for _, r := range rows {
		complete = complete && !r.Unseen
		n[r.Lamp()]++
		if len(r.Needs) > 0 {
			apps++
		}
		needs = append(needs, r.Needs...)
	}
	slices.SortStableFunc(needs, func(a, b needItem) int { return strings.Compare(a.Tone, b.Tone) })
	h := pageHead{Title: stateCopy["list.plain"]}
	switch {
	case apps > 0 && len(rows) == 1:
		h.Title = say("list.need.only", "app", rows[0].App)
	case apps > 0:
		h.Title = sayN("list.need", apps, "total", strconv.Itoa(len(rows)))
	case complete && n["bad"]+n["unknown"]+n["wait"] == 0 && n["ok"] > 0:
		h.Title = stateCopy["list.fine"]
	}
	var counts []string
	for _, c := range []struct{ lamp, tmpl string }{
		{"ok", approvedAppListCopy.CountDeployed}, {"unknown", approvedAppListCopy.CountUnknown}, {"off", approvedAppListCopy.CountNotDeployed},
	} {
		if k := n[c.lamp]; k > 0 {
			counts = append(counts, strings.ReplaceAll(c.tmpl, "{n}", strconv.Itoa(k)))
		}
	}
	h.Line = strings.Join(counts, ", ")
	return needs, h
}

// fillAppLists marks p.Apps with their icons, the viewer's stars and each
// temporary app's expiry, then fills the page's four lists from the rows q keeps.
// p.Apps stays every live app, so the page can tell "no apps" from "no
// matches". icons were read before the rows were (queueIconLook).
func (s *Server) fillAppLists(ctx context.Context, p *page, acct *Account, icons map[string]AppIcon, addr, q string) error {
	lives, err := s.store.AppLivesIn(ctx, acct.ID)
	if err != nil {
		return err
	}
	stars, err := s.store.StarredLifetimes(ctx, acct.ID, addr)
	if err != nil {
		return err
	}
	lifeOf := make(map[string]AppLife, len(lives))
	for _, l := range lives {
		lifeOf[l.App] = l
	}
	for i := range p.Apps {
		l, ok := lifeOf[p.Apps[i].App]
		if !ok {
			continue
		}
		p.Apps[i].Icon = appIconURL(acct.Sqid, l.App, icons[l.App])
		s.queueIconLook(acct, l.App, icons[l.App], p.Apps[i].iconSite)
		p.Apps[i].Starred = l.Lifetime != "" && stars[l.Lifetime]
		if l.Temporary() {
			p.Apps[i].ExpiresAt = time.Unix(l.ExpiresAt, 0).UTC()
		}
	}
	p.AppFilter = appFilter(q)
	p.StarredApps, p.DeployedApps, p.TemporaryApps, p.UndeployedApps = partitionApps(filterApps(p.Apps, p.AppFilter))
	return nil
}

// appFilter reads the q filter: trimmed, lower-cased, bounded.
func appFilter(q string) string {
	q = strings.ToLower(strings.TrimSpace(q))
	if len(q) > maxAppFilter {
		q = q[:maxAppFilter]
	}
	return q
}

// filterApps keeps the rows whose name or host contains q. An empty q keeps
// every row.
func filterApps(rows []appRow, q string) []appRow {
	if q == "" {
		return rows
	}
	var out []appRow
	for _, r := range rows {
		if strings.Contains(strings.ToLower(r.App), q) || strings.Contains(strings.ToLower(r.URL), q) {
			out = append(out, r)
		}
	}
	return out
}

// accountHomeURL is where the star and Extend forms return to, carrying the
// filter the form posted. The path is built here, never taken from the
// request, so it cannot leave the console.
func accountHomeURL(sqid, q string) string {
	u := "/a/" + url.PathEscape(sqid) + "/"
	if q = appFilter(q); q != "" {
		u += "?" + url.Values{"q": {q}}.Encode()
	}
	return u
}

// handleAppStar is POST /a/{sqid}/apps/{app}/star: any member, CSRF,
// starred=true or false as the desired state. The star is the viewer's own,
// so a member cannot change anyone else's.
func (s *Server) handleAppStar(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, _, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	var on bool
	switch r.FormValue("starred") {
	case "true":
		on = true
	case "false":
	default:
		s.renderMessage(w, r, http.StatusBadRequest, "Refused", "That request could not be read.")
		return
	}
	life, err := s.store.AppLife(acct.ID, app)
	if err == nil && (life == nil || life.Trashed()) {
		// Trashed or purged since accountApp looked.
		s.renderMessage(w, r, http.StatusNotFound, "Not found", "No such app here.")
		return
	}
	if err == nil {
		err = s.store.SetAppStar(acct.ID, addr, life.Lifetime, on, time.Now())
	}
	if err != nil {
		log.Printf("console: star %s/%s: %v", acct.Sqid, app, err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", approvedAppListRefusals.StarFailed)
		return
	}
	http.Redirect(w, r, accountHomeURL(acct.Sqid, r.FormValue("q")), http.StatusSeeOther)
}

var (
	errTemporaryExpired = errors.New("console: the app's expiry has passed")
	errExpiryAtLimit    = errors.New("console: the app's expiry is already at the limit")
)

// extendAppExpiry moves a live temporary app's expiry later by days, from
// the current expiry, but never past temporaryTTLMax from now. It never
// moves an expiry earlier, and refuses an app whose expiry has passed: the
// expiry pass owns that app now. It holds the app lock and settles first,
// exactly as setAppTTL does, so it serialises with keep, ttl, restore, trash
// and the expiry pass.
func (s *Server) extendAppExpiry(ctx context.Context, acct *Account, app string, days int, now time.Time) (time.Time, error) {
	h, unhold := s.holdSigninShape() // before the app lock (spec §4.3), for the settle
	defer unhold()
	defer s.lockApp(acct.Sqid, app)()
	life, err := s.temporaryLive(ctx, h, acct, app, now)
	if err != nil {
		return time.Time{}, err
	}
	cur := time.Unix(life.ExpiresAt, 0)
	if !cur.After(now) {
		return time.Time{}, errTemporaryExpired
	}
	exp := cur.Add(time.Duration(days) * 24 * time.Hour)
	if limit := now.Add(temporaryTTLMax).Truncate(time.Second); exp.After(limit) {
		exp = limit
	}
	if !exp.After(cur) {
		return time.Time{}, errExpiryAtLimit
	}
	ok, err := s.store.SetAppExpiryContext(ctx, acct.ID, app, exp)
	if err != nil {
		return time.Time{}, err
	}
	if !ok {
		return time.Time{}, errTemporaryInTrash
	}
	return exp, nil
}

// handleAppExtend is POST /a/{sqid}/apps/{app}/extend, the app list's
// Extend form: owners only, CSRF, days=1, 7 or 30. No passkey step: like
// Keep, it only delays the app's deletion.
func (s *Server) handleAppExtend(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if role != RoleOwner {
		http.NotFound(w, r)
		return
	}
	days, ok := extendDays[r.FormValue("days")]
	if !ok {
		s.renderMessage(w, r, http.StatusBadRequest, "Refused", "That request could not be read.")
		return
	}
	back := func(kind, msg string) {
		if msg != "" {
			s.setFlash(w, kind, msg)
		}
		http.Redirect(w, r, appSettingsURL(acct.Sqid, app, "general"), http.StatusSeeOther)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	exp, err := s.extendAppExpiry(ctx, acct, app, days, time.Now())
	switch {
	case err == nil:
	case errors.Is(err, errNotTemporary):
		back("ok", app+" is already permanent.")
		return
	case errors.Is(err, errTemporaryInTrash), errors.Is(err, errAppGone):
		back("err", app+" is in the Trash. Restore it from the Trash page first.")
		return
	case errors.Is(err, errTemporaryExpired):
		back("err", approvedAppListRefusals.ExtendExpired)
		return
	case errors.Is(err, errExpiryAtLimit):
		back("err", approvedAppListRefusals.ExtendAtLimit)
		return
	default:
		log.Printf("console: extend %s/%s: %v", acct.Sqid, app, err)
		back("err", approvedAppListRefusals.ExtendFailed)
		return
	}
	s.audit(acct, app, addr, "ttl", "set "+app+" to expire "+exp.UTC().Format("2006-01-02 15:04 UTC"))
	back("ok", strings.NewReplacer("{app}", app, "{date}", exp.UTC().Format("2006-01-02 15:04 UTC")).Replace(approvedAppListRefusals.ExtendSuccess))
}

// appGroupView is one list on the account home with the page around it, so
// the shared row template can reach the CSRF token, the filter and the copy.
type appGroupView struct {
	Page  page
	Title string
	Rows  []appRow
}

// Group hands a list to the "app_group" template.
func (p page) Group(title string, rows []appRow) appGroupView { return appGroupView{p, title, rows} }

// OnDate is a future day in a line of its own: "29 December".
func (page) OnDate(t time.Time) string { return t.UTC().Format("2 January") }
