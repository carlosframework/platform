package console

// The interactive policy door (spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md §6):
// tightenings land at once, loosenings wait for the owner's passkey
// approval, and every interactive on/off resets passkey approval to on.
// Messages are compared with interactivecopy.go's constants.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// do sends method to the app's interactive path plus suffix.
func (fx *interactiveFx) do(t *testing.T, method, suffix, token, body string) (int, string) {
	t.Helper()
	code, _, out := rawReq(t, method, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/shop/interactive"+suffix, token, body)
	return code, out
}

// lifetime is the shop app row's lifetime.
func (fx *interactiveFx) lifetime(t *testing.T) string {
	t.Helper()
	life, _, err := fx.st.AppLifetime(context.Background(), fx.acctID, "shop")
	if err != nil {
		t.Fatal(err)
	}
	return life
}

func (fx *interactiveFx) policy(t *testing.T) InteractivePolicy {
	t.Helper()
	return policyOf(t, fx.st, fx.lifetime(t))
}

// turnOn turns interactive sessions on as the owner.
func (fx *interactiveFx) turnOn(t *testing.T) {
	t.Helper()
	if code, out := fx.put(t, fx.owner, `{"interactive":true}`); code != http.StatusOK {
		t.Fatalf("owner on = %d %s", code, out)
	}
}

// secondOwner adds olive as an owner and returns her CLI token.
func (fx *interactiveFx) secondOwner(t *testing.T, code string) string {
	t.Helper()
	if err := fx.st.AddMember(fx.acctID, "olive@keymail.dev", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	return cliToken(t, fx.consoleFixture, "olive@keymail.dev", code+"-olive")
}

// settingRows counts settings approvals in state.
func (fx *interactiveFx) settingRows(t *testing.T, state string) int {
	t.Helper()
	return countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM session_approvals WHERE kind = ? AND state = ?`,
		approvalKindSetting, state)
}

type policyAnswer struct {
	Interactive   *bool `json:"interactive"`
	Passkey       bool  `json:"passkey"`
	OwnerApproval bool  `json:"owner_approval"`
	LimitSeconds  int   `json:"limit_seconds"`
	PasskeyReset  bool  `json:"passkey_reset"`
}

func decodeAnswer[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	return v
}

// loosen asks, as token, for passkey approval off and returns the 202's
// approval.
func (fx *interactiveFx) loosen(t *testing.T, token string) apiInteractiveApproval {
	t.Helper()
	code, out := fx.put(t, token, `{"passkey":false}`)
	if code != http.StatusAccepted {
		t.Fatalf("loosen = %d %s, want 202", code, out)
	}
	return decodeAnswer[apiInteractiveApproval](t, out)
}

func (fx *interactiveFx) hasEvent(t *testing.T, action, detail string) bool {
	t.Helper()
	evs, err := fx.st.Events(fx.acctID, "shop", 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Action == action && strings.Contains(e.Detail, detail) {
			return true
		}
	}
	return false
}

// A tightening (a limit) by any member lands at once.
func TestInteractivePutTightenByMember(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-tighten")
	code, out := fx.put(t, fx.alice, `{"limit_seconds":1800}`)
	if code != http.StatusOK {
		t.Fatalf("member limit = %d %s, want 200", code, out)
	}
	got := decodeAnswer[policyAnswer](t, out)
	if !got.Passkey || got.OwnerApproval || got.LimitSeconds != 1800 || got.Interactive != nil {
		t.Fatalf("answer %+v, want passkey on, no owner approval, 1800 s, no interactive", got)
	}
	if p := fx.policy(t); p != (InteractivePolicy{LimitSeconds: 1800}) {
		t.Fatalf("stored %+v", p)
	}
	// A lower limit is a tightening too.
	if code, out := fx.put(t, fx.alice, `{"limit_seconds":600}`); code != http.StatusOK {
		t.Fatalf("lower limit = %d %s", code, out)
	}
	if !fx.hasEvent(t, "interactive", limitWords(600)) {
		t.Fatal("no interactive row naming the new limit")
	}
	if n := fx.settingRows(t, approvalPending); n != 0 {
		t.Fatalf("a tightening made %d approvals", n)
	}
}

// A loosening applies nothing: it answers 202 with an approval to complete
// in the console.
func TestInteractivePutLoosenReturns202(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-loosen")
	fx.turnOn(t)
	a := fx.loosen(t, fx.owner)
	if len(a.ID) != 64 || a.Code == "" || a.Expires.IsZero() ||
		a.URL != fx.srv.cfg.Origin+"/sessions/approve?code="+a.Code ||
		a.Poll != "/api/cli/apps/"+fx.acct+"/shop/interactive/approvals/"+a.ID {
		t.Fatalf("202 answer %+v", a)
	}
	if p := fx.policy(t); p.PasskeyOff {
		t.Fatal("the loosening applied before its approval")
	}
	row, err := fx.st.ApprovalByID(context.Background(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Kind != approvalKindSetting || row.State != approvalPending || row.Requester != "paul@keymail.dev" ||
		row.CLITokenHash != hashToken(fx.owner) || row.Change == nil || row.Change.PasskeyOff == nil || !*row.Change.PasskeyOff ||
		row.Change.OwnerApproval != nil || row.Change.LimitSeconds != nil || row.Lifetime != fx.lifetime(t) || row.UserCode != a.Code {
		t.Fatalf("approval row %+v", row)
	}
	if !fx.hasEvent(t, "interactive-policy-requested", a.Code) {
		t.Fatal("no interactive-policy-requested row naming the code")
	}
}

func TestInteractivePutLoosenByMemberRefused(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-member-loosen")
	fx.turnOn(t)
	if code, out := fx.put(t, fx.owner, `{"limit_seconds":600}`); code != http.StatusOK {
		t.Fatalf("limit = %d %s", code, out)
	}
	for _, body := range []string{`{"passkey":false}`, `{"limit_seconds":1200}`, `{"limit_seconds":0}`} {
		code, out := fx.put(t, fx.alice, body)
		if code != http.StatusForbidden || interactiveError(t, out) != copyPolicyLoosenOwnerOnly {
			t.Errorf("member %s = %d %s, want 403 %q", body, code, out, copyPolicyLoosenOwnerOnly)
		}
	}
	if n := fx.settingRows(t, approvalPending); n != 0 || fx.policy(t) != (InteractivePolicy{LimitSeconds: 600}) {
		t.Fatalf("a refused loosening made %d approvals or changed the policy to %+v", n, fx.policy(t))
	}
}

func TestInteractivePutMixedRefused(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-mixed")
	for _, body := range []string{`{"interactive":true,"passkey":false}`, `{"interactive":false,"limit_seconds":600}`,
		`{"interactive":true,"owner_approval":true}`} {
		code, out := fx.put(t, fx.owner, body)
		if code != http.StatusBadRequest || interactiveError(t, out) != copyPolicyMixed {
			t.Errorf("%s = %d %s, want 400 %q", body, code, out, copyPolicyMixed)
		}
	}
	if fx.stored(t) || fx.policy(t) != (InteractivePolicy{}) {
		t.Fatal("a mixed request changed something")
	}
}

func TestInteractivePutCombinationRefused(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-combo")
	fx.turnOn(t)
	// One owner: nobody else could approve.
	code, out := fx.put(t, fx.owner, `{"owner_approval":true}`)
	if code != http.StatusConflict || interactiveError(t, out) != copyPolicyOwnerNeedsTwoOwners {
		t.Fatalf("one-owner owner approval = %d %s, want 409 %q", code, out, copyPolicyOwnerNeedsTwoOwners)
	}
	fx.secondOwner(t, "code-ixp-combo")
	// Owner approval with passkey approval off, stored or asked together.
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{PasskeyOff: true})
	code, out = fx.put(t, fx.alice, `{"owner_approval":true}`)
	if code != http.StatusConflict || interactiveError(t, out) != copyPolicyOwnerNeedsPasskey {
		t.Fatalf("owner approval over passkey off = %d %s, want 409 %q", code, out, copyPolicyOwnerNeedsPasskey)
	}
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{})
	code, out = fx.put(t, fx.owner, `{"owner_approval":true,"passkey":false}`)
	if code != http.StatusConflict || interactiveError(t, out) != copyPolicyOwnerNeedsPasskey {
		t.Fatalf("owner approval with passkey off = %d %s, want 409 %q", code, out, copyPolicyOwnerNeedsPasskey)
	}
	for _, body := range []string{`{"limit_seconds":240}`, `{"limit_seconds":21660}`, `{"limit_seconds":330}`, `{"limit_seconds":-60}`} {
		code, out := fx.put(t, fx.owner, body)
		if code != http.StatusBadRequest || interactiveError(t, out) != copyPolicyLimitRange {
			t.Errorf("%s = %d %s, want 400 %q", body, code, out, copyPolicyLimitRange)
		}
	}
	if p := fx.policy(t); p != (InteractivePolicy{}) || fx.settingRows(t, approvalPending) != 0 {
		t.Fatalf("refusals left policy %+v or an approval", p)
	}
	// Two owners and passkey on: owner approval lands, by any member.
	if code, out := fx.put(t, fx.alice, `{"owner_approval":true}`); code != http.StatusOK {
		t.Fatalf("owner approval = %d %s", code, out)
	}
	if p := fx.policy(t); !p.OwnerApproval {
		t.Fatalf("stored %+v", p)
	}
}

// Turning interactive off resets passkey approval to on, DB first (§6.2).
func TestInteractiveOffResetsPasskey(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-off-reset")
	fx.turnOn(t)
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{PasskeyOff: true, LimitSeconds: 600})
	code, out := fx.put(t, fx.alice, `{"interactive":false}`)
	if code != http.StatusOK {
		t.Fatalf("member off = %d %s", code, out)
	}
	got := decodeAnswer[policyAnswer](t, out)
	if got.Interactive == nil || *got.Interactive || !got.PasskeyReset || !got.Passkey || got.LimitSeconds != 600 {
		t.Fatalf("answer %+v, want off, passkey_reset, passkey on, the limit kept", got)
	}
	if p := fx.policy(t); p != (InteractivePolicy{LimitSeconds: 600}) {
		t.Fatalf("stored %+v, want passkey on and the limit kept", p)
	}
	if !fx.hasEvent(t, "interactive", fmt.Sprintf(auditPolicyReset, "shop", "off")) {
		t.Fatal("no audit row for the reset")
	}
	// Nothing to reset the second time: no passkey_reset.
	code, out = fx.put(t, fx.alice, `{"interactive":false}`)
	if got := decodeAnswer[policyAnswer](t, out); code != http.StatusOK || got.PasskeyReset {
		t.Fatalf("second off = %d %s", code, out)
	}
}

// Turning interactive on resets it too: interactive can go off by routes
// that never reach the PUT (§6.2).
func TestInteractiveOnResetsPasskey(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-on-reset")
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{PasskeyOff: true})
	code, out := fx.put(t, fx.owner, `{"interactive":true}`)
	got := decodeAnswer[policyAnswer](t, out)
	if code != http.StatusOK || got.Interactive == nil || !*got.Interactive || !got.PasskeyReset || !got.Passkey {
		t.Fatalf("owner on = %d %s, want on with passkey_reset", code, out)
	}
	if p := fx.policy(t); p.PasskeyOff || !fx.stored(t) {
		t.Fatalf("stored %+v (interactive %v), want gated and on", p, fx.stored(t))
	}
	if !fx.hasEvent(t, "interactive", fmt.Sprintf(auditPolicyReset, "shop", "on")) {
		t.Fatal("no audit row for the reset")
	}
}

// A member's refused "on" resets nothing: the refusal comes first.
func TestInteractiveRefusedOnResetsNothing(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-refused-on")
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{PasskeyOff: true})
	if code, _ := fx.put(t, fx.alice, `{"interactive":true}`); code != http.StatusForbidden {
		t.Fatalf("member on = %d, want 403", code)
	}
	if p := fx.policy(t); !p.PasskeyOff {
		t.Fatal("a refused request reset the policy")
	}
}

// The reset lands before the bucket write and stays when that write fails.
func TestInteractiveResetSurvivesBucketFailure(t *testing.T) {
	var hs *hookStore
	fx := newInteractiveFxWith(t, 7, "code-ixp-bucket", consoleFixtureOptions{WithKey: true,
		WrapReleases: func(r release.Store) release.Store {
			hs = &hookStore{Store: r, failPut: map[string]int{}}
			return hs
		}})
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{PasskeyOff: true})
	hs.mu.Lock()
	hs.failPut[appconfig.Key(fx.acct, "shop")] = -1
	hs.mu.Unlock()
	code, out := fx.put(t, fx.owner, `{"interactive":true}`)
	if want := resetUnconfirmed(); code < 500 || interactiveError(t, out) != want {
		t.Fatalf("on over a failing bucket = %d %s, want a 5xx %q", code, out, want)
	}
	if p := fx.policy(t); p.PasskeyOff {
		t.Fatal("the reset did not survive the failed bucket write")
	}
	if fx.stored(t) {
		t.Fatal("interactive went on through a failing bucket")
	}
	fx.wantUnconfirmedAudit(t)
}

// resetUnconfirmed is the answer to an on whose passkey reset landed and
// whose bucket write failed or went unanswered.
func resetUnconfirmed() string {
	return fmt.Sprintf(copyPolicyResetBucketFailed, "shop",
		configStoreRefusal("test", errors.New("store failed")).Msg, "shop")
}

// wantUnconfirmedAudit: the reset is audited; the interactive change, not
// confirmed, is not.
func (fx *interactiveFx) wantUnconfirmedAudit(t *testing.T) {
	t.Helper()
	if !fx.hasEvent(t, "interactive", fmt.Sprintf(auditPolicyReset, "shop", "on")) {
		t.Fatal("no audit row for the confirmed reset")
	}
	if fx.hasEvent(t, "interactive", fmt.Sprintf(apiInteractiveAudit, "on", "shop", "cli")) {
		t.Fatal("audited interactive as turned on, unconfirmed")
	}
}

// landThenFail is a store whose Put of key lands and then reports an error,
// as a write whose answer was lost does.
type landThenFail struct {
	release.Store
	mu  sync.Mutex
	key string
}

func (l *landThenFail) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := l.Store.Put(ctx, key, body, ifMatch)
	l.mu.Lock()
	fail := key == l.key
	l.mu.Unlock()
	if err == nil && fail {
		return "", errors.New("landThenFail: the answer was lost")
	}
	return etag, err
}

// A write that landed but whose answer was lost is not reported as
// unchanged: the reset is confirmed, the interactive change unconfirmed.
func TestInteractiveResetWriteLandedUnconfirmed(t *testing.T) {
	var ls *landThenFail
	fx := newInteractiveFxWith(t, 7, "code-ixp-landed", consoleFixtureOptions{WithKey: true,
		WrapReleases: func(r release.Store) release.Store {
			ls = &landThenFail{Store: r}
			return ls
		}})
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{PasskeyOff: true})
	ls.mu.Lock()
	ls.key = appconfig.Key(fx.acct, "shop")
	ls.mu.Unlock()
	code, out := fx.put(t, fx.owner, `{"interactive":true}`)
	if want := resetUnconfirmed(); code < 500 || interactiveError(t, out) != want {
		t.Fatalf("on with a lost answer = %d %s, want a 5xx %q", code, out, want)
	}
	if p := fx.policy(t); p.PasskeyOff {
		t.Fatal("the reset did not hold")
	}
	if !fx.stored(t) {
		t.Fatal("the fake did not land the write")
	}
	fx.wantUnconfirmedAudit(t)
}

// A passkey-off loosening (any loosening) is refused while interactive is
// off: turning it on would reset it at once.
func TestInteractivePasskeyOffRefusedWhileOff(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-off-loosen")
	code, out := fx.put(t, fx.owner, `{"passkey":false}`)
	if want := fmt.Sprintf(copyPolicyLoosenWhileOff, "shop", "shop"); code != http.StatusConflict || interactiveError(t, out) != want {
		t.Fatalf("loosen while off = %d %s, want 409 %q", code, out, want)
	}
	if fx.settingRows(t, approvalPending) != 0 {
		t.Fatal("a refused loosening made an approval")
	}
	// A tightening while off is kept for when it is on.
	if code, out := fx.put(t, fx.alice, `{"limit_seconds":900}`); code != http.StatusOK {
		t.Fatalf("tighten while off = %d %s", code, out)
	}
	fx.turnOn(t)
	if p := fx.policy(t); p != (InteractivePolicy{LimitSeconds: 900}) {
		t.Fatalf("after on: %+v, want the limit kept", p)
	}
}

func TestInteractiveOffCancelsSettingApproval(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-off-cancels")
	fx.turnOn(t)
	a := fx.loosen(t, fx.owner)
	if code, out := fx.put(t, fx.alice, `{"interactive":false}`); code != http.StatusOK {
		t.Fatalf("off = %d %s", code, out)
	}
	row, err := fx.st.ApprovalByID(context.Background(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != approvalCancelled || row.CancelReason != approvalCancelInteractiveOff {
		t.Fatalf("after off: %s (%s), want cancelled (interactive-off)", row.State, row.CancelReason)
	}
	// Exactly one cancellation row, naming the request, by who turned off.
	evs, err := fx.st.Events(fx.acctID, "shop", 200)
	if err != nil {
		t.Fatal(err)
	}
	var got []Event
	for _, e := range evs {
		if e.Action == auditActionApprovalCancelled {
			got = append(got, e)
		}
	}
	want := fmt.Sprintf(auditPolicyCancelledOff, copyPolicyPasskeyOff, "shop", a.Code)
	if len(got) != 1 || got[0].Detail != want || got[0].Address != "alice@keymail.dev" {
		t.Fatalf("cancellation rows %+v, want one by alice: %q", got, want)
	}
	// Off again: nothing more to cancel, no more rows.
	if code, out := fx.put(t, fx.alice, `{"interactive":false}`); code != http.StatusOK {
		t.Fatalf("second off = %d %s", code, out)
	}
	if n := countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM audit WHERE action = ?`, auditActionApprovalCancelled); n != 1 {
		t.Fatalf("%d cancellation rows after a second off, want 1", n)
	}
}

// The cancellation is durable before the bucket write, so its audit row
// names the request to turn interactive off, never the outcome: with the
// write refused, or landed with its answer lost, the approval is cancelled,
// the bucket holds what it holds, and no row claims interactive went off
// (Astra Task 5-6 R2).
func TestInteractiveOffCancelAuditNamesTheRequest(t *testing.T) {
	for _, tc := range []struct {
		name    string
		landed  bool
		storeOn bool
	}{
		{"refused", false, true},
		{"landed, answer lost", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hs *hookStore
			var ls *landThenFail
			fx := newInteractiveFxWith(t, 7, "code-ixp-off-audit", consoleFixtureOptions{WithKey: true,
				WrapReleases: func(r release.Store) release.Store {
					ls = &landThenFail{Store: r}
					hs = &hookStore{Store: ls, failPut: map[string]int{}}
					return hs
				}})
			fx.turnOn(t)
			a := fx.loosen(t, fx.owner)
			key := appconfig.Key(fx.acct, "shop")
			if tc.landed {
				ls.mu.Lock()
				ls.key = key
				ls.mu.Unlock()
			} else {
				hs.mu.Lock()
				hs.failPut[key] = -1
				hs.mu.Unlock()
			}
			if code, out := fx.put(t, fx.alice, `{"interactive":false}`); code < 500 {
				t.Fatalf("off over a failing bucket = %d %s, want a 5xx", code, out)
			}
			if row, _ := fx.st.ApprovalByID(context.Background(), a.ID); row.State != approvalCancelled || row.CancelReason != approvalCancelInteractiveOff {
				t.Fatalf("approval %s (%s), want cancelled (interactive-off)", row.State, row.CancelReason)
			}
			if got := fx.stored(t); got != tc.storeOn {
				t.Fatalf("bucket holds interactive %v, want %v", got, tc.storeOn)
			}
			want := fmt.Sprintf(auditPolicyCancelledOff, copyPolicyPasskeyOff, "shop", a.Code)
			if n := countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM audit WHERE action = ? AND detail = ?`,
				auditActionApprovalCancelled, want); n != 1 {
				t.Fatalf("%d cancellation rows %q, want 1", n, want)
			}
			if strings.Contains(want, "were turned off") ||
				fx.hasEvent(t, "interactive", fmt.Sprintf(apiInteractiveAudit, "off", "shop", "cli")) {
				t.Fatal("an audit row claims interactive went off, unconfirmed")
			}
		})
	}
}

// A request that resolved the app, then waited while the app was purged
// and its name reused, makes nothing against the new app (§6.1).
func TestInteractiveApprovalLifetimeRace(t *testing.T) {
	for _, body := range []string{`{"passkey":false}`, `{"limit_seconds":600}`} {
		t.Run(body, func(t *testing.T) {
			fx := newInteractiveFx(t, 7, "code-ixp-race")
			fx.turnOn(t)
			old := fx.lifetime(t)
			var once sync.Once
			fx.st.setAppNameWaiting(func(_ int64, app string) {
				if app != "shop" {
					return
				}
				once.Do(func() {
					fx.st.setAppNameWaiting(nil)
					now := time.Now()
					if err := fx.st.TrashAppRow(fx.acctID, "shop", now); err != nil {
						t.Error(err)
					}
					if err := fx.st.PurgeAppRow(fx.acctID, "shop"); err != nil {
						t.Error(err)
					}
					if _, err := fx.st.CreateAppIn(fx.acctID, "shop", "paul@keymail.dev", now); err != nil {
						t.Error(err)
					}
				})
			})
			code, out := fx.put(t, fx.owner, body)
			want := fmt.Sprintf(copyPolicyAppChanged, "shop")
			if code != http.StatusConflict || interactiveError(t, out) != want {
				t.Fatalf("raced %s = %d %s, want 409 %q", body, code, out, want)
			}
			if fx.lifetime(t) == old {
				t.Fatal("the race did not recreate the app")
			}
			if p := fx.policy(t); p != (InteractivePolicy{}) || fx.settingRows(t, approvalPending) != 0 {
				t.Fatalf("the new app got policy %+v or an approval", p)
			}
		})
	}
}

// The poll door answers only the credential that asked; everyone else gets
// the bytes of an unknown id.
func TestInteractiveApprovalPollOwnerOnly(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-poll")
	olive := fx.secondOwner(t, "code-ixp-poll")
	other := cliToken(t, fx.consoleFixture, "paul@keymail.dev", "code-ixp-poll-again")
	fx.turnOn(t)
	a := fx.loosen(t, fx.owner)
	code, out := fx.do(t, http.MethodGet, "/approvals/"+a.ID, fx.owner, "")
	got := decodeAnswer[apiInteractiveApprovalState](t, out)
	if code != http.StatusOK || got.State != "pending" || !got.Expires.Equal(a.Expires) || got.Policy != nil {
		t.Fatalf("own poll = %d %s", code, out)
	}
	_, missing := fx.do(t, http.MethodGet, "/approvals/"+strings.Repeat("ab", 32), fx.owner, "")
	for name, tok := range map[string]string{"another owner": olive, "a member": fx.alice, "the same person's other credential": other} {
		for _, m := range []string{http.MethodGet, http.MethodDelete} {
			code, out := fx.do(t, m, "/approvals/"+a.ID, tok, "")
			if code != http.StatusNotFound || out != missing {
				t.Errorf("%s %s = %d %q, want the unknown id's 404 %q", name, m, code, out, missing)
			}
		}
	}
	if row, _ := fx.st.ApprovalByID(context.Background(), a.ID); row.State != approvalPending {
		t.Fatalf("someone else's DELETE moved the row to %s", row.State)
	}
}

func TestInteractiveApprovalDelete(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-delete")
	fx.turnOn(t)
	a := fx.loosen(t, fx.owner)
	code, out := fx.do(t, http.MethodDelete, "/approvals/"+a.ID, fx.owner, "")
	if got := decodeAnswer[apiInteractiveApprovalState](t, out); code != http.StatusOK || got.State != "cancelled" {
		t.Fatalf("delete = %d %s", code, out)
	}
	row, _ := fx.st.ApprovalByID(context.Background(), a.ID)
	if row.State != approvalCancelled || row.CancelReason != approvalCancelCLI {
		t.Fatalf("row %s (%s)", row.State, row.CancelReason)
	}
	if !fx.hasEvent(t, "interactive-approval-cancelled", "") {
		t.Fatal("no interactive-approval-cancelled row")
	}
	// Again: nothing to cancel, the same answer.
	code, out = fx.do(t, http.MethodDelete, "/approvals/"+a.ID, fx.owner, "")
	if got := decodeAnswer[apiInteractiveApprovalState](t, out); code != http.StatusOK || got.State != "cancelled" {
		t.Fatalf("second delete = %d %s", code, out)
	}
	// The cancelled approval frees the app for another.
	fx.loosen(t, fx.owner)
}

// Review Focus: an owner asks twice before approving; the second is refused
// with who asked and when it expires.
func TestInteractiveSecondLoosenRefused(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-second")
	fx.turnOn(t)
	a := fx.loosen(t, fx.owner)
	code, out := fx.put(t, fx.owner, `{"passkey":false}`)
	want := fmt.Sprintf(copyPolicySettingLive, "shop", "paul@keymail.dev", a.Expires.UTC().Format(time.RFC3339))
	if code != http.StatusConflict || interactiveError(t, out) != want {
		t.Fatalf("second = %d %s, want 409 %q", code, out, want)
	}
	if n := fx.settingRows(t, approvalPending); n != 1 {
		t.Fatalf("%d live settings approvals, want 1", n)
	}
}

// Service credentials meet the closed door on the PUT's new fields and on
// the poll door alike (the routes' zero role set).
func TestInteractivePutServiceCredentialRefused(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-svc")
	fx.turnOn(t)
	a := fx.loosen(t, fx.owner)
	for _, role := range []svcrole.Role{svcrole.Admin, svcrole.Publish, svcrole.Instance} {
		tok := serviceToken(t, fx.st, fx.acctID, "ci-"+string(role), "shop", role)
		for _, c := range []struct{ method, suffix, body string }{
			{http.MethodPut, "", `{"limit_seconds":600}`},
			{http.MethodPut, "", `{"passkey":false}`},
			{http.MethodGet, "/approvals/" + a.ID, ""},
			{http.MethodDelete, "/approvals/" + a.ID, ""},
		} {
			code, out := fx.do(t, c.method, c.suffix, tok, c.body)
			if code != http.StatusForbidden || !strings.Contains(out, "closed to service credentials") {
				t.Errorf("%s %s %s%s = %d %s, want the closed-door 403", role, c.method, c.suffix, c.body, code, out)
			}
		}
	}
	if p := fx.policy(t); p != (InteractivePolicy{}) {
		t.Fatalf("a service credential changed the policy to %+v", p)
	}
	if row, _ := fx.st.ApprovalByID(context.Background(), a.ID); row.State != approvalPending {
		t.Fatalf("a service credential moved the approval to %s", row.State)
	}
}

// A host-claim console refuses interactive sessions, so it refuses their
// approval settings before any approval is made; interactive on and off
// still work there.
func TestInteractivePolicyHostClaimRefused(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixp-claim")
	fx.srv.cfg.HostClaim = true
	defer func() { fx.srv.cfg.HostClaim = false }()
	for _, body := range []string{`{"passkey":false}`, `{"limit_seconds":600}`, `{"owner_approval":true}`} {
		code, out := fx.put(t, fx.owner, body)
		if code != http.StatusConflict || interactiveError(t, out) != claimInteractiveUnsupportedMsg {
			t.Errorf("%s = %d %s, want 409 %q", body, code, out, claimInteractiveUnsupportedMsg)
		}
	}
	if n := countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM session_approvals`); n != 0 {
		t.Fatalf("%d approvals on a host-claim console", n)
	}
	if code, out := fx.put(t, fx.owner, `{"interactive":true}`); code != http.StatusOK || !fx.stored(t) {
		t.Fatalf("on = %d %s", code, out)
	}
}
