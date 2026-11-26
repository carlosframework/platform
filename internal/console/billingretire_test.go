package console

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/domains"
)

// ---- fixture -----------------------------------------------------------------

// newDeleteFixture is an ops fixture whose account can be deleted: its
// manifest is in the bucket, it holds no app, renewal is on or stopped as
// asked (and synced), and the owner is signed in with no fresh sign-in
// proof, counters reset.
func newDeleteFixture(t *testing.T, packs map[string]int64, renewing bool) *opsFixture {
	t.Helper()
	o := newOpsFixture(t, packs)
	o.deletable(t)
	if !renewing {
		o.setRenewal(t, "sub_1", false)
	}
	o.signInOwner(t)
	if err := o.st.ClearStepUp(o.csrf); err != nil {
		t.Fatal(err)
	}
	o.reset()
	return o
}

// deletable writes the account's manifest to the bucket, which deletion
// tombstones.
func (o *opsFixture) deletable(t *testing.T) {
	t.Helper()
	body, err := json.Marshal(domains.AccountManifest{ID: o.acct.ID, Sqid: o.acct.Sqid, Name: o.acct.Name, CreatedAt: time.Unix(1_700_000_000, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.rel.Put(context.Background(), AccountManifestKey(o.acct.Sqid), body, ""); err != nil {
		t.Fatal(err)
	}
}

// setRenewal sets renewal at the provider (renew false: cancel at period
// end) and syncs it.
func (o *opsFixture) setRenewal(t *testing.T, subID string, renew bool) {
	t.Helper()
	o.fake.Lock()
	o.fake.Subs[subID].CancelAtPeriodEnd = !renew
	o.fake.Unlock()
	if err := o.srv.syncSubscription(context.Background(), subID, billingNow); err != nil {
		t.Fatal(err)
	}
}

// editSub changes the provider's subscription in place, without a sync.
func (o *opsFixture) editSub(subID string, edit func(s *billing.Subscription)) {
	o.fake.Lock()
	edit(o.fake.Subs[subID])
	o.fake.Unlock()
}

func (o *opsFixture) settingsPath() string { return "/a/" + o.acct.Sqid + "/settings" }

// deleteAccount is the owner's Delete account, through ServeHTTP.
func (o *opsFixture) deleteAccount(t *testing.T) billingReply {
	t.Helper()
	return o.request(t, http.MethodPost, "/a/"+o.acct.Sqid+"/delete", url.Values{"confirm": {o.acct.Name}})
}

// deleteStashed is the owner's Delete account with no fresh sign-in proof,
// through the owner's browser so the step-up cookie lands in its jar: the
// gate runs, and on a pass the request is stashed for the step-up. It
// answers the Keymail redirect.
func (o *opsFixture) deleteStashed(t *testing.T) string {
	t.Helper()
	status, loc, body := postForm(t, o.owner, o.ts.URL+"/a/"+o.acct.Sqid+"/delete",
		url.Values{"csrf": {o.csrf}, "confirm": {o.acct.Name}})
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, o.fk.srv.URL) {
		t.Fatalf("delete without a fresh proof = %d %q, want a redirect into Keymail\n%s", status, loc, body)
	}
	return loc
}

// jarFlash is the flash the owner's browser holds.
func (o *opsFixture) jarFlash(t *testing.T) (kind, msg string) {
	t.Helper()
	u, _ := url.Parse(o.ts.URL)
	for _, ck := range o.owner.Jar.Cookies(u) {
		if ck.Name == flashCookie && ck.Value != "" {
			v, _ := url.QueryUnescape(ck.Value)
			kind, msg, _ = strings.Cut(v, "|")
		}
	}
	return kind, msg
}

func (o *opsFixture) retiring(t *testing.T) bool {
	t.Helper()
	r, err := o.st.BillingRetiring(o.acct.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// outstandingOps counts the account's operations still sending, unresolved
// or pending.
func (o *opsFixture) outstandingOps(t *testing.T) int {
	t.Helper()
	var n int
	if err := o.st.db.QueryRow(`SELECT COUNT(*) FROM billing_operations WHERE account_id = ? AND state IN (?, ?, ?)`,
		o.acct.ID, opSending, opUnresolved, opPending).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// wantDeleteRefused is the settings page with the refusal's text, the
// account still there and no longer retiring.
func (o *opsFixture) wantDeleteRefused(t *testing.T, r billingReply, text string) {
	t.Helper()
	if text == "" {
		t.Fatal("the refusal's copy is missing from the map")
	}
	if r.Status != http.StatusSeeOther || r.Loc != o.settingsPath() || r.Flash != "err" || r.FlashMsg != text {
		t.Fatalf("delete = %d %q flash %s:%q, want the refusal %q", r.Status, r.Loc, r.Flash, r.FlashMsg, text)
	}
	o.wantKept(t)
}

func (o *opsFixture) wantKept(t *testing.T) {
	t.Helper()
	if a, _ := o.st.AccountBySqid(o.acct.Sqid); a == nil {
		t.Fatal("the account was deleted")
	}
	if o.retiring(t) {
		t.Fatal("a refused deletion left the account retiring")
	}
}

// wantDeleted is the account gone, never with an operation outstanding
// (an unresolved operation on a deleted account cannot be closed).
func (o *opsFixture) wantDeleted(t *testing.T, status int, flash string) {
	t.Helper()
	if status != http.StatusSeeOther || !strings.HasPrefix(flash, "Deleted") {
		t.Fatalf("delete = %d flash %q, want deleted", status, flash)
	}
	if a, _ := o.st.AccountBySqid(o.acct.Sqid); a != nil {
		t.Fatal("the account survived its deletion")
	}
	if n := o.outstandingOps(t); n != 0 {
		t.Fatalf("deleted with %d operations outstanding", n)
	}
	if m := readManifest(t, o.rel, o.acct.Sqid); !m.Deleted() {
		t.Fatal("the manifest was not tombstoned")
	}
}

func renewingText(periodEnd time.Time) string {
	return fmt.Sprintf(billingCopy["delete.renewing"], billingDate(periodEnd))
}

// ---- the gate, with a fresh sign-in proof ------------------------------------

// Review Focus 1: renewal stopped, then an owner's resume-renewal request
// that never reached the provider, then deletion with a fresh proof. The
// gate finishes the operation first (renewal resumes), then judges: renewing.
func TestDeleteFinishesOpsBeforeChecksWithFreshProof(t *testing.T) {
	o := newDeleteFixture(t, nil, false)
	o.unresolved(t, o.renewalOp(t, "op_resume", "sub_1", true))
	o.stepUp(t)
	r := o.deleteAccount(t)
	o.wantDeleteRefused(t, r, renewingText(o.sub("sub_1").PeriodEnd))
	// F (the read, then the stored bytes) + L(1) + S.
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2, "Send": 1, "LiveSubscriptions": 1})
	if op := o.op(t, "op_resume"); op.State != opApplied {
		t.Fatalf("op = %+v, want applied", op)
	}
	if o.sub("sub_1").CancelAtPeriodEnd {
		t.Fatal("the resume was not delivered")
	}
}

func TestDeleteRefusedWhileRenewing(t *testing.T) {
	o := newDeleteFixture(t, nil, true)
	o.stepUp(t)
	o.wantDeleteRefused(t, o.deleteAccount(t), renewingText(o.sub("sub_1").PeriodEnd))
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Subscription": 1})
	if o.fake.Writes() != 0 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
}

func TestDeleteAfterCompletedPurchaseAndStop(t *testing.T) {
	o := newCheckoutFixture(t, true)
	o.deletable(t)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	ci := o.intent(t)
	if _, err := o.fake.CompleteCheckout(ci.Session); err != nil {
		t.Fatal(err)
	}
	if r := o.request(t, http.MethodGet, o.billingBase()+"/done?session="+ci.Session, nil); r.Flash != "ok" {
		t.Fatalf("done = %+v", r)
	}
	if r := o.renewal(t, "stop"); r.Flash != "ok" {
		t.Fatalf("stop = %+v", r)
	}
	o.stepUp(t)
	o.reset()
	r := o.deleteAccount(t)
	// The intent is history; L(1) + S for the one live subscription.
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Subscription": 1})
	if o.fake.Writes() != 0 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
	o.wantDeleted(t, r.Status, r.FlashMsg)
}

func TestDeleteRefusedWhileCollecting(t *testing.T) {
	t.Run("collecting", func(t *testing.T) {
		o := newDeleteFixture(t, nil, false)
		o.editSub("sub_1", func(s *billing.Subscription) { s.Collecting = true })
		o.stepUp(t)
		o.wantDeleteRefused(t, o.deleteAccount(t), billingCopy["delete.collecting"])
		wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Subscription": 1})
	})
	t.Run("a pending update", func(t *testing.T) {
		o := newDeleteFixture(t, nil, false)
		expires := o.providerClock().Add(23 * time.Hour)
		o.editSub("sub_1", func(s *billing.Subscription) { s.PendingUpdate, s.PendingExpires = true, expires })
		o.stepUp(t)
		o.wantDeleteRefused(t, o.deleteAccount(t), billingCopy["delete.collecting"])
		wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Subscription": 1})
	})
	t.Run("a pending operation", func(t *testing.T) {
		o := newDeleteFixture(t, map[string]int64{"apps": 1}, false)
		o.observe()
		o.fake.FailPayment = 1
		if out, _, err := o.send(t, o.packOp(t, "op_raise", "sub_1", "apps", 2, billing.ProrateNow, opPack)); err != nil || out.State != opPending {
			t.Fatalf("send = %+v %v, want pending", out, err)
		}
		o.reset()
		o.stepUp(t)
		o.wantDeleteRefused(t, o.deleteAccount(t), billingCopy["delete.pending"])
		// Step 1's read settles nothing (still pending); nothing after it runs.
		wantCounts(t, o.counts(), map[string]int{"Subscription": 1})
	})
}

// An owner stopped renewal; the request reached the provider and its answer
// was lost. The gate's read proves it applied, so nothing is resent, and the
// account is deleted with no operation outstanding.
func TestDeleteFinishesUnresolvedOp(t *testing.T) {
	o := newDeleteFixture(t, nil, true)
	o.unresolved(t, o.renewalOp(t, "op_stop", "sub_1", false))
	o.editSub("sub_1", func(s *billing.Subscription) { s.CancelAtPeriodEnd = true })
	o.stepUp(t)
	r := o.deleteAccount(t)
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2, "LiveSubscriptions": 1})
	if op := o.op(t, "op_stop"); op.State != opApplied {
		t.Fatalf("op = %+v, want applied", op)
	}
	o.wantDeleted(t, r.Status, r.FlashMsg)
}

// An unresolved operation that may not be resent (indeterminate) and whose
// target the read does not show stays outstanding, and deletion is refused:
// an account is never deleted with an unresolved operation.
func TestDeleteRefusedWithIndeterminateOp(t *testing.T) {
	o := newDeleteFixture(t, nil, false)
	o.unresolved(t, o.renewalOp(t, "op_resume", "sub_1", true))
	if err := o.st.PutBillingOpState("op_resume", opUnresolved, true, billingNow); err != nil {
		t.Fatal(err)
	}
	o.stepUp(t)
	o.wantDeleteRefused(t, o.deleteAccount(t), billingCopy["delete.pending"])
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1})
	if op := o.op(t, "op_resume"); op.State != opUnresolved {
		t.Fatalf("op = %+v", op)
	}
}

func TestDeleteSeesLiveSubscriptionOnPageTwo(t *testing.T) {
	o := newCheckoutFixture(t, true)
	o.deletable(t)
	for i := 0; i < 150; i++ {
		o.put(o.personalSub(fmt.Sprintf("sub_a%03d", i), "canceled", nil))
	}
	o.put(o.personalSub("sub_z", "active", nil))
	o.stepUp(t)
	o.wantDeleteRefused(t, o.deleteAccount(t), renewingText(o.sub("sub_z").PeriodEnd))
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 2, "Subscription": 1})
	if o.fake.Writes() != 0 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
}

func TestDeleteRefusesIncompleteList(t *testing.T) {
	o := newCheckoutFixture(t, true)
	o.deletable(t)
	o.fake.PageSize = 1
	for i := 0; i < 11; i++ {
		o.put(o.personalSub(fmt.Sprintf("sub_a%03d", i), "canceled", nil))
	}
	o.stepUp(t)
	o.wantDeleteRefused(t, o.deleteAccount(t), billingCopy["delete.unverified"])
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": billing.MaxListPages})
}

func TestDeleteExpiresOpenCheckoutThenJudges(t *testing.T) {
	t.Run("completed before the expiry", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		o.deletable(t)
		wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
		old := o.intent(t)
		o.reset()
		// The buyer pays just before the expiry arrives.
		o.fake.Lock()
		o.fake.BeforeSend = func(p billing.Prepared) error {
			if p.Kind == billing.PreparedExpire {
				if _, err := o.fake.CompleteCheckout(old.Session); err != nil {
					t.Error(err)
				}
			}
			return nil
		}
		o.fake.Unlock()
		o.stepUp(t)
		r := o.deleteAccount(t)
		ci := o.intent(t)
		if ci.ID != old.ID || ci.State != intentCompleted {
			t.Fatalf("intent = %+v", ci)
		}
		b, _ := o.st.BillingAccount(o.acct.ID)
		o.wantDeleteRefused(t, r, renewingText(o.sub(b.Subscription).PeriodEnd))
		// Step 2: the session read, the refused expiry, the read that
		// decides, then S; step 3: L(1) + S for the completed purchase.
		wantCounts(t, o.counts(), map[string]int{"Checkout": 2, "Send": 1, "Subscription": 2, "LiveSubscriptions": 1})
	})
	t.Run("expired", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		o.deletable(t)
		wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
		old := o.intent(t)
		o.reset()
		o.stepUp(t)
		r := o.deleteAccount(t)
		// The session read, the expiry, then L(1) with nothing live.
		wantCounts(t, o.counts(), map[string]int{"Checkout": 1, "Send": 1, "LiveSubscriptions": 1})
		if ci := o.intent(t); ci.ID != old.ID || ci.State != intentExpired {
			t.Fatalf("intent = %+v", ci)
		}
		if o.session(old.Session).State != billing.CheckoutExpired {
			t.Fatal("the session is still open")
		}
		o.wantDeleted(t, r.Status, r.FlashMsg)
	})
}

func TestDeleteFinishesCreatingIntent(t *testing.T) {
	o := newCheckoutFixture(t, true)
	o.deletable(t)
	ci := o.unresolvedCreate(t)
	o.stepUp(t)
	r := o.deleteAccount(t)
	// The create's F (its session list, then the stored bytes), then the
	// expiry of the session it made, then L(1) with nothing live.
	wantCounts(t, o.counts(), map[string]int{"CustomerCheckouts": 1, "Send": 2, "LiveSubscriptions": 1})
	sent := o.sent()
	if len(sent) != 2 || sent[0].Key != ci.Prepared.Key || sent[1].Kind != billing.PreparedExpire {
		t.Fatalf("sent = %+v, want the stored create then its expiry", sent)
	}
	if got := o.intent(t); got.ID != ci.ID || got.State != intentExpired {
		t.Fatalf("intent = %+v", got)
	}
	o.wantDeleted(t, r.Status, r.FlashMsg)
}

// ---- the gate around the sign-in step -----------------------------------------

// The first run of the gate passes and the account is retiring while the
// owner signs in again; a resume of renewal then is refused with no request,
// and the replayed deletion runs the gate again and deletes.
func TestResumeDuringRetirementRefused(t *testing.T) {
	o := newDeleteFixture(t, nil, false)
	loc := o.deleteStashed(t)
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Subscription": 1})
	if !o.retiring(t) {
		t.Fatal("the account is not retiring while the deletion waits for the sign-in")
	}
	if a, _ := o.st.AccountBySqid(o.acct.Sqid); a == nil {
		t.Fatal("deleted before the sign-in")
	}
	o.reset()
	o.wantFlash(t, o.renewal(t, "resume"), "err", billingCopy["billing.retiring"])
	wantCounts(t, o.counts(), map[string]int{})
	if !o.sub("sub_1").CancelAtPeriodEnd {
		t.Fatal("renewal resumed while retiring")
	}
	status, _, body := completeStepUp(t, o.consoleFixture, o.owner, loc)
	_, msg := o.jarFlash(t)
	if status != http.StatusSeeOther {
		t.Fatalf("replay = %d\n%s", status, body)
	}
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Subscription": 1})
	o.wantDeleted(t, status, msg)
}

// The replay after the sign-in runs the gate again: a payment that started
// collecting meanwhile refuses it, and the account stops retiring.
func TestDeleteGateRerunsAfterStepUp(t *testing.T) {
	o := newDeleteFixture(t, nil, false)
	loc := o.deleteStashed(t)
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Subscription": 1})
	o.editSub("sub_1", func(s *billing.Subscription) { s.Collecting = true })
	o.reset()
	status, rloc, body := completeStepUp(t, o.consoleFixture, o.owner, loc)
	if status != http.StatusSeeOther || rloc != o.settingsPath() {
		t.Fatalf("replay = %d %q\n%s", status, rloc, body)
	}
	if kind, msg := o.jarFlash(t); kind != "err" || msg != billingCopy["delete.collecting"] || msg == "" {
		t.Fatalf("flash = %s:%q, want delete.collecting", kind, msg)
	}
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Subscription": 1})
	o.wantKept(t)
}

// A refusal on the first run never asks for the sign-in: the gate runs
// before the step-up, and the account does not stay retiring.
func TestDeleteRefusedBeforeStepUp(t *testing.T) {
	o := newDeleteFixture(t, nil, true)
	o.wantDeleteRefused(t, o.deleteAccount(t), renewingText(o.sub("sub_1").PeriodEnd))
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Subscription": 1})
	var stashed int
	o.st.db.QueryRow(`SELECT COUNT(*) FROM pending_actions`).Scan(&stashed)
	if stashed != 0 {
		t.Fatalf("%d pending actions parked for a refused deletion", stashed)
	}
}

// A retirement mark an hour old is stale (a deletion that crashed or was
// never confirmed): it is cleared and the account can be changed again.
func TestStaleRetirementClears(t *testing.T) {
	t.Run("a fresh mark refuses", func(t *testing.T) {
		o := newDeleteFixture(t, nil, true)
		if err := o.st.BeginBillingRetirement(o.acct.ID, o.ownerAddr(), time.Now()); err != nil {
			t.Fatal(err)
		}
		o.wantFlash(t, o.renewal(t, "stop"), "err", billingCopy["billing.retiring"])
		wantCounts(t, o.counts(), map[string]int{})
	})
	t.Run("a stale mark clears", func(t *testing.T) {
		o := newDeleteFixture(t, nil, true)
		if err := o.st.BeginBillingRetirement(o.acct.ID, o.ownerAddr(), time.Now().Add(-retirementTTL-time.Minute)); err != nil {
			t.Fatal(err)
		}
		r := o.renewal(t, "stop")
		if r.Flash != "ok" {
			t.Fatalf("stop under a stale mark = %+v", r)
		}
		var n int
		if err := o.st.db.QueryRow(`SELECT COUNT(*) FROM billing_retirements WHERE account_id = ?`, o.acct.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("stale mark not cleared: %d %v", n, err)
		}
		// And the deletion it never finished can run again.
		o.stepUp(t)
		o.reset()
		r = o.deleteAccount(t)
		o.wantDeleted(t, r.Status, r.FlashMsg)
	})
}

// ---- fix round 1: the mark's lifecycle around the sign-in step ---------------

// A step-up that cannot start (Keymail cannot re-authenticate) parks no
// deletion, so the retirement mark the gate set is cleared at once and the
// account can be changed straight away.
func TestStepUpSetupFailureClearsRetirement(t *testing.T) {
	o := newDeleteFixture(t, nil, false)
	o.fk.mu.Lock()
	o.fk.reauth = false
	o.fk.mu.Unlock()
	status, loc, body := postForm(t, o.owner, o.ts.URL+"/a/"+o.acct.Sqid+"/delete",
		url.Values{"csrf": {o.csrf}, "confirm": {o.acct.Name}})
	if status != http.StatusServiceUnavailable || !strings.Contains(body, html.EscapeString("can't be asked right now")) {
		t.Fatalf("delete with step-up unavailable = %d %q\n%s", status, loc, body)
	}
	o.wantKept(t)
	var stashed int
	o.st.db.QueryRow(`SELECT COUNT(*) FROM pending_actions`).Scan(&stashed)
	if stashed != 0 {
		t.Fatalf("%d pending actions parked", stashed)
	}
	o.reset()
	o.wantFlash(t, o.renewal(t, "resume"), "ok", billingCopy["renewal.resumed"])
	if o.sub("sub_1").CancelAtPeriodEnd {
		t.Fatal("renewal did not resume")
	}
}

// A replay needs the retirement its first run set to still hold: cleared in
// between, the replay is refused before the gate and nothing is deleted. A
// first request that already has a fresh proof still marks the account
// itself (TestDeleteAfterCompletedPurchaseAndStop).
func TestReplayNeedsRetirementToHold(t *testing.T) {
	o := newDeleteFixture(t, nil, false)
	loc := o.deleteStashed(t)
	if err := o.st.EndBillingRetirement(o.acct.ID); err != nil {
		t.Fatal(err)
	}
	o.reset()
	status, rloc, body := completeStepUp(t, o.consoleFixture, o.owner, loc)
	if status != http.StatusSeeOther || rloc != o.settingsPath() {
		t.Fatalf("replay = %d %q\n%s", status, rloc, body)
	}
	if kind, msg := o.jarFlash(t); kind != "err" || msg == "" || msg != billingCopy["delete.retry"] {
		t.Fatalf("flash = %s:%q, want delete.retry", kind, msg)
	}
	wantCounts(t, o.counts(), map[string]int{})
	o.wantKept(t)
}

// A replay whose proof expired between the callback and the dispatch, with
// its retirement mark gone, is still a replay: refused before the gate, no
// new mark and no new step-up, nothing deleted.
func TestReplayWithExpiredProofNeedsRetirement(t *testing.T) {
	o := newDeleteFixture(t, nil, false)
	form := url.Values{"csrf": {o.csrf}, "confirm": {o.acct.Name}}
	req := httptest.NewRequest(http.MethodPost, o.ts.URL+"/a/"+o.acct.Sqid+"/delete", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	u, _ := url.Parse(o.ts.URL)
	for _, ck := range o.owner.Jar.Cookies(u) {
		req.AddCookie(ck)
	}
	req = req.WithContext(context.WithValue(req.Context(), stepUpReplayKey{}, true))
	rr := httptest.NewRecorder()
	o.srv.ServeHTTP(rr, req)
	var flash string
	for _, ck := range rr.Result().Cookies() {
		if ck.Name == flashCookie {
			flash, _ = url.QueryUnescape(ck.Value)
		}
	}
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != o.settingsPath() || flash != "err|"+billingCopy["delete.retry"] {
		t.Fatalf("replay = %d %q flash %q, want delete.retry", rr.Code, rr.Header().Get("Location"), flash)
	}
	wantCounts(t, o.counts(), map[string]int{})
	o.wantKept(t)
	var stashed int
	o.st.db.QueryRow(`SELECT COUNT(*) FROM pending_actions`).Scan(&stashed)
	if stashed != 0 {
		t.Fatalf("%d pending actions parked by a refused replay", stashed)
	}
}

// An account deletion whose form is too large to park for the step-up is
// refused before the retirement gate runs: the open checkout is not expired,
// nothing is parked and the account is not marked retiring.
func TestDeleteOversizeFormRefusedBeforeRetirement(t *testing.T) {
	o := newCheckoutFixture(t, true)
	o.deletable(t)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	old := o.intent(t)
	before := o.session(old.Session).State
	o.reset()
	status, loc, body := postForm(t, o.owner, o.ts.URL+"/a/"+o.acct.Sqid+"/delete", url.Values{"csrf": {o.csrf},
		"confirm": {o.acct.Name}, "pad": {strings.Repeat("a", pendingFormMax)}})
	if status != http.StatusInternalServerError || strings.HasPrefix(loc, o.fk.srv.URL) ||
		!strings.Contains(html.UnescapeString(body), stepUpHoldFailed) {
		t.Fatalf("oversize delete = %d %q, want the stash-failed refusal\n%s", status, loc, body)
	}
	if ci := o.intent(t); ci.ID != old.ID || ci.State != intentOpen || ci.ExpirePrepared != nil {
		t.Fatalf("intent = %+v, want the open checkout untouched", ci)
	}
	if got := o.session(old.Session).State; got != before {
		t.Fatalf("checkout session %v, was %v", got, before)
	}
	wantCounts(t, o.counts(), map[string]int{})
	var stashed int
	o.st.db.QueryRow(`SELECT COUNT(*) FROM pending_actions`).Scan(&stashed)
	if stashed != 0 {
		t.Fatalf("%d pending actions parked", stashed)
	}
	o.wantKept(t)
}
