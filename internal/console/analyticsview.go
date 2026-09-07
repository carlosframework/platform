package console

// The Analytics switch (spec 2026-09-07 §3.3, §3.6): the two settings
// forms that turn edge counting on, at app and account level. The switch
// is the whole feature's consent — counting is off until an owner turns it
// on — so these two doors are the owner's alone, and every write moves the
// serial: a box acts on this setting, unlike the Errors log level, which
// only the console reads.

import (
	"crypto/subtle"
	"log"
	"net/http"
	"net/url"

	"github.com/carlosframework/platform/internal/telemetry"
)

// validCount and validDoor name the two keys' vocabularies, the way
// telemetry.ValidLogLevel names the errors half's. "browser" is a mode the
// spec reserves and no box acts on yet, so it is NOT valid here: a setting
// nothing honours must not be storable.
func validCount(s string) bool { return s == telemetry.CountEdge || s == telemetry.CountOff }
func validDoor(s string) bool  { return s == telemetry.DoorOn || s == telemetry.DoorOff }

// mergeAnalytics folds the keys a caller actually sent into st, keeping the
// one they did not: an owner flipping counting on must not silently reset a
// door someone set from the CLI. An empty string means "leave alone", which
// is also how the stored shape spells "not set here" (telemetry.Analytics).
func mergeAnalytics(st *telemetry.Settings, count, door string) {
	if st.Analytics == nil {
		st.Analytics = &telemetry.Analytics{}
	}
	if count != "" {
		st.Analytics.Count = count
	}
	if door != "" {
		st.Analytics.Door = door
	}
}

// analyticsFormValues reads the two form fields both switches share. An
// empty field leaves that key unchanged; a form that names neither changed
// nothing, and says so rather than writing an empty object and bumping the
// serial over it.
func analyticsFormValues(r *http.Request) (count, door, bad string) {
	count, door = r.FormValue("count"), r.FormValue("door")
	if count == "" && door == "" {
		return "", "", "Choose what to change."
	}
	if count != "" && !validCount(count) {
		return "", "", "Choose edge or off for counting."
	}
	if door != "" && !validDoor(door) {
		return "", "", "Choose on or off for the browser door."
	}
	return count, door, ""
}

// analyticsFlash is what the owner is told after a save: what is now true,
// named, rather than "saved".
func analyticsFlash(count, door, scope string) string {
	switch {
	case count != "" && door != "":
		return "Analytics counting is now " + count + " and the browser door " + door + " " + scope + "."
	case door != "":
		return "The analytics browser door is now " + door + " " + scope + "."
	default:
		return "Analytics counting is now " + count + " " + scope + "."
	}
}

// handleAppAnalyticsSetting is the app Settings tab's form: owner, CSRF,
// the two analytics keys. It mirrors handleAppErrorLevel gate for gate —
// the session first, then the constant-time CSRF compare, then the bare
// 404 a non-owner gets, so nobody learns from here what they could not
// already see.
func (s *Server) handleAppAnalyticsSetting(w http.ResponseWriter, r *http.Request) {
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
	count, door, bad := analyticsFormValues(r)
	back := "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app) + "/settings"
	// The setting lives in the deployment bucket, so a console without one
	// has nowhere to put it — refused before the write rather than panicking
	// inside it, exactly as the errors level is.
	if s.cfg.Releases == nil {
		s.setFlash(w, "err", "No deployment bucket on this host, so this setting cannot be stored.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if bad != "" {
		s.setFlash(w, "err", bad)
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if err := telemetry.Update(r.Context(), s.cfg.Releases, telemetry.AppKey(acct.Sqid, app), func(st *telemetry.Settings) {
		mergeAnalytics(st, count, door)
	}); err != nil {
		log.Printf("console: analytics setting %s/%s: %v", acct.Sqid, app, err)
		s.setFlash(w, "err", "The setting could not be saved — try again in a moment.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	s.audit(acct, app, addr, "analytics-setting", "set "+analyticsAudit(count, door)+" for this app")
	// Box-consumed: the edge starts or stops counting on the next pass, so
	// the serial moves rather than leaving it to the hourly floor.
	s.bumpSerial(r.Context())
	s.setFlash(w, "ok", analyticsFlash(count, door, "for this app"))
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// handleAccountAnalyticsSetting is the account settings form: the default
// every app without its own setting inherits.
func (s *Server) handleAccountAnalyticsSetting(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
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
	count, door, bad := analyticsFormValues(r)
	back := "/a/" + url.PathEscape(acct.Sqid) + "/settings"
	if s.cfg.Releases == nil {
		s.setFlash(w, "err", "No deployment bucket on this host, so this setting cannot be stored.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if bad != "" {
		s.setFlash(w, "err", bad)
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if err := telemetry.Update(r.Context(), s.cfg.Releases, telemetry.AccountKey(acct.Sqid), func(st *telemetry.Settings) {
		mergeAnalytics(st, count, door)
	}); err != nil {
		log.Printf("console: account analytics setting %s: %v", acct.Sqid, err)
		s.setFlash(w, "err", "The setting could not be saved — try again in a moment.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	// Filed under the account subject rather than an empty app column, for
	// the reason handleAccountErrorLevel spells out.
	s.audit(acct, accountAuditSubject, addr, "analytics-setting", "set the account's "+analyticsAudit(count, door))
	s.bumpSerial(r.Context())
	s.setFlash(w, "ok", analyticsFlash(count, door, "for every app without its own setting"))
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// analyticsAudit names the change for the activity feed: only the keys the
// form actually carried.
func analyticsAudit(count, door string) string {
	switch {
	case count != "" && door != "":
		return "analytics counting to " + count + " and the browser door to " + door
	case door != "":
		return "the analytics browser door to " + door
	default:
		return "analytics counting to " + count
	}
}
