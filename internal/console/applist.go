package console

import (
	"context"
	"crypto/subtle"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The account home's app list: personal stars, the temporary apps' expiry
// and the owner's Extend form. Stars are one person's bookmarks in one
// account; they grant nothing and change nothing about the app.

// appListRefusals is the Extend form's new refusal text. The page's own
// labels are appListCopy (applistcopy.go). Both are held at their zero
// values until Paul approves them in copy review (the proposed ids are in
// writing/app-lists/backend-strings.json); a refusal whose text is still
// empty redirects without a notice.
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

var approvedAppListRefusals = appListRefusals{}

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
func (s *Store) StarredLifetimes(accountID int64, address string) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT lifetime FROM app_stars WHERE account_id = ? AND address = ?`, accountID, address)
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

// partitionApps splits the rows into the page's three lists, in their
// given order. A star wins: a starred temporary app is listed under
// Starred and keeps its ExpiresAt.
func partitionApps(rows []appRow) (starred, regular, temporary []appRow) {
	for _, r := range rows {
		switch {
		case r.Starred:
			starred = append(starred, r)
		case !r.ExpiresAt.IsZero():
			temporary = append(temporary, r)
		default:
			regular = append(regular, r)
		}
	}
	return starred, regular, temporary
}

// fillAppLists marks p.Apps with the viewer's stars and each temporary
// app's expiry, then fills the page's three lists from the rows q keeps.
// p.Apps stays every live app, so the page can tell "no apps" from "no
// matches".
func (s *Server) fillAppLists(p *page, acct *Account, addr, q string) error {
	lives, err := s.store.AppLivesIn(acct.ID)
	if err != nil {
		return err
	}
	stars, err := s.store.StarredLifetimes(acct.ID, addr)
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
		p.Apps[i].Starred = l.Lifetime != "" && stars[l.Lifetime]
		if l.Temporary() {
			p.Apps[i].ExpiresAt = time.Unix(l.ExpiresAt, 0).UTC()
		}
	}
	p.AppFilter = appFilter(q)
	p.StarredApps, p.RegularApps, p.TemporaryApps = partitionApps(filterApps(p.Apps, p.AppFilter))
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
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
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
	defer s.lockApp(acct.Sqid, app)()
	life, err := s.temporaryLive(ctx, acct, app, now)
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
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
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
