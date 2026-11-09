package console

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

var paymentAt = time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)

// testCharge is a subscription charge on cus_1 of 1200 eur with 200 tax,
// settled 1200 eur.
func testCharge(movement, charge string) billing.Payment {
	return billing.Payment{
		Movement: movement, Source: charge, Kind: billing.PaymentSubscription, Reason: billing.ReasonRenewal,
		Customer: "cus_1", Subscription: "sub_1", PaymentIntent: "pi_" + charge, Charge: charge,
		Amount: 1200, Tax: 200, Currency: "eur",
		Settled: 1200, Fee: 40, SettledTax: 200, SettledCurrency: "eur",
		At: paymentAt, LiveMode: true,
	}
}

func recordPayment(t *testing.T, s *Store, p billing.Payment) {
	t.Helper()
	wrote, err := s.RecordPayment(p, billingNow)
	if err != nil || !wrote {
		t.Fatalf("RecordPayment(%s) = %v, %v; want true, nil", p.Movement, wrote, err)
	}
}

func paymentByMovement(t *testing.T, s *Store, movement string) paymentRow {
	t.Helper()
	rows, _, err := s.Payments(paymentFilter{Kind: "all"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Movement == movement {
			return r
		}
	}
	t.Fatalf("no row for %s", movement)
	return paymentRow{}
}

func TestRecordPaymentIdempotent(t *testing.T) {
	s, _ := planStore(t, "bab")
	p := testCharge("mv_1", "ch_1")
	if wrote, err := s.RecordPayment(p, billingNow); err != nil || !wrote {
		t.Fatalf("first = %v, %v; want true", wrote, err)
	}
	if wrote, err := s.RecordPayment(p, billingNow); err != nil || wrote {
		t.Fatalf("second = %v, %v; want false", wrote, err)
	}
	other := p
	other.Amount, other.Settled, other.Tax = 9999, 9999, 0
	if wrote, err := s.RecordPayment(other, billingNow.Add(time.Hour)); err != nil || wrote {
		t.Fatalf("other amounts = %v, %v; want false", wrote, err)
	}
	rows, total, err := s.Payments(paymentFilter{Kind: "all"})
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("rows %d total %d err %v; want one", len(rows), total, err)
	}
	got := rows[0]
	if got.Payment.Amount != 1200 || got.Settled != 1200 || got.Tax != 200 || !got.RecordedAt.Equal(billingNow) {
		t.Errorf("row changed: %+v", got)
	}
	if !got.At.Equal(p.At) || got.Customer != "cus_1" || got.Subscription != "sub_1" || got.Fee != 40 ||
		got.SettledTax != 200 || got.SettledCurrency != "eur" || !got.LiveMode || got.Source != "ch_1" ||
		got.Kind != billing.PaymentSubscription || got.Reason != billing.ReasonRenewal || got.PaymentIntent != "pi_ch_1" {
		t.Errorf("row does not round trip: %+v", got)
	}
	if ok, err := s.HasPayment("mv_1"); err != nil || !ok {
		t.Errorf("HasPayment(mv_1) = %v, %v", ok, err)
	}
	if ok, err := s.HasPayment("mv_2"); err != nil || ok {
		t.Errorf("HasPayment(mv_2) = %v, %v", ok, err)
	}
}

func TestRecordPaymentMatchesCustomer(t *testing.T) {
	s, ids := planStore(t, "bab", "shop")
	if err := s.SetBillingCustomer(ids["shop"], "cus_1", billingNow); err != nil {
		t.Fatal(err)
	}
	recordPayment(t, s, testCharge("mv_1", "ch_1"))
	if got := paymentByMovement(t, s, "mv_1"); got.AccountID != ids["shop"] {
		t.Errorf("account = %d, want shop %d", got.AccountID, ids["shop"])
	}
}

func TestRecordPaymentMatchesDomainPurchase(t *testing.T) {
	s, ids := planStore(t, "bab", "shop")
	if err := s.CreateDomainPurchase(DomainPurchase{AccountID: ids["shop"], Domain: "shop.example.com", App: "web",
		Currency: "usd", Amount: 1500, PaymentIntent: "pi_dom"}); err != nil {
		t.Fatal(err)
	}
	p := billing.Payment{
		Movement: "mv_dom", Source: "ch_dom", Kind: billing.PaymentOnceOff, Reason: billing.ReasonOther,
		Customer: "cus_other", PaymentIntent: "pi_dom", Charge: "ch_dom",
		Amount: 1800, Currency: "usd", Settled: 1700, Fee: 50, SettledCurrency: "eur", At: paymentAt,
	}
	recordPayment(t, s, p)
	got := paymentByMovement(t, s, "mv_dom")
	if got.AccountID != ids["shop"] || got.Reason != billing.ReasonDomain || got.Detail != "shop.example.com" {
		t.Errorf("got account %d reason %q detail %q; want shop, domain, shop.example.com", got.AccountID, got.Reason, got.Detail)
	}
	if got.Tax != 300 || got.SettledTax != billing.SettledShare(300, 1800, 1700) {
		t.Errorf("tax %d settled tax %d; want 300, %d", got.Tax, got.SettledTax, billing.SettledShare(300, 1800, 1700))
	}
}

func TestRecordPaymentRefundFollowsCharge(t *testing.T) {
	s, ids := planStore(t, "bab", "shop")
	if err := s.SetBillingCustomer(ids["bab"], "cus_1", billingNow); err != nil {
		t.Fatal(err)
	}
	recordPayment(t, s, testCharge("mv_1", "ch_1"))
	refund := billing.Payment{
		Movement: "mv_re", Source: "re_1", Kind: billing.PaymentRefund, Reason: billing.ReasonOther,
		Charge: "ch_1", Amount: -600, Tax: -100, Currency: "eur",
		Settled: -600, SettledTax: -100, SettledCurrency: "eur", At: paymentAt.Add(time.Hour),
	}
	recordPayment(t, s, refund)
	got := paymentByMovement(t, s, "mv_re")
	if got.AccountID != ids["bab"] || got.Subscription != "sub_1" {
		t.Errorf("refund account %d subscription %q; want bab, sub_1", got.AccountID, got.Subscription)
	}
	if got.Tax != -100 || got.SettledTax != -100 {
		t.Errorf("refund tax %d/%d changed; want -100/-100", got.Tax, got.SettledTax)
	}
}

func TestRecordPaymentDomainRefundInheritsTax(t *testing.T) {
	s, ids := planStore(t, "bab")
	if err := s.CreateDomainPurchase(DomainPurchase{AccountID: ids["bab"], Domain: "shop.example.com", App: "web",
		Currency: "eur", Amount: 10000, PaymentIntent: "pi_dom"}); err != nil {
		t.Fatal(err)
	}
	charge := billing.Payment{
		Movement: "mv_dom", Source: "ch_dom", Kind: billing.PaymentOnceOff, Reason: billing.ReasonOther,
		PaymentIntent: "pi_dom", Charge: "ch_dom",
		Amount: 12000, Currency: "eur", Settled: 13000, Fee: 400, SettledCurrency: "usd", At: paymentAt,
	}
	recordPayment(t, s, charge)
	refund := billing.Payment{
		Movement: "mv_re", Source: "re_dom", Kind: billing.PaymentRefund, Reason: billing.ReasonOther,
		Charge: "ch_dom", Amount: -12000, Currency: "eur", Settled: -13000, SettledCurrency: "usd",
		At: paymentAt.Add(time.Hour),
	}
	recordPayment(t, s, refund)
	c, r := paymentByMovement(t, s, "mv_dom"), paymentByMovement(t, s, "mv_re")
	if c.Tax != 2000 {
		t.Fatalf("charge tax %d, want derived 2000", c.Tax)
	}
	if r.Tax != -2000 {
		t.Errorf("refund tax %d, want -2000", r.Tax)
	}
	if r.AccountID != ids["bab"] {
		t.Errorf("refund account %d, want bab", r.AccountID)
	}
	if sum := (c.Settled - c.SettledTax) + (r.Settled - r.SettledTax); sum != 0 {
		t.Errorf("charge %d-%d plus refund %d-%d = %d, want 0", c.Settled, c.SettledTax, r.Settled, r.SettledTax, sum)
	}

	// A failed refund's reversal inherits the opposite share and keeps its
	// reason.
	reversal := refund
	reversal.Movement, reversal.Reason, reversal.Amount, reversal.Settled = "mv_rv", billing.ReasonReversed, 12000, 13000
	recordPayment(t, s, reversal)
	v := paymentByMovement(t, s, "mv_rv")
	if v.Tax != 2000 || v.SettledTax != -r.SettledTax || v.Reason != billing.ReasonReversed {
		t.Errorf("reversal tax %d settled tax %d reason %q; want 2000, %d, reversed", v.Tax, v.SettledTax, v.Reason, -r.SettledTax)
	}
}

// A domain charge whose payment failed after it succeeded: the failure
// row carries the charge's payment intent, so it matches the domain
// purchase, but keeps its reason and takes the charge's whole tax back.
func TestRecordPaymentDomainPaymentFailure(t *testing.T) {
	s, ids := planStore(t, "bab")
	if err := s.CreateDomainPurchase(DomainPurchase{AccountID: ids["bab"], Domain: "shop.example.com", App: "web",
		Currency: "eur", Amount: 10000, PaymentIntent: "pi_dom"}); err != nil {
		t.Fatal(err)
	}
	recordPayment(t, s, billing.Payment{
		Movement: "mv_dom", Source: "ch_dom", Kind: billing.PaymentOnceOff, Reason: billing.ReasonOther,
		PaymentIntent: "pi_dom", Charge: "ch_dom",
		Amount: 12000, Currency: "eur", Settled: 12000, Fee: 400, SettledCurrency: "eur", At: paymentAt,
	})
	recordPayment(t, s, billing.Payment{
		Movement: "mv_pf", Source: "ch_dom", Kind: billing.PaymentRefund, Reason: billing.ReasonPaymentFailed,
		PaymentIntent: "pi_dom", Charge: "ch_dom", Amount: -12000, Currency: "eur", Settled: -12000, SettledCurrency: "eur",
		At: paymentAt.Add(72 * time.Hour),
	})
	c, f := paymentByMovement(t, s, "mv_dom"), paymentByMovement(t, s, "mv_pf")
	if f.Reason != billing.ReasonPaymentFailed || f.AccountID != ids["bab"] || f.Detail != "shop.example.com" {
		t.Errorf("failure reason %q account %d detail %q; want payment_failed on bab's domain", f.Reason, f.AccountID, f.Detail)
	}
	if f.Tax != -c.Tax || f.SettledTax != -c.SettledTax {
		t.Errorf("failure tax %d/%d, want the charge's %d/%d negated", f.Tax, f.SettledTax, c.Tax, c.SettledTax)
	}
}

func TestRecordPaymentUnmatched(t *testing.T) {
	s, _ := planStore(t, "bab")
	p := testCharge("mv_1", "ch_1")
	p.Customer = "cus_nobody"
	recordPayment(t, s, p)
	if got := paymentByMovement(t, s, "mv_1"); got.AccountID != 0 {
		t.Errorf("account = %d, want 0", got.AccountID)
	}
	rows, total, err := s.Payments(paymentFilter{Kind: "unmatched"})
	if err != nil || total != 1 || len(rows) != 1 || rows[0].Movement != "mv_1" {
		t.Errorf("unmatched = %+v, %d, %v; want mv_1", rows, total, err)
	}
}

func TestRematchPayments(t *testing.T) {
	s, ids := planStore(t, "bab")
	recordPayment(t, s, testCharge("mv_1", "ch_1"))
	fee := billing.Payment{Movement: "mv_fee", Kind: billing.PaymentFee, Settled: -100, SettledCurrency: "eur", At: paymentAt}
	recordPayment(t, s, fee)
	if n, err := s.RematchPayments(); err != nil || n != 0 {
		t.Fatalf("rematch before binding = %d, %v; want 0", n, err)
	}
	if err := s.SetBillingCustomer(ids["bab"], "cus_1", billingNow); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RematchPayments(); err != nil || n != 1 {
		t.Fatalf("rematch = %d, %v; want 1", n, err)
	}
	if got := paymentByMovement(t, s, "mv_1"); got.AccountID != ids["bab"] {
		t.Errorf("account = %d, want bab", got.AccountID)
	}
	if n, err := s.RematchPayments(); err != nil || n != 0 {
		t.Errorf("second rematch = %d, %v; want 0", n, err)
	}
}

func TestPaymentsFilter(t *testing.T) {
	s, ids := planStore(t, "bab", "shop")
	if err := s.SetBillingCustomer(ids["bab"], "cus_1", billingNow); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBillingCustomer(ids["shop"], "cus_2", billingNow); err != nil {
		t.Fatal(err)
	}
	oct := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	nov := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	mk := func(mv string, kind billing.PaymentKind, customer string, at time.Time) billing.Payment {
		return billing.Payment{Movement: mv, Source: "src_" + mv, Kind: kind, Reason: billing.ReasonOther, Customer: customer,
			Amount: 100, Currency: "eur", Settled: 100, SettledCurrency: "eur", At: at}
	}
	for _, p := range []billing.Payment{
		mk("mv_sep", billing.PaymentSubscription, "cus_1", oct.Add(-time.Hour)), // September
		mk("mv_a", billing.PaymentSubscription, "cus_1", oct),                   // first second of October
		mk("mv_b", billing.PaymentOnceOff, "cus_2", oct.Add(48*time.Hour)),      //
		mk("mv_c", billing.PaymentRefund, "cus_1", oct.Add(72*time.Hour)),       //
		mk("mv_d", billing.PaymentFee, "", oct.Add(96*time.Hour)),               // a fee: no account
		mk("mv_e", billing.PaymentOnceOff, "cus_nobody", oct.Add(96*time.Hour)), // same instant as the fee
		mk("mv_f", billing.PaymentSubscription, "cus_2", nov.Add(-time.Second)), // last second of October
		mk("mv_nov", billing.PaymentSubscription, "cus_2", nov),                 // November
	} {
		recordPayment(t, s, p)
	}
	movements := func(rows []paymentRow) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Movement)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		f    paymentFilter
		want []string
		n    int
	}{
		{"october", paymentFilter{From: oct, To: nov}, []string{"mv_f", "mv_e", "mv_c", "mv_b", "mv_a"}, 5},
		{"october all", paymentFilter{From: oct, To: nov, Kind: "all"}, []string{"mv_f", "mv_e", "mv_d", "mv_c", "mv_b", "mv_a"}, 6},
		{"every row", paymentFilter{Kind: "all"}, []string{"mv_nov", "mv_f", "mv_e", "mv_d", "mv_c", "mv_b", "mv_a", "mv_sep"}, 8},
		{"open start", paymentFilter{To: oct}, []string{"mv_sep"}, 1},
		{"open end", paymentFilter{From: nov}, []string{"mv_nov"}, 1},
		{"subscription", paymentFilter{From: oct, To: nov, Kind: "subscription"}, []string{"mv_f", "mv_a"}, 2},
		{"once off", paymentFilter{Kind: "once_off"}, []string{"mv_e", "mv_b"}, 2},
		{"refund", paymentFilter{Kind: "refund"}, []string{"mv_c"}, 1},
		{"fee", paymentFilter{Kind: "fee"}, []string{"mv_d"}, 1},
		{"unmatched", paymentFilter{Kind: "unmatched"}, []string{"mv_e"}, 1},
		{"account", paymentFilter{AccountID: ids["shop"]}, []string{"mv_nov", "mv_f", "mv_b"}, 3},
		{"page", paymentFilter{Kind: "all", Offset: 2, Limit: 3}, []string{"mv_e", "mv_d", "mv_c"}, 8},
		{"past the end", paymentFilter{Offset: 10, Limit: 3}, nil, 7},
	} {
		rows, n, err := s.Payments(tc.f)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := movements(rows); n != tc.n || !equalStrings(got, tc.want) {
			t.Errorf("%s: %v (count %d); want %v (count %d)", tc.name, got, n, tc.want, tc.n)
		}
	}
	if _, _, err := s.Payments(paymentFilter{Kind: "bogus"}); err == nil {
		t.Error("an unknown kind was accepted")
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestPaymentCursorRoundTrip(t *testing.T) {
	// A reconcile recorded before any cursor leaves the cursor unset.
	early, _ := planStore(t, "bab")
	if err := early.SetPaymentsReconciled(billingNow); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := early.PaymentCursor(); err != nil || ok {
		t.Fatalf("cursor after a reconcile alone ok=%v err=%v; want none", ok, err)
	}

	s, _ := planStore(t, "bab")
	if _, ok, err := s.PaymentCursor(); err != nil || ok {
		t.Fatalf("fresh cursor ok=%v err=%v; want none", ok, err)
	}
	if at, err := s.PaymentsReconciledAt(); err != nil || !at.IsZero() {
		t.Fatalf("fresh reconciled = %v, %v; want zero", at, err)
	}
	through := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	if err := s.SetPaymentCursor(through); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.PaymentCursor(); err != nil || !ok || !got.Equal(through) {
		t.Fatalf("cursor = %v, %v, %v; want %v", got, ok, err, through)
	}
	if err := s.SetPaymentCursor(through.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.PaymentCursor(); !got.Equal(through.Add(time.Hour)) {
		t.Fatalf("cursor after move = %v", got)
	}
	if at, err := s.PaymentsReconciledAt(); err != nil || !at.IsZero() {
		t.Fatalf("reconciled after a cursor write = %v, %v; want zero", at, err)
	}
	done := through.Add(2 * time.Hour)
	if err := s.SetPaymentsReconciled(done); err != nil {
		t.Fatal(err)
	}
	if at, err := s.PaymentsReconciledAt(); err != nil || !at.Equal(done) {
		t.Fatalf("reconciled = %v, %v; want %v", at, err, done)
	}
	if got, ok, _ := s.PaymentCursor(); !ok || !got.Equal(through.Add(time.Hour)) {
		t.Errorf("cursor after reconcile = %v, %v", got, ok)
	}
}

func TestPaymentsSurviveAccountReap(t *testing.T) {
	s, ids := planStore(t, "bab")
	if err := s.SetBillingCustomer(ids["bab"], "cus_1", billingNow); err != nil {
		t.Fatal(err)
	}
	recordPayment(t, s, testCharge("mv_1", "ch_1"))
	if err := s.ReapAccount(ids["bab"], billingNow); err != nil {
		t.Fatal(err)
	}
	rows, n, err := s.Payments(paymentFilter{AccountID: ids["bab"]})
	if err != nil || n != 1 || len(rows) != 1 || rows[0].AccountID != ids["bab"] {
		t.Errorf("after reap: %+v, %d, %v; want the row kept", rows, n, err)
	}
}

// A partial refund of a domain charge, and its reversal, carry the charge's
// payment intent: both match the purchase, but neither takes tax from the
// purchase price; each takes the charge's share, so they cancel.
func TestRecordPaymentDomainPartialRefundAndReversal(t *testing.T) {
	s, ids := planStore(t, "bab")
	if err := s.CreateDomainPurchase(DomainPurchase{AccountID: ids["bab"], Domain: "shop.example.com", App: "web",
		Currency: "eur", Amount: 10000, PaymentIntent: "pi_dom"}); err != nil {
		t.Fatal(err)
	}
	recordPayment(t, s, billing.Payment{
		Movement: "mv_dom", Source: "ch_dom", Kind: billing.PaymentOnceOff, Reason: billing.ReasonOther,
		PaymentIntent: "pi_dom", Charge: "ch_dom",
		Amount: 12000, Currency: "eur", Settled: 13000, Fee: 400, SettledCurrency: "usd", At: paymentAt,
	})
	debit := billing.Payment{
		Movement: "mv_re", Source: "re_dom", Kind: billing.PaymentRefund, Reason: billing.ReasonOther,
		PaymentIntent: "pi_dom", Charge: "ch_dom", Amount: -11000, Currency: "eur",
		Settled: -11917, SettledCurrency: "usd", At: paymentAt.Add(time.Hour),
	}
	recordPayment(t, s, debit)
	reversal := debit
	reversal.Movement, reversal.Reason, reversal.Amount, reversal.Settled = "mv_rv", billing.ReasonReversed, 11000, 11917
	reversal.At = paymentAt.Add(2 * time.Hour)
	recordPayment(t, s, reversal)

	c, d, v := paymentByMovement(t, s, "mv_dom"), paymentByMovement(t, s, "mv_re"), paymentByMovement(t, s, "mv_rv")
	if c.Tax != 2000 || c.Reason != billing.ReasonDomain {
		t.Fatalf("charge tax %d reason %q; want 2000, domain", c.Tax, c.Reason)
	}
	wantTax := billing.SettledShare(2000, 12000, -11000) // -1833
	if d.Tax != wantTax || v.Tax != -wantTax {
		t.Errorf("debit tax %d reversal tax %d; want %d, %d (the charge's share)", d.Tax, v.Tax, wantTax, -wantTax)
	}
	if d.SettledTax != billing.SettledShare(wantTax, -11000, -11917) || v.SettledTax != -d.SettledTax {
		t.Errorf("debit settled tax %d reversal %d; want %d and its negation", d.SettledTax, v.SettledTax,
			billing.SettledShare(wantTax, -11000, -11917))
	}
	if d.Reason != billing.ReasonDomain || v.Reason != billing.ReasonReversed {
		t.Errorf("debit reason %q reversal reason %q; want domain, reversed", d.Reason, v.Reason)
	}
	if d.AccountID != ids["bab"] || v.AccountID != ids["bab"] || d.Detail != "shop.example.com" || v.Detail != "shop.example.com" {
		t.Errorf("debit %d %q reversal %d %q; want bab, shop.example.com", d.AccountID, d.Detail, v.AccountID, v.Detail)
	}
	if net := (d.Settled - d.SettledTax) + (v.Settled - v.SettledTax); net != 0 {
		t.Errorf("debit plus reversal before tax = %d, want 0", net)
	}
	if sum, want := (c.Settled-c.SettledTax)+(d.Settled-d.SettledTax)+(v.Settled-v.SettledTax), c.Settled-c.SettledTax; sum != want {
		t.Errorf("charge+debit+reversal before tax = %d, want the charge's %d", sum, want)
	}
}

// Rule 3 takes an unmatched charge's subscription even though there is no
// account to take.
func TestRecordPaymentRefundTakesUnmatchedChargeSubscription(t *testing.T) {
	s, _ := planStore(t, "bab")
	c := testCharge("mv_1", "ch_1")
	c.Customer, c.Subscription = "cus_nobody", "sub_9"
	recordPayment(t, s, c)
	recordPayment(t, s, billing.Payment{
		Movement: "mv_re", Source: "re_1", Kind: billing.PaymentRefund, Reason: billing.ReasonOther,
		Charge: "ch_1", Amount: -600, Tax: -100, Currency: "eur",
		Settled: -600, SettledTax: -100, SettledCurrency: "eur", At: paymentAt.Add(time.Hour),
	})
	if got := paymentByMovement(t, s, "mv_re"); got.AccountID != 0 || got.Subscription != "sub_9" {
		t.Errorf("refund account %d subscription %q; want 0, sub_9", got.AccountID, got.Subscription)
	}
}

// A rematch keeps a subscription rule 3 learns from an unmatched charge
// recorded after the refund, though the refund stays unmatched; it does
// not count as a row that gained an account.
func TestRematchPaymentsKeepsLearnedSubscription(t *testing.T) {
	s, _ := planStore(t, "bab")
	recordPayment(t, s, billing.Payment{
		Movement: "mv_re", Source: "re_1", Kind: billing.PaymentRefund, Reason: billing.ReasonOther,
		Charge: "ch_1", Amount: -600, Tax: -100, Currency: "eur",
		Settled: -600, SettledTax: -100, SettledCurrency: "eur", At: paymentAt.Add(time.Hour),
	})
	c := testCharge("mv_1", "ch_1")
	c.Customer, c.Subscription = "cus_nobody", "sub_9"
	recordPayment(t, s, c)
	if got := paymentByMovement(t, s, "mv_re"); got.Subscription != "" {
		t.Fatalf("refund subscription %q before the rematch, want none", got.Subscription)
	}
	if n, err := s.RematchPayments(); err != nil || n != 0 {
		t.Fatalf("rematch = %d, %v; want 0 (no row gained an account)", n, err)
	}
	if got := paymentByMovement(t, s, "mv_re"); got.AccountID != 0 || got.Subscription != "sub_9" {
		t.Errorf("refund account %d subscription %q; want 0, sub_9", got.AccountID, got.Subscription)
	}
}
