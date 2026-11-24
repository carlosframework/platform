package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registrar"
)

// The final review's fixes to the transfer engine: bounded sends (F1),
// payment reads on a schedule (F2), bounded notices (F3), Checkout expiry on
// the provider's word (F4) and the refund's amount with tax (F5).

// failSends fails every send of the given kinds with a 500, recording keys.
func (tf *transferFixture) failSends(kinds ...string) *[]string {
	var keys []string
	tf.fake.BeforeSend = func(pr billing.Prepared) error {
		if slices.Contains(kinds, pr.Kind) {
			keys = append(keys, pr.Key)
			return fmt.Errorf("%w: 500", billing.ErrIndeterminate)
		}
		return nil
	}
	return &keys
}

// TestTransferReleaseOfHoldBacksOffAndAlerts: a refused transfer's hold
// release that keeps failing waits out the send backoff (and a restart does
// not shorten it), moves its key on after each 500, and alerts the operator
// from the third failure, then daily. Once the provider answers, the hold is
// released and the transfer ends failed.
func TestTransferReleaseOfHoldBacksOffAndAlerts(t *testing.T) {
	tf := newTransferFixture(t)
	keys := tf.failSends(billing.PreparedCancelPayment)
	p := tf.submitted(t)
	tf.reg.Advance("shop.com", registrar.TransferStatus{State: registrar.TransferFailed, Reason: "auth_code"})
	p = tf.pass(t, p.ID) // failed: the first release fails
	for step, wait := range transferSendSchedule[:3] {
		if p.Facts.Cancel.Failures != step+1 || !p.Facts.Cancel.NextAt.Equal(tf.now.Add(wait)) {
			t.Fatalf("after failure %d: %+v", step+1, p.Facts.Cancel)
		}
		tf.tick(wait - time.Second)
		tf.restart(t)
		before := tf.sent(billing.PreparedCancelPayment)
		p = tf.pass(t, p.ID)
		if tf.sent(billing.PreparedCancelPayment) != before {
			t.Fatalf("release sent inside its %s backoff", wait)
		}
		tf.tick(time.Second)
		p = tf.pass(t, p.ID)
	}
	if want := []string{p.ID + ":cancel", p.ID + ":cancel:1", p.ID + ":cancel:2", p.ID + ":cancel:3"}; !slices.Equal(*keys, want) {
		t.Fatalf("release keys %v, want %v", *keys, want)
	}
	if tf.alerts(alertCancelFailing) != 1 || p.Facts.Cancel.Failures != 4 {
		t.Fatalf("cancel-failing alerts %d after %d failures", tf.alerts(alertCancelFailing), p.Facts.Cancel.Failures)
	}
	for i := 0; i < 8; i++ { // two days at 6 h
		tf.tick(6 * time.Hour)
		p = tf.pass(t, p.ID)
	}
	if n := tf.alerts(alertCancelFailing); n < 2 || n > 3 {
		t.Fatalf("cancel-failing alerts %d over two more days, want daily", n)
	}
	tf.fake.BeforeSend = nil
	tf.tick(6 * time.Hour)
	for i := 0; i < 2 && purchaseLive(p.State); i++ {
		p = tf.pass(t, p.ID)
		tf.tick(time.Minute)
	}
	if p.State != PurchaseFailed || tf.intentStatus(t, p) != "canceled" {
		t.Fatalf("not released and failed: %s %s", p.State, tf.intentStatus(t, p))
	}
}

// TestTransferRefundSendsBackOffWithOneKey: a refund create that keeps
// failing (not refused) is resent on the backoff under the same key, the
// attempt's stored request, never as a new attempt; the operator hears from
// the third failure. Once the provider answers, exactly one refund is made.
func TestTransferRefundSendsBackOffWithOneKey(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.failAfterCapture(t, "rejected")
	keys := tf.failSends(billing.PreparedRefund)
	p = tf.pass(t, p.ID) // failed: refund attempt 1 fails to send
	for step, wait := range transferSendSchedule[:3] {
		if p.Facts.RefundSend.Failures != step+1 || !p.Facts.RefundSend.NextAt.Equal(tf.now.Add(wait)) || p.Facts.RefundAttempt != 1 {
			t.Fatalf("after failure %d: %+v attempt %d", step+1, p.Facts.RefundSend, p.Facts.RefundAttempt)
		}
		tf.tick(wait - time.Second)
		before := tf.sent(billing.PreparedRefund)
		p = tf.pass(t, p.ID)
		if tf.sent(billing.PreparedRefund) != before {
			t.Fatalf("refund sent inside its %s backoff", wait)
		}
		tf.tick(time.Second)
		p = tf.pass(t, p.ID)
	}
	for _, k := range *keys {
		if k != p.ID+":refund:1" {
			t.Fatalf("refund resent under a new key: %v", *keys)
		}
	}
	if tf.alerts(alertRefundFailing) != 1 {
		t.Fatalf("refund-failing alerts = %d", tf.alerts(alertRefundFailing))
	}
	tf.fake.BeforeSend = nil
	tf.tick(time.Hour)
	for i := 0; i < 3 && purchaseLive(p.State); i++ {
		p = tf.pass(t, p.ID)
		tf.tick(time.Minute)
	}
	if refunds := tf.refunds(t, p); p.State != PurchaseFailed || len(refunds) != 1 || refunds[0].Attempt != 1 {
		t.Fatalf("not refunded once: %s %+v", p.State, refunds)
	}
}

// TestTransferCapturedWaitReadsPaymentWithStatus: a captured transfer
// waiting on the registrar reads the payment only with the registrar's
// status (every 30 minutes), not every pass; one waiting on its capture
// reads every pass.
func TestTransferCapturedWaitReadsPaymentWithStatus(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.submitted(t)
	p = tf.pass(t, p.ID) // pending: capture
	p = tf.pass(t, p.ID) // captured observed
	if p.Facts.Payment != pCaptured {
		t.Fatalf("not captured: %+v", p.Facts)
	}
	reads := tf.fake.CallsBy["PaymentCheckout"]
	for i := 0; i < 240; i++ { // an hour of 15 s passes
		tf.tick(15 * time.Second)
		p = tf.pass(t, p.ID)
	}
	if n := tf.fake.CallsBy["PaymentCheckout"] - reads; n < 1 || n > 3 {
		t.Fatalf("payment read %d times in an hour of passes, want with the status reads only", n)
	}

	// Authorised and accepted, the capture failing: read every pass.
	tf2 := newTransferFixture(t)
	tf2.failSends(billing.PreparedCapture)
	p2 := tf2.submitted(t)
	p2 = tf2.pass(t, p2.ID)
	reads = tf2.fake.CallsBy["PaymentCheckout"]
	for i := 0; i < 4; i++ {
		tf2.tick(15 * time.Second)
		p2 = tf2.pass(t, p2.ID)
	}
	if n := tf2.fake.CallsBy["PaymentCheckout"] - reads; n != 4 {
		t.Fatalf("a capture under way read the payment %d times in 4 passes", n)
	}
}

// addressMail fails delivery to the addresses in fail and records the rest.
type addressMail struct {
	mu   sync.Mutex
	fail map[string]error
	sent []string // to|subject
}

func (m *addressMail) Ready(context.Context) bool { return true }

func (m *addressMail) Send(_ context.Context, to, subject, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail[to]; err != nil {
		return err
	}
	m.sent = append(m.sent, to+"|"+subject)
	return nil
}

func (m *addressMail) count(to string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.sent {
		if strings.HasPrefix(s, to+"|") {
			n++
		}
	}
	return n
}

// doneTransfer drives a transfer to done with its owner email still owed.
func (tf *transferFixture) doneTransfer(t *testing.T) *DomainPurchase {
	t.Helper()
	p := tf.submitted(t)
	p = tf.pass(t, p.ID) // capture
	tf.reg.Advance("shop.com", registrar.TransferStatus{State: registrar.TransferCompleted, Registered: registrar.Registered{Domain: "shop.com", RegistrarID: "reg-shop", Expires: tf.now.AddDate(1, 0, 0).Truncate(time.Second)}})
	tf.tick(transferStatusEvery)
	for i := 0; i < 3 && purchaseLive(p.State); i++ {
		p = tf.pass(t, p.ID)
	}
	if p.State != PurchaseDone {
		t.Fatalf("not done: %+v", p)
	}
	return p
}

// noticePass runs the ended purchases' notice step.
func (tf *transferFixture) noticePass(t *testing.T) {
	t.Helper()
	if err := tf.srv.transferNoticesPass(context.Background()); err != nil {
		t.Logf("notices: %v", err)
	}
}

// TestTransferNoticePerOwnerWithBackoff: with two owners and one of them
// failing, the healthy owner is emailed once, the failing one is retried on
// the notice backoff (1 h, 6 h, then daily) and never more often, and once
// it gets through, nobody is emailed again.
func TestTransferNoticePerOwnerWithBackoff(t *testing.T) {
	tf := newTransferFixture(t)
	owner := ownerAddress(t, tf)
	second := "second-owner@example.test"
	if err := tf.st.AddMember(tf.acct.ID, second, RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	mail := &addressMail{fail: map[string]error{second: errors.New("mail down for this one")}}
	tf.srv.consoleMail = mail
	p := tf.doneTransfer(t)
	if mail.count(owner) != 1 || mail.count(second) != 0 {
		t.Fatalf("first try: owner %d, second %d", mail.count(owner), mail.count(second))
	}
	for _, wait := range []time.Duration{time.Hour, 6 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		p = tf.read(t, p.ID)
		d := p.Facts.Delivery[noticeOwnerDone]
		if !slices.Equal(d.To, []string{owner}) || d.NextAt.Sub(tf.now) != wait {
			t.Fatalf("delivery %+v, want the next try %s from now", d, wait)
		}
		tf.tick(wait - time.Minute)
		tf.noticePass(t)
		if mail.count(owner) != 1 {
			t.Fatalf("the reached owner was emailed again: %d", mail.count(owner))
		}
		tf.tick(time.Minute)
		tf.noticePass(t)
	}
	mail.mu.Lock()
	mail.fail = nil
	mail.mu.Unlock()
	tf.tick(24 * time.Hour)
	tf.noticePass(t)
	tf.tick(24 * time.Hour)
	tf.noticePass(t)
	p = tf.read(t, p.ID)
	if mail.count(owner) != 1 || mail.count(second) != 1 || len(outstandingNotices(p.Facts)) != 0 || p.Facts.Alerts[noticeOwnerDone].IsZero() {
		t.Fatalf("owner %d, second %d, outstanding %v", mail.count(owner), mail.count(second), outstandingNotices(p.Facts))
	}
	if tf.alerts(alertNoticeDropped) != 0 {
		t.Fatal("a delivered notice was reported dropped")
	}
}

// TestTransferOperatorAlertRetriedWithinAnHour: an operator alert whose
// page keeps failing is tried again within the hour on every failure, the
// third and later ones included (an owner email would wait 6 h, then a
// day), so a lapse alert never lands after the hold has lapsed. Once the
// page goes through it is delivered once.
func TestTransferOperatorAlertRetriedWithinAnHour(t *testing.T) {
	tf := newTransferFixture(t)
	tf.fake.CaptureWindow = 30 * time.Hour
	p := tf.start(t)
	tf.authorise(t, p)
	tf.reg.RequestErr = registrar.ErrIndeterminate // unknown: nothing captured, the hold stays
	p = tf.pass(t, p.ID)
	tf.pageErr = errors.New("paging down")
	tf.tick(7 * time.Hour) // within a day of the hold's lapse
	p = tf.pass(t, p.ID)
	for failures := 1; failures <= 5; failures++ {
		d := p.Facts.Delivery[alertLapse]
		if d.Failures != failures || d.NextAt.Sub(tf.now) != time.Hour {
			t.Fatalf("lapse alert after failure %d: %+v, next try %s from now, want 1h", failures, d, d.NextAt.Sub(tf.now))
		}
		tf.tick(time.Hour)
		p = tf.pass(t, p.ID)
	}
	if tf.alerts(alertLapse) != 0 {
		t.Fatal("delivered while paging was down")
	}
	tf.pageErr = nil
	tf.tick(time.Hour)
	p = tf.pass(t, p.ID)
	p = tf.pass(t, p.ID)
	if tf.alerts(alertLapse) != 1 || p.Facts.Alerts[alertLapse].IsZero() || !tf.now.Before(p.Facts.CaptureBefore) {
		t.Fatalf("lapse alerts %d, delivered at %v, hold lapses %v", tf.alerts(alertLapse), p.Facts.Alerts[alertLapse], p.Facts.CaptureBefore)
	}
	// The schedules themselves: an owner email backs off further.
	for n, want := range []time.Duration{time.Hour, 6 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		if got := noticeBackoff(noticeOwnerDone, n+1); got != want {
			t.Fatalf("owner email after %d failures: %s, want %s", n+1, got, want)
		}
		if got := noticeBackoff(alertUnpaid, n+1); got != time.Hour {
			t.Fatalf("operator alert after %d failures: %s", n+1, got)
		}
	}
}

// TestTransferNoticeDroppedOnPermanentFailures: an owner who blocked the
// console, no email sender, or an account deleted after the transfer ended
// end the notice's retries: it is given up with one operator alert, and
// not tried again.
func TestTransferNoticeDroppedOnPermanentFailures(t *testing.T) {
	for _, mode := range []string{"no email sender", "account gone"} {
		t.Run(mode, func(t *testing.T) {
			tf := newTransferFixture(t)
			tf.mailFails(errors.New("mail down"))
			p := tf.doneTransfer(t)
			switch mode {
			case "no email sender":
				tf.srv.consoleMail = nil
			case "account gone":
				tf.mailFails(nil)
				if _, err := tf.st.db.Exec(`DELETE FROM accounts WHERE id=?`, tf.acct.ID); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 4; i++ {
				tf.tick(25 * time.Hour)
				tf.noticePass(t)
			}
			p = tf.read(t, p.ID)
			if p.Facts.Dropped[noticeOwnerDone].IsZero() || len(outstandingNotices(p.Facts)) != 0 {
				t.Fatalf("not dropped: %+v", p.Facts)
			}
			if tf.alerts(alertNoticeDropped+noticeOwnerDone) != 1 {
				t.Fatalf("dropped alerts %d, want 1: %v", tf.alerts(alertNoticeDropped+noticeOwnerDone), tf.pages)
			}
			if owing, _ := tf.st.TransfersOwingNotices(context.Background()); len(owing) != 0 {
				t.Fatalf("still owing: %d", len(owing))
			}
		})
	}
	if !deliveryPermanent(fmt.Errorf("x: %w", errNoEmailSender)) || deliveryPermanent(errors.New("mail down")) {
		t.Fatal("deliveryPermanent misreads")
	}

	// A blocked owner is given up on alone: the other owner gets it, and the
	// operator hears once that one could not be reached.
	tf := newTransferFixture(t)
	owner := ownerAddress(t, tf)
	blocked := "blocked-owner@example.test"
	if err := tf.st.AddMember(tf.acct.ID, blocked, RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	mail := &addressMail{}
	tf.srv.consoleMail = mail
	tf.srv.sendFederated = func(_ context.Context, to, _, _ string) (string, error) {
		if to == blocked {
			return "", &keymailError{Status: 403, Msg: "blocked"}
		}
		return "", ErrNoKeymailMailbox
	}
	p := tf.doneTransfer(t)
	for i := 0; i < 3; i++ {
		tf.tick(25 * time.Hour)
		tf.noticePass(t)
	}
	p = tf.read(t, p.ID)
	if mail.count(owner) != 1 || mail.count(blocked) != 0 || p.Facts.Alerts[noticeOwnerDone].IsZero() || len(outstandingNotices(p.Facts)) != 0 {
		t.Fatalf("owner %d, blocked %d, facts %+v", mail.count(owner), mail.count(blocked), p.Facts)
	}
	if tf.alerts(alertNoticeDropped+noticeOwnerDone) != 1 {
		t.Fatalf("dropped alerts %d, want 1", tf.alerts(alertNoticeDropped+noticeOwnerDone))
	}
}

// ownerAddress is the fixture account's owner.
func ownerAddress(t *testing.T, tf *transferFixture) string {
	t.Helper()
	members, err := tf.st.Members(tf.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if m.Role == RoleOwner {
			return m.Name
		}
	}
	t.Fatal("no owner")
	return ""
}

// TestTransferCheckoutExpiryOnTheProvidersWord: the console's clock runs
// ahead of the provider's. Past expiry on the console's clock the purchase
// is not ended: the provider is asked to expire the session, and only its
// expired session ends it. A customer who pays in the gap, before the
// console asks, is settled as any authorisation is (the transfer is sent);
// one who pays just as the request arrives has the hold released, and the
// purchase ends expired with nothing held.
func TestTransferCheckoutExpiryOnTheProvidersWord(t *testing.T) {
	for _, mode := range []string{"nobody pays", "pays in the gap", "pays as the expiry arrives"} {
		t.Run(mode, func(t *testing.T) {
			tf := newTransferFixture(t)
			p := tf.start(t)
			tf.fake.SetProviderClock(tf.now.Add(-20 * time.Minute)) // the provider is behind
			// Past the console's expiry (the start stamps it from the wall
			// clock, a moment after the fixture's); the provider's is 20
			// minutes off.
			tf.tick(time.Hour + time.Minute)
			switch mode {
			case "pays in the gap":
				tf.authorise(t, p)
			case "pays as the expiry arrives":
				tf.fake.BeforeSend = func(pr billing.Prepared) error {
					if pr.Kind == billing.PreparedExpire {
						tf.fake.BeforeSend = nil
						_, err := tf.fake.CompletePaymentCheckout(tf.read(t, p.ID).CheckoutSession)
						return err
					}
					return nil
				}
			}
			p = tf.pass(t, p.ID)
			if mode == "pays in the gap" {
				if p.State != PurchaseTransferSubmitting || tf.sent(billing.PreparedExpire) != 0 {
					t.Fatalf("an authorisation in the gap was not settled: %s, expiries %d", p.State, tf.sent(billing.PreparedExpire))
				}
				return
			}
			if !purchaseLive(p.State) || !p.Facts.Expire.Asked || tf.sent(billing.PreparedExpire) != 1 {
				t.Fatalf("ended on the console's clock, or not asked: %s %+v", p.State, p.Facts.Expire)
			}
			for i := 0; i < 4 && purchaseLive(p.State); i++ {
				tf.tick(time.Minute)
				p = tf.pass(t, p.ID)
			}
			if p.State != PurchaseExpired {
				t.Fatalf("not expired: %s %+v", p.State, p.Facts)
			}
			info, err := tf.fake.PaymentCheckout(context.Background(), p.CheckoutSession)
			if err != nil || info.IntentStatus == "requires_capture" || info.IntentStatus == "succeeded" {
				t.Fatalf("ended with money held: %+v %v", info, err)
			}
			if mode == "pays as the expiry arrives" && (info.IntentStatus != "canceled" || tf.sent(billing.PreparedCancelPayment) != 1 || purchaseCalls(tf.reg.Calls, "request-transfer:") != 0) {
				t.Fatalf("the late hold was not released, or the transfer was sent: %+v %v", info, tf.reg.Calls)
			}
		})
	}
}

// TestTransferRefundNoteIncludesTax: with exclusive tax on the Checkout,
// the captured total is recorded, and the card, the status reply and the
// CLI's line state the refund as that total, not the price.
func TestTransferRefundNoteIncludesTax(t *testing.T) {
	tf := newTransferFixture(t)
	tf.fake.PaymentTax = 276 // 23% on 12.00
	p := tf.failAfterCapture(t, "rejected")
	for i := 0; i < 4 && purchaseLive(p.State); i++ {
		p = tf.pass(t, p.ID)
	}
	if p.State != PurchaseFailed || p.Facts.CapturedTotal != p.Amount+276 {
		t.Fatalf("captured total %d (price %d): %s", p.Facts.CapturedTotal, p.Amount, p.State)
	}
	total := plans.FormatMinor(p.Currency, p.Amount+276)
	card := transferCard(tf.acct, p, tf.now)
	if !strings.Contains(card.Note, total) || strings.Contains(card.Note, plans.FormatMinor(p.Currency, p.Amount)+" ") {
		t.Fatalf("card note %q, want the total %s", card.Note, total)
	}
	w := httptest.NewRecorder()
	tf.srv.writeDomainPurchaseStatus(w, httptest.NewRequest("GET", "/", nil), tf.acct, p)
	var reply domainPurchaseReply
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Money != "refunded" || reply.Refund != p.Amount+276 || reply.Currency != p.Currency {
		t.Fatalf("status reply %s: %v", w.Body.String(), err)
	}
	// A record from before the total was kept falls back to the price.
	old := *p
	old.Facts.CapturedTotal = 0
	if transferRefundAmount(&old) != p.Amount {
		t.Fatal("no fallback to the price")
	}
}

// TestAPIDomainsListTransferShapes: the account list says which registered
// domains have their DNS hosted elsewhere (moved in by a transfer, nothing
// to point) and which purchase under way is a transfer, so the CLI can say
// so; a domain bought here with its zone reads as before.
func TestAPIDomainsListTransferShapes(t *testing.T) {
	tf := newTransferFixture(t)
	tf.boughtUnpointed(t) // shop.com, bought with its zone
	adTransferred(t, tf.consoleFixture, tf.acct, "moved.com", time.Now().AddDate(1, 0, 0))
	if _, ref := tf.startTransfer(t, tf.acct, "other.com"); ref != nil {
		tf.reg.TransferChecks["other.com"] = tf.reg.TransferChecks["shop.com"]
		if _, ref := tf.startTransfer(t, tf.acct, "other.com"); ref != nil {
			t.Fatalf("start: %+v", ref)
		}
	}
	status, body := buyRequest(t, tf.purchaseFixture, "GET", buyAPIPath(tf.purchaseFixture), buyToken(t, tf.purchaseFixture), "")
	if status != 200 {
		t.Fatalf("list: %d %s", status, body)
	}
	var got struct {
		Domains []struct {
			Domain       string `json:"domain"`
			Bought       bool   `json:"bought"`
			DNSElsewhere bool   `json:"dns_elsewhere"`
			Purchase     *struct {
				State string `json:"state"`
				Kind  string `json:"kind"`
			} `json:"purchase"`
		} `json:"domains"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, d := range got.Domains {
		seen[d.Domain] = true
		switch d.Domain {
		case "shop.com":
			if !d.Bought || d.DNSElsewhere || d.Purchase != nil {
				t.Fatalf("bought with its zone: %+v", d)
			}
		case "moved.com":
			if !d.Bought || !d.DNSElsewhere {
				t.Fatalf("moved here: %+v", d)
			}
		case "other.com":
			if d.Purchase == nil || d.Purchase.Kind != string(PurchaseKindTransfer) {
				t.Fatalf("transfer under way: %+v", d)
			}
		}
	}
	if !seen["shop.com"] || !seen["moved.com"] || !seen["other.com"] {
		t.Fatalf("domains: %s", body)
	}
}

// TestTransferNoticeDroppedAlertOwedOnLoss: the operator's dropped-notice
// alert is owed in the move that establishes an owner will not get the
// email, whoever else was reached and whatever retries are still pending:
//   - owner A delivered, owner B failing transiently, then the account is
//     deleted: owed once, delivered once, B never emailed;
//   - owner A blocked the console, owner B failing transiently: owed after
//     the first try, before B's retries, and not again once B gets it.
//
// The alert names the email by its kind without the "owner-" prefix.
func TestTransferNoticeDroppedAlertOwedOnLoss(t *testing.T) {
	dropped := alertNoticeDropped + noticeOwnerDone
	t.Run("delivered to one, then the account gone", func(t *testing.T) {
		tf := newTransferFixture(t)
		owner := ownerAddress(t, tf)
		second := "second-owner@example.test"
		if err := tf.st.AddMember(tf.acct.ID, second, RoleOwner, time.Now()); err != nil {
			t.Fatal(err)
		}
		mail := &addressMail{fail: map[string]error{second: errors.New("mail down for this one")}}
		tf.srv.consoleMail = mail
		p := tf.doneTransfer(t)
		if !tf.read(t, p.ID).Facts.Owed[dropped].IsZero() {
			t.Fatal("owed before any loss was known")
		}
		if _, err := tf.st.db.Exec(`DELETE FROM accounts WHERE id=?`, tf.acct.ID); err != nil {
			t.Fatal(err)
		}
		mail.mu.Lock()
		mail.fail = nil
		mail.mu.Unlock()
		for i := 0; i < 4; i++ {
			tf.tick(25 * time.Hour)
			tf.noticePass(t)
		}
		p = tf.read(t, p.ID)
		if p.Facts.Owed[dropped].IsZero() || tf.alerts(dropped) != 1 || len(outstandingNotices(p.Facts)) != 0 {
			t.Fatalf("dropped alerts %d, facts %+v", tf.alerts(dropped), p.Facts)
		}
		if mail.count(owner) != 1 || mail.count(second) != 0 {
			t.Fatalf("owner %d, second %d", mail.count(owner), mail.count(second))
		}
	})
	t.Run("one blocked, one failing for now", func(t *testing.T) {
		tf := newTransferFixture(t)
		blocked, second := "blocked-owner@example.test", "second-owner@example.test"
		for _, m := range []string{blocked, second} {
			if err := tf.st.AddMember(tf.acct.ID, m, RoleOwner, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		mail := &addressMail{fail: map[string]error{second: errors.New("mail down for this one")}}
		tf.srv.consoleMail = mail
		tf.srv.sendFederated = func(_ context.Context, to, _, _ string) (string, error) {
			if to == blocked {
				return "", &keymailError{Status: 403, Msg: "blocked"}
			}
			return "", ErrNoKeymailMailbox
		}
		p := tf.read(t, tf.doneTransfer(t).ID)
		if p.Facts.Owed[dropped].IsZero() || p.Facts.Delivery[noticeOwnerDone].NextAt.IsZero() {
			t.Fatalf("not owed at once while a retry is pending: %+v", p.Facts)
		}
		tf.noticePass(t) // the alert goes; the email still waits out its backoff
		if tf.alerts(dropped) != 1 || mail.count(second) != 0 {
			t.Fatalf("dropped alerts %d, second %d", tf.alerts(dropped), mail.count(second))
		}
		mail.mu.Lock()
		mail.fail = nil
		mail.mu.Unlock()
		for i := 0; i < 3; i++ {
			tf.tick(25 * time.Hour)
			tf.noticePass(t)
		}
		if tf.alerts(dropped) != 1 || mail.count(second) != 1 || mail.count(blocked) != 0 {
			t.Fatalf("dropped alerts %d, second %d, blocked %d", tf.alerts(dropped), mail.count(second), mail.count(blocked))
		}
		tf.mu.Lock()
		pages := strings.Join(tf.pages, "\n")
		tf.mu.Unlock()
		if want := fmt.Sprintf(transferNoticeDroppedCopy, "done"); !strings.Contains(pages, want) {
			t.Fatalf("the alert does not name the email as %q:\n%s", want, pages)
		}
	})
	for kind, name := range map[string]string{noticeOwnerDone: "done", noticeOwnerUnpaid: "unpaid", noticeOwnerFailed: "failed"} {
		if got, want := transferAlertReason(alertNoticeDropped+kind), fmt.Sprintf(transferNoticeDroppedCopy, name); got != want {
			t.Errorf("%s: %q, want %q", kind, got, want)
		}
	}
}

// TestDeliverNoMailerKeymailOutageIsTransient: with no mailer, a Keymail
// lookup that cannot be reached answers with its own error, never
// errNoEmailSender, so an outage never gives an owner up for good. A
// definite "no mailbox" with no mailer is still errNoEmailSender.
func TestDeliverNoMailerKeymailOutageIsTransient(t *testing.T) {
	tf := newTransferFixture(t)
	tf.srv.consoleMail = nil
	tf.srv.sendFederated = func(context.Context, string, string, string) (string, error) {
		return "", fmt.Errorf("%w: lookup timed out", ErrKeymailUnreachable)
	}
	_, err := tf.srv.deliver(context.Background(), "owner@example.test", "s", "b", time.Second)
	if err == nil || errors.Is(err, errNoEmailSender) || !errors.Is(err, ErrKeymailUnreachable) || deliveryPermanent(err) {
		t.Fatalf("an unreachable lookup with no mailer: %v", err)
	}
	tf.srv.sendFederated = func(context.Context, string, string, string) (string, error) { return "", ErrNoKeymailMailbox }
	if _, err := tf.srv.deliver(context.Background(), "owner@example.test", "s", "b", time.Second); !errors.Is(err, errNoEmailSender) || !deliveryPermanent(err) {
		t.Fatalf("no mailbox and no mailer: %v", err)
	}
}
