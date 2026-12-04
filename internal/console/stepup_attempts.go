package console

// Step-up attempts: the binding in one place (spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md
// §7.4.1, Paul's ruling A3).
//
// The invariant: a verified Keymail callback replays exactly the action the
// console started that step-up for, once, in the browser session that started
// it. The step-up cookie used to carry state.verifier.pending unsigned, and
// the callback took the verifier and the pending token from it independently,
// so a client controlling its own cookies could pair one action's verified
// callback with another parked action (Astra R2 P1-1). Now the browser holds
// the state alone, in a cookie named for it; everything else is a server-side
// attempt row found by the state's hash, bound to the session, and redeemed
// once by a conditional UPDATE before the code is exchanged.
//
// Every verified callback also records its gesture (address, auth_time) in
// spent_gestures, so an approval (a bound attempt) can tell a gesture made
// for it from one made for anything else.

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
)

const (
	// stepUpCookiePrefix names a per-attempt step-up cookie: the prefix and
	// the first 12 hex of hashToken(state). On an https console the name
	// also takes the __Host- prefix (stepUpCookieName).
	stepUpCookiePrefix = "carlos_stepup_"

	// legacyStepUpCookie is the one cookie that carried
	// state.verifier.pending before attempts moved server-side. A callback
	// that finds it clears it; it is never read for anything.
	legacyStepUpCookie = "carlos_console_stepup"

	// stepUpAttemptsMax is how many unexpired, unused attempts one browser
	// session may hold: enough for a few tabs, few enough that the cookies
	// stay bounded. A start beyond it retires the oldest.
	stepUpAttemptsMax = 3

	// stepUpKeep is how long used and expired attempts, and spent gestures,
	// are kept before the step-up write path prunes them. A gesture only
	// matters while its auth_time is inside StepUpWindow, so a day is ample.
	stepUpKeep = 24 * time.Hour
)

// errStepUpAttemptGone is a redeem or lookup that found no attempt it could
// use: unknown, another session's, expired, retired or already used.
var errStepUpAttemptGone = errors.New("step-up: attempt not found, expired or already used")

// stepUpBinding ties a step-up attempt to one approval row and one stage of
// it (requester or owner). The zero value is an ordinary attempt.
type stepUpBinding struct {
	ApprovalHash, Stage string
}

// String is the binding as the attempt row stores it: "" for an ordinary
// attempt, else ApprovalHash:Stage.
func (b stepUpBinding) String() string {
	if b == (stepUpBinding{}) {
		return ""
	}
	return b.ApprovalHash + ":" + b.Stage
}

// parseStepUpBinding reads String's form back. The approval hash is hex, so
// the first colon is the separator.
func parseStepUpBinding(s string) (stepUpBinding, error) {
	if s == "" {
		return stepUpBinding{}, nil
	}
	h, st, ok := strings.Cut(s, ":")
	if !ok || h == "" || st == "" {
		return stepUpBinding{}, errors.New("step-up: malformed attempt binding")
	}
	return stepUpBinding{ApprovalHash: h, Stage: st}, nil
}

// stepUpAttempt is what a redeemed attempt hands the callback: who started
// it, the PKCE verifier to exchange with, the parked action to replay, and
// what it is bound to.
type stepUpAttempt struct {
	Address, Verifier, PendingHash string
	Binding                        stepUpBinding
}

// stepUpAttemptTables is this file's schema, created by migrateStepUp.
func stepUpAttemptTables() []string {
	return []string{
		// One row per step-up the console started. The browser holds only
		// the state; this row holds everything the callback acts on.
		`CREATE TABLE IF NOT EXISTS step_up_attempts (
  state_hash    TEXT PRIMARY KEY,
  session_hash  TEXT NOT NULL,
  address       TEXT NOT NULL,
  verifier      TEXT NOT NULL,
  pending_hash  TEXT NOT NULL,
  binding       TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  expires_at    INTEGER NOT NULL,
  used_at       INTEGER,
  auth_time     INTEGER,
  gesture_first INTEGER NOT NULL DEFAULT 0
);`,
		`CREATE INDEX IF NOT EXISTS step_up_attempts_session ON step_up_attempts (session_hash, used_at, expires_at);`,
		// One row per gesture a verified callback accepted, from any attempt.
		// The primary key is what makes "first" mean first. auth_time is in
		// whole seconds (the ID token's claim), so two real gestures by one
		// person in the same second share a key: the second reads as
		// already spent, and an approval made with it is refused (try
		// again). That fails closed, and two gestures by one person within
		// a second are rare, so it is accepted.
		`CREATE TABLE IF NOT EXISTS spent_gestures (
  address    TEXT NOT NULL,
  auth_time  INTEGER NOT NULL,
  state_hash TEXT NOT NULL,
  PRIMARY KEY (address, auth_time)
);`,
	}
}

// StartStepUpAttempt records a new attempt for the browser session
// rawSession and returns its state, the only thing the browser will hold.
// pendingToken is the parked action's token (StashPendingAction); only its
// hash is stored.
//
// A session holds at most stepUpAttemptsMax unexpired, unused attempts. A
// start beyond that RETIRES the oldest (spec rev 5 §7.4.1): marked used, so
// its callback is refused, and its parked action burned, so it never runs.
// The retired attempts' state hashes come back so the caller can clear their
// cookies (stepUpCookieNameForHash). Retiring and inserting are one
// transaction, so concurrent starts cannot leave more than the cap live.
//
// It also prunes attempts and spent gestures older than stepUpKeep, the same
// write-path housekeeping as StashPendingAction's.
func (s *Store) StartStepUpAttempt(ctx context.Context, rawSession, address, verifier, pendingToken string, b stepUpBinding, now time.Time) (state string, retired []string, err error) {
	cutoff := now.Add(-stepUpKeep).Unix()
	s.db.ExecContext(ctx, `DELETE FROM step_up_attempts WHERE created_at < ?`, cutoff)
	s.db.ExecContext(ctx, `DELETE FROM spent_gestures WHERE auth_time < ?`, cutoff)
	state, err = NewVerifier()
	if err != nil {
		return "", nil, err
	}
	sessionHash := hashToken(rawSession)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()
	// The live attempts beyond the newest stepUpAttemptsMax-1, oldest first:
	// what must go so the new one fits.
	rows, err := tx.QueryContext(ctx, `SELECT state_hash, pending_hash FROM step_up_attempts
WHERE session_hash = ? AND used_at IS NULL AND expires_at > ?
ORDER BY created_at DESC, rowid DESC LIMIT -1 OFFSET ?`, sessionHash, now.Unix(), stepUpAttemptsMax-1)
	if err != nil {
		return "", nil, err
	}
	var pendings []string
	for rows.Next() {
		var sh, ph string
		if err := rows.Scan(&sh, &ph); err != nil {
			rows.Close()
			return "", nil, err
		}
		retired = append(retired, sh)
		pendings = append(pendings, ph)
	}
	if err := rows.Close(); err != nil {
		return "", nil, err
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	for i, sh := range retired {
		if _, err := tx.ExecContext(ctx, `UPDATE step_up_attempts SET used_at = ? WHERE state_hash = ? AND used_at IS NULL`,
			now.Unix(), sh); err != nil {
			return "", nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM pending_actions WHERE token_hash = ? AND session_hash = ?`,
			pendings[i], sessionHash); err != nil {
			return "", nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO step_up_attempts
(state_hash, session_hash, address, verifier, pending_hash, binding, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		hashToken(state), sessionHash, address, verifier, hashToken(pendingToken), b.String(),
		now.Unix(), now.Add(stepUpFlowTTL).Unix()); err != nil {
		return "", nil, err
	}
	if err := tx.Commit(); err != nil {
		return "", nil, err
	}
	return state, retired, nil
}

// pruneStepUpAttempts is the step-up attempts' share of the console's
// write-path housekeeping (PurgeExpired), so attempts and spent gestures
// are shed even on a console where nobody starts another step-up. An
// attempt goes one flow TTL after it expired: a redeemed attempt is read
// again by its replay (AttemptGesture), and the grace keeps that read from
// racing the prune. A spent gesture goes after stepUpKeep: it only matters
// while its auth_time could still be inside StepUpWindow.
func (s *Store) pruneStepUpAttempts(ctx context.Context, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM step_up_attempts WHERE expires_at < ?`, now.Add(-stepUpFlowTTL).Unix()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM spent_gestures WHERE auth_time < ?`, now.Add(-stepUpKeep).Unix())
	return err
}

// RedeemStepUpAttempt spends the attempt for state, once, for the session
// that started it: one conditional UPDATE marks it used where it is unused,
// unexpired and this session's, and returns what the callback needs. Any
// other case is errStepUpAttemptGone and spends nothing; in particular,
// another session presenting the state does not burn the attempt for the
// browser that started it.
func (s *Store) RedeemStepUpAttempt(ctx context.Context, state, rawSession string, now time.Time) (*stepUpAttempt, error) {
	if state == "" {
		return nil, errStepUpAttemptGone
	}
	var a stepUpAttempt
	var binding string
	err := s.db.QueryRowContext(ctx, `UPDATE step_up_attempts SET used_at = ?
WHERE state_hash = ? AND session_hash = ? AND used_at IS NULL AND expires_at > ?
RETURNING address, verifier, pending_hash, binding`,
		now.Unix(), hashToken(state), hashToken(rawSession), now.Unix()).
		Scan(&a.Address, &a.Verifier, &a.PendingHash, &binding)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errStepUpAttemptGone
	}
	if err != nil {
		return nil, err
	}
	if a.Binding, err = parseStepUpBinding(binding); err != nil {
		return nil, err
	}
	return &a, nil
}

// RecordGesture records the gesture (address, authTime) a verified callback
// for the attempt state accepted, and answers whether this was the first
// time the console saw it. Every verified callback records one. strict is
// for a bound attempt: the answer and the auth_time are also stored on the
// attempt, where AttemptGesture reads them, so an approval reads its gesture
// from its own attempt and never from step_ups, which another tab can
// overwrite. An ordinary attempt records insert-or-ignore: a gesture already
// spent does not stop an ordinary action, which keeps the five-minute
// window as before.
func (s *Store) RecordGesture(ctx context.Context, state, address string, authTime time.Time, strict bool) (first bool, err error) {
	stateHash := hashToken(state)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO spent_gestures (address, auth_time, state_hash)
VALUES (?, ?, ?) ON CONFLICT (address, auth_time) DO NOTHING`, address, authTime.Unix(), stateHash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	first = n == 1
	if strict {
		res, err := tx.ExecContext(ctx, `UPDATE step_up_attempts SET auth_time = ?, gesture_first = ?
WHERE state_hash = ? AND used_at IS NOT NULL`, authTime.Unix(), boolInt(first), stateHash)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return false, err
		} else if n != 1 {
			return false, errStepUpAttemptGone
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return first, nil
}

// AttemptGesture is what a bound attempt's callback recorded: the gesture's
// auth_time, whether it was the first use of that gesture, and the
// attempt's binding. The approve handler reads it on the replay, by the
// state hash the replay context carries (stepUpAttemptHash). An attempt
// with no gesture recorded (unused, or ordinary) is errStepUpAttemptGone.
func (s *Store) AttemptGesture(ctx context.Context, stateHash string) (authTime time.Time, first bool, b stepUpBinding, err error) {
	var at sql.NullInt64
	var gf int
	var binding string
	err = s.db.QueryRowContext(ctx, `SELECT auth_time, gesture_first, binding FROM step_up_attempts
WHERE state_hash = ? AND used_at IS NOT NULL`, stateHash).Scan(&at, &gf, &binding)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, stepUpBinding{}, errStepUpAttemptGone
	}
	if err != nil {
		return time.Time{}, false, stepUpBinding{}, err
	}
	if !at.Valid {
		return time.Time{}, false, stepUpBinding{}, errStepUpAttemptGone
	}
	if b, err = parseStepUpBinding(binding); err != nil {
		return time.Time{}, false, stepUpBinding{}, err
	}
	return time.Unix(at.Int64, 0), gf == 1, b, nil
}

// signInGesture is the Keymail sign-in callback's handling of the grant's
// gesture. The gesture is spent like any other (spec §7.4.1): recorded in
// spent_gestures, insert-or-ignore, so a gesture made to sign in can never
// later count as a first gesture for an approval. state is the sign-in
// flow's state. It returns the auth_time a sign-in that asked for a fresh
// gesture passes on to finishSignin (zero otherwise). On false the response
// is written and the sign-in stops.
func (s *Server) signInGesture(w http.ResponseWriter, r *http.Request, state string, g Grant, fresh bool) (time.Time, bool) {
	if !g.AuthTime.IsZero() {
		if _, err := s.store.RecordGesture(r.Context(), state, g.Address, g.AuthTime, false); err != nil {
			log.Printf("console: record sign-in gesture: %v", err)
			s.renderMessage(w, r, http.StatusInternalServerError, "Sign-in failed",
				"Could not record your sign-in. Please start again.")
			return time.Time{}, false
		}
	}
	if fresh && usableStepUpAuthTime(g.AuthTime, time.Now()) {
		return g.AuthTime, true
	}
	return time.Time{}, true
}

// stepUpCookieName is the per-attempt cookie for state: the prefix and the
// first 12 hex of hashToken(state), under __Host- on an https console so a
// sibling subdomain cannot set one. A plain-http console (local development)
// drops the __Host- prefix, because a browser refuses a __Host- cookie that
// is not Secure, and Secure follows the origin's scheme like every other
// cookie here.
func (s *Server) stepUpCookieName(state string) string {
	return s.stepUpCookieNameForHash(hashToken(state))
}

// stepUpCookieNameForHash is stepUpCookieName for a caller holding only the
// state's hash (a retired attempt's row).
func (s *Server) stepUpCookieNameForHash(stateHash string) string {
	name := stepUpCookiePrefix + stateHash[:12]
	if s.secure {
		return "__Host-" + name
	}
	return name
}

// stepUpAttemptKey carries, in a replay's context, the attempt the replay
// came from. Only resume sets it: a browser cannot send a context.
type stepUpAttemptKey struct{}

type stepUpAttemptRef struct {
	stateHash string
	binding   stepUpBinding
}

// withStepUpAttempt is ctx carrying the attempt stateHash, bound to b.
func withStepUpAttempt(ctx context.Context, stateHash string, b stepUpBinding) context.Context {
	return context.WithValue(ctx, stepUpAttemptKey{}, stepUpAttemptRef{stateHash: stateHash, binding: b})
}

// stepUpAttemptFrom is the binding of the attempt whose replay r is. ok is
// false for any request that is not a Keymail step-up replay (an email
// step-up's replay included).
func stepUpAttemptFrom(r *http.Request) (stepUpBinding, bool) {
	ref, ok := r.Context().Value(stepUpAttemptKey{}).(stepUpAttemptRef)
	if !ok || ref.stateHash == "" {
		return stepUpBinding{}, false
	}
	return ref.binding, true
}

// stepUpAttemptHash is the state hash of the attempt whose replay r is ("" if
// none), the key AttemptGesture reads.
func stepUpAttemptHash(r *http.Request) string {
	ref, _ := r.Context().Value(stepUpAttemptKey{}).(stepUpAttemptRef)
	return ref.stateHash
}
