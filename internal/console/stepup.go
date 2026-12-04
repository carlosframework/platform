package console

// Passkey step-up for sensitive actions (spec §7a).
//
// Membership answers *who you are*. It does not answer *are you here now* — and
// for the handful of actions where that is the whole question (approving a
// `carlos auth login` device grant, removing a member, transferring ownership,
// deleting an account, revoking CLI tokens) a session cookie lifted from a
// laptop is currently indistinguishable from the person it belongs to.
//
// The route is a FRESH Keymail authentication, not console-native WebAuthn:
// identity belongs in one place in this platform, and a console holding its own
// credentials would be a second identity system with a second attack surface.
// Keymail already asserts with `UserVerification: VerificationRequired`; what it
// gained for this is `prompt=login` and an `auth_time` claim (keymail
// docs/apps.md), so the console can DEMAND a gesture and then VERIFY one
// happened rather than trusting the redirect it got back.
//
// Three properties this file exists to hold, in order of how easily they are
// lost:
//
//  1. UNSKIPPABLE SERVER-SIDE. The gate is not a UI affordance. requireFreshAuth
//     reads database state written only by a verified callback; a direct POST
//     with a valid session and a valid CSRF token is refused all the same.
//
//  2. THE PENDING ACTION IS NOT A CAPABILITY. The action is preserved across the
//     round trip so a human is not dumped back at square one, but it is stored
//     SERVER-SIDE, bound to the session that stashed it, single-use (burned by
//     row deletion) and short-lived. The browser carries an opaque token in an
//     HttpOnly cookie and nothing else — it cannot swap the action, replay it,
//     or hand it to another session.
//
//  3. NO ORACLE. Step-up runs AFTER the membership/ownership gate, never before.
//     A non-member probing an owner-only action must still get the
//     byte-identical http.NotFound, not a redirect to Keymail that would confirm
//     the account exists.
//
// The CSRF check stays exactly where it was. Step-up is in addition to it: CSRF
// answers "did this browser mean to send this?", step-up answers "is the human
// still here?", and neither substitutes for the other.

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// StepUpWindow is how recent the authenticator gesture must be for a
	// sensitive action to proceed.
	//
	// Five minutes. Shorter is not obviously safer here and is definitely
	// worse: the gated flows are multi-step (approving a device grant means
	// typing a code, reading the terminal's description, then deciding), and a
	// window that expires mid-decision trains people to click through
	// authenticator prompts without reading them. Longer starts to defeat the
	// point — the threat is a session stolen and used soon after, and every
	// extra minute is a minute of that theft that lands inside the window.
	// Five minutes also covers the round trip itself (redirect, consent card,
	// a slow authenticator) with room to spare, so the common case is one
	// touch, not two.
	//
	// It is measured from the GESTURE (Keymail's auth_time), not from when the
	// console heard about it — the freshness that matters is the human's, and
	// timing the console's own bookkeeping would let a slow network buy time.
	StepUpWindow = 5 * time.Minute

	// stepUpFlowTTL bounds the round trip: mint state, go to Keymail, come
	// back. Ten minutes is the same order as the sign-in flow's own cookie.
	stepUpFlowTTL = 10 * time.Minute

	// stepUpSkew tolerates a small clock difference between this console and
	// the Keymail deployment. Deliberately tiny — this is skew tolerance, not
	// a second freshness window.
	stepUpSkew = 60 * time.Second

	// pendingFormMax is the most a parked form may be, in bytes of its URL
	// encoding (the form column). Most gated forms read their body with
	// net/http's 10 MB default, so without a cap one POST could park
	// megabytes per session in the database. The largest legitimate form,
	// the letterhead with a logo at its limit, is about 273 KB.
	pendingFormMax = 1 << 20
)

// stepUpUnavailable is what a human sees when the identity provider cannot
// re-authenticate them, or cannot be reached to try. Failing CLOSED is the
// whole design: the alternative — quietly proceeding on session-only
// authority — is precisely the hole this feature exists to close, and it would
// close it only on the days Keymail happens to be up.
const stepUpUnavailable = "Keymail can't confirm your passkey right now. Nothing was changed. Try again in a moment."

// keymailAddressRefused is the sign-in answer when Keymail vouches for an
// address that is not in the identity contract's canonical form
// (identity.go). Keymail's mailbox names are lowercase ASCII and the rest is
// its KEYMAIL_HOST, so on a deployment meeting that prerequisite (a lowercase
// ASCII KEYMAIL_HOST) this means a misconfigured or misbehaving identity
// provider, not a person who typed something wrong.
const keymailAddressRefused = "Keymail vouched for an address in a form this console can't use, so you have not been signed in."

// stepUpHoldFailed is the message when the console cannot hold on to the
// action, or (an email session) cannot send the confirmation for it.
const stepUpHoldFailed = "Could not hold on to that action. Please try again."

// ---- storage ----------------------------------------------------------------

// migrateStepUp adds this feature's tables (and stepup_attempts.go's).
// Additive and idempotent, and kept here rather than in store.go's list so
// the feature is one file to read and one file to remove (the authstore.go
// precedent).
func (s *Store) migrateStepUp() error {
	for _, stmt := range append([]string{
		// One row per session that has stepped up. Keyed by the session hash,
		// so it dies with the session and cannot be moved to another one.
		// address is stored alongside for a belt-and-braces check: a session
		// row could in principle be re-pointed, and a step-up recorded for one
		// identity must never satisfy another.
		`CREATE TABLE IF NOT EXISTS step_ups (
  session_hash TEXT PRIMARY KEY,
  address      TEXT NOT NULL,
  auth_time    INTEGER NOT NULL,
  recorded_at  INTEGER NOT NULL
);`,
		// The action a human was part-way through when the gate stopped them.
		// Stored server-side precisely so it cannot be edited in flight: the
		// browser holds an opaque token, never the method, path or fields.
		`CREATE TABLE IF NOT EXISTS pending_actions (
  token_hash   TEXT PRIMARY KEY,
  session_hash TEXT NOT NULL,
  address      TEXT NOT NULL,
  method       TEXT NOT NULL,
  path         TEXT NOT NULL,
  form         TEXT NOT NULL,
  created_at   INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL
);`,
	}, stepUpAttemptTables()...) {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// RecordStepUp remembers that this session's owner proved presence at
// authTime. Upsert: a newer gesture replaces an older one.
func (s *Store) RecordStepUp(rawSession, address string, authTime, now time.Time) error {
	_, err := s.db.Exec(`INSERT INTO step_ups (session_hash, address, auth_time, recorded_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(session_hash) DO UPDATE SET
  address = excluded.address, auth_time = excluded.auth_time, recorded_at = excluded.recorded_at`,
		hashToken(rawSession), address, authTime.Unix(), now.Unix())
	return err
}

func usableStepUpAuthTime(authTime, now time.Time) bool {
	age := now.Sub(authTime)
	return !authTime.IsZero() && age >= -stepUpSkew && age <= StepUpWindow
}

// FreshStepUp is the gate's one question. Both the session AND the address must
// match, and the gesture must be inside the window; anything else — no row, a
// stale row, a row belonging to another identity — is false.
func (s *Store) FreshStepUp(rawSession, address string, now time.Time, window time.Duration) bool {
	var storedAddr string
	var authTime int64
	err := s.db.QueryRow(`SELECT address, auth_time FROM step_ups WHERE session_hash = ?`,
		hashToken(rawSession)).Scan(&storedAddr, &authTime)
	if err != nil || storedAddr != address {
		return false
	}
	age := now.Sub(time.Unix(authTime, 0))
	return age >= -stepUpSkew && age <= window
}

// ClearStepUp drops a session's proof of presence. Called on sign-out: the
// session is gone, and so is any authority it had accrued.
func (s *Store) ClearStepUp(rawSession string) error {
	_, err := s.db.Exec(`DELETE FROM step_ups WHERE session_hash = ?`, hashToken(rawSession))
	return err
}

// pendingAction is a POST held mid-flight.
type pendingAction struct {
	Method string
	Path   string
	Form   string
}

// errPendingTooLarge is a form over pendingFormMax, which is not stashed.
var errPendingTooLarge = errors.New("pending action form too large")

// StashPendingAction parks the request the gate interrupted and returns the
// opaque token that redeems it. A form over pendingFormMax is refused, so the
// caller fails closed as for any stash that failed. Housekeeping on the write
// path: expired stashes have nothing left to resume.
func (s *Store) StashPendingAction(rawSession, address, method, path, form string, now time.Time) (string, error) {
	if len(form) > pendingFormMax {
		return "", errPendingTooLarge
	}
	s.db.Exec(`DELETE FROM pending_actions WHERE expires_at < ?`, now.Unix())
	raw, err := NewVerifier()
	if err != nil {
		return "", err
	}
	_, err = s.db.Exec(`INSERT INTO pending_actions
(token_hash, session_hash, address, method, path, form, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		hashToken(raw), hashToken(rawSession), address, method, path, form,
		now.Unix(), now.Add(stepUpFlowTTL).Unix())
	if err != nil {
		return "", err
	}
	return raw, nil
}

// TakePendingAction redeems a stash exactly once, and only for the session that
// created it. Burn-then-check, like the OAuth code and the confirmation link: the
// row is deleted before any verdict is returned, so a wrong-session or expired
// attempt cannot be retried into a right one.
func (s *Store) TakePendingAction(rawToken, rawSession string, now time.Time) (*pendingAction, bool) {
	if rawToken == "" {
		return nil, false
	}
	return s.takePendingActionByHash(hashToken(rawToken), rawSession, now)
}

// takePendingActionByHash is TakePendingAction for a caller that holds only
// the token's hash (an email step-up challenge stores the hash, never the
// token): the same transaction, single-use delete, session binding and expiry
// check.
func (s *Store) takePendingActionByHash(hash, rawSession string, now time.Time) (*pendingAction, bool) {
	if hash == "" {
		return nil, false
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false
	}
	defer tx.Rollback()
	var sessionHash string
	var expires int64
	var p pendingAction
	err = tx.QueryRow(`SELECT session_hash, method, path, form, expires_at
FROM pending_actions WHERE token_hash = ?`, hash).
		Scan(&sessionHash, &p.Method, &p.Path, &p.Form, &expires)
	if err == sql.ErrNoRows {
		return nil, false
	}
	if err != nil {
		return nil, false
	}
	if _, err := tx.Exec(`DELETE FROM pending_actions WHERE token_hash = ?`, hash); err != nil {
		return nil, false
	}
	if err := tx.Commit(); err != nil {
		return nil, false
	}
	if subtle.ConstantTimeCompare([]byte(sessionHash), []byte(hashToken(rawSession))) != 1 {
		return nil, false
	}
	if now.Unix() > expires {
		return nil, false
	}
	return &p, true
}

// ---- the gate ---------------------------------------------------------------

// requireFreshAuth is the step-up gate. It returns true only when this session
// has proved presence inside StepUpWindow; otherwise it has ALREADY written the
// response (a redirect into Keymail's re-authentication, for an email session
// the "Confirm it's you" page of an emailed link and code, or a fail-closed
// message) and the caller must simply return.
//
// Call it LAST — after the membership/ownership gate and after the CSRF check.
// Order is load-bearing twice over: a non-member must get the byte-identical
// 404 rather than a redirect that confirms the account exists, and a
// cross-site POST must be refused before it can park a pending action.
func (s *Server) requireFreshAuth(w http.ResponseWriter, r *http.Request, addr, raw string) bool {
	fresh, _ := s.stepUpGate(w, r, addr, raw)
	return fresh
}

// stepUpGate is requireFreshAuth that also says, when it returns false,
// whether the request was parked for a step-up that can resume it
// (suspended) or nothing is pending because the step-up could not start
// (Keymail unreachable or unable, a confirmation that could not be minted
// or sent, a stash that failed). Either way the response is written.
func (s *Server) stepUpGate(w http.ResponseWriter, r *http.Request, addr, raw string) (fresh, suspended bool) {
	now := time.Now()
	if s.store.FreshStepUp(raw, addr, now, StepUpWindow) {
		return true, false
	}
	// A form too large to park is refused before anything else on the way to
	// a stash: no Keymail call, no email, nothing parked.
	if !s.pendingFormFits(w, r) {
		return false, false
	}
	// A session that signed in by email re-confirms by email (spec 6). Only
	// that method does: a Keymail session, or one whose method cannot be
	// read, takes the passkey path below and never an email instead.
	if _, method, ok := s.store.SessionInfo(raw, now); ok && method == MethodEmail {
		return false, s.emailStepUp(w, r, addr, raw, now)
	}
	return false, s.startStepUp(w, r, addr, raw, stepUpBinding{}, now)
}

// startStepUp sends this browser to Keymail for a fresh gesture: it parks the
// request, mints the state and the PKCE verifier, records the attempt
// (StartStepUpAttempt, bound to b, zero for an ordinary action) and sets the
// attempt's own cookie holding the state alone. The verifier and the parked
// action's token never leave the server (spec §7.4.1). It answers whether the
// request was parked for a callback that can resume it; either way the
// response is written. It has no "already fresh" shortcut: stepUpGate checks
// that first, and a bound attempt (an approval) must always ask.
func (s *Server) startStepUp(w http.ResponseWriter, r *http.Request, addr, raw string, b stepUpBinding, now time.Time) bool {
	// Ask the identity provider whether it can do this at all before sending a
	// human off to try. Unreachable and "no" are the same answer here — see
	// stepUpUnavailable.
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	switch supported, err := s.km.SupportsStepUp(ctx); {
	case err != nil:
		log.Printf("console: step-up capability check: %v", err)
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Can't confirm it's you", stepUpUnavailable)
		return false
	case !supported:
		log.Printf("console: step-up refused: %s does not advertise re-authentication", s.cfg.Keymail)
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Can't confirm it's you", stepUpUnavailable)
		return false
	}
	verifier, err := NewVerifier()
	if err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not start the confirmation. Please try again.")
		return false
	}
	pending, ok := s.stashRequest(w, r, addr, raw, now)
	if !ok {
		return false
	}
	state, retired, err := s.store.StartStepUpAttempt(r.Context(), raw, addr, verifier, pending, b, now)
	if err != nil {
		// Nothing will ever redeem the stash now: burn it rather than leave
		// it parked until it expires.
		s.store.TakePendingAction(pending, raw, now)
		log.Printf("console: start step-up attempt: %v", err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not start the confirmation. Please try again.")
		return false
	}
	// The oldest attempts this start retired (over stepUpAttemptsMax) are
	// spent and their actions burned; their cookies go too, which keeps the
	// browser's step-up cookies bounded.
	for _, h := range retired {
		s.clearCookie(w, s.stepUpCookieNameForHash(h))
	}
	s.setStepUpCookie(w, state)
	http.Redirect(w, r, s.km.StepUpURL(state, ChallengeS256(verifier), StepUpWindow), http.StatusSeeOther)
	return true
}

// setStepUpCookie sets the attempt's cookie (stepUpCookieName): the state
// alone, HttpOnly, SameSite=Lax (the callback is a top-level GET from
// Keymail), path /, for the flow's TTL. Secure on an https console, where the
// name is __Host-, which also requires no Domain and path /.
func (s *Server) setStepUpCookie(w http.ResponseWriter, state string) {
	s.setCookie(w, s.stepUpCookieName(state), state, int(stepUpFlowTTL.Seconds()))
}

// stashRequest parks the request the gate interrupted (StashPendingAction)
// and returns the token that redeems it. On false it has already written the
// response.
func (s *Server) stashRequest(w http.ResponseWriter, r *http.Request, addr, raw string, now time.Time) (string, bool) {
	form, err := pendingForm(r)
	if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Refused", "That request could not be read.")
		return "", false
	}
	pending, err := s.store.StashPendingAction(raw, addr, r.Method, r.URL.Path, form, now)
	if err != nil {
		log.Printf("console: stash pending action: %v", err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", stepUpHoldFailed)
		return "", false
	}
	return pending, true
}

// pendingFormFits is false, with the stash-failed answer written, when r's
// form is too large to park (pendingFormMax, measured as pendingForm encodes
// it). The step-up gate asks it before starting a step-up, and a caller with
// side effects of its own before the gate (retireForDeletion) asks it before
// those, so an oversize form is refused with nothing applied.
// StashPendingAction's own check stays as the backstop.
func (s *Server) pendingFormFits(w http.ResponseWriter, r *http.Request) bool {
	form, err := pendingForm(r)
	if err != nil {
		// stashRequest answers an unreadable form.
		return true
	}
	if len(form) > pendingFormMax {
		log.Printf("console: pending action form for %s is %d bytes, over %d; not parked", r.URL.Path, len(form), pendingFormMax)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", stepUpHoldFailed)
		return false
	}
	return true
}

// pendingForm is r's form as a stash stores it: URL-encoded, without csrf.
func pendingForm(r *http.Request) (string, error) {
	// The handler has already read fields off this request, so PostForm is
	// parsed and cached; Encode gives back exactly what it will be re-fed.
	if err := r.ParseForm(); err != nil {
		return "", err
	}
	// The csrf field is deliberately NOT stored. It is derived from the session
	// (csrf.go) and, from a page rendered before csrf-v1, may be the raw session
	// token itself; sessions are kept hashed here precisely so a database read
	// is not a session, and parking one in a form blob would undo that. The
	// resume re-injects it from the cookie the resuming request carries — which
	// costs nothing in safety, because the cross-site question was already
	// answered before this stash was ever created.
	form := url.Values{}
	for k, v := range r.PostForm {
		if k != "csrf" {
			form[k] = v
		}
	}
	return form.Encode(), nil
}

// stepUpExpiredText answers a callback with no attempt this browser can use.
const stepUpExpiredText = "That confirmation is stale or was started in another browser. Nothing has been changed — please try the action again."

// handleStepUpCallback is where a re-authentication lands. It trusts nothing
// about the redirect itself: the cookie named for the query state must hold
// that state, the attempt it names must be this session's and unused, and is
// spent before anything else happens; the code is exchanged server-side with
// the attempt's own verifier, and the grant that comes back must name the
// SAME address as the session and carry an auth_time inside the window. Only
// then is the gesture recorded and the attempt's own parked action resumed
// (spec §7.4.1).
func (s *Server) handleStepUpCallback(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	// A step-up started before attempts moved server-side carries
	// state.verifier.pending under the old name. It is never read: cleared,
	// and the callback below finds no attempt cookie for it.
	if _, err := r.Cookie(legacyStepUpCookie); err == nil {
		s.clearCookie(w, legacyStepUpCookie)
	}
	state := r.URL.Query().Get("state")
	if state == "" {
		s.renderMessage(w, r, http.StatusBadRequest, "Confirmation expired", stepUpExpiredText)
		return
	}
	// The cookie named for the query state ties the callback to the browser
	// that started it; only that attempt's cookie is cleared.
	name := s.stepUpCookieName(state)
	c, err := r.Cookie(name)
	if err != nil || c.Value == "" {
		s.renderMessage(w, r, http.StatusBadRequest, "Confirmation expired", stepUpExpiredText)
		return
	}
	s.clearCookie(w, name)
	if subtle.ConstantTimeCompare([]byte(c.Value), []byte(state)) != 1 {
		s.renderMessage(w, r, http.StatusBadRequest, "Confirmation mismatch",
			"That response didn't match this browser's confirmation attempt. Nothing has been changed — please try the action again.")
		return
	}
	// Spent here, before the code exchange: Keymail's code is single use, so
	// a failed exchange could not be retried anyway, and a second landing of
	// this callback finds nothing to redeem.
	att, err := s.store.RedeemStepUpAttempt(r.Context(), state, raw, time.Now())
	if err != nil {
		if !errors.Is(err, errStepUpAttemptGone) {
			log.Printf("console: redeem step-up attempt: %v", err)
		}
		s.renderMessage(w, r, http.StatusBadRequest, "Confirmation expired", stepUpExpiredText)
		return
	}
	// burn drops the attempt's parked action on every refusal below: the
	// attempt is spent, so nothing could ever resume it.
	burn := func() { s.store.takePendingActionByHash(att.PendingHash, raw, time.Now()) }
	if e := r.URL.Query().Get("error"); e != "" {
		// Cancelled at Keymail, or refused there. Not an error state — but
		// emphatically not a pass either.
		burn()
		s.renderMessage(w, r, http.StatusOK, "Not confirmed",
			"You didn't confirm it was you, so nothing has been changed.")
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		burn()
		s.renderMessage(w, r, http.StatusBadRequest, "Not confirmed",
			"Keymail sent no authorization code. Nothing has been changed — please try the action again.")
		return
	}
	// The attempt was started for this session's address; a session row is
	// never re-pointed, but the check costs nothing.
	if att.Address != addr {
		burn()
		log.Printf("console: step-up attempt for another address in the session of %s", addr)
		s.renderMessage(w, r, http.StatusBadRequest, "Confirmation expired", stepUpExpiredText)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	grant, err := s.km.ExchangeGrant(ctx, code, att.Verifier, true)
	if err != nil {
		burn()
		log.Printf("console: step-up exchange: %v", err)
		s.renderMessage(w, r, http.StatusBadGateway, "Can't confirm it's you", stepUpUnavailable)
		return
	}
	now := time.Now()
	// The identity check. Keymail's identity service is deliberately anonymous —
	// a fresh assertion there proves SOME registered passkey was verified, not
	// whose. This comparison is what turns it into proof about this session's
	// owner: step up with somebody else's passkey and the address won't match.
	//
	// EXACT bytes, never a fold (H4-M11). Keymail's grant carries no subject
	// beyond the address, and sign-in keys a Keymail identity by the address
	// Keymail returns, verbatim (ResolveSignIn), so the session's address IS
	// that string for the same identity. strings.EqualFold would accept
	// SAM@... or ſam@... (U+017F folds to "s"): different Keymail identities
	// that sign-in itself treats as different people.
	if !isCanonicalIdentity(grant.Address) {
		burn()
		log.Printf("console: step-up refused: Keymail returned a non-canonical address for session of %s", addr)
		s.renderMessage(w, r, http.StatusForbidden, "Not confirmed",
			"Keymail vouched for an address in a form this console can't use. Nothing has been changed.")
		return
	}
	if grant.Address != addr {
		burn()
		log.Printf("console: step-up address mismatch for session of %s", addr)
		s.renderMessage(w, r, http.StatusForbidden, "Not confirmed",
			"That passkey belongs to a different Keymail address than the one you're signed in as. Nothing has been changed.")
		return
	}
	// A re-authorization rotates the console's grant at Keymail, so the stored
	// token would otherwise be dead by the next invite or confirmation send.
	if err := s.store.SetGrantToken(grant.Address, grant.Token, now); err != nil {
		log.Printf("console: step-up grant refresh: %v", err)
	}
	// Fail closed on a missing or stale auth_time. An IdP that did not report
	// when the gesture happened has not proved that one did.
	if !usableStepUpAuthTime(grant.AuthTime, now) {
		burn()
		log.Printf("console: step-up produced no usable auth_time (zero=%v age=%s)", grant.AuthTime.IsZero(), now.Sub(grant.AuthTime))
		s.renderMessage(w, r, http.StatusForbidden, "Can't confirm it's you", stepUpUnavailable)
		return
	}
	// Every verified callback records its gesture: strictly for a bound
	// attempt, which stores on the attempt whether it was the gesture's first
	// use; insert-or-ignore for an ordinary one.
	bound := att.Binding != (stepUpBinding{})
	if _, err := s.store.RecordGesture(r.Context(), state, addr, grant.AuthTime, bound); err != nil {
		burn()
		log.Printf("console: record step-up gesture: %v", err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not record your confirmation. Please try the action again.")
		return
	}
	// Only an ordinary attempt makes the browser fresh for StepUpWindow. A
	// bound attempt (an approval) does not: approving one thing must not
	// open the window for every other gated action.
	if !bound {
		if err := s.store.RecordStepUp(raw, addr, grant.AuthTime, now); err != nil {
			burn()
			log.Printf("console: record step-up: %v", err)
			s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not record your confirmation. Please try the action again.")
			return
		}
	}
	// Exactly the attempt's own parked action, never a token from the request.
	pending, ok := s.store.takePendingActionByHash(att.PendingHash, raw, now)
	if !ok {
		// Confirmed, but the held action is gone (expired or already
		// resumed). Say so plainly rather than guessing.
		s.renderMessage(w, r, http.StatusOK, "Confirmed",
			"Thanks — that's you. The action you were doing has expired, so nothing was changed. Please try it again.")
		return
	}
	s.resume(w, r.WithContext(withStepUpAttempt(r.Context(), hashToken(state), att.Binding)), pending)
}

// stepUpReplayKey marks a request's context as the replay of a held POST
// (resume). Only the server sets it: a browser cannot send a context.
type stepUpReplayKey struct{}

// stepUpReplay is whether r is resume's replay of a held POST.
func stepUpReplay(r *http.Request) bool {
	v, _ := r.Context().Value(stepUpReplayKey{}).(bool)
	return v
}

// resume re-runs the held POST through the console's own router, so it meets
// every gate it would have met the first time — session, CSRF, membership,
// ownership, and the step-up gate that now passes. Re-dispatching rather than
// calling a handler directly is the point: there is no bypass path, because
// there is no second door.
func (s *Server) resume(w http.ResponseWriter, r *http.Request, p *pendingAction) {
	_, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	form, err := url.ParseQuery(p.Form)
	if err != nil {
		log.Printf("console: resume %s %s: %v", p.Method, p.Path, err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not resume that action. Please try it again.")
		return
	}
	// The claim-only cookie cannot reach /auth. Return to its path after
	// proof with the explicit selection already confirmed before step-up.
	// Only this consumed select stash can request a browser POST; OAuth alone cannot.
	if p.Path == "/demo/claim/select" {
		if p.Method == http.MethodPost {
			s.setDemoClaimSelection(w, raw, form)
		}
		http.Redirect(w, r, "/demo/claim", http.StatusSeeOther)
		return
	}
	// Put back the one field the stash refuses to hold (see requireFreshAuth):
	// the resumed request must satisfy the same CSRF check as any other, and
	// the token it satisfies it with is this browser's own, read from its
	// cookie, not something recovered from storage.
	form.Set("csrf", csrfToken(raw))
	// The replay context is r's plus stepUpReplayKey. A Keymail callback's r
	// already carries the attempt it redeemed (withStepUpAttempt), which the
	// approve handler reads with stepUpAttemptFrom; an email step-up's r
	// carries none.
	req, err := http.NewRequestWithContext(context.WithValue(r.Context(), stepUpReplayKey{}, true), p.Method, p.Path, strings.NewReader(form.Encode()))
	if err != nil {
		log.Printf("console: resume %s %s: %v", p.Method, p.Path, err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not resume that action. Please try it again.")
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// The session cookie rides along — the resumed request is the same browser,
	// and every gate it passes it passes on its own credentials, not on ours.
	req.Header["Cookie"] = r.Header["Cookie"]
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	req.Host = r.Host
	req.RemoteAddr = r.RemoteAddr
	// Admitted as the held POST's own unit of record work (the callback
	// path is exempt from the gate; the action it resumes is not), so a
	// resumed purge or teardown dispatches by the unit like any other.
	s.serveAdmitted(w, req)
}
