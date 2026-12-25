package console

// The approve page (spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md §7.4):
// GET /sessions/approve?code= describes a session or settings approval to
// the one person who may decide it, and POST /sessions/approve decides it.
// It is built on the device page's rules (authcli.go): signed out gets the
// sign-in page; the GET only describes, behind a lookup budget; the POST is
// session- and CSRF-gated, behind the guess budget; Deny is ungated.
//
// WHO SEES WHAT (approvalStage). A code resolves for the viewer only if:
//   - the viewer is the requester, still a member, and the row is pending
//     (approve or deny) or owner-pending (deny only);
//   - the row is owner-pending and the viewer is an owner of the account now
//     and not the requester (approve or deny);
//   - (settings) the viewer is the requester, an owner now, and the row is
//     pending.
//
// OUTCOMES (approvalOutcome) are a separate, narrower door: a row that is
// decided (used, denied, expired or cancelled, or past its expiry) or
// approved and waiting for its terminal (ready) shows how it ended, and
// only to someone who acted on it and still belongs: its requester while a
// member (an owner, for a setting), or the owner who approved it while a
// member. A live row who-sees-what refused never falls through to it.
//
// Anyone else gets exactly the answer a wrong code gets, and spends the
// budget: no oracle.
//
// APPROVE IS A BOUND GESTURE. An approve POST first applies who-sees-what and
// the method check (a wrong code or an email session never costs a passkey
// round trip or sends an email), then requireBoundGesture parks it behind a
// step-up attempt bound to this row and stage, always, even when the session
// already holds a fresh step-up. Only the replay of that attempt approves,
// and only when its callback was the first use of the gesture
// (AttemptGesture). On the replay, one transaction re-reads the row,
// re-checks who-sees-what with roles read now, makes the §7.3.1 transition
// (approveTx, which also re-checks the app's lifetime), and for a settings
// approval re-runs the §6.2 rules on the policy as it is now and writes it.
// The form carries the row's id hash, never the code, so a replay can only
// resolve to the row it was parked for.

import (
	"context"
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

// Activity actions of the approve page (spec §8).
const (
	auditActionApproved      = "interactive-approved"
	auditActionOwnerApproved = "interactive-owner-approved"
	auditActionDenied        = "interactive-approval-denied"
)

// approvalDecidedKeep is how far back the approve page looks for a decided
// row the viewer was party to, by its code: long enough for a refresh or a
// second look, short enough that an old code says nothing.
const approvalDecidedKeep = 24 * time.Hour

// errGestureSpent is an approve replay whose gesture was not the first use
// of its (address, auth_time): a gesture made for something else.
var errGestureSpent = errors.New("console: that gesture was already used")

// approveCopy is the approve page's strings (interactivecopy.go), for the
// templates.
type approveCopy struct {
	TypeCode, CodeHint, Continue, Check                               string
	LabelApp, LabelInstance, LabelCommand, LabelChange, LabelBy       string
	LabelWhen, LabelFrom, LabelCredential, LabelExpires               string
	WaitingOwner, Button, Deny, DenyNote, SettingsLink, HomeLink      string
	TitleSession, TitleSetting, ChipYours, ChipOwner, ChipOthers, Sep string
}

var approvePageCopy = approveCopy{
	TypeCode: copyApproveTypeCode, CodeHint: copyApproveCodeHint, Continue: copyApproveContinue, Check: copyApproveCheck,
	LabelApp: copyApproveLabelApp, LabelInstance: copyApproveLabelInstance, LabelCommand: copyApproveLabelCommand,
	LabelChange: copyApproveLabelChange, LabelBy: copyApproveLabelBy, LabelWhen: copyApproveLabelWhen,
	LabelFrom: copyApproveLabelFrom, LabelCredential: copyApproveLabelCredential, LabelExpires: copyApproveLabelExpires,
	WaitingOwner: copyApproveWaitingOwner, Button: copyApproveButton, Deny: copyApproveDeny, DenyNote: copyApproveDenyNote,
	SettingsLink: copyDecidedSettingsLink, HomeLink: copyDecidedHomeLink,
	TitleSession: copyApproveTitleSession, TitleSetting: copyApproveTitleSetting,
	ChipYours: copyApproveChipYours, ChipOwner: copyApproveChipOwner, ChipOthers: copyApproveChipOthers,
}

// approveView is the approve and decided pages' data. It embeds page so the
// shared chrome keeps working.
type approveView struct {
	page
	C approveCopy
	// A is the described approval; nil on the bare page and the wrong-code
	// answer.
	A *SessionApproval
	// Stage is the stage the viewer would approve (requester or owner), ""
	// when they may only deny.
	Stage   string
	CanDeny bool
	// Chip is the state chip's text.
	Chip string
	// What says what approving does.
	What string
	// Command is a session's command, Change a setting's change, in words.
	Command, Change string
	// Credential is the label of the CLI credential that asked.
	Credential string
	// EmailOnly marks a viewer who would approve (Stage) but signed in with
	// an email link, which cannot approve (ruling A, fail-closed): the page
	// says so up front and shows no Approve button. Deny stays.
	EmailOnly bool
	// EmailNote is the sentence saying so.
	EmailNote string
	// Done marks a decided page that reports a success.
	Done bool
}

// approvalStage is what viewer may do with a, by who-sees-what with roles
// read through q now: the stage they would approve ("" for none) and
// whether they may deny. A row that is not live, or is past its expiry,
// allows nothing. It does not look at the row's console boot.
func approvalStage(ctx context.Context, q rowQuerier, a *SessionApproval, viewer string, now time.Time) (stage string, deny bool, err error) {
	if !now.Before(a.ExpiresAt) || a.State != approvalPending && a.State != approvalOwnerPending {
		return "", false, nil
	}
	role, err := roleQ(ctx, q, a.AccountID, viewer)
	if err != nil {
		return "", false, err
	}
	switch {
	case a.Kind == approvalKindSetting:
		if viewer == a.Requester && role == RoleOwner && a.State == approvalPending {
			return approvalStageRequester, true, nil
		}
	case viewer == a.Requester:
		if role == "" {
			return "", false, nil
		}
		if a.State == approvalPending {
			return approvalStageRequester, true, nil
		}
		return "", true, nil
	case role == RoleOwner && a.State == approvalOwnerPending:
		return approvalStageOwner, true, nil
	}
	return "", false, nil
}

// approvalOutcome is whether viewer may see how a ended (the outcome door,
// apart from who-sees-what). Only a row nobody can decide any more: decided
// (used, denied, expired, cancelled), past its expiry, or approved and
// waiting for its terminal (ready). Only to someone who acted on it and
// still belongs, with roles read through q now: its requester while a
// member (while an owner, for a setting, as who-sees-what asks), or the
// owner who approved it while a member. Pending and owner-pending rows
// inside their expiry are who-sees-what's alone, never this.
func approvalOutcome(ctx context.Context, q rowQuerier, a *SessionApproval, viewer string, now time.Time) bool {
	switch {
	case a.State == approvalUsed, a.State == approvalDenied, a.State == approvalExpired, a.State == approvalCancelled:
	case a.State == approvalReady:
	case !now.Before(a.ExpiresAt):
	default:
		return false
	}
	if viewer == "" || viewer != a.Requester && viewer != a.OwnerBy {
		return false
	}
	role, err := roleQ(ctx, q, a.AccountID, viewer)
	switch {
	case err != nil, role == "":
		return false
	case a.Kind == approvalKindSetting:
		return viewer == a.Requester && role == RoleOwner
	}
	return true
}

// roleQ is viewer's role in the account through q, "" when not a member.
func roleQ(ctx context.Context, q rowQuerier, accountID int64, viewer string) (string, error) {
	var role string
	err := q.QueryRowContext(ctx, `SELECT role FROM memberships WHERE account_id = ? AND address = ?`,
		accountID, viewer).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// decidedApprovalByCode is the newest NOT live row with code (decided, or
// past its expiry) that viewer requested or approved as an owner, created
// inside approvalDecidedKeep: the row a refresh, or a second look at the
// link, is about. The caller still asks approvalOutcome.
func (s *Store) decidedApprovalByCode(ctx context.Context, code, viewer string, now time.Time) (*SessionApproval, error) {
	a, err := scanApproval(s.db.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM session_approvals
WHERE user_code = ? AND (requester = ? OR owner_by = ?) AND created_at > ?
  AND (state NOT IN `+approvalLiveSQL+` OR expires_at <= ?)
ORDER BY created_at DESC LIMIT 1`, NormalizeUserCode(code), viewer, viewer, now.Add(-approvalDecidedKeep).Unix(), now.Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errApprovalNotFound
	}
	return a, err
}

// cliTokenLabel is the label of the CLI credential whose hash is hash, ""
// when there is none.
func (s *Store) cliTokenLabel(ctx context.Context, hash string) string {
	var label string
	if err := s.db.QueryRowContext(ctx, `SELECT label FROM cli_tokens WHERE token_hash = ?`, hash).Scan(&label); err != nil {
		return ""
	}
	return label
}

func (s *Server) approveView(addr, raw string) approveView {
	return approveView{page: page{Title: copyApproveTitleSession, Address: addr, CSRF: csrfToken(raw)}, C: approvePageCopy}
}

func (s *Server) renderApprove(w http.ResponseWriter, status int, name string, v approveView) {
	s.chrome(&v.page)
	_ = s.writeTemplate(w, status, name, v)
}

// renderApproveUnknown is the wrong-code answer: the same bytes for a code
// nobody holds, someone else's, and a decided row the viewer was not party
// to.
func (s *Server) renderApproveUnknown(w http.ResponseWriter, addr, raw string) {
	v := s.approveView(addr, raw)
	v.Error = copyApproveUnknown
	s.renderApprove(w, http.StatusOK, "session_approve", v)
}

// handleSessionApprovePage is where the CLI's link lands. Signed out, it is
// the sign-in page with next back here. Signed in, it looks ?code= up behind
// the lookup budget (checked before, spent only by a miss) and describes
// what the viewer may decide, or how a request they took part in ended.
// It writes nothing but the budget.
func (s *Server) handleSessionApprovePage(w http.ResponseWriter, r *http.Request) {
	code := NormalizeUserCode(r.URL.Query().Get("code"))
	codeShaped := len(code) == userCodeLen+1
	addr, raw, ok := s.session(r)
	if !ok {
		next := "/sessions/approve"
		if codeShaped {
			next += "?code=" + url.QueryEscape(code)
		}
		s.renderHome(w, r, homeForm{Next: next, Banner: copyApproveSignIn})
		return
	}
	switch {
	case code == "":
		s.renderApprove(w, http.StatusOK, "session_approve", s.approveView(addr, raw))
		return
	case !codeShaped:
		// No code has this shape: nothing to look up, nothing to guess.
		s.renderApproveUnknown(w, addr, raw)
		return
	}
	now := time.Now()
	ip := s.clientIP(r)
	if !s.cliBudgetOpen(s.cli.lookAddr, s.cli.lookIP, addr, ip, now) {
		s.renderMessage(w, r, http.StatusTooManyRequests, copyApproveTooManyTitle, copyApproveTooMany)
		return
	}
	ctx := r.Context()
	a, err := s.store.ApprovalByCode(ctx, code, now)
	switch {
	case err == nil:
		// A live row: who-sees-what decides; for a ready row, the outcome
		// door. A row both refuse is a miss, never a look further back.
		stage, deny, err := approvalStage(ctx, s.store.db, a, addr, now)
		switch {
		case err != nil:
			log.Printf("console: approve page: who-sees-what: %v", err)
		case (stage != "" || deny) && s.deadDoor(a):
			s.renderDecided(w, r, addr, raw, a, now)
			return
		case stage != "" || deny:
			s.renderDescribed(w, r, addr, raw, a, stage, deny, now)
			return
		case approvalOutcome(ctx, s.store.db, a, addr, now):
			s.renderDecided(w, r, addr, raw, a, now)
			return
		}
	case errors.Is(err, errApprovalNotFound):
		if d, err := s.store.decidedApprovalByCode(ctx, code, addr, now); err == nil && approvalOutcome(ctx, s.store.db, d, addr, now) {
			s.renderDecided(w, r, addr, raw, d, now)
			return
		}
	default:
		log.Printf("console: approve page: lookup: %v", err)
	}
	s.cliBudgetSpend(s.cli.lookAddr, s.cli.lookIP, addr, ip, now)
	s.renderApproveUnknown(w, addr, raw)
}

// deadDoor is whether a is a session approval whose door was held by
// another console process: its terminal has gone (spec §7.3).
func (s *Server) deadDoor(a *SessionApproval) bool {
	return a.Kind == approvalKindSession && a.ConsoleBoot != s.bootID
}

// renderDescribed is the page for an approval the viewer may decide.
func (s *Server) renderDescribed(w http.ResponseWriter, r *http.Request, addr, raw string, a *SessionApproval, stage string, deny bool, now time.Time) {
	v := s.approveView(addr, raw)
	v.A, v.Stage, v.CanDeny = a, stage, deny
	v.Credential = s.store.cliTokenLabel(r.Context(), a.CLITokenHash)
	switch {
	case a.Kind == approvalKindSetting:
		v.Title, v.Chip, v.What = copyApproveTitleSetting, copyApproveChipYours, copyApproveWhatSetting
		v.Change = policyChangeWords(derefChange(a.Change))
	case stage == approvalStageOwner:
		v.Chip, v.What = copyApproveChipOwner, copyApproveWhatOwner
	case stage == "":
		v.Chip = copyApproveChipOthers
	default:
		v.Chip, v.What = copyApproveChipYours, copyApproveWhatSession
	}
	if a.Kind == approvalKindSession {
		v.Command = strings.Join(a.Argv, " ")
		if a.Process != "" {
			v.Command = fmt.Sprintf(copyApproveConsoleProcess, v.Command)
		}
	}
	if _, method, ok := s.store.SessionInfo(raw, now); stage != "" && (!ok || method != MethodKeymail) {
		// Ruling A: an email-method session cannot approve (the approve POST
		// refuses it in requireBoundGesture). Say so before anyone tries.
		v.EmailOnly, v.Chip, v.EmailNote = true, copyApproveChipEmail, copyApproveEmailOnly
	}
	s.renderApprove(w, http.StatusOK, "session_approve", v)
}

// renderDecided is the page saying how a ended, for a party to it.
func (s *Server) renderDecided(w http.ResponseWriter, r *http.Request, addr, raw string, a *SessionApproval, now time.Time) {
	v := s.approveView(addr, raw)
	v.A = a
	live := a.State == approvalPending || a.State == approvalOwnerPending || a.State == approvalReady
	switch {
	case live && !now.Before(a.ExpiresAt), a.State == approvalExpired:
		v.Title, v.Msg = copyDecidedExpiredTitle, copyDecidedExpired
	case live && s.deadDoor(a):
		v.Title, v.Msg = copyDecidedGoneTitle, copyDecidedGone
	case a.State == approvalReady:
		v.Title, v.Msg, v.Done = copyDecidedApprovedTitle, copyDecidedApproved, true
		if addr != a.Requester {
			v.Msg = fmt.Sprintf(copyDecidedOwnerApproved, a.Requester)
		}
	case a.State == approvalUsed && a.Kind == approvalKindSetting:
		pol, err := s.store.InteractivePolicyOf(r.Context(), a.Lifetime)
		if err != nil {
			log.Printf("console: approve page: policy: %v", err)
		}
		v.Title, v.Msg, v.Done = copyDecidedAppliedTitle, fmt.Sprintf(copyDecidedApplied, a.App, policyWords(pol)), true
	case a.State == approvalUsed:
		v.Title, v.Msg = copyDecidedUsedTitle, copyDecidedUsed
	case a.State == approvalDenied:
		v.Title, v.Msg = copyDecidedDeniedTitle, copyDecidedDenied
	case a.State == approvalCancelled && (a.CancelReason == approvalCancelGone || a.CancelReason == approvalCancelRestart):
		v.Title, v.Msg = copyDecidedGoneTitle, copyDecidedGone
	case a.State == approvalCancelled && a.CancelReason == approvalCancelInteractiveOff:
		v.Title, v.Msg = copyDecidedRefusedTitle, fmt.Sprintf(copyDecidedRefused, copyDecidedRefusedOff)
	case a.State == approvalCancelled && a.CancelReason == approvalCancelRules:
		v.Title, v.Msg = copyDecidedRefusedTitle, fmt.Sprintf(copyDecidedRefused, copyDecidedRefusedRules)
	case live:
		// Pending or owner-pending, for a party who may not act on it now.
		v.Title, v.Msg = copyDecidedWaitingTitle, copyDecidedWaiting
	default:
		v.Title, v.Msg = copyDecidedCancelTitle, copyDecidedCancelled
	}
	s.renderApprove(w, http.StatusOK, "session_decided", v)
}

// handleSessionApprove decides an approval: action approve or deny, on the
// row whose id hash the form carries. Gate order: session, CSRF, the guess
// budget (not spent again by the step-up replay of a POST that already
// passed it), who-sees-what, then for approve the method check and the
// bound gesture LAST.
func (s *Server) handleSessionApprove(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	replay := stepUpReplay(r)
	now := time.Now()
	ip := s.clientIP(r)
	if !replay && !s.cliBudgetOpen(s.cli.guessAddr, s.cli.guessIP, addr, ip, now) {
		s.renderMessage(w, r, http.StatusTooManyRequests, copyApproveTooManyTitle, copyApproveTooMany)
		return
	}
	miss := func() {
		if !replay {
			s.cliBudgetSpend(s.cli.guessAddr, s.cli.guessIP, addr, ip, now)
		}
		s.renderApproveUnknown(w, addr, raw)
	}
	ctx := r.Context()
	hash := r.FormValue("approval")
	if len(hash) != 64 || strings.Trim(hash, "0123456789abcdef") != "" {
		miss()
		return
	}
	a, err := s.store.ApprovalByHash(ctx, hash)
	if err != nil {
		if !errors.Is(err, errApprovalNotFound) {
			log.Printf("console: approve: read %s: %v", hash, err)
		}
		miss()
		return
	}
	stage, deny, err := approvalStage(ctx, s.store.db, a, addr, now)
	if err != nil {
		log.Printf("console: approve: who-sees-what: %v", err)
		miss()
		return
	}
	switch {
	case deny && s.deadDoor(a):
		// Who-sees-what lets the viewer see it, and its terminal has gone.
		s.renderDecided(w, r, addr, raw, a, now)
		return
	case !deny && approvalOutcome(ctx, s.store.db, a, addr, now):
		// Nothing to decide: how it ended, for someone who acted on it.
		s.renderDecided(w, r, addr, raw, a, now)
		return
	case !deny:
		miss()
		return
	}
	switch r.FormValue("action") {
	case "deny":
		s.denyApproval(w, r, addr, raw, a, now)
	case "approve":
		if stage == "" {
			// The requester's own request waiting for another owner: deny
			// is all they may do.
			s.renderDescribed(w, r, addr, raw, a, stage, deny, now)
			return
		}
		if s.refuseSuspended(w, r, &Account{ID: a.AccountID}, a.App) {
			return
		}
		b := stepUpBinding{ApprovalHash: a.IDHash, Stage: stage}
		if !s.requireBoundGesture(w, r, addr, raw, b) {
			return
		}
		s.approveBound(w, r, addr, raw, a, b)
	default:
		s.renderDescribed(w, r, addr, raw, a, stage, deny, now)
	}
}

// requireBoundGesture is the approve gate (spec §7.4 item 1, §7.4.1). It
// returns true only on the step-up replay of a POST whose attempt is bound
// to b (this approval row and stage). Otherwise it has written the response
// and the caller returns: a replay bound to anything else is refused; an
// email-method session is told to sign in with its passkey, with nothing
// parked or sent; any other request starts a new attempt bound to b and
// goes to Keymail, with no "already fresh" shortcut.
func (s *Server) requireBoundGesture(w http.ResponseWriter, r *http.Request, addr, raw string, b stepUpBinding) bool {
	if stepUpReplay(r) {
		if got, ok := stepUpAttemptFrom(r); ok && got == b {
			return true
		}
		// An email step-up's replay carries no attempt; a Keymail one bound
		// elsewhere is not this approval's.
		s.renderMessage(w, r, http.StatusForbidden, copyApproveNotBoundTitle, copyApproveNotBound)
		return false
	}
	now := time.Now()
	if _, method, ok := s.store.SessionInfo(raw, now); !ok || method != MethodKeymail {
		s.renderMessage(w, r, http.StatusForbidden, copyApproveEmailTitle, copyApproveEmail)
		return false
	}
	if !s.pendingFormFits(w, r) {
		return false
	}
	s.startStepUp(w, r, addr, raw, b, now)
	return false
}

// approveBound completes an approve replay that requireBoundGesture let
// through: the attempt's gesture must be the first use of it, then one
// transaction applies the approval (applyApproval). On success the browser
// is sent to the code's page, so a refresh shows the outcome rather than
// landing the spent callback again.
func (s *Server) approveBound(w http.ResponseWriter, r *http.Request, addr, raw string, a *SessionApproval, b stepUpBinding) {
	ctx := r.Context()
	authTime, first, ab, err := s.store.AttemptGesture(ctx, stepUpAttemptHash(r))
	if err != nil || ab != b {
		if err != nil && !errors.Is(err, errStepUpAttemptGone) {
			log.Printf("console: approve: attempt gesture: %v", err)
		}
		s.renderMessage(w, r, http.StatusForbidden, copyApproveNotBoundTitle, copyApproveNotBound)
		return
	}
	if !first {
		s.renderMessage(w, r, http.StatusForbidden, copyApproveNotBoundTitle, copyApproveSpent)
		return
	}
	now := time.Now()
	after, err := s.applyApproval(ctx, addr, a, b, authTime, now)
	var rules *approvalRulesError
	switch {
	case errors.As(err, &rules):
		// The change can no longer be made: cancelled, with why (§6.3).
		if cerr := s.store.CancelApproval(ctx, a.IDHash, rules.reason, now); cerr != nil && !errors.Is(cerr, errApprovalNotPending) {
			log.Printf("console: approve: cancel %s: %v", a.IDHash, cerr)
		}
		s.auditApproval(a, addr, auditActionApprovalCancelled, fmt.Sprintf(auditPolicyRefusedAtApply,
			policyChangeWords(derefChange(a.Change)), a.App, rules.words))
		s.renderApprove(w, http.StatusConflict, "session_decided", approveView{
			page: page{Title: copyDecidedRefusedTitle, Msg: fmt.Sprintf(copyDecidedRefused, rules.words), Address: addr, CSRF: csrfToken(raw)},
			C:    approvePageCopy})
		return
	case err != nil:
		if !errors.Is(err, errApprovalNotPending) && !errors.Is(err, errApprovalAppGone) {
			log.Printf("console: approve %s: %v", a.IDHash, err)
		}
		// It moved, expired or lost its app meanwhile: say how it stands.
		if cur, rerr := s.store.ApprovalByHash(ctx, a.IDHash); rerr == nil && approvalOutcome(ctx, s.store.db, cur, addr, now) {
			s.renderDecided(w, r, addr, raw, cur, now)
			return
		}
		s.renderApproveUnknown(w, addr, raw)
		return
	}
	switch {
	case after.Kind == approvalKindSetting:
		s.auditApproval(after, addr, "interactive", fmt.Sprintf(auditPolicyApproved, policyChangeWords(derefChange(after.Change)), after.App, addr))
	case b.Stage == approvalStageOwner:
		s.auditApproval(after, addr, auditActionOwnerApproved, fmt.Sprintf(auditSessionOwnerApproved, after.Requester, after.Host, authTime.UTC().Format(time.RFC3339)))
		s.interactive.wake.notify(after.IDHash)
	default:
		s.auditApproval(after, addr, auditActionApproved, fmt.Sprintf(auditSessionApproved, after.Host, authTime.UTC().Format(time.RFC3339)))
		s.interactive.wake.notify(after.IDHash)
	}
	http.Redirect(w, r, "/sessions/approve?code="+url.QueryEscape(after.UserCode), http.StatusSeeOther)
}

// approvalRulesError is a settings approval that can no longer be applied:
// interactive sessions are off, or the change breaks the §6.2 rules against
// the policy as it is now. reason is the row's cancel reason, words the
// sentence's.
type approvalRulesError struct {
	reason, words string
}

func (e *approvalRulesError) Error() string {
	return "console: settings approval refused at apply: " + e.words
}

// policyRuleWords is a §6.2 rule's refusal, as the decided page says it.
func policyRuleWords(err error) string {
	switch {
	case errors.Is(err, errPolicyOwnerNeedsPasskey):
		return copyPolicyOwnerNeedsPasskey
	case errors.Is(err, errPolicyOwnerNeedsTwoOwners):
		return copyPolicyOwnerNeedsTwoOwners
	}
	return copyPolicyLimitRange
}

// applyApproval is the approve replay's one transaction (spec §7.4): the
// row re-read, who-sees-what re-checked with roles read now and the stage
// it gives equal to the attempt's, then the §7.3.1 transition with addr and
// the attempt's authTime (approveTx re-checks the app's lifetime). A session
// requester's approval goes to owner-pending when the policy now asks for
// owner approval, else ready. A settings approval goes pending to used and
// writes the policy, re-running the §6.2 rules on the policy as it is now,
// with interactive sessions on (read from the bucket just before); a broken
// rule is an *approvalRulesError and changes nothing. It returns the row as
// the transaction left it.
func (s *Server) applyApproval(ctx context.Context, addr string, a *SessionApproval, b stepUpBinding, authTime, now time.Time) (*SessionApproval, error) {
	on := true
	if a.Kind == approvalKindSetting {
		acct, err := s.store.AccountByIDContext(ctx, a.AccountID)
		if err != nil {
			return nil, err
		}
		if on, err = appconfig.GetInteractive(ctx, s.cfg.Releases, acct.Sqid, a.App); err != nil {
			return nil, err
		}
	}
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	row, err := approvalByHashQ(ctx, tx, a.IDHash)
	if err != nil {
		return nil, err
	}
	stage, _, err := approvalStage(ctx, tx, row, addr, now)
	if err != nil {
		return nil, err
	}
	if stage == "" || stage != b.Stage || s.deadDoor(row) {
		return nil, errApprovalNotPending
	}
	switch {
	case row.Kind == approvalKindSetting:
		if err := approveTx(ctx, tx, row.IDHash, approvalPending, approvalUsed, addr, authTime, now); err != nil {
			return nil, err
		}
		if !on {
			return nil, &approvalRulesError{reason: approvalCancelInteractiveOff, words: copyDecidedRefusedOff}
		}
		_, next, err := policyChangeTx(ctx, tx, row.AccountID, row.App, row.Lifetime, derefChange(row.Change))
		switch {
		case errors.Is(err, errPolicyOwnerNeedsPasskey), errors.Is(err, errPolicyOwnerNeedsTwoOwners), errors.Is(err, errPolicyLimitRange):
			return nil, &approvalRulesError{reason: approvalCancelRules, words: policyRuleWords(err)}
		case err != nil:
			return nil, err
		}
		if err := putInteractivePolicyTx(ctx, tx, row.Lifetime, next, addr, now); err != nil {
			return nil, err
		}
	case stage == approvalStageOwner:
		if err := approveTx(ctx, tx, row.IDHash, approvalOwnerPending, approvalReady, addr, authTime, now); err != nil {
			return nil, err
		}
	default:
		pol, err := interactivePolicyTx(ctx, tx, row.Lifetime)
		if err != nil {
			return nil, err
		}
		to := approvalReady
		if pol.OwnerApproval {
			to = approvalOwnerPending
		}
		if err := approveTx(ctx, tx, row.IDHash, approvalPending, to, addr, authTime, now); err != nil {
			return nil, err
		}
	}
	after, err := approvalByHashQ(ctx, tx, a.IDHash)
	if err != nil {
		return nil, err
	}
	return after, tx.Commit()
}

// denyApproval is "That wasn't me": ungated and final, for the requester
// (pending or owner-pending) or an eligible owner (owner-pending).
func (s *Server) denyApproval(w http.ResponseWriter, r *http.Request, addr, raw string, a *SessionApproval, now time.Time) {
	ctx := r.Context()
	err := s.store.MoveApproval(ctx, a.IDHash, []string{approvalPending, approvalOwnerPending}, approvalDenied, now)
	if err != nil {
		if !errors.Is(err, errApprovalNotPending) && !errors.Is(err, errApprovalNotFound) {
			log.Printf("console: deny %s: %v", a.IDHash, err)
		}
		// It moved meanwhile: how it ended, for someone who acted on it.
		if cur, rerr := s.store.ApprovalByHash(ctx, a.IDHash); rerr == nil && approvalOutcome(ctx, s.store.db, cur, addr, now) {
			s.renderDecided(w, r, addr, raw, cur, now)
			return
		}
		s.renderApproveUnknown(w, addr, raw)
		return
	}
	what := fmt.Sprintf(auditApprovalForSession, a.Host)
	if a.Kind == approvalKindSetting {
		what = fmt.Sprintf(auditApprovalForChange, policyChangeWords(derefChange(a.Change)), a.App)
	} else {
		s.interactive.wake.notify(a.IDHash)
	}
	s.auditApproval(a, addr, auditActionDenied, fmt.Sprintf(auditApprovalDenied, a.Requester, what))
	a.State = approvalDenied
	s.renderDecided(w, r, addr, raw, a, now)
}

// auditApproval writes one activity row for approval a, in its app.
func (s *Server) auditApproval(a *SessionApproval, addr, action, detail string) {
	if err := s.store.RecordEvent(a.AccountID, a.App, addr, action, detail, time.Now()); err != nil {
		log.Printf("console: audit %s %s: %v", action, a.App, err)
	}
}
