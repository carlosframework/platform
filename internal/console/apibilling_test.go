package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/fxrate"
)

func billingProblemsURL(fx *consoleFixture) string { return fx.ts.URL + "/api/cli/billing/problems" }

func billingCloseURL(fx *consoleFixture, id int64) string {
	return fx.ts.URL + "/api/cli/billing/problems/" + strconv.FormatInt(id, 10) + "/close"
}

func TestBillingProblemsDoorIsOperatorOnly(t *testing.T) {
	bf := newBillingFixture(t)
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_1", problemUnrecognised, "price x is not in the price map", billingNow); err != nil {
		t.Fatal(err)
	}
	owner := "owner" + bf.acct.Sqid + "@example.com"
	member := cliToken(t, bf.consoleFixture, owner, "code-billing-owner")
	if status, body := getRaw(t, billingProblemsURL(bf.consoleFixture), member); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("member: %d %q, want the stdlib 404", status, body)
	}
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-op")
	status, body := getRaw(t, billingProblemsURL(bf.consoleFixture), op)
	if status != http.StatusOK {
		t.Fatalf("operator: %d %s", status, body)
	}
	var got []billingProblemReply
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	if len(got) != 1 || got[0].Account != bf.acct.Sqid || got[0].Reason != problemUnrecognised || got[0].Subscription != "sub_1" || got[0].ClosedAt != nil {
		t.Fatalf("problems = %+v", got)
	}

	off := newConsoleFixture(t)
	opOff := planOperatorToken(t, off, "ops@keymail.dev", "code-billing-off")
	if status, out := getJSON(t, billingProblemsURL(off), opOff); status != http.StatusConflict || out["error"] != billingCopyOff {
		t.Fatalf("billing off: %d %v, want 409 %q", status, out, billingCopyOff)
	}
}

func TestCloseRefusedWhileLive(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_1", problemSecondSubscription, "", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ := bf.st.BillingProblems(false)
	id := open[0].ID
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-close")
	note := map[string]any{"note": "refunded and cancelled in the dashboard"}
	if status, out := postJSON(t, billingCloseURL(bf.consoleFixture, id), note, op); status != http.StatusConflict || out["error"] != billingCopyStillLive {
		t.Fatalf("live: %d %v", status, out)
	}
	bf.put(bf.personalSub("sub_1", "canceled", nil))
	status, out := postJSON(t, billingCloseURL(bf.consoleFixture, id), note, op)
	if status != http.StatusOK || out["closed_by"] != "ops@keymail.dev" || out["note"] != note["note"] || out["closed_at"] == nil {
		t.Fatalf("ended: %d %v", status, out)
	}
	if status, _ := postJSON(t, billingCloseURL(bf.consoleFixture, id), note, op); status != http.StatusConflict {
		t.Fatalf("closed twice: %d, want 409", status)
	}
	if status, _ := postRaw(t, billingCloseURL(bf.consoleFixture, 99999), note, op); status != http.StatusNotFound {
		t.Fatalf("unknown: %d, want 404", status)
	}
	// A subscription the provider does not know any more can be closed.
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_gone", problemUnrecognised, "", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ = bf.st.BillingProblems(false)
	if status, out := postJSON(t, billingCloseURL(bf.consoleFixture, open[0].ID), note, op); status != http.StatusOK {
		t.Fatalf("not found at the provider: %d %v", status, out)
	}
	// A transient provider error is 503 and closes nothing.
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_1", problemUnrecognised, "", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ = bf.st.BillingProblems(false)
	bf.fake.Err = http.ErrHandlerTimeout
	if status, _ := postJSON(t, billingCloseURL(bf.consoleFixture, open[0].ID), note, op); status != http.StatusServiceUnavailable {
		t.Fatalf("transient: %d, want 503", status)
	}
	if p, _ := bf.st.BillingProblem(open[0].ID); !p.ClosedAt.IsZero() {
		t.Fatal("closed on a transient error")
	}
}

func TestCloseNeedsANote(t *testing.T) {
	bf := newBillingFixture(t)
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_1", problemUnrecognised, "", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ := bf.st.BillingProblems(false)
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-note")
	for _, note := range []string{"", "   "} {
		if status, _ := postJSON(t, billingCloseURL(bf.consoleFixture, open[0].ID), map[string]any{"note": note}, op); status != http.StatusBadRequest {
			t.Errorf("note %q: %d, want 400", note, status)
		}
	}
}

// Call 2: unpaid has lost paid limits (Call 12) but Stripe can still collect
// on it, so its problem cannot be closed until it is cancelled there.
func TestCloseRefusedWhileUnpaid(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_1", "unpaid", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	if p := bf.plan(t); p != "free" {
		t.Fatalf("unpaid kept paid limits: plan %q", p)
	}
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_1", problemUnrecognised, "", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ := bf.st.BillingProblems(false)
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-unpaid")
	if status, out := postJSON(t, billingCloseURL(bf.consoleFixture, open[0].ID), map[string]any{"note": "x"}, op); status != http.StatusConflict || out["error"] != billingCopyStillLive {
		t.Fatalf("unpaid: %d %v, want 409", status, out)
	}
}

// TestPaymentsFigureGateInvariant: the payments door's list is a figure
// declaring the payment record, and only that.
func TestPaymentsFigureGateInvariant(t *testing.T) {
	good := goodMoneyInputs(time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC))
	checkGateInvariant(t, good, func(in moneyInputs) []moneyFigure {
		return []moneyFigure{paymentsFigure(in)}
	})
	if f := paymentsFigure(good); f.Name != "payments" || f.Use.Inputs != inPayments {
		t.Fatalf("payments figure %+v; want it to declare inPayments only", f)
	}
}

// TestRevenueFiguresGateInvariant: every figure of the revenue door goes
// through the money gate with the inputs it declares, over a usd and an
// eur paying account.
func TestRevenueFiguresGateInvariant(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	good := goodMoneyInputs(now)
	facts := []billingFact{payingFact(2, "eur", 2400), payingFact(3, "usd", 2800)}
	checkGateInvariant(t, good, func(in moneyInputs) []moneyFigure {
		rev := billingRevenue{arrTotals: arrOf(facts, OpsAccountID, in.Rates), Groups: map[billingGroup]int{groupPaying: 2},
			Accounts: 2, Inputs: in}
		figs, _ := revenueFigures(rev, in)
		return figs
	})
	figs, reply := revenueFigures(billingRevenue{arrTotals: arrOf(facts, OpsAccountID, good.Rates),
		Groups: map[billingGroup]int{groupPaying: 2}, Accounts: 2, Inputs: good}, good)
	var names []string
	for _, f := range figs {
		names = append(names, f.Name)
	}
	if want := []string{"arr", "mrr", "paying", "attention", "groups", "accounts"}; !slices.Equal(names, want) {
		t.Fatalf("figures %v, want %v", names, want)
	}
	if !slices.Equal(figs[0].Use.Currencies, []string{"eur", "usd"}) {
		t.Fatalf("arr converts %v, want eur and usd", figs[0].Use.Currencies)
	}
	if reply.ARR.EUR == nil || *reply.ARR.EUR != 4900 || reply.MRR.EUR == nil || *reply.MRR.EUR != 408 {
		t.Fatalf("reply = %+v; want arr 4900 and mrr 408 (4900 / 12, rounded)", reply)
	}
}

// revenueWorld puts acct on a paying eur subscription read at now, its
// first payment recorded, the payments reconciled at now and a rate day
// stored at now.
func revenueWorld(t *testing.T, st *Store, acct *Account, customer, sub string, annual int64, now time.Time) {
	t.Helper()
	if err := st.SetBillingCustomer(acct.ID, customer, now); err != nil {
		t.Fatal(err)
	}
	b, err := st.BillingAccount(acct.ID)
	if err != nil || b == nil {
		t.Fatalf("billing row %d: %+v, %v", acct.ID, b, err)
	}
	b.Subscription, b.ProviderStatus, b.State, b.Currency = sub, "active", billing.StatePaid, "eur"
	b.Billable, b.Live, b.Annual, b.FactsReadAt = true, true, annual, now
	if err := st.PutBillingState(*b); err != nil {
		t.Fatal(err)
	}
	p := testCharge("mv_"+sub, "ch_"+sub)
	p.Customer, p.Subscription, p.At = customer, sub, now.Add(-time.Hour)
	recordPayment(t, st, p)
	if err := st.SetPaymentsReconciled(now); err != nil {
		t.Fatal(err)
	}
	if err := st.PutEURRates(fxrate.Rates{Day: "2026-11-06", PerEUR: map[string]float64{"usd": 1.12}}, now); err != nil {
		t.Fatal(err)
	}
}

func billingRevenueURL(fx *consoleFixture) string { return fx.ts.URL + "/api/cli/billing/revenue" }

func TestAPIBillingRevenue(t *testing.T) {
	bf := newBillingFixture(t)
	now := time.Now()
	revenueWorld(t, bf.st, bf.acct, "cus_1", "sub_1", 2400, now)
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-revenue")
	status, body := getRaw(t, billingRevenueURL(bf.consoleFixture), op)
	if status != http.StatusOK {
		t.Fatalf("operator: %d %s", status, body)
	}
	facts, err := bf.st.BillingFacts()
	if err != nil {
		t.Fatal(err)
	}
	free := 0
	for _, f := range facts {
		if billingGroupOf(f, bf.st.planExemptID) == groupFree {
			free++
		}
	}
	ours := len(facts) - 1 - free
	want := fmt.Sprintf(`{"arr":{"available":true,"by_currency":{"eur":2400},"eur":2400,"rate_day":"2026-11-06"},`+
		`"mrr":{"available":true,"eur":200},"paying":{"available":true,"count":1},"attention":{"available":true,"count":0},`+
		`"groups":{"available":true,"counts":{"free":%d,"house":0,"ours":%d,"paying":1,"sponsored":0}},"accounts":%d,"test_mode":%t}`,
		free, ours, len(facts), !bf.srv.billing.cfg.LiveMode)
	if strings.TrimSpace(body) != want {
		t.Fatalf("revenue:\n%s\nwant\n%s", strings.TrimSpace(body), want)
	}

	// A second paying account whose yearly amount is unknown: ARR and MRR
	// are refused, the counts still shown.
	second := planAccount(t, bf.consoleFixture, 502)
	revenueWorld(t, bf.st, second, "cus_2", "sub_2", -1, now)
	status, body = getRaw(t, billingRevenueURL(bf.consoleFixture), op)
	if status != http.StatusOK {
		t.Fatalf("unknown amount: %d %s", status, body)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"arr", "mrr"} {
		if string(got[k]) != `{"available":false,"why":"amounts"}` {
			t.Errorf("%s = %s, want refused for amounts with no number", k, got[k])
		}
	}
	if string(got["paying"]) != `{"available":true,"count":2}` {
		t.Errorf("paying = %s, want shown", got["paying"])
	}

	member := cliToken(t, bf.consoleFixture, "owner"+bf.acct.Sqid+"@example.com", "code-billing-revenue-owner")
	if status, body := getRaw(t, billingRevenueURL(bf.consoleFixture), member); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("member: %d %q, want the stdlib 404", status, body)
	}
	off := newConsoleFixture(t)
	opOff := planOperatorToken(t, off, "ops@keymail.dev", "code-billing-revenue-off")
	if status, out := getJSON(t, billingRevenueURL(off), opOff); status != http.StatusConflict || out["error"] != billingCopyOff {
		t.Fatalf("billing off: %d %v, want 409 %q", status, out, billingCopyOff)
	}
}

func TestAPIBillingPayments(t *testing.T) {
	bf := newBillingFixture(t)
	oct := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	nov := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	mk := func(mv string, kind billing.PaymentKind, customer string, at time.Time) billing.Payment {
		return billing.Payment{Movement: mv, Source: "src_" + mv, Kind: kind, Reason: billing.ReasonOther, Customer: customer,
			Amount: 1200, Tax: 200, Currency: "eur", Settled: 1200, Fee: 40, SettledCurrency: "eur", At: at}
	}
	for _, p := range []billing.Payment{
		mk("mv_sep", billing.PaymentSubscription, "cus_1", oct.Add(-time.Hour)),
		mk("mv_a", billing.PaymentSubscription, "cus_1", oct.Add(time.Hour)),
		mk("mv_b", billing.PaymentOnceOff, "cus_nobody", oct.Add(48*time.Hour)),
		billing.FeePayment(billing.Movement{ID: "mv_c", Kind: billing.MovementFee, Amount: -45, Currency: "eur", At: oct.Add(72 * time.Hour)}, false),
		mk("mv_nov", billing.PaymentRefund, "cus_1", nov),
	} {
		recordPayment(t, bf.st, p)
	}
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-payments")

	// Before the payment record has caught up, the door lists nothing and
	// says why, whatever is recorded; and says test mode.
	if status, body := getRaw(t, bf.ts.URL+"/api/cli/billing/payments", op); status != http.StatusOK ||
		body != `{"available":false,"why":"payments","test_mode":true}`+"\n" {
		t.Fatalf("never reconciled: %d %q; want refused for payments, no list", status, body)
	}
	if err := bf.st.SetPaymentsReconciled(time.Now().Add(-3 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if status, body := getRaw(t, bf.ts.URL+"/api/cli/billing/payments?kind=fee", op); status != http.StatusOK ||
		body != `{"available":false,"why":"payments","test_mode":true}`+"\n" {
		t.Fatalf("reconciled 3 h ago: %d %q; want refused for payments", status, body)
	}
	if err := bf.st.SetPaymentsReconciled(time.Now()); err != nil {
		t.Fatal(err)
	}
	list := func(query string) []billingPaymentReply {
		t.Helper()
		status, body := getRaw(t, bf.ts.URL+"/api/cli/billing/payments"+query, op)
		if status != http.StatusOK {
			t.Fatalf("%s: %d %s", query, status, body)
		}
		var out billingPaymentsReply
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatalf("%s: decode %q: %v", query, body, err)
		}
		if !out.Available || out.Why != "" || !out.TestMode || out.Payments == nil {
			t.Fatalf("%s: %q; want available, test mode, a list", query, body)
		}
		return out.Payments
	}
	movements := func(rows []billingPaymentReply) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Movement)
		}
		return out
	}
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"", []string{"mv_nov", "mv_b", "mv_a", "mv_sep"}},
		{"?month=2026-10", []string{"mv_b", "mv_a"}},
		{"?month=2026-10&kind=fee", []string{"mv_c"}},
		{"?kind=once_off", []string{"mv_b"}},
		{"?kind=refund", []string{"mv_nov"}},
		{"?kind=subscription&month=2026-09", []string{"mv_sep"}},
		{"?kind=unmatched", []string{"mv_b"}},
	} {
		if got := movements(list(c.query)); !slices.Equal(got, c.want) {
			t.Errorf("%q: %v, want %v", c.query, got, c.want)
		}
	}
	rows := list("?month=2026-10")
	wantA := billingPaymentReply{Movement: "mv_a", Source: "src_mv_a", At: oct.Add(time.Hour), Account: bf.acct.Sqid,
		Kind: "subscription", Reason: billing.ReasonOther, Amount: 1200, Tax: 200, Currency: "eur", Settled: 1200,
		Fee: 40, SettledCurrency: "eur"}
	if rows[1] != wantA {
		t.Errorf("mv_a = %+v\nwant %+v", rows[1], wantA)
	}
	if rows[0].Account != "" {
		t.Errorf("unmatched account = %q, want empty", rows[0].Account)
	}
	// A fee row as the reconcile writes it carries its currency and reason.
	wantFee := billingPaymentReply{Movement: "mv_c", At: oct.Add(72 * time.Hour), Kind: "fee", Reason: billing.ReasonOther,
		Amount: -45, Currency: "eur", Settled: -45, SettledCurrency: "eur"}
	if fees := list("?kind=fee"); len(fees) != 1 || fees[0] != wantFee {
		t.Errorf("fee rows = %+v\nwant %+v", fees, wantFee)
	}
	for _, c := range []struct{ query, want string }{
		{"?month=2026-13", billingCopyMonth},
		{"?month=2026-1", billingCopyMonth},
		{"?month=october", billingCopyMonth},
		{"?kind=x", billingCopyKind},
		{"?kind=all", billingCopyKind},
		{"?kind=once-off", billingCopyKind},
	} {
		if status, out := getJSON(t, bf.ts.URL+"/api/cli/billing/payments"+c.query, op); status != http.StatusBadRequest || out["error"] != c.want {
			t.Errorf("%q: %d %v, want 400 %q", c.query, status, out, c.want)
		}
	}

	member := cliToken(t, bf.consoleFixture, "owner"+bf.acct.Sqid+"@example.com", "code-billing-payments-owner")
	if status, body := getRaw(t, bf.ts.URL+"/api/cli/billing/payments", member); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("member: %d %q, want the stdlib 404", status, body)
	}
	off := newConsoleFixture(t)
	opOff := planOperatorToken(t, off, "ops@keymail.dev", "code-billing-payments-off")
	if status, out := getJSON(t, off.ts.URL+"/api/cli/billing/payments", opOff); status != http.StatusConflict || out["error"] != billingCopyOff {
		t.Fatalf("billing off: %d %v, want 409 %q", status, out, billingCopyOff)
	}
}
