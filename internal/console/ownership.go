package console

// The three owner-only account-administration actions the multi-account spec
// names (§1) and the step-up spec gates (§7a): remove a member, transfer
// ownership, delete the account. They live together because they share one
// shape — owner gate, CSRF, passkey step-up, then a store call that cannot
// leave an account with nobody able to administer it.
//
// All three were previously reachable only through `carlos members …` or not at
// all. Putting them behind the console's gates is what makes "membership says
// who you are, not whether you are here now" something a browser can act on.

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/domains"
)

// handleRemoveMember drops someone's membership. Owner-only, CSRF-checked and
// step-up gated, in that order: a non-owner must meet the byte-identical 404
// before step-up is ever mentioned, or the redirect itself would confirm the
// account exists.
func (s *Server) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.owner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	target := strings.TrimSpace(r.FormValue("address"))
	if err := s.store.RemoveMember(acct.ID, target); err != nil {
		log.Printf("console: remove member: %v", err)
		s.setFlash(w, "err", removalAdvice(err, target))
	} else {
		s.setFlash(w, "ok", target+" is no longer a member of this account.")
	}
	http.Redirect(w, r, "/a/"+acct.Sqid+"/", http.StatusSeeOther)
}

// handleTransferOwnership hands the account to another member and steps the
// current owner down to member — one transaction, so there is no instant with
// two owners by accident or none by failure.
func (s *Server) handleTransferOwnership(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.owner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	target := strings.TrimSpace(r.FormValue("address"))
	if err := s.store.TransferOwnership(acct.ID, addr, target, time.Now()); err != nil {
		log.Printf("console: transfer ownership: %v", err)
		s.setFlash(w, "err", transferAdvice(err, target))
	} else {
		s.setFlash(w, "ok", target+" now owns this account. You are a member of it.")
	}
	http.Redirect(w, r, "/a/"+acct.Sqid+"/", http.StatusSeeOther)
}

// handleDeleteAccount retires an EMPTY account. Deliberately narrow: an account
// that still holds apps is refused rather than cascading, because the objects,
// registry routes and platform domains an app owns are not this handler's to
// destroy and undoing that is not a thing anyone can do. The useful case — a
// mistyped or abandoned account — is fully served, and the dangerous case is
// left to a deliberate migration.
func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.owner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	// Typing the name is not a security control — it is a "did you mean this
	// account?" control, and it is checked before step-up so a slip does not
	// cost a passkey touch.
	if strings.TrimSpace(r.FormValue("confirm")) != acct.Name {
		s.setFlash(w, "err", "Type the account's name exactly to delete it.")
		http.Redirect(w, r, "/a/"+acct.Sqid+"/", http.StatusSeeOther)
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	// Both refusals that DeleteAccount enforces are re-checked HERE, before the
	// bucket is touched. They are cheap, and getting them in the wrong order is
	// expensive: tombstoning an account the store then refuses to delete would
	// leave a live account marked retired, which the next reconcile pass would
	// act on by dropping its registry row.
	if acct.ID == OpsAccountID {
		s.setFlash(w, "err", deletionAdvice(fmt.Errorf("console: ops")))
		http.Redirect(w, r, "/a/"+acct.Sqid+"/", http.StatusSeeOther)
		return
	}
	if n, err := s.store.AppCount(acct.ID); err != nil || n > 0 {
		if err != nil {
			log.Printf("console: count apps for %s: %v", acct.Sqid, err)
			s.setFlash(w, "err", "Could not check whether this account still holds apps. Nothing was deleted.")
		} else {
			s.setFlash(w, "err", deletionAdvice(fmt.Errorf("console: still holds %d app(s)", n)))
		}
		http.Redirect(w, r, "/a/"+acct.Sqid+"/", http.StatusSeeOther)
		return
	}
	// The bucket first, and the deletion is abandoned if it will not take.
	//
	// This console's rows are not where account identity lives — every console
	// start materializes accounts from accounts/<sqid>/account.json, so a
	// deletion that only emptied these tables would be undone by the next
	// deploy, silently, re-creating the account AND re-adopting the owner the
	// manifest names. That is not the person who deleted it if ownership was
	// ever transferred.
	//
	// Ordering is the safe way round. Tombstone-then-rows can fail after the
	// tombstone, leaving an account that still works here and is retired in the
	// bucket — visibly wrong, recoverable, and harmless while it lasts, because
	// an account with apps never reaches this line. Rows-then-tombstone fails
	// the other way: the account is gone from under the operator and comes back
	// on its own, which is the bug this replaces.
	if err := s.tombstoneAccount(r.Context(), acct); err != nil {
		log.Printf("console: tombstone account %s: %v", acct.Sqid, err)
		s.setFlash(w, "err", "Could not retire this account in the deployment bucket, so nothing "+
			"was deleted — an account deleted only here would come back on the next restart. "+
			"Try again once the bucket is reachable.")
		http.Redirect(w, r, "/a/"+acct.Sqid+"/", http.StatusSeeOther)
		return
	}
	if err := s.store.DeleteAccount(acct.ID, time.Now()); err != nil {
		log.Printf("console: delete account: %v", err)
		s.setFlash(w, "err", deletionAdvice(err))
		http.Redirect(w, r, "/a/"+acct.Sqid+"/", http.StatusSeeOther)
		return
	}
	s.setFlash(w, "ok", "Deleted “"+acct.Name+"”.")
	s.redirectToCurrentAccount(w, r, addr, http.StatusSeeOther)
}

// tombstoneAccount retires the account where identity actually lives. A
// deployment with no release store configured cannot delete an account at all,
// and says so: the alternative is a console-only deletion that undoes itself,
// which is worse than a refusal because it looks like it worked.
func (s *Server) tombstoneAccount(ctx context.Context, acct *Account) error {
	if s.cfg.Releases == nil {
		return errors.New("console: no deployment release store is configured on this box")
	}
	return domains.TombstoneAccount(ctx, s.cfg.Releases, acct.Sqid, time.Now())
}

// AppCount reports how many apps are homed in an account. Read-only pre-flight
// for deletion; DeleteAccount re-checks it inside its own transaction, which is
// the check that actually binds.
//
// Deliberately UNFILTERED by deleted_at, unlike AppsIn/HasAppIn: a trashed
// app's payload — its objects, routes, everything that made it expensive in
// the first place — still exists until purge, so account deletion must keep
// refusing while trashed rows remain. Counting only live apps would let an
// owner trash every app, delete the account out from under them, and strand
// a name-reservation (and, before purge, real bucket state) with no account
// left to hold it accountable.
func (s *Store) AppCount(accountID int64) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM apps WHERE account_id = ?`, accountID).Scan(&n)
	return n, err
}

// removalAdvice / transferAdvice / deletionAdvice turn a store error into
// something a human can act on. The store's own messages are written for a log;
// these are written for the person who just pressed the button.
func removalAdvice(err error, target string) string {
	if strings.Contains(err.Error(), "last owner") {
		return target + " is the last owner of this account — transfer ownership first."
	}
	return "Could not remove " + target + " from this account."
}

func transferAdvice(err error, target string) string {
	if strings.Contains(err.Error(), "not a member") {
		return target + " is not a member of this account. Invite them first, then transfer."
	}
	if strings.Contains(err.Error(), "already") {
		return target + " already owns this account."
	}
	return "Could not transfer ownership to " + target + "."
}

func deletionAdvice(err error) string {
	if strings.Contains(err.Error(), "still holds") {
		return "This account still holds apps. Move or retire them first — deleting an account " +
			"never deletes an app."
	}
	if strings.Contains(err.Error(), "ops") {
		return "The ops account is the platform's own and cannot be deleted."
	}
	return "Could not delete this account."
}

// ---- store ------------------------------------------------------------------

// TransferOwnership promotes `to` and demotes `from`, atomically. Both must
// already be members: ownership is handed to someone who is here, never used as
// a back door for adding a person. The order inside the transaction matters —
// promote first, so lastOwnerGuard sees two owners when the demotion runs and
// there is no window in which the account has none.
func (s *Store) TransferOwnership(accountID int64, from, to string, now time.Time) error {
	if strings.EqualFold(from, to) {
		return fmt.Errorf("console: %s already owns this account", to)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var role string
	err = tx.QueryRow(`SELECT role FROM memberships WHERE account_id = ? AND address = ?`,
		accountID, to).Scan(&role)
	if err == sql.ErrNoRows {
		return fmt.Errorf("console: %s is not a member of this account", to)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE memberships SET role = ? WHERE account_id = ? AND address = ?`,
		RoleOwner, accountID, to); err != nil {
		return err
	}
	if err := lastOwnerGuard(tx, accountID, from); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE memberships SET role = ? WHERE account_id = ? AND address = ?`,
		RoleMember, accountID, from); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteAccount retires an account that owns nothing. It refuses the ops
// account (id 1 is the platform's own) and refuses while any app is still
// homed here — an account row is cheap to delete and an app's objects, routes
// and domains are not, so the two are never destroyed by one click.
//
// The accounts ROW is MARKED (deleted_at set), never removed — this is the
// console's own path, and the identical resurrection hole the spec's §8
// describes for materialization exists here too if the row simply vanishes:
// account identity is minted into the bucket and re-read into this table on
// every start (MaterializeAccounts), so a console that forgets a sqid was
// ever seen would let anyone with bucket write access rewrite the manifest
// un-tombstoned, name themselves owner, and get the account BACK on the next
// restart — same id, same sqid, same platform hostnames. Keeping the marked
// row is what lets AccountAnyBySqid answer "seen, and deleted" instead of
// "never seen", which is the only way materialization's birth-only adoption
// rule stays safe. An account id is spent once; there is no un-deleting one.
//
// Audit rows are deliberately left behind: they are the record of what was
// done, and a deletion is not a reason to lose it.
func (s *Store) DeleteAccount(accountID int64, now time.Time) error {
	if accountID == OpsAccountID {
		return fmt.Errorf("console: the ops account cannot be deleted")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var apps int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM apps WHERE account_id = ?`, accountID).Scan(&apps); err != nil {
		return err
	}
	if apps > 0 {
		return fmt.Errorf("console: this account still holds %d app(s)", apps)
	}
	for _, stmt := range []string{
		`DELETE FROM memberships WHERE account_id = ?`,
		`DELETE FROM invites WHERE account_id = ?`,
	} {
		if _, err := tx.Exec(stmt, accountID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE accounts SET deleted_at = ? WHERE id = ?`, now.Unix(), accountID); err != nil {
		return err
	}
	// Anyone whose landing spot was this account gets sent back to the picker
	// rather than to a 404 they cannot explain.
	if _, err := tx.Exec(`UPDATE users SET last_account = 0 WHERE last_account = ?`, accountID); err != nil {
		return err
	}
	return tx.Commit()
}
