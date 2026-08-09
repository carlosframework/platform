// The app Settings tab's write half: rename, delete, and the account-move
// repair — the app-level siblings of ownership.go's account actions, holding
// the same gate order (session → CSRF → owner 404 → cheap refusals → confirm
// → requireFreshAuth LAST) and the same posture: the console mutates its own
// database and the bucket's markers, never the registry.
//
// What is deliberately NOT here, and why:
//
//   - Renaming a LIVE app. The name is a literal key segment in every store
//     this platform has — bucket prefixes, signed pointer payloads, registry
//     rows, platform hostnames, even a host-role app's Unix user — so a live
//     rename is a coordinated migration, not a settings write. The form
//     refuses with that reason once anything outside this database knows the
//     name.
//   - Creating routes (custom domains). The console reads the registry and
//     writes it nothing; domains attach on the box today, and the console-
//     driven path wants the bucket-record + reconciler design instance
//     provisioning proved out — a platform feature, not a handler here.
//   - The full account move. `carlos accounts migrate` moves bucket objects
//     and re-stamps routes on the box; what the console owns is its own
//     record, so what Settings offers is the repair half — making this
//     database agree with what the routes already say.
package console

import (
	"context"
	"crypto/subtle"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// SettingsView is what the Settings tab knows beyond the shared AppView.
type SettingsView struct {
	// CanRename: nothing outside the console database knows this name yet.
	// RenameBlocked carries the reason when it is false.
	CanRename     bool
	RenameBlocked string

	// The account-move repair: MismatchTarget is the account the app's
	// routes say it belongs to ("" when console and routes agree),
	// TargetKnown whether this console has that account at all, and
	// ViewerInTarget whether the signed-in owner is a member of it — the
	// difference between offering the button and explaining the operator
	// path.
	MismatchTarget string
	TargetKnown    bool
	ViewerInTarget bool
}

// assembleSettings fills the Settings tab's view. Best-effort by design: a
// bucket hiccup here blocks the rename form (fail closed — an unverifiable
// emptiness claim must not enable an identity change) and never the page.
func (s *Server) assembleSettings(ctx context.Context, p *page, acct *Account) *SettingsView {
	sv := &SettingsView{}
	if s.cfg.Releases == nil {
		sv.RenameBlocked = "No deployment bucket on this host, so the never-shipped check cannot run."
		return sv
	}
	switch empty, err := s.appDeployEmpty(ctx, acct.Sqid, p.AppName); {
	case err != nil:
		sv.RenameBlocked = "Could not check the deployment bucket, so renaming is off until it can be."
	case len(p.Detail.Routes) > 0:
		sv.RenameBlocked = "This app is wired to a host — its name is its address, in routes and bucket keys alike."
	case !empty:
		sv.RenameBlocked = "This app has shipped — its name is baked into its releases' bucket keys."
	default:
		sv.CanRename = true
	}
	if ra := p.Detail.RouteAccount; ra != "" {
		sv.MismatchTarget = ra
		if target, err := s.store.AccountBySqid(ra); err == nil && target != nil {
			sv.TargetKnown = true
			if role, err := s.store.Role(target.ID, p.Address); err == nil && role != "" {
				sv.ViewerInTarget = true
			}
		}
	}
	return sv
}

// appDeployEmpty reports whether the bucket holds ANYTHING under the app's
// prefix — account-qualified or legacy-unqualified. One key is enough to
// refuse a rename; the caller never needs the listing itself.
func (s *Server) appDeployEmpty(ctx context.Context, acct, app string) (bool, error) {
	for _, prefix := range []string{release.AppPrefix(acct, app), release.LegacyAppPrefix(app)} {
		keys, err := s.cfg.Releases.List(ctx, prefix)
		if err != nil {
			return false, err
		}
		if len(keys) > 0 {
			return false, nil
		}
	}
	return true, nil
}

// appHasRoutes reports whether ANY registry route wears the name — any
// account's. Deliberately wider than the tenant boundary: a rename must not
// free a name some other tenant's route still resolves by.
func (s *Server) appHasRoutes(app string) (bool, error) {
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return false, err
	}
	routes, err := reg.List()
	if err != nil {
		return false, err
	}
	for _, rt := range routes {
		if rt.App == app {
			return true, nil
		}
	}
	return false, nil
}

// handleAppRename renames a never-deployed app. Owner's, behind the confirm
// card, without the passkey: nothing outside this console's database changes,
// and the refusals above guarantee exactly that.
func (s *Server) handleAppRename(w http.ResponseWriter, r *http.Request) {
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
	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		http.Redirect(w, r, "/a/"+url.PathEscape(acct.Sqid)+"/apps/"+url.PathEscape(app)+"/settings", http.StatusSeeOther)
	}
	// Normalized exactly as the create doors normalize (normalizeAppName),
	// and refused exactly where claimApp refuses: "new" is the create form's
	// own literal route, and an app renamed onto it would be unreachable —
	// the mux prefers the literal, so no console page could ever show it.
	to := normalizeAppName(r.FormValue("to"))
	if !release.ValidApp(to) {
		back("err", "App names are lowercase letters, digits and dashes.")
		return
	}
	if to == "new" {
		back("err", "That name is reserved.")
		return
	}
	if to == app {
		back("err", "That is already this app's name.")
		return
	}
	if s.cfg.Releases == nil {
		back("err", "No deployment bucket on this host, so the never-shipped check cannot run — renaming is refused.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	// The two wider stores that know app names, checked at action time — the
	// Settings view's CanRename was advice, this is the refusal. Both fail
	// CLOSED: "could not check" is not "empty".
	switch empty, err := s.appDeployEmpty(ctx, acct.Sqid, app); {
	case err != nil:
		back("err", "Could not check the deployment bucket — nothing was renamed. Try again.")
		return
	case !empty:
		back("err", "This app has shipped — its name is baked into its releases' bucket keys, so renaming it is not supported. Create a new app and ship there instead.")
		return
	}
	switch wired, err := s.appHasRoutes(app); {
	case err != nil:
		back("err", "Could not check the routes — nothing was renamed. Try again.")
		return
	case wired:
		back("err", "A host still routes this name — remove its routes first.")
		return
	}
	if !confirmed(r) {
		cv := &ConfirmView{
			Title: "Rename " + app + " to " + to + "?",
			Lines: []string{
				app + " has never shipped, so nothing outside this console knows the name yet.",
				"After this, the app is " + to + " — commands, pages and its future addresses all say so.",
			},
			Action: "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app) + "/rename",
			Fields: [][2]string{
				{"csrf", raw}, {"to", to},
			},
			Button:    "Rename",
			CancelTab: "settings",
		}
		s.renderConfirm(w, r, addr, raw, acct, role, app, cv)
		return
	}
	if err := s.store.RenameAppIn(acct.ID, app, to); err != nil {
		log.Printf("console: rename %s/%s -> %s: %v", acct.Sqid, app, to, err)
		back("err", renameAdvice(err, to))
		return
	}
	// The emptiness checks above cannot join the database transaction — the
	// bucket and the registry are other stores — so a `carlos ship` or
	// `carlos add` racing this request can land under the old name between
	// check and commit. Re-checking AFTER the commit closes most of that
	// window: on detection the rename is undone and the human told, which
	// converges toward the safe state (the console record naming what the
	// bucket and routes name) instead of silently splitting the identity.
	stale := false
	if empty, err := s.appDeployEmpty(ctx, acct.Sqid, app); err == nil && !empty {
		stale = true
	}
	if wired, err := s.appHasRoutes(app); err == nil && wired {
		stale = true
	}
	if stale {
		if err := s.store.RenameAppIn(acct.ID, to, app); err != nil {
			log.Printf("console: rename %s/%s -> %s: mid-rename ship detected and UNDO FAILED: %v — console record and platform state now disagree", acct.Sqid, app, to, err)
			back("err", "A ship or route landed under "+app+" while renaming, and undoing hit an error — the record may disagree with the platform. Re-check this page.")
			return
		}
		back("err", "A ship or route landed under "+app+" while renaming — the rename was undone; the name stays.")
		return
	}
	s.audit(acct, to, addr, "rename", "renamed "+app+" to "+to)
	s.setFlash(w, "ok", "Renamed "+app+" to "+to+".")
	http.Redirect(w, r, "/a/"+url.PathEscape(acct.Sqid)+"/apps/"+url.PathEscape(to)+"/settings", http.StatusSeeOther)
}

// renameAdvice maps RenameAppIn's refusals onto the sentence a person can
// act on, without leaking storage details they cannot.
func renameAdvice(err error, to string) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "already has an app"):
		return "This account already has an app (or a trashed app) named " + to + "."
	case strings.Contains(msg, "legacy owner grant"):
		return "One of these names carries a legacy grant — renaming across it is an operator act."
	case strings.Contains(msg, "app credentials"):
		return to + " still has app credentials from a previous app of that name — revoke them on the tokens page first."
	default:
		return "Could not rename — nothing changed. Try again."
	}
}

// handleAppDelete puts the app in the trash: the deletion-policy marker in
// the bucket, then this console's row — the same order and the same clock
// discipline as the API door (handleAPITrashApp), behind the account-owner
// ceremony: type the name, then the passkey. Restorable from the Trash for
// the cooloff; hosts drop the app's routes on their next reconcile pass.
func (s *Server) handleAppDelete(w http.ResponseWriter, r *http.Request) {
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
	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		http.Redirect(w, r, "/a/"+url.PathEscape(acct.Sqid)+"/apps/"+url.PathEscape(app)+"/settings", http.StatusSeeOther)
	}
	// Typing the name is a "did you mean this app?" control, not a security
	// one — checked before step-up so a slip does not cost a passkey touch.
	if strings.TrimSpace(r.FormValue("confirm")) != app {
		back("err", "Type the app's name exactly to delete it.")
		return
	}
	if s.cfg.Releases == nil {
		back("err", "No deployment bucket on this host — this console cannot delete an app.")
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	// Production outranks deletion, and an unreadable flag IS production —
	// the deletion-policy reconciler will refuse the marker anyway, so
	// writing one would only manufacture disagreement.
	flag, err := release.GetProduction(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app)
	if err != nil {
		log.Printf("console: trash %s/%s: production flag: %v", acct.Sqid, app, err)
		back("err", "Could not read this app's production setting — when in doubt it's treated as production, so deleting is refused. Set it again on the Releases page, then try again.")
		return
	}
	if flag != nil && flag.Production {
		back("err", app+" is marked as production, so deleting is refused. Turn the safety delay off first (owner + passkey, on the Releases page; it takes effect after ~72h), then try again.")
		return
	}
	now := time.Now()
	if err := release.TrashApp(ctx, s.cfg.Releases, acct.Sqid, app, addr, now); err != nil {
		log.Printf("console: trash %s/%s: %v", acct.Sqid, app, err)
		back("err", "Could not write the trash marker — nothing was deleted. Try again.")
		return
	}
	// The marker's clock is the feature's one clock: TrashApp is create-only,
	// so a racing or repeated delete keeps the ORIGINAL DeletedAt, and the
	// row must carry that, not this request's time. A re-read that fails
	// therefore HARD-FAILS with nothing written to the row — the same rule as
	// the API door: a row stamped with this request's clock would promise a
	// restore deadline the purge pass does not honor, and it never self-heals
	// (materialize short-circuits on a trashed row). The marker is already
	// written, so a retry simply finishes the job.
	tomb, err := release.ReadAppTombstone(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil || tomb == nil {
		log.Printf("console: trash %s/%s: re-read marker: %v", acct.Sqid, app, err)
		back("err", "The trash marker was written but could not be read back, so this console's record was left alone — delete again to finish.")
		return
	}
	deletedAt := tomb.DeletedAt
	if err := s.store.TrashAppRow(acct.ID, app, deletedAt); err != nil {
		log.Printf("console: trash row %s/%s: %v", acct.Sqid, app, err)
		back("err", "The trash marker was written, but this console's record did not update — reload; if the app still shows, try deleting again.")
		return
	}
	s.audit(acct, app, addr, "trash", "moved "+app+" to the trash")
	// Box-consumed (carlos-deploy §3), symmetric with the web restore door
	// (ownership.go, handleRestoreApp): the trash marker is what stops
	// instance minting and drops the app's routes (provision/reconcile.go,
	// domains/reconcile.go). Without the bump a trash through this door sits
	// invisible to the fleet until the hourly floor comes round, while
	// restore already announces in seconds.
	s.bumpSerial(ctx)
	s.setFlash(w, "ok", "Moved "+app+" to the trash — restorable there until "+
		deletedAt.Add(release.TrashCooloff).UTC().Format("2006-01-02")+"; hosts stop serving it on their next pass.")
	http.Redirect(w, r, "/a/"+url.PathEscape(acct.Sqid)+"/", http.StatusSeeOther)
}

// handleAppMoveAccount is the repair half of an account move: when the
// app's routes already say another account owns it (AccountMismatch), this
// makes the console's record agree — `console migrate-app`, from the
// browser, for the owner standing in both accounts. The target comes from
// the ROUTES, never the form: this door re-homes the record to where the
// platform already deploys from, and nowhere else.
func (s *Server) handleAppMoveAccount(w http.ResponseWriter, r *http.Request) {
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
	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		http.Redirect(w, r, "/a/"+url.PathEscape(acct.Sqid)+"/apps/"+url.PathEscape(app)+"/settings", http.StatusSeeOther)
	}
	target, err := s.routeAccountFor(app)
	if err != nil {
		back("err", "Could not read the routes — nothing was moved. Try again.")
		return
	}
	if target == "" || target == acct.Sqid {
		back("err", "This app's routes agree with this account — there is nothing to move.")
		return
	}
	dest, err := s.store.AccountBySqid(target)
	if err != nil || dest == nil {
		back("err", "The routes name account "+target+", which this console does not know — that is an operator repair.")
		return
	}
	if drole, err := s.store.Role(dest.ID, addr); err != nil || drole == "" {
		back("err", "You are not a member of "+dest.Name+" ("+target+"), so moving the record there would strand the app for you. Ask an owner of that account, or an operator, to finish the move.")
		return
	}
	// The card PINS its target: the confirmed POST carries the sqid the card
	// named, and a mismatch with the freshly re-derived target refuses. The
	// window between card and confirmed POST includes a passkey round trip —
	// long enough for an operator to re-stamp the routes to some OTHER
	// account the viewer also belongs to, and the record must never move to
	// an account nobody saw on a card.
	if !confirmed(r) {
		cv := &ConfirmView{
			Title: "Move " + app + " to " + dest.Name + "?",
			Lines: []string{
				"This app's hosts already read releases from " + dest.Name + " (" + target + ") — the console's own record is what still says " + acct.Name + ".",
				"Moving makes them agree: the app's page, promotes and activity live under " + dest.Name + " from here on.",
			},
			Note:   "You'll confirm it's really you with your passkey.",
			Action: "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app) + "/move",
			Fields: [][2]string{
				{"csrf", raw}, {"to", dest.Sqid},
			},
			Button:    "Move to " + dest.Name,
			CancelTab: "settings",
		}
		s.renderConfirm(w, r, addr, raw, acct, role, app, cv)
		return
	}
	if pinned := strings.TrimSpace(r.FormValue("to")); pinned != "" && pinned != dest.Sqid {
		back("err", "This app's routes changed while you were confirming — review the move again.")
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	if err := s.store.MoveApp(app, acct.ID, dest.ID); err != nil {
		log.Printf("console: move %s %s -> %s: %v", app, acct.Sqid, target, err)
		back("err", "Could not move the record — nothing changed. "+moveAdvice(err, dest.Name))
		return
	}
	s.audit(acct, app, addr, "move", "moved "+app+" to account "+dest.Name+" ("+target+")")
	if err := s.store.RecordEvent(dest.ID, app, addr, "move", "arrived from account "+acct.Name+" ("+acct.Sqid+")", time.Now()); err != nil {
		log.Printf("console: move event %s: %v", app, err)
	}
	s.setFlash(w, "ok", "Moved "+app+" to "+dest.Name+" — console and routes agree again.")
	http.Redirect(w, r, "/a/"+url.PathEscape(dest.Sqid)+"/apps/"+url.PathEscape(app), http.StatusSeeOther)
}

// moveAdvice maps MoveApp's refusals to actionable text.
func moveAdvice(err error, destName string) string {
	if strings.Contains(err.Error(), "already claims") {
		return destName + " already has a different app with this name."
	}
	return "Try again."
}

// routeAccountFor reads what the ROUTES say the app's account is — the same
// rule Assemble applies (first non-platform route's stamped account), read
// fresh at action time so the move never trusts a stale page.
func (s *Server) routeAccountFor(app string) (string, error) {
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return "", err
	}
	routes, err := reg.List()
	if err != nil {
		return "", err
	}
	for _, rt := range routes {
		if rt.App == app && !rt.Platform {
			return release.RouteAccount(rt), nil
		}
	}
	return "", nil
}
