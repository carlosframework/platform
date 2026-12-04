package console

// The approve page (sessionapprove.go, spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md
// §7.4): who sees what, the bound gesture, and the decided pages. Browsers
// sign in through the fake Keymail, which enforces PKCE; session approvals
// are made in the store as the door (Task 7) will make them, settings
// approvals through the PUT. Messages are compared with interactivecopy.go's
// constants.

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
)

const (
	saAlice = "alice@keymail.dev"
	saPaul  = "paul@keymail.dev"
	saOlive = "olive@keymail.dev"
	saBob   = "bob@keymail.dev"
)

// gestureSeq makes each freshGesture's auth_time new: about four minutes
// ago (inside the step-up window), one second later than the last. No
// sign-in or ordinary step-up in a test lands that far back, so a fresh
// gesture is never one they recorded.
var gestureSeq atomic.Int64

// freshGesture arms the fake Keymail's next exchange with an auth_time no
// callback has reported before, and returns it.
func freshGesture(fx *consoleFixture) time.Time {
	at := time.Now().Add(-4 * time.Minute).Truncate(time.Second).Add(time.Duration(gestureSeq.Add(1)) * time.Second)
	fx.fk.mu.Lock()
	fx.fk.authTime = at
	fx.fk.mu.Unlock()
	return at
}

type approveFx struct {
	*interactiveFx
}

func newApproveFx(t *testing.T, code string) *approveFx {
	t.Helper()
	return &approveFx{newInteractiveFx(t, 7, code)}
}

// browserFor signs address in on a new browser.
func (fx *approveFx) browserFor(t *testing.T, address, code string) *http.Client {
	t.Helper()
	c := newBrowser(t)
	fx.setUser(address)
	signUp(t, fx.consoleFixture, c, code)
	return c
}

// sessionApproval makes requester's session approval on host, held by
// this console process, as the door makes it.
func (fx *approveFx) sessionApproval(t *testing.T, requester, token, host string) (id, code string) {
	t.Helper()
	return fx.sessionApprovalAt(t, requester, token, host, fx.srv.bootID, time.Now())
}

func (fx *approveFx) sessionApprovalAt(t *testing.T, requester, token, host, boot string, now time.Time) (id, code string) {
	t.Helper()
	id, code, err := fx.st.NewSessionApproval(context.Background(), SessionApproval{Kind: approvalKindSession,
		AccountID: fx.acctID, App: "shop", Lifetime: fx.lifetime(t), Host: host, Process: "console",
		Argv: []string{"bin/rails", "console"}, Version: "v1", Requester: requester, CLITokenHash: hashToken(token),
		ClientIP: "192.0.2.7", ConsoleBoot: boot}, now)
	if err != nil {
		t.Fatal(err)
	}
	return id, code
}

func (fx *approveFx) row(t *testing.T, id string) *SessionApproval {
	t.Helper()
	a, err := fx.st.ApprovalByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (fx *approveFx) page(t *testing.T, c *http.Client, code string) (int, string) {
	t.Helper()
	status, _, body := get(t, c, fx.ts.URL+"/sessions/approve?code="+url.QueryEscape(code))
	return status, body
}

// decide POSTs action on the row hash from c.
func (fx *approveFx) decide(t *testing.T, c *http.Client, hash, action string) (int, string, string) {
	t.Helper()
	return postForm(t, c, fx.ts.URL+"/sessions/approve", url.Values{
		"csrf": {csrfToken(sessionToken(t, fx.consoleFixture, c))}, "approval": {hash}, "action": {action}})
}

// park POSTs approve and returns the Keymail redirect it must answer with.
func (fx *approveFx) park(t *testing.T, c *http.Client, hash string) string {
	t.Helper()
	status, loc, body := fx.decide(t, c, hash, "approve")
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("approve POST = %d -> %q, want a redirect into Keymail:\n%s", status, loc, body)
	}
	return loc
}

// land completes a parked approve as address with a fresh gesture.
func (fx *approveFx) land(t *testing.T, c *http.Client, address, loc string) (int, string, string, time.Time) {
	t.Helper()
	fx.setUser(address)
	at := freshGesture(fx.consoleFixture)
	status, next, body := completeStepUp(t, fx.consoleFixture, c, loc)
	return status, next, body, at
}

// approveAs parks and lands an approve as address, wanting the redirect
// to the code's page.
func (fx *approveFx) approveAs(t *testing.T, c *http.Client, address, hash, code string) time.Time {
	t.Helper()
	status, next, body, at := fx.land(t, c, address, fx.park(t, c, hash))
	if status != http.StatusSeeOther || next != "/sessions/approve?code="+url.QueryEscape(code) {
		t.Fatalf("approve replay = %d -> %q, want 303 to the code's page:\n%s", status, next, body)
	}
	return at
}

func (fx *approveFx) eventCount(t *testing.T, action string) int {
	t.Helper()
	return countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM audit WHERE action = ?`, action)
}

// hasCopy is whether a rendered page holds s, as the template escapes it.
func hasCopy(body, s string) bool {
	return strings.Contains(body, html.EscapeString(s))
}

// otherCode is a well-formed code no row holds.
func otherCode(t *testing.T, not string) string {
	t.Helper()
	for {
		c, err := newUserCode()
		if err != nil {
			t.Fatal(err)
		}
		if c != not {
			return c
		}
	}
}

func TestSessionApproveRequesterHappyPath(t *testing.T) {
	fx := newApproveFx(t, "code-sa-happy")
	c := fx.browserFor(t, saAlice, "code-sa-happy-alice")
	// A fresh ordinary step-up changes nothing: approving still asks.
	now := time.Now()
	if err := fx.st.RecordStepUp(sessionToken(t, fx.consoleFixture, c), saAlice, now, now); err != nil {
		t.Fatal(err)
	}
	id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	hash := hashToken(id)
	wake := fx.srv.interactive.wake.register(hash)
	defer fx.srv.interactive.wake.drop(hash)

	status, body := fx.page(t, c, code)
	for _, want := range []string{code, "shop-1.example.com", "bin/rails console", copyApproveButton, copyApproveDeny,
		copyApproveChipYours, "192.0.2.7", "test@harness"} {
		if status != http.StatusOK || !hasCopy(body, want) {
			t.Fatalf("page = %d, missing %q:\n%s", status, want, body)
		}
	}
	for _, want := range []string{`name="approval" value="` + hash + `"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("page = %d, missing %q:\n%s", status, want, body)
		}
	}
	if strings.Contains(body, id) {
		t.Fatal("the page shows the approval's id")
	}
	at := fx.approveAs(t, c, saAlice, hash, code)
	a := fx.row(t, id)
	if a.State != approvalReady || a.ApprovedBy != saAlice || !a.ApprovedAuthTime.Equal(at) || a.OwnerBy != "" {
		t.Fatalf("row %+v, want ready, approved by alice at the gesture's auth_time", a)
	}
	select {
	case <-wake:
	default:
		t.Fatal("the approval did not wake the door")
	}
	if fx.eventCount(t, auditActionApproved) != 1 {
		t.Fatal("no interactive-approved row")
	}
	// The bound attempt left the browser no fresher for other actions.
	if n := countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM step_ups WHERE auth_time = ?`, at.Unix()); n != 0 {
		t.Fatal("the approval's gesture was written to step_ups")
	}
	if status, body := fx.page(t, c, code); status != http.StatusOK || !hasCopy(body, copyDecidedApprovedTitle) {
		t.Fatalf("page after = %d:\n%s", status, body)
	}
}

// Review Focus: a person approves from a different browser than the one
// they would usually use.
func TestSessionApproveOtherBrowserSamePerson(t *testing.T) {
	fx := newApproveFx(t, "code-sa-other-browser")
	fx.browserFor(t, saAlice, "code-sa-ob-laptop")
	phone := fx.browserFor(t, saAlice, "code-sa-ob-phone")
	id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	if status, body := fx.page(t, phone, code); status != http.StatusOK || !hasCopy(body, copyApproveButton) {
		t.Fatalf("phone page = %d:\n%s", status, body)
	}
	fx.approveAs(t, phone, saAlice, hashToken(id), code)
	if a := fx.row(t, id); a.State != approvalReady {
		t.Fatalf("state %s, want ready", a.State)
	}
}

func TestSessionApproveNonRequesterSeesWrongCode(t *testing.T) {
	fx := newApproveFx(t, "code-sa-wrong")
	paul := fx.browserFor(t, saPaul, "code-sa-wrong-paul")
	id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")

	s1, b1 := fx.page(t, paul, code)
	s2, b2 := fx.page(t, paul, otherCode(t, code))
	if s1 != http.StatusOK || s1 != s2 || b1 != b2 || !hasCopy(b1, copyApproveUnknown) {
		t.Fatalf("someone else's code = %d, a random code = %d; bodies equal %v:\n%s", s1, s2, b1 == b2, b1)
	}
	// The POST by hash answers the same as a hash nobody holds, and parks
	// nothing.
	ps1, loc1, pb1 := fx.decide(t, paul, hashToken(id), "approve")
	ps2, _, pb2 := fx.decide(t, paul, strings.Repeat("ab", 32), "approve")
	if ps1 != ps2 || pb1 != pb2 || loc1 != "" {
		t.Fatalf("approve someone else's = %d -> %q, unknown = %d; bodies equal %v", ps1, loc1, ps2, pb1 == pb2)
	}
	if ds, _, db := fx.decide(t, paul, hashToken(id), "deny"); ds != ps2 || db != pb2 {
		t.Fatalf("deny someone else's = %d, want the unknown answer", ds)
	}
	if a := fx.row(t, id); a.State != approvalPending {
		t.Fatalf("state %s, want pending", a.State)
	}
	// Each lookup spent the budget: it runs out for a live code too.
	limited := false
	for i := 0; i < cliGuessBurst && !limited; i++ {
		s, _ := fx.page(t, paul, code)
		limited = s == http.StatusTooManyRequests
	}
	if !limited {
		t.Fatal("lookups of someone else's code never ran out of budget")
	}
}

func TestSessionApproveOwnerStage(t *testing.T) {
	fx := newApproveFx(t, "code-sa-owner")
	fx.secondOwner(t, "code-sa-owner")
	if err := fx.st.AddMember(fx.acctID, saBob, RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{OwnerApproval: true})
	alice := fx.browserFor(t, saAlice, "code-sa-owner-alice")
	bob := fx.browserFor(t, saBob, "code-sa-owner-bob")
	paul := fx.browserFor(t, saPaul, "code-sa-owner-paul")
	id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	hash := hashToken(id)

	// A non-owner member cannot see it before or after the requester's
	// stage; an owner cannot see it before. Each browser's wrong-code
	// answer is its own (the chrome names the viewer).
	_, random := fx.page(t, bob, otherCode(t, code))
	_, paulRandom := fx.page(t, paul, otherCode(t, code))
	if _, body := fx.page(t, paul, code); body != paulRandom {
		t.Fatal("an owner saw a request still at the requester's stage")
	}
	if _, body := fx.page(t, bob, code); body != random {
		t.Fatal("a non-owner member saw the requester's stage")
	}
	fx.approveAs(t, alice, saAlice, hash, code)
	if a := fx.row(t, id); a.State != approvalOwnerPending || a.ApprovedBy != saAlice {
		t.Fatalf("after alice: %s by %q, want owner-pending", a.State, a.ApprovedBy)
	}
	// The requester sees it waiting, with Deny only.
	status, body := fx.page(t, alice, code)
	if status != http.StatusOK || !hasCopy(body, copyApproveWaitingOwner) || strings.Contains(body, `value="approve"`) ||
		!strings.Contains(body, `value="deny"`) {
		t.Fatalf("requester at owner stage = %d:\n%s", status, body)
	}
	if _, body := fx.page(t, bob, code); body != random {
		t.Fatal("a non-owner member saw the owner stage")
	}
	status, body = fx.page(t, paul, code)
	if status != http.StatusOK || !hasCopy(body, copyApproveChipOwner) || !strings.Contains(body, `value="approve"`) {
		t.Fatalf("owner page = %d:\n%s", status, body)
	}
	fx.approveAs(t, paul, saPaul, hash, code)
	a := fx.row(t, id)
	if a.State != approvalReady || a.OwnerBy != saPaul || a.OwnerAuthTime.IsZero() {
		t.Fatalf("after paul: %+v, want ready with paul's owner stage", a)
	}
	if fx.eventCount(t, auditActionOwnerApproved) != 1 {
		t.Fatal("no interactive-owner-approved row")
	}
}

func TestSessionApproveOwnerCannotApproveOwn(t *testing.T) {
	fx := newApproveFx(t, "code-sa-own")
	fx.secondOwner(t, "code-sa-own")
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{OwnerApproval: true})
	paul := fx.browserFor(t, saPaul, "code-sa-own-paul")
	id, code := fx.sessionApproval(t, saPaul, fx.owner, "shop-1.example.com")
	fx.approveAs(t, paul, saPaul, hashToken(id), code)
	status, loc, body := fx.decide(t, paul, hashToken(id), "approve")
	if loc != "" || status != http.StatusOK || strings.Contains(body, `value="approve"`) {
		t.Fatalf("own owner stage = %d -> %q:\n%s", status, loc, body)
	}
	if a := fx.row(t, id); a.State != approvalOwnerPending || a.OwnerBy != "" {
		t.Fatalf("row %s owner %q, want owner-pending with no owner", a.State, a.OwnerBy)
	}
}

func TestSessionApproveOwnerRoleRereadAtReplay(t *testing.T) {
	fx := newApproveFx(t, "code-sa-demote")
	fx.secondOwner(t, "code-sa-demote")
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{OwnerApproval: true})
	alice := fx.browserFor(t, saAlice, "code-sa-demote-alice")
	paul := fx.browserFor(t, saPaul, "code-sa-demote-paul")
	id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	fx.approveAs(t, alice, saAlice, hashToken(id), code)
	loc := fx.park(t, paul, hashToken(id))
	if err := fx.st.AddMember(fx.acctID, saPaul, RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	status, next, _, _ := fx.land(t, paul, saPaul, loc)
	if status == http.StatusSeeOther && strings.HasPrefix(next, "/sessions/approve") {
		t.Fatal("a demoted owner's replay approved")
	}
	if a := fx.row(t, id); a.State != approvalOwnerPending || a.OwnerBy != "" {
		t.Fatalf("row %s owner %q, want owner-pending", a.State, a.OwnerBy)
	}
}

func TestSessionApproveEmailSessionRefused(t *testing.T) {
	fx := newApproveFx(t, "code-sa-email")
	c := fx.browserFor(t, saAlice, "code-sa-email-alice")
	if _, err := fx.st.db.Exec(`UPDATE sessions SET method = ? WHERE token_hash = ?`, MethodEmail,
		hashToken(sessionToken(t, fx.consoleFixture, c))); err != nil {
		t.Fatal(err)
	}
	id, _ := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	fx.fk.mu.Lock()
	sends := len(fx.fk.sends)
	fx.fk.mu.Unlock()
	parked := countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM pending_actions`)
	status, loc, body := fx.decide(t, c, hashToken(id), "approve")
	if status != http.StatusForbidden || loc != "" || !hasCopy(body, copyApproveEmail) {
		t.Fatalf("email session approve = %d -> %q:\n%s", status, loc, body)
	}
	fx.fk.mu.Lock()
	sent := len(fx.fk.sends) - sends
	fx.fk.mu.Unlock()
	if sent != 0 || countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM pending_actions`) != parked ||
		countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM step_up_attempts WHERE binding != ''`) != 0 {
		t.Fatalf("an email session's approve sent %d emails or parked something", sent)
	}
	if a := fx.row(t, id); a.State != approvalPending {
		t.Fatalf("state %s", a.State)
	}
}

// Ruling A (fail-closed, documented): an email-method session that would
// approve is told up front, on the GET, that it can't: the chip and the
// sentence, no Approve button, Deny kept. A passkey session's page is as it
// was. The POST still refuses (TestSessionApproveEmailSessionRefused).
func TestSessionApproveEmailSessionSaysSoUpFront(t *testing.T) {
	fx := newApproveFx(t, "code-sa-email-get")
	email := fx.browserFor(t, saAlice, "code-sa-email-get-alice")
	if _, err := fx.st.db.Exec(`UPDATE sessions SET method = ? WHERE token_hash = ?`, MethodEmail,
		hashToken(sessionToken(t, fx.consoleFixture, email))); err != nil {
		t.Fatal(err)
	}
	id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	status, body := fx.page(t, email, code)
	if status != http.StatusOK || !hasCopy(body, copyApproveChipEmail) || !hasCopy(body, copyApproveEmailOnly) ||
		strings.Contains(body, `value="approve"`) || !strings.Contains(body, `value="deny"`) || hasCopy(body, copyApproveWhatSession) {
		t.Fatalf("email session's page = %d, want the notice, Deny and no Approve:\n%s", status, body)
	}
	if status, _, body := fx.decide(t, email, hashToken(id), "approve"); status != http.StatusForbidden || !hasCopy(body, copyApproveEmail) {
		t.Fatalf("email session approve = %d:\n%s", status, body)
	}
	passkey := fx.browserFor(t, saAlice, "code-sa-email-get-passkey")
	status, body = fx.page(t, passkey, code)
	if status != http.StatusOK || hasCopy(body, copyApproveEmailOnly) || hasCopy(body, copyApproveChipEmail) || !strings.Contains(body, `value="approve"`) {
		t.Fatalf("passkey session's page = %d, want Approve and no notice:\n%s", status, body)
	}
	if a := fx.row(t, id); a.State != approvalPending {
		t.Fatalf("state %s", a.State)
	}
}

// replayRequest is an approve POST from c for hash, carrying ctx as only
// the step-up callback's replay can: the shape of a replay that did not come
// from this row's own bound attempt.
func (fx *approveFx) replayRequest(t *testing.T, c *http.Client, ctx context.Context, hash string) *httptest.ResponseRecorder {
	t.Helper()
	raw := sessionToken(t, fx.consoleFixture, c)
	form := url.Values{"csrf": {csrfToken(raw)}, "approval": {hash}, "action": {"approve"}}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/sessions/approve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: raw})
	rec := httptest.NewRecorder()
	fx.srv.handleSessionApprove(rec, req)
	return rec
}

func TestSessionApproveNotReplayNeverApproves(t *testing.T) {
	fx := newApproveFx(t, "code-sa-notreplay")
	c := fx.browserFor(t, saAlice, "code-sa-notreplay-alice")
	now := time.Now()
	if err := fx.st.RecordStepUp(sessionToken(t, fx.consoleFixture, c), saAlice, now, now); err != nil {
		t.Fatal(err)
	}
	id, _ := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	hash := hashToken(id)
	// A direct POST, fresh step-up and all, only parks.
	fx.park(t, c, hash)
	// An email step-up's replay carries no attempt.
	email := context.WithValue(context.Background(), stepUpReplayKey{}, true)
	// A replay naming this row's binding but no attempt that ever ran.
	forged := withStepUpAttempt(email, hashToken("no-such-state"), stepUpBinding{ApprovalHash: hash, Stage: approvalStageRequester})
	for name, ctx := range map[string]context.Context{"email replay": email, "forged attempt": forged} {
		rec := fx.replayRequest(t, c, ctx, hash)
		if rec.Code != http.StatusForbidden || !hasCopy(rec.Body.String(), copyApproveNotBound) {
			t.Errorf("%s = %d:\n%s", name, rec.Code, rec.Body.String())
		}
	}
	if a := fx.row(t, id); a.State != approvalPending {
		t.Fatalf("state %s, want pending", a.State)
	}
}

func TestSessionApproveAttemptBoundToRow(t *testing.T) {
	fx := newApproveFx(t, "code-sa-bound")
	c := fx.browserFor(t, saAlice, "code-sa-bound-alice")
	idA, codeA := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	idB, _ := fx.sessionApproval(t, saAlice, fx.alice, "shop-2.example.com")
	locA := fx.park(t, c, hashToken(idA))
	stateA := hashToken(redirectState(t, locA))
	replay := context.WithValue(context.Background(), stepUpReplayKey{}, true)
	for name, tc := range map[string]struct {
		b    stepUpBinding
		form string
	}{
		"row A's attempt on row B":          {stepUpBinding{hashToken(idA), approvalStageRequester}, hashToken(idB)},
		"a requester attempt as owner on A": {stepUpBinding{hashToken(idA), approvalStageOwner}, hashToken(idA)},
	} {
		rec := fx.replayRequest(t, c, withStepUpAttempt(replay, stateA, tc.b), tc.form)
		if rec.Code != http.StatusForbidden || !hasCopy(rec.Body.String(), copyApproveNotBound) {
			t.Errorf("%s = %d:\n%s", name, rec.Code, rec.Body.String())
		}
	}
	if a, b := fx.row(t, idA), fx.row(t, idB); a.State != approvalPending || b.State != approvalPending {
		t.Fatalf("A %s, B %s, want both pending", a.State, b.State)
	}
	// A's own callback approves A, and only A.
	status, next, body, _ := fx.land(t, c, saAlice, locA)
	if status != http.StatusSeeOther || next != "/sessions/approve?code="+url.QueryEscape(codeA) {
		t.Fatalf("A's callback = %d -> %q:\n%s", status, next, body)
	}
	if a, b := fx.row(t, idA), fx.row(t, idB); a.State != approvalReady || b.State != approvalPending {
		t.Fatalf("A %s, B %s, want ready and pending", a.State, b.State)
	}
}

// One gesture approves one row: Keymail reporting the same auth_time for a
// second approval does not approve it.
func TestSessionApproveSameAuthTimeTwice(t *testing.T) {
	fx := newApproveFx(t, "code-sa-same")
	c := fx.browserFor(t, saAlice, "code-sa-same-alice")
	idA, codeA := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	idB, _ := fx.sessionApproval(t, saAlice, fx.alice, "shop-2.example.com")
	fx.approveAs(t, c, saAlice, hashToken(idA), codeA)
	// The fake keeps the auth_time it reported.
	status, next, body := completeStepUp(t, fx.consoleFixture, c, fx.park(t, c, hashToken(idB)))
	if status != http.StatusForbidden || next != "" || !hasCopy(body, copyApproveSpent) {
		t.Fatalf("second approval with the same gesture = %d -> %q:\n%s", status, next, body)
	}
	if b := fx.row(t, idB); b.State != approvalPending {
		t.Fatalf("B %s, want pending", b.State)
	}
	// A fresh gesture approves it.
	fx.approveAs(t, c, saAlice, hashToken(idB), fx.row(t, idB).UserCode)
}

// Review Focus: the link opened again, or the page refreshed, after
// approving shows the approval, with no second transition.
func TestSessionApproveRefreshAfterApprove(t *testing.T) {
	fx := newApproveFx(t, "code-sa-refresh")
	c := fx.browserFor(t, saAlice, "code-sa-refresh-alice")
	id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	loc := fx.park(t, c, hashToken(id))
	status, next, body, _ := fx.land(t, c, saAlice, loc)
	if status != http.StatusSeeOther {
		t.Fatalf("approve = %d:\n%s", status, body)
	}
	first := fx.row(t, id)
	for i := 0; i < 2; i++ {
		s, _, b := get(t, c, fx.ts.URL+next)
		if s != http.StatusOK || !hasCopy(b, copyDecidedApprovedTitle) || strings.Contains(b, `value="approve"`) {
			t.Fatalf("refresh %d = %d:\n%s", i, s, b)
		}
	}
	if s, b := fx.page(t, c, code); s != http.StatusOK || !hasCopy(b, copyDecidedApprovedTitle) {
		t.Fatalf("link again = %d:\n%s", s, b)
	}
	// The callback landed again is spent; the row does not move.
	completeStepUp(t, fx.consoleFixture, c, loc)
	if a := fx.row(t, id); a.State != approvalReady || !a.ApprovedAt.Equal(first.ApprovedAt) || fx.eventCount(t, auditActionApproved) != 1 {
		t.Fatalf("row %s at %v (first %v), %d approved rows", a.State, a.ApprovedAt, first.ApprovedAt, fx.eventCount(t, auditActionApproved))
	}
}

func TestSessionApproveDenyUngated(t *testing.T) {
	fx := newApproveFx(t, "code-sa-deny")
	c := fx.browserFor(t, saAlice, "code-sa-deny-alice")
	id, _ := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	wake := fx.srv.interactive.wake.register(hashToken(id))
	defer fx.srv.interactive.wake.drop(hashToken(id))
	for i := 0; i < 2; i++ {
		status, loc, body := fx.decide(t, c, hashToken(id), "deny")
		if status != http.StatusOK || loc != "" || !hasCopy(body, copyDecidedDeniedTitle) {
			t.Fatalf("deny %d = %d -> %q:\n%s", i, status, loc, body)
		}
	}
	if a := fx.row(t, id); a.State != approvalDenied {
		t.Fatalf("state %s, want denied", a.State)
	}
	select {
	case <-wake:
	default:
		t.Fatal("the deny did not wake the door")
	}
	if n := fx.eventCount(t, auditActionDenied); n != 1 {
		t.Fatalf("%d denied rows, want 1", n)
	}
	if n := countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM step_up_attempts WHERE binding != ''`); n != 0 {
		t.Fatal("deny started a step-up")
	}
}

func TestSessionApproveExpired(t *testing.T) {
	fx := newApproveFx(t, "code-sa-expired")
	c := fx.browserFor(t, saAlice, "code-sa-expired-alice")
	id, code := fx.sessionApprovalAt(t, saAlice, fx.alice, "shop-1.example.com", fx.srv.bootID, time.Now().Add(-approvalTTL-time.Minute))
	if s, b := fx.page(t, c, code); s != http.StatusOK || !hasCopy(b, copyDecidedExpiredTitle) {
		t.Fatalf("expired page = %d:\n%s", s, b)
	}
	status, loc, body := fx.decide(t, c, hashToken(id), "approve")
	if status != http.StatusOK || loc != "" || !hasCopy(body, copyDecidedExpiredTitle) {
		t.Fatalf("approve expired = %d -> %q:\n%s", status, loc, body)
	}
	if a := fx.row(t, id); a.State != approvalPending || a.ApprovedBy != "" {
		t.Fatalf("row %s by %q", a.State, a.ApprovedBy)
	}
}

// A session row held by another console process: its terminal has gone.
func TestSessionApproveDeadBoot(t *testing.T) {
	fx := newApproveFx(t, "code-sa-dead")
	c := fx.browserFor(t, saAlice, "code-sa-dead-alice")
	id, code := fx.sessionApprovalAt(t, saAlice, fx.alice, "shop-1.example.com", "boot-gone", time.Now())
	check := func(when string) {
		t.Helper()
		if s, b := fx.page(t, c, code); s != http.StatusOK || !hasCopy(b, copyDecidedGoneTitle) {
			t.Fatalf("%s: page = %d:\n%s", when, s, b)
		}
		status, loc, body := fx.decide(t, c, hashToken(id), "approve")
		if status != http.StatusOK || loc != "" || !hasCopy(body, copyDecidedGoneTitle) {
			t.Fatalf("%s: approve = %d -> %q:\n%s", when, status, loc, body)
		}
	}
	check("live, another boot's")
	if err := fx.st.CancelOtherBootApprovals(context.Background(), fx.srv.bootID, time.Now()); err != nil {
		t.Fatal(err)
	}
	check("cancelled at start")
	if a := fx.row(t, id); a.State != approvalCancelled || a.ApprovedBy != "" {
		t.Fatalf("row %s by %q", a.State, a.ApprovedBy)
	}
}

func TestSessionApproveSettingApplies(t *testing.T) {
	t.Run("applies", func(t *testing.T) {
		fx := newApproveFx(t, "code-sa-setting")
		fx.turnOn(t)
		paul := fx.browserFor(t, saPaul, "code-sa-setting-paul")
		ap := fx.loosen(t, fx.owner)
		u, _ := url.Parse(ap.URL)
		status, _, body := get(t, paul, fx.ts.URL+u.RequestURI())
		if status != http.StatusOK || !hasCopy(body, copyApproveTitleSetting) || !hasCopy(body, copyPolicyPasskeyOff) {
			t.Fatalf("setting page = %d:\n%s", status, body)
		}
		// A member does not see it.
		alice := fx.browserFor(t, saAlice, "code-sa-setting-alice")
		_, random := fx.page(t, alice, otherCode(t, ap.Code))
		if _, b := fx.page(t, alice, ap.Code); b != random {
			t.Fatal("a member saw an owner's settings approval")
		}
		fx.approveAs(t, paul, saPaul, hashToken(ap.ID), ap.Code)
		if p := fx.policy(t); !p.PasskeyOff {
			t.Fatalf("policy %+v, want passkey off", p)
		}
		if a := fx.row(t, ap.ID); a.State != approvalUsed || a.ApprovedBy != saPaul {
			t.Fatalf("row %s by %q, want used by paul", a.State, a.ApprovedBy)
		}
		if !fx.hasEvent(t, "interactive", saPaul) {
			t.Fatal("no interactive row naming the approver")
		}
		code, out := fx.do(t, http.MethodGet, "/approvals/"+ap.ID, fx.owner, "")
		got := decodeAnswer[apiInteractiveApprovalState](t, out)
		if code != http.StatusOK || got.State != "approved" || got.Policy == nil || got.Policy.Passkey {
			t.Fatalf("poll after = %d %s", code, out)
		}
		if s, b := fx.page(t, paul, ap.Code); s != http.StatusOK || !hasCopy(b, copyDecidedAppliedTitle) {
			t.Fatalf("page after = %d:\n%s", s, b)
		}
	})
	t.Run("a tightening landed first", func(t *testing.T) {
		fx := newApproveFx(t, "code-sa-setting-rules")
		fx.secondOwner(t, "code-sa-setting-rules")
		fx.turnOn(t)
		paul := fx.browserFor(t, saPaul, "code-sa-setting-rules-paul")
		ap := fx.loosen(t, fx.owner)
		if code, out := fx.put(t, fx.alice, `{"owner_approval":true}`); code != http.StatusOK {
			t.Fatalf("owner approval = %d %s", code, out)
		}
		status, next, body, _ := fx.land(t, paul, saPaul, fx.park(t, paul, hashToken(ap.ID)))
		if status != http.StatusConflict || next != "" || !hasCopy(body, copyDecidedRefusedTitle) {
			t.Fatalf("apply over a tightening = %d -> %q:\n%s", status, next, body)
		}
		if p := fx.policy(t); p != (InteractivePolicy{OwnerApproval: true}) {
			t.Fatalf("policy %+v, want the tightening alone", p)
		}
		if a := fx.row(t, ap.ID); a.State != approvalCancelled || a.CancelReason != approvalCancelRules {
			t.Fatalf("row %s (%s), want cancelled (rules)", a.State, a.CancelReason)
		}
	})
	t.Run("interactive went off", func(t *testing.T) {
		fx := newApproveFx(t, "code-sa-setting-off")
		fx.turnOn(t)
		paul := fx.browserFor(t, saPaul, "code-sa-setting-off-paul")
		ap := fx.loosen(t, fx.owner)
		// Off by a route that never reaches the PUT.
		if _, err := appconfig.SetInteractive(context.Background(), fx.rel, fx.acct, "shop", false); err != nil {
			t.Fatal(err)
		}
		status, _, body, _ := fx.land(t, paul, saPaul, fx.park(t, paul, hashToken(ap.ID)))
		if status != http.StatusConflict || !hasCopy(body, copyDecidedRefusedOff) {
			t.Fatalf("apply while off = %d:\n%s", status, body)
		}
		if p := fx.policy(t); p.PasskeyOff {
			t.Fatal("applied while interactive was off")
		}
		if a := fx.row(t, ap.ID); a.State != approvalCancelled || a.CancelReason != approvalCancelInteractiveOff {
			t.Fatalf("row %s (%s)", a.State, a.CancelReason)
		}
	})
}

// Keymail cannot step up: nothing is parked and the request stays pending.
func TestSessionApproveKeymailUnavailable(t *testing.T) {
	fx := newApproveFx(t, "code-sa-nokm")
	c := fx.browserFor(t, saAlice, "code-sa-nokm-alice")
	id, _ := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	fx.fk.mu.Lock()
	fx.fk.reauth = false
	fx.fk.mu.Unlock()
	parked := countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM pending_actions`)
	status, loc, body := fx.decide(t, c, hashToken(id), "approve")
	if status != http.StatusServiceUnavailable || loc != "" || !hasCopy(body, stepUpUnavailable) {
		t.Fatalf("approve with no step-up = %d -> %q:\n%s", status, loc, body)
	}
	if countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM pending_actions`) != parked {
		t.Fatal("parked an action Keymail cannot confirm")
	}
	if a := fx.row(t, id); a.State != approvalPending {
		t.Fatalf("state %s", a.State)
	}
}

// The replay of a POST that passed the guess budget is not refused by it.
func TestSessionApproveReplaySkipsGuessBudget(t *testing.T) {
	fx := newApproveFx(t, "code-sa-budget")
	c := fx.browserFor(t, saAlice, "code-sa-budget-alice")
	id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	loc := fx.park(t, c, hashToken(id))
	now := time.Now()
	for i := 0; i <= cliGuessBurst; i++ {
		fx.srv.cliBudgetSpend(fx.srv.cli.guessAddr, fx.srv.cli.guessIP, saAlice, "127.0.0.1", now)
	}
	if status, _, _ := fx.decide(t, c, hashToken(id), "approve"); status != http.StatusTooManyRequests {
		t.Fatalf("a fresh POST past the budget = %d, want 429", status)
	}
	status, next, body, _ := fx.land(t, c, saAlice, loc)
	if status != http.StatusSeeOther || next != "/sessions/approve?code="+url.QueryEscape(code) {
		t.Fatalf("replay past the budget = %d -> %q:\n%s", status, next, body)
	}
	if a := fx.row(t, id); a.State != approvalReady {
		t.Fatalf("state %s, want ready", a.State)
	}
}

// Signed out, the link is the sign-in page with next back to it.
func TestSessionApproveSignedOut(t *testing.T) {
	fx := newApproveFx(t, "code-sa-signedout")
	_, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	status, _, body := get(t, newBrowser(t), fx.ts.URL+"/sessions/approve?code="+code)
	if status != http.StatusOK || !hasCopy(body, copyApproveSignIn) || !strings.Contains(body, "sessions/approve") {
		t.Fatalf("signed out = %d:\n%s", status, body)
	}
	if strings.Contains(body, "shop-1.example.com") {
		t.Fatal("the signed-out page described the request")
	}
}

func TestSessionApproveWake(t *testing.T) {
	var w approvalWake
	w.notify("nobody") // no waiter: dropped, never blocks
	c := w.register("h")
	w.notify("h")
	w.notify("h") // a burst wakes once
	select {
	case <-c:
	default:
		t.Fatal("no wake")
	}
	select {
	case <-c:
		t.Fatal("a burst woke twice")
	default:
	}
	if w.register("h") != c {
		t.Fatal("a second register made a second channel")
	}
	w.drop("h")
	w.notify("h")
	select {
	case <-c:
		t.Fatal("woke after drop")
	default:
	}
}

// wantMiss: to viewer c, the row (code, hash) is exactly a wrong code, on
// the GET and on both POST actions, and every one of those lookups spends
// its budget (the GET's and the POST's run out). It leaves both budgets
// spent, so it is the last thing a fixture does.
func (fx *approveFx) wantMiss(t *testing.T, c *http.Client, code, hash string) {
	t.Helper()
	_, random := fx.page(t, c, otherCode(t, code))
	if s, body := fx.page(t, c, code); s != http.StatusOK || body != random {
		t.Fatalf("GET = %d, not the wrong-code answer:\n%s", s, body)
	}
	_, _, unknown := fx.decide(t, c, strings.Repeat("ab", 32), "deny")
	for _, action := range []string{"approve", "deny"} {
		if s, loc, body := fx.decide(t, c, hash, action); s != http.StatusOK || loc != "" || body != unknown {
			t.Fatalf("POST %s = %d -> %q, not the wrong-code answer:\n%s", action, s, loc, body)
		}
	}
	spends := func(what string, probe func() int) {
		t.Helper()
		for i := 0; i < cliGuessBurst; i++ {
			if probe() == http.StatusTooManyRequests {
				return
			}
		}
		t.Fatalf("%s never ran out of budget: the miss does not spend", what)
	}
	spends("GET", func() int { s, _ := fx.page(t, c, code); return s })
	spends("POST", func() int { s, _, _ := fx.decide(t, c, hash, "approve"); return s })
}

// The outcome door is not a way round who-sees-what (Astra Task 5-6 R1
// P1): a removed requester, a demoted settings requester and an owner who
// took no part each get the wrong-code answer, and spend the budget.
func TestSessionApproveOutcomeOnlyForParties(t *testing.T) {
	removeAlice := func(t *testing.T, fx *approveFx) {
		t.Helper()
		if err := fx.st.RemoveMember(fx.acctID, saAlice); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("removed requester, pending", func(t *testing.T) {
		fx := newApproveFx(t, "code-sao-rm-pending")
		alice := fx.browserFor(t, saAlice, "code-sao-rm-pending-alice")
		id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
		removeAlice(t, fx)
		fx.wantMiss(t, alice, code, hashToken(id))
		if a := fx.row(t, id); a.State != approvalPending {
			t.Fatalf("state %s", a.State)
		}
	})
	t.Run("removed requester, denied", func(t *testing.T) {
		fx := newApproveFx(t, "code-sao-rm-denied")
		alice := fx.browserFor(t, saAlice, "code-sao-rm-denied-alice")
		id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
		if s, _, _ := fx.decide(t, alice, hashToken(id), "deny"); s != http.StatusOK {
			t.Fatalf("deny = %d", s)
		}
		removeAlice(t, fx)
		fx.wantMiss(t, alice, code, hashToken(id))
	})
	t.Run("removed requester, approved", func(t *testing.T) {
		fx := newApproveFx(t, "code-sao-rm-ready")
		alice := fx.browserFor(t, saAlice, "code-sao-rm-ready-alice")
		id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
		fx.approveAs(t, alice, saAlice, hashToken(id), code)
		removeAlice(t, fx)
		fx.wantMiss(t, alice, code, hashToken(id))
	})
	demotedSetting := func(t *testing.T, name string, cancel bool) {
		fx := newApproveFx(t, name)
		fx.secondOwner(t, name)
		fx.turnOn(t)
		paul := fx.browserFor(t, saPaul, name+"-paul")
		ap := fx.loosen(t, fx.owner)
		if cancel {
			if code, out := fx.do(t, http.MethodDelete, "/approvals/"+ap.ID, fx.owner, ""); code != http.StatusOK {
				t.Fatalf("cancel = %d %s", code, out)
			}
		}
		if err := fx.st.AddMember(fx.acctID, saPaul, RoleMember, time.Now()); err != nil {
			t.Fatal(err)
		}
		fx.wantMiss(t, paul, ap.Code, hashToken(ap.ID))
	}
	t.Run("demoted settings requester, pending", func(t *testing.T) { demotedSetting(t, "code-sao-demote-pending", false) })
	t.Run("demoted settings requester, cancelled", func(t *testing.T) { demotedSetting(t, "code-sao-demote-cancelled", true) })
	t.Run("uninvolved owner, approved session", func(t *testing.T) {
		fx := newApproveFx(t, "code-sao-owner")
		alice := fx.browserFor(t, saAlice, "code-sao-owner-alice")
		paul := fx.browserFor(t, saPaul, "code-sao-owner-paul")
		id, code := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
		fx.approveAs(t, alice, saAlice, hashToken(id), code)
		// The requester, still a member, sees how it ended.
		if s, body := fx.page(t, alice, code); s != http.StatusOK || !hasCopy(body, copyDecidedApprovedTitle) {
			t.Fatalf("requester = %d:\n%s", s, body)
		}
		fx.wantMiss(t, paul, code, hashToken(id))
	})
}
