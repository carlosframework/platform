package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

func billingPost(t *testing.T, fx *consoleFixture, body string, signed bool) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, fx.ts.URL+"/billing/webhook", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if signed {
		req.Header.Set("Fake-Signature", "ok")
	}
	resp, err := fx.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// billingDeliver posts one Fake event and returns the status, checking the
// answer body is empty: the sender is the provider, not a person.
func billingDeliver(t *testing.T, fx *consoleFixture, kind, object string, live bool) int {
	t.Helper()
	resp := billingPost(t, fx, fmt.Sprintf(`{"id":"evt_1","kind":%q,"object":%q,"live":%v}`, kind, object, live), true)
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); len(b) != 0 {
		t.Errorf("webhook answered a body: %q", b)
	}
	return resp.StatusCode
}

func (bf *billingFixture) ready(t *testing.T) {
	t.Helper()
	if err := bf.srv.billingReadyCheck(context.Background()); err != nil {
		t.Fatalf("ready check: %v", err)
	}
}

func (bf *billingFixture) plan(t *testing.T) string {
	t.Helper()
	row, err := bf.st.AccountPlan(bf.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil {
		return ""
	}
	return row.Plan
}

func TestBillingWebhookOff(t *testing.T) {
	fx := newConsoleFixture(t)
	if got := billingDeliver(t, fx, "subscription", "sub_1", false); got != http.StatusNotFound {
		t.Fatalf("billing off: %d, want 404", got)
	}
	var n int
	if err := fx.st.db.QueryRow(`SELECT (SELECT COUNT(*) FROM billing_accounts) + (SELECT COUNT(*) FROM billing_problems) + (SELECT COUNT(*) FROM billing_price_books)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("billing rows with billing off: %d, %v", n, err)
	}
}

func TestBillingNotReadyAnswers503ThenRecovers(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	bf.fake.CheckErr = errors.New("stripe unreachable")
	if err := bf.srv.billingReadyCheck(context.Background()); err == nil {
		t.Fatal("ready check passed with the provider failing")
	}
	if got := billingDeliver(t, bf.consoleFixture, "subscription", "sub_1", false); got != http.StatusServiceUnavailable {
		t.Fatalf("not ready: %d, want 503", got)
	}
	if p := bf.plan(t); p != "" {
		t.Fatalf("plan changed while not ready: %q", p)
	}
	bf.fake.CheckErr = nil
	bf.ready(t)
	if got := billingDeliver(t, bf.consoleFixture, "subscription", "sub_1", false); got != http.StatusNoContent {
		t.Fatalf("ready: %d, want 204", got)
	}
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("plan = %q, want personal", p)
	}
}

func TestBillingWebhookRefusesBadEvents(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	resp := billingPost(t, bf.consoleFixture, `{"id":"evt_1","kind":"subscription","object":"sub_1","live":false}`, false)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unsigned: %d, want 400", resp.StatusCode)
	}
	if got := billingDeliver(t, bf.consoleFixture, "subscription", "sub_1", true); got != http.StatusBadRequest {
		t.Errorf("live event on a test console: %d, want 400", got)
	}
	big := `{"id":"evt_1","kind":"ignored","object":"","live":false,"pad":"` + strings.Repeat("a", 1<<20) + `"}`
	resp = billingPost(t, bf.consoleFixture, big, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("over 1 MiB: %d, want 400", resp.StatusCode)
	}
}

func TestBillingWebhookIgnoredKinds(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.fake.Calls = 0
	if got := billingDeliver(t, bf.consoleFixture, "ignored", "", false); got != http.StatusNoContent {
		t.Fatalf("ignored: %d, want 204", got)
	}
	if bf.fake.Calls != 0 {
		t.Fatalf("ignored event made %d provider calls", bf.fake.Calls)
	}
}

func TestBillingWebhookCheckoutSyncsItsSubscription(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	bf.fake.Checkouts["cs_1"] = "sub_1"
	if got := billingDeliver(t, bf.consoleFixture, "checkout", "cs_1", false); got != http.StatusNoContent {
		t.Fatalf("checkout: %d, want 204", got)
	}
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("plan = %q", p)
	}
	// A checkout that made no subscription, or that the provider does
	// not know: nothing to do.
	for _, cs := range []string{"cs_none"} {
		if got := billingDeliver(t, bf.consoleFixture, "checkout", cs, false); got != http.StatusNoContent {
			t.Errorf("%s: %d, want 204", cs, got)
		}
	}
}

func TestBillingWebhookTransientIs503(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	bf.fake.Err = errors.New("timeout")
	if got := billingDeliver(t, bf.consoleFixture, "subscription", "sub_1", false); got != http.StatusServiceUnavailable {
		t.Fatalf("transient: %d, want 503", got)
	}
}

func TestStaleEventAppliesTheFreshRead(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	if got := billingDeliver(t, bf.consoleFixture, "subscription", "sub_1", false); got != http.StatusNoContent {
		t.Fatal(got)
	}
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("plan = %q", p)
	}
	bf.put(bf.personalSub("sub_1", "canceled", nil))
	// The old "updated" event, delivered again late: the fresh read wins.
	if got := billingDeliver(t, bf.consoleFixture, "subscription", "sub_1", false); got != http.StatusNoContent {
		t.Fatal(got)
	}
	if p := bf.plan(t); p != "free" {
		t.Fatalf("plan = %q, want free", p)
	}
	if b, _ := bf.st.BillingAccount(bf.acct.ID); b.State != billing.StateEnded {
		t.Errorf("billing state = %q", b.State)
	}
}

func TestWebhookPaymentEventRecords(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.seedCharge("ch_1", billingNow.Add(-time.Minute), 1200)
	if got := billingDeliver(t, bf.consoleFixture, "payment", "ch_1", false); got != http.StatusNoContent {
		t.Fatalf("payment event: %d, want 204", got)
	}
	r, ok := paymentRows(t, bf.st)["mv_ch_1"]
	if !ok || r.AccountID != bf.acct.ID {
		t.Fatalf("row = %+v, %v; want the charge on the account", r, ok)
	}
	// A charge the provider does not have: nothing to record.
	if got := billingDeliver(t, bf.consoleFixture, "payment", "ch_none", false); got != http.StatusNoContent {
		t.Fatalf("unknown charge: %d, want 204", got)
	}
}

func TestWebhookPaymentEventTransient(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.seedCharge("ch_1", billingNow.Add(-time.Minute), 1200)
	bf.fake.Lock()
	bf.fake.Err = errors.New("timeout")
	bf.fake.Unlock()
	if got := billingDeliver(t, bf.consoleFixture, "payment", "ch_1", false); got != http.StatusServiceUnavailable {
		t.Fatalf("transient: %d, want 503", got)
	}
	if rows := paymentRows(t, bf.st); len(rows) != 0 {
		t.Fatalf("rows = %v; want none", rows)
	}
}

func TestWebhookThenReconcileOneRow(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	now := billingNow
	bf.seedCharge("ch_1", now.Add(-30*time.Minute), 1200)
	if got := billingDeliver(t, bf.consoleFixture, "payment", "ch_1", false); got != http.StatusNoContent {
		t.Fatalf("payment event: %d, want 204", got)
	}
	setCursor(t, bf.st, now.Add(-2*time.Hour))
	if err := bf.srv.reconcilePayments(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if rows := paymentRows(t, bf.st); len(rows) != 1 {
		t.Fatalf("rows = %v; want one", rows)
	}
	if n := bf.chargeReads(); n != 1 {
		t.Fatalf("charge read %d times; the reconcile should skip a recorded movement", n)
	}
}
