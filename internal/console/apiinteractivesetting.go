// The interactive sessions setting (rootfs apps spec §5.10, C9): `carlos
// apps set --interactive on|off`. While it is off, no member can open a
// terminal on the app's instances with `carlos run -it` or `carlos console`.
//
// The same door sets the app's interactive session policy (spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md §6):
// `passkey`, `owner_approval` and `limit_seconds`, kept in the console
// database (interactivepolicy.go), never in the same request as
// `interactive`, which lives in config.json.
//
// GATE: apiAccountApp proves membership, and the route is registered with
// the ZERO role set: a session is a live shell into production data, so a
// credential the app holds must not open that door for itself. Turning it
// ON is an account owner's act; any member may turn it OFF, since off only
// takes authority away. Likewise any member may TIGHTEN the policy; a
// LOOSENING is an owner's, and is not applied here at all: it becomes a
// settings approval (sessionapprovals.go) that the owner completes with a
// passkey on the approve page (sessionapprove.go), which applies it.
//
// THE OFF/ON INVARIANT (§6.2, Paul's ruling B): every PUT that sets
// interactive, on or off, first clears passkey_off in the console database,
// durably, and only then writes config.json. It is enforced in one place,
// setInteractiveWithPolicy, under the app's name lock. A bucket write that
// fails leaves the stricter policy in place.
package console

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
)

const (
	// RFS-6-C38: a member asked to turn it on.
	apiInteractiveOwnerOnly = "only an owner of the account can turn interactive sessions on"
	// RFS-6-C39: the body did not say on or off.
	apiInteractiveMissing = "say whether interactive sessions are on or off"
	// RFS-6-C40: "on" or "off", the app, then "cli".
	apiInteractiveAudit = "turned interactive sessions %s for %s (%s)"
)

// Activity actions of the policy door (spec §8).
const (
	auditActionPolicyRequested   = "interactive-policy-requested"
	auditActionApprovalCancelled = "interactive-approval-cancelled"
)

// apiInteractivePut is the PUT body. Each field is a pointer: absent leaves
// that setting alone. `interactive` may not travel with the others.
type apiInteractivePut struct {
	Interactive *bool `json:"interactive"`
	// Passkey is passkey approval: true is on (the default), false off.
	Passkey       *bool `json:"passkey"`
	OwnerApproval *bool `json:"owner_approval"`
	// LimitSeconds is the session limit; 0 removes it.
	LimitSeconds *int `json:"limit_seconds"`
}

// change is the body's policy fields as a change, and whether it has any.
func (b apiInteractivePut) change() (InteractivePolicyChange, bool) {
	var c InteractivePolicyChange
	if b.Passkey != nil {
		off := !*b.Passkey
		c.PasskeyOff = &off
	}
	c.OwnerApproval, c.LimitSeconds = b.OwnerApproval, b.LimitSeconds
	return c, c.PasskeyOff != nil || c.OwnerApproval != nil || c.LimitSeconds != nil
}

// apiInteractivePolicy is the door's 200 answer: the policy in force after
// the request, with interactive when the request set it, and passkey_reset
// when setting it turned passkey approval back on.
type apiInteractivePolicy struct {
	Interactive   *bool `json:"interactive,omitempty"`
	Passkey       bool  `json:"passkey"`
	OwnerApproval bool  `json:"owner_approval"`
	LimitSeconds  int   `json:"limit_seconds"`
	PasskeyReset  bool  `json:"passkey_reset,omitempty"`
}

func policyAnswerOf(p InteractivePolicy) apiInteractivePolicy {
	return apiInteractivePolicy{Passkey: !p.PasskeyOff, OwnerApproval: p.OwnerApproval, LimitSeconds: p.LimitSeconds}
}

// apiInteractiveApproval is the door's 202 answer to a loosening: the
// approval the owner completes in the console. ID is the secret only this
// credential holds (the row keeps its hash); Poll is the path that answers
// to it.
type apiInteractiveApproval struct {
	ID      string    `json:"id"`
	URL     string    `json:"url"`
	Code    string    `json:"code"`
	Poll    string    `json:"poll"`
	Expires time.Time `json:"expires"`
}

// apiInteractiveApprovalState is the poll door's answer. State is pending,
// approved (the change is applied), denied, expired or cancelled; Reason
// says why a cancelled one was (approvalCancel*); Policy is the policy in
// force once approved.
type apiInteractiveApprovalState struct {
	State   string                `json:"state"`
	Expires time.Time             `json:"expires"`
	Reason  string                `json:"reason,omitempty"`
	Policy  *apiInteractivePolicy `json:"policy,omitempty"`
}

// apiInteractiveState is the read door's answer (`carlos apps interactive`):
// whether interactive sessions are on, and the policy in force, the
// defaults when the app has no policy row. The policy fields are absent
// from a host-claim console, which holds no policy.
type apiInteractiveState struct {
	Interactive   bool  `json:"interactive"`
	Passkey       *bool `json:"passkey,omitempty"`
	OwnerApproval *bool `json:"owner_approval,omitempty"`
	LimitSeconds  *int  `json:"limit_seconds,omitempty"`
	// Sessions is every session open on the app (#1678), by instance and
	// then by when it opened; empty, never absent, from a console that
	// holds the policy, so a CLI can tell "none open" from an older
	// console that does not say (omitzero: nil, on a host-claim console,
	// is left out; empty is not).
	Sessions []apiInteractiveSession `json:"sessions,omitzero"`
}

// apiInteractiveSession is one open session: the instance, who opened it,
// and when (UTC).
type apiInteractiveSession struct {
	Instance string    `json:"instance"`
	By       string    `json:"by"`
	Since    time.Time `json:"since"`
}

// handleAPIInteractiveGet is the read door: any member of the account, a
// person only (the route's zero role set, as the PUT's). It reads
// interactive from config.json, as the box does, and the policy from the
// console database by the app's lifetime.
func (s *Server) handleAPIInteractiveGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	var out apiInteractiveState
	if !s.cfg.HostClaim {
		life, trashed, err := s.store.AppLifetime(ctx, acct.ID, app)
		switch {
		case errors.Is(err, errAppLifetimeNone) || err == nil && trashed:
			http.NotFound(w, r)
			return
		case err != nil:
			log.Printf("console: api interactive read %s/%s: lifetime: %v", acct.Sqid, app, err)
			jsonError(w, http.StatusInternalServerError, copyPolicyReadFailed)
			return
		}
		pol, err := s.store.InteractivePolicyOf(ctx, life)
		if err != nil {
			log.Printf("console: api interactive read %s/%s: policy: %v", acct.Sqid, app, err)
			jsonError(w, http.StatusInternalServerError, copyPolicyReadFailed)
			return
		}
		passkey, owner, limit := !pol.PasskeyOff, pol.OwnerApproval, pol.LimitSeconds
		out.Passkey, out.OwnerApproval, out.LimitSeconds = &passkey, &owner, &limit
		out.Sessions = []apiInteractiveSession{}
		for _, o := range s.interactive.openSessions(acct.Sqid, app) {
			out.Sessions = append(out.Sessions, apiInteractiveSession{Instance: o.Host, By: o.By, Since: o.Since.UTC()})
		}
	}
	on, err := appconfig.GetInteractive(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		s.configStoreError(w, fmt.Sprintf("api interactive read %s/%s", acct.Sqid, app), err)
		return
	}
	out.Interactive = on
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAPIInteractivePut(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, apiSwapLimited)
		return
	}
	// Pointers, so an absent field is refused rather than read as off. The
	// strict reader refuses a misspelt key by name.
	var req apiInteractivePut
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	c, hasPolicy := req.change()
	switch {
	case req.Interactive == nil && !hasPolicy:
		jsonError(w, http.StatusBadRequest, apiInteractiveMissing)
	case req.Interactive != nil && hasPolicy:
		// Two stores: one approval could not apply both atomically (Astra
		// R2 P2-4). The CLI makes two calls.
		jsonError(w, http.StatusBadRequest, copyPolicyMixed)
	case req.Interactive != nil:
		s.putInteractiveSetting(w, r, addr, acct, app, *req.Interactive)
	default:
		s.putInteractivePolicy(w, r, addr, acct, app, c)
	}
}

// putInteractiveSetting is the PUT that sets interactive on or off.
func (s *Server) putInteractiveSetting(w http.ResponseWriter, r *http.Request, addr string, acct *Account, app string, on bool) {
	if on && acct.Role != RoleOwner {
		jsonError(w, http.StatusForbidden, apiInteractiveOwnerOnly)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	res, err := s.setInteractiveWithPolicy(ctx, acct, app, addr, on, time.Now())
	// The database step is durable before the bucket write, so it is
	// audited whether or not that write landed, in words that claim nothing
	// about interactive itself: that is audited below, once confirmed.
	if res.reset {
		s.audit(acct, app, addr, "interactive", fmt.Sprintf(auditPolicyReset, app, onOff(on)))
	}
	for _, a := range res.cancelled {
		s.audit(acct, app, addr, auditActionApprovalCancelled,
			fmt.Sprintf(auditPolicyCancelledOff, policyChangeWords(derefChange(a.Change)), app, a.UserCode))
	}
	var bw *interactiveBucketError
	switch {
	case errors.As(err, &bw):
		// A failed or unanswered write: it may have landed. The reset is
		// confirmed; the interactive change is not, either way.
		ref := configStoreRefusal(fmt.Sprintf("api interactive %s/%s", acct.Sqid, app), bw.err)
		msg := ref.Msg
		if res.reset {
			msg = fmt.Sprintf(copyPolicyResetBucketFailed, app, ref.Msg, app)
		}
		jsonError(w, ref.Status, msg)
		return
	case errors.Is(err, errAppLifetimeNone):
		http.NotFound(w, r)
		return
	case err != nil:
		log.Printf("console: api interactive %s/%s: passkey reset: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusInternalServerError, copyPolicyFailed)
		return
	}
	s.audit(acct, app, addr, "interactive", fmt.Sprintf(apiInteractiveAudit, onOff(res.on), app, "cli"))
	// The box reads the setting with the app's config: the serial makes the
	// fast loop read it within seconds.
	s.bumpSerial(ctx)
	out := policyAnswerOf(res.policy)
	out.Interactive, out.PasskeyReset = &res.on, res.reset
	writeJSON(w, http.StatusOK, out)
}

// interactiveSet is what setInteractiveWithPolicy did: interactive as the
// bucket now holds it (when the write was confirmed), the policy in force,
// whether passkey approval was turned back on, and the settings approvals
// turning interactive off cancelled.
type interactiveSet struct {
	on        bool
	policy    InteractivePolicy
	reset     bool
	cancelled []*SessionApproval
}

// interactiveBucketError is setInteractiveWithPolicy's config.json write
// failing, after the database step landed.
type interactiveBucketError struct{ err error }

func (e *interactiveBucketError) Error() string { return e.err.Error() }
func (e *interactiveBucketError) Unwrap() error { return e.err }

// setInteractiveWithPolicy sets interactive on or off for the app, holding
// the app's name lock: first, in one database transaction, passkey_off is
// cleared (and, turning off, the app's live settings approvals are
// cancelled, §6.2); then config.json is written. A failed bucket write is
// an *interactiveBucketError and leaves the database step in place.
//
// A host-claim console refuses every interactive session and every policy
// write (claimInteractiveUnsupportedMsg), so it holds no policy to reset
// and skips the database step.
func (s *Server) setInteractiveWithPolicy(ctx context.Context, acct *Account, app, by string, on bool, now time.Time) (interactiveSet, error) {
	defer s.store.lockAppNames(appNameKey{acct.ID, app})()
	var res interactiveSet
	if !s.cfg.HostClaim {
		var err error
		if res, err = s.store.resetInteractivePasskey(ctx, acct.ID, app, !on, by, now); err != nil {
			return interactiveSet{}, err
		}
	}
	got, err := appconfig.SetInteractive(ctx, s.cfg.Releases, acct.Sqid, app, on)
	if err != nil {
		return res, &interactiveBucketError{err}
	}
	res.on = got
	return res, nil
}

// resetInteractivePasskey is setInteractiveWithPolicy's database step, in
// one transaction: the app row's (live) lifetime, its policy with
// passkey_off cleared, and with off its live settings approvals cancelled.
// It returns the policy now in force, whether it cleared passkey_off, and
// the approvals it cancelled (on leaves on unset).
func (s *Store) resetInteractivePasskey(ctx context.Context, accountID int64, app string, off bool, by string, now time.Time) (interactiveSet, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return interactiveSet{}, err
	}
	defer tx.Rollback()
	life, trashed, err := s.AppLifetimeTx(ctx, tx, accountID, app)
	if err != nil {
		return interactiveSet{}, err
	}
	if trashed {
		return interactiveSet{}, errAppLifetimeNone
	}
	var res interactiveSet
	if res.policy, err = interactivePolicyTx(ctx, tx, life); err != nil {
		return interactiveSet{}, err
	}
	if res.reset = res.policy.PasskeyOff; res.reset {
		res.policy.PasskeyOff = false
		if err := putInteractivePolicyTx(ctx, tx, life, res.policy, by, now); err != nil {
			return interactiveSet{}, err
		}
	}
	if off {
		if res.cancelled, err = cancelSettingApprovalsTx(ctx, tx, life, approvalCancelInteractiveOff, now); err != nil {
			return interactiveSet{}, err
		}
	}
	return res, tx.Commit()
}

// putInteractivePolicy is the PUT that changes the policy: a tightening
// lands at once; a loosening becomes a settings approval (§6.3).
func (s *Server) putInteractivePolicy(w http.ResponseWriter, r *http.Request, addr string, acct *Account, app string, c InteractivePolicyChange) {
	if s.cfg.HostClaim {
		// Before anything is read or written: a host-claim console refuses
		// interactive sessions, so it refuses their policy too, and makes no
		// approval (the claim gate refuses session_approvals writes).
		jsonError(w, http.StatusConflict, claimInteractiveUnsupportedMsg)
		return
	}
	if c.LimitSeconds != nil && (InteractivePolicy{LimitSeconds: *c.LimitSeconds}).Valid(0) != nil {
		jsonError(w, http.StatusBadRequest, copyPolicyLimitRange)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	// The app's lifetime as this request resolved it (§6.1): everything
	// below acts on this life of the app, or on nothing.
	life, trashed, err := s.store.AppLifetime(ctx, acct.ID, app)
	switch {
	case errors.Is(err, errAppLifetimeNone) || err == nil && trashed:
		http.NotFound(w, r)
		return
	case err != nil:
		log.Printf("console: api interactive policy %s/%s: lifetime: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusInternalServerError, copyPolicyFailed)
		return
	}
	defer s.store.lockAppNames(appNameKey{acct.ID, app})()
	now := time.Now()
	pol, applied, err := s.store.tightenInteractivePolicy(ctx, acct.ID, app, life, c, addr, now)
	if !s.policyRefused(w, acct, app, err) {
		return
	}
	if applied {
		s.audit(acct, app, addr, "interactive", fmt.Sprintf(auditPolicyTightened, policyChangeWords(c), app))
		writeJSON(w, http.StatusOK, policyAnswerOf(pol))
		return
	}
	// A loosening: an owner's, while interactive sessions are on (turning
	// them on would reset it at once, and applying it re-checks that).
	if acct.Role != RoleOwner {
		jsonError(w, http.StatusForbidden, copyPolicyLoosenOwnerOnly)
		return
	}
	on, err := appconfig.GetInteractive(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		s.configStoreError(w, fmt.Sprintf("api interactive policy %s/%s: read the setting", acct.Sqid, app), err)
		return
	}
	if !on {
		jsonError(w, http.StatusConflict, fmt.Sprintf(copyPolicyLoosenWhileOff, app, app))
		return
	}
	id, code, err := s.store.newSessionApprovalLocked(ctx, SessionApproval{Kind: approvalKindSetting, AccountID: acct.ID,
		App: app, Lifetime: life, Change: &c, Requester: addr, CLITokenHash: hashToken(bearer(r)), ClientIP: s.clientIP(r)}, now)
	if !s.policyRefused(w, acct, app, err) {
		return
	}
	s.audit(acct, app, addr, auditActionPolicyRequested, fmt.Sprintf(auditPolicyRequested, policyChangeWords(c), app, code))
	writeJSON(w, http.StatusAccepted, apiInteractiveApproval{
		ID:      id,
		URL:     s.approveURL(code),
		Code:    code,
		Poll:    "/api/cli/apps/" + acct.Sqid + "/" + app + "/interactive/approvals/" + id,
		Expires: now.Add(approvalTTL).UTC().Truncate(time.Second),
	})
}

// policyRefused answers err, a policy step's refusal, and reports whether
// there was none (true: carry on).
func (s *Server) policyRefused(w http.ResponseWriter, acct *Account, app string, err error) bool {
	var live *settingApprovalLiveError
	switch {
	case err == nil:
		return true
	case errors.Is(err, errApprovalAppGone):
		jsonError(w, http.StatusConflict, fmt.Sprintf(copyPolicyAppChanged, app))
	case errors.Is(err, errPolicyOwnerNeedsPasskey):
		jsonError(w, http.StatusConflict, copyPolicyOwnerNeedsPasskey)
	case errors.Is(err, errPolicyOwnerNeedsTwoOwners):
		jsonError(w, http.StatusConflict, copyPolicyOwnerNeedsTwoOwners)
	case errors.Is(err, errPolicyLimitRange):
		jsonError(w, http.StatusBadRequest, copyPolicyLimitRange)
	case errors.As(err, &live):
		jsonError(w, http.StatusConflict, fmt.Sprintf(copyPolicySettingLive, app, live.Requester, live.Expires.UTC().Format(time.RFC3339)))
	default:
		log.Printf("console: api interactive policy %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusInternalServerError, copyPolicyFailed)
	}
	return false
}

// tightenInteractivePolicy applies c to the policy of the app lifetime life
// in one transaction, if c tightens it: the name (accountID, app) must still
// hold that live lifetime (errApprovalAppGone), and the result must pass
// the §6.2 rules (errPolicy*). It reports the policy in force and whether
// it wrote c; a loosening writes nothing and returns the current policy.
func (s *Store) tightenInteractivePolicy(ctx context.Context, accountID int64, app, life string, c InteractivePolicyChange, by string, now time.Time) (InteractivePolicy, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return InteractivePolicy{}, false, err
	}
	defer tx.Rollback()
	cur, next, err := policyChangeTx(ctx, tx, accountID, app, life, c)
	if err != nil {
		return InteractivePolicy{}, false, err
	}
	if cur.Loosens(next) {
		return cur, false, nil
	}
	if next != cur {
		if err := putInteractivePolicyTx(ctx, tx, life, next, by, now); err != nil {
			return InteractivePolicy{}, false, err
		}
	}
	return next, true, tx.Commit()
}

// policyChangeTx is c applied to the policy of life as tx sees it: the
// current policy and the next, once the name (accountID, app) is checked to
// still hold that live lifetime (errApprovalAppGone) and the next passes the
// §6.2 rules. The two-owner rule is checked only when c turns owner
// approval on: an account that has dropped to one owner is refused at the
// door (§7.2 step 4), and must still be able to change anything else.
func policyChangeTx(ctx context.Context, tx *sql.Tx, accountID int64, app, life string, c InteractivePolicyChange) (cur, next InteractivePolicy, err error) {
	got, trashed, err := appLifetimeQ(ctx, tx, accountID, app)
	switch {
	case errors.Is(err, errAppLifetimeNone):
		return cur, next, errApprovalAppGone
	case err != nil:
		return cur, next, err
	case trashed || got != life:
		return cur, next, errApprovalAppGone
	}
	if cur, err = interactivePolicyTx(ctx, tx, life); err != nil {
		return cur, next, err
	}
	next = c.Apply(cur)
	owners, err := ownersQ(ctx, tx, accountID)
	if err != nil {
		return cur, next, err
	}
	if c.OwnerApproval == nil || !*c.OwnerApproval {
		// Not this change's rule to enforce (see above).
		owners = max(owners, 2)
	}
	return cur, next, next.Valid(owners)
}

// ownersQ counts the account's owners.
func ownersQ(ctx context.Context, q rowQuerier, accountID int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM memberships WHERE account_id = ? AND role = ?`,
		accountID, RoleOwner).Scan(&n)
	return n, err
}

// cancelSettingApprovalsTx cancels, inside tx, the live unexpired settings
// approvals of the app lifetime, recording reason, and returns them as they
// were, for the caller's audit rows (one per approval). Session approvals
// are left to their doors, which re-check interactive before they admit.
func cancelSettingApprovalsTx(ctx context.Context, tx *sql.Tx, lifetime, reason string, now time.Time) ([]*SessionApproval, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+approvalCols+` FROM session_approvals
WHERE lifetime = ? AND kind = ? AND state IN `+approvalLiveSQL+` AND expires_at > ?`,
		lifetime, approvalKindSetting, now.Unix())
	if err != nil {
		return nil, err
	}
	var live []*SessionApproval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		live = append(live, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, a := range live {
		if _, err := tx.ExecContext(ctx, `UPDATE session_approvals SET state = ?, cancel_reason = ? WHERE id_hash = ?`,
			approvalCancelled, reason, a.IDHash); err != nil {
			return nil, err
		}
	}
	return live, nil
}

// approveURL is the approve page's link for code, as the CLI prints it.
func (s *Server) approveURL(code string) string {
	return s.cfg.Origin + "/sessions/approve?code=" + url.QueryEscape(code)
}

// handleAPIInteractiveApproval is the poll door of a settings approval:
// GET answers its state; DELETE cancels it (the CLI's Ctrl-C) and answers
// the same. It answers only the credential that asked for it, by the hash
// on the row; every other caller, a member, another owner, the same
// person's other credential, gets the byte-identical 404 an unknown id
// gets (§6.3).
func (s *Server) handleAPIInteractiveApproval(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	a, ok := s.ownSettingApproval(ctx, r, acct, app)
	if !ok {
		http.NotFound(w, r)
		return
	}
	now := time.Now()
	if r.Method == http.MethodDelete {
		err := s.store.CancelApproval(ctx, a.IDHash, approvalCancelCLI, now)
		switch {
		case err == nil:
			words := policyChangeWords(derefChange(a.Change))
			s.audit(acct, app, addr, auditActionApprovalCancelled, fmt.Sprintf(auditPolicyCancelled, words, app))
		case errors.Is(err, errApprovalNotPending), errors.Is(err, errApprovalAppGone):
			// Already decided, expired or its app gone: nothing to cancel.
		default:
			log.Printf("console: api interactive approval %s/%s: cancel: %v", acct.Sqid, app, err)
			jsonError(w, http.StatusInternalServerError, copyPolicyFailed)
			return
		}
		if a, err = s.store.ApprovalByHash(ctx, a.IDHash); err != nil {
			log.Printf("console: api interactive approval %s/%s: re-read: %v", acct.Sqid, app, err)
			jsonError(w, http.StatusInternalServerError, copyPolicyFailed)
			return
		}
	}
	out := apiInteractiveApprovalState{State: a.State, Expires: a.ExpiresAt.UTC()}
	switch {
	case a.State == approvalUsed:
		out.State = "approved"
		pol, err := s.store.InteractivePolicyOf(ctx, a.Lifetime)
		if err != nil {
			log.Printf("console: api interactive approval %s/%s: policy: %v", acct.Sqid, app, err)
			jsonError(w, http.StatusInternalServerError, copyPolicyFailed)
			return
		}
		pa := policyAnswerOf(pol)
		out.Policy = &pa
	case a.State == approvalCancelled:
		out.Reason = a.CancelReason
	case a.State == approvalPending && !now.Before(a.ExpiresAt):
		out.State = approvalExpired
	}
	writeJSON(w, http.StatusOK, out)
}

// ownSettingApproval is the settings approval the request's {id} names, if
// it is this app's and this credential asked for it.
func (s *Server) ownSettingApproval(ctx context.Context, r *http.Request, acct *Account, app string) (*SessionApproval, bool) {
	id := r.PathValue("id")
	if len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" {
		return nil, false
	}
	a, err := s.store.ApprovalByID(ctx, id)
	if err != nil {
		if !errors.Is(err, errApprovalNotFound) {
			log.Printf("console: api interactive approval %s/%s: %v", acct.Sqid, app, err)
		}
		return nil, false
	}
	mine := subtle.ConstantTimeCompare([]byte(a.CLITokenHash), []byte(hashToken(bearer(r)))) == 1
	if !mine || a.Kind != approvalKindSetting || a.AccountID != acct.ID || a.App != app {
		return nil, false
	}
	return a, true
}

func derefChange(c *InteractivePolicyChange) InteractivePolicyChange {
	if c == nil {
		return InteractivePolicyChange{}
	}
	return *c
}

// policyChangeWords names what c sets, in the policy's words.
func policyChangeWords(c InteractivePolicyChange) string {
	var w []string
	if c.PasskeyOff != nil {
		w = append(w, choose(*c.PasskeyOff, copyPolicyPasskeyOff, copyPolicyPasskeyOn))
	}
	if c.OwnerApproval != nil {
		w = append(w, choose(*c.OwnerApproval, copyPolicyOwnerOn, copyPolicyOwnerOff))
	}
	if c.LimitSeconds != nil {
		w = append(w, limitWords(*c.LimitSeconds))
	}
	if len(w) == 0 {
		return copyPolicyChangeNoWord
	}
	return strings.Join(w, copyPolicyWordsJoin)
}

// policyWords names the whole policy p.
func policyWords(p InteractivePolicy) string {
	return strings.Join([]string{
		choose(p.PasskeyOff, copyPolicyPasskeyOff, copyPolicyPasskeyOn),
		choose(p.OwnerApproval, copyPolicyOwnerOn, copyPolicyOwnerOff),
		limitWords(p.LimitSeconds),
	}, copyPolicyWordsJoin)
}

// limitWords names a session limit of sec seconds (0: none).
func limitWords(sec int) string {
	if sec == 0 {
		return copyPolicyLimitNone
	}
	d := (time.Duration(sec) * time.Second).String()
	d = strings.TrimSuffix(d, "0s")
	if strings.HasSuffix(d, "h0m") {
		d = strings.TrimSuffix(d, "0m")
	}
	return fmt.Sprintf(copyPolicyLimit, d)
}

func choose(b bool, yes, no string) string {
	if b {
		return yes
	}
	return no
}

// onOff is the setting's own value word.
func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
