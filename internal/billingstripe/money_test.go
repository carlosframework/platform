package billingstripe

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

var moneyT0 = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func txnJSON(id, typ string, amount, fee int64, currency string, at time.Time, source string) string {
	return fmt.Sprintf(`{"id":%q,"object":"balance_transaction","type":%q,"amount":%d,"fee":%d,"net":%d,"currency":%q,"created":%d,"source":%s}`,
		id, typ, amount, fee, amount-fee, currency, at.Unix(), source)
}

func TestMoneyMovementsMapsTypes(t *testing.T) {
	refund := `{"id":"re_1","object":"refund","amount":2904,"charge":"ch_2","currency":"eur","status":"succeeded"}`
	failed := `{"id":"re_2","object":"refund","amount":1000,"charge":"ch_1","currency":"eur","status":"failed"}`
	// Stripe lists newest first.
	page := []string{
		// A delayed payment method failing after the charge succeeded:
		// Stripe's source is the charge itself (documented shape), or an
		// object naming it.
		txnJSON("txn_9", "payment_failure_refund", -2000, 0, "eur", moneyT0.Add(9*time.Hour), `{"id":"pyr_9","object":"payment_refund","charge":"py_9"}`),
		txnJSON("txn_8", "payment_failure_refund", -2904, 0, "eur", moneyT0.Add(8*time.Hour), `{"id":"py_2","object":"charge","status":"failed"}`),
		txnJSON("txn_7", "stripe_fx_fee", -12, 0, "eur", moneyT0.Add(7*time.Hour), `null`),
		txnJSON("txn_6", "payout", -5000, 0, "eur", moneyT0.Add(6*time.Hour), `"po_1"`),
		txnJSON("txn_5", "stripe_fee", -45, 0, "eur", moneyT0.Add(5*time.Hour), `null`),
		txnJSON("txn_4", "refund_failure", 1000, 0, "eur", moneyT0.Add(4*time.Hour), failed),
		txnJSON("txn_3", "refund", -2904, 0, "eur", moneyT0.Add(3*time.Hour), refund),
		txnJSON("txn_2", "payment", 2904, 60, "eur", moneyT0.Add(2*time.Hour), `{"id":"py_2","object":"charge"}`),
		txnJSON("txn_1", "charge", 2610, 106, "eur", moneyT0.Add(1*time.Hour), `{"id":"ch_1","object":"charge"}`),
	}
	var got url.Values
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, path = r.URL.Query(), r.URL.Path
		if r.Method != http.MethodGet {
			t.Errorf("method %s", r.Method)
		}
		fmt.Fprintf(w, `{"object":"list","data":[%s],"has_more":false}`, strings.Join(page, ","))
	}))
	defer srv.Close()
	from, to := moneyT0, moneyT0.Add(24*time.Hour)
	ms, err := prepProvider(t, srv.URL, nil).MoneyMovements(context.Background(), from, to)
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/balance_transactions" || got.Get("created[gte]") != fmt.Sprint(from.Unix()) ||
		got.Get("created[lt]") != fmt.Sprint(to.Unix()) || !slices.Equal(got["expand[]"], []string{"data.source"}) {
		t.Errorf("request %s %v", path, got)
	}
	want := []billing.Movement{
		{ID: "txn_1", Kind: billing.MovementCharge, Type: "charge", Source: "ch_1", Charge: "ch_1", Amount: 2610, Fee: 106, Currency: "eur", At: moneyT0.Add(1 * time.Hour)},
		{ID: "txn_2", Kind: billing.MovementCharge, Type: "payment", Source: "py_2", Charge: "py_2", Amount: 2904, Fee: 60, Currency: "eur", At: moneyT0.Add(2 * time.Hour)},
		{ID: "txn_3", Kind: billing.MovementRefund, Type: "refund", Source: "re_1", Charge: "ch_2", Amount: -2904, Currency: "eur", At: moneyT0.Add(3 * time.Hour)},
		{ID: "txn_4", Kind: billing.MovementRefundFailure, Type: "refund_failure", Source: "re_2", Charge: "ch_1", Amount: 1000, Currency: "eur", At: moneyT0.Add(4 * time.Hour)},
		{ID: "txn_5", Kind: billing.MovementFee, Type: "stripe_fee", Amount: -45, Currency: "eur", At: moneyT0.Add(5 * time.Hour)},
		{ID: "txn_6", Kind: billing.MovementOther, Type: "payout", Source: "po_1", Amount: -5000, Currency: "eur", At: moneyT0.Add(6 * time.Hour)},
		{ID: "txn_7", Kind: billing.MovementFee, Type: "stripe_fx_fee", Amount: -12, Currency: "eur", At: moneyT0.Add(7 * time.Hour)},
		{ID: "txn_8", Kind: billing.MovementPaymentFailure, Type: "payment_failure_refund", Source: "py_2", Charge: "py_2", Amount: -2904, Currency: "eur", At: moneyT0.Add(8 * time.Hour)},
		{ID: "txn_9", Kind: billing.MovementPaymentFailure, Type: "payment_failure_refund", Source: "pyr_9", Charge: "py_9", Amount: -2000, Currency: "eur", At: moneyT0.Add(9 * time.Hour)},
	}
	if len(ms) != len(want) {
		t.Fatalf("got %d movements: %+v", len(ms), ms)
	}
	for i := range want {
		if ms[i] != want[i] {
			t.Errorf("movement %d:\n got %+v\nwant %+v", i, ms[i], want[i])
		}
	}
}

// The window is [from, to) to the nanosecond, though Stripe's times are
// whole seconds: a fractional bound rounds up, so a movement at from's
// second is out when from is past it, and one at to's second is in when to
// is past it. Movements in the same second come back by id.
func TestMoneyMovementsWindowAndTies(t *testing.T) {
	var got url.Values
	page := []string{
		txnJSON("txn_b", "charge", 2, 0, "eur", moneyT0.Add(time.Hour), `"ch_b"`),
		txnJSON("txn_c", "charge", 3, 0, "eur", moneyT0.Add(time.Hour), `"ch_c"`),
		txnJSON("txn_a", "charge", 1, 0, "eur", moneyT0.Add(time.Hour), `"ch_a"`),
		txnJSON("txn_0", "charge", 9, 0, "eur", moneyT0.Add(time.Minute), `"ch_0"`),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		fmt.Fprintf(w, `{"data":[%s],"has_more":false}`, strings.Join(page, ","))
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	for _, tc := range []struct {
		name     string
		from, to time.Time
		gte, lt  int64
	}{
		{"whole seconds", moneyT0, moneyT0.Add(2 * time.Hour), moneyT0.Unix(), moneyT0.Add(2 * time.Hour).Unix()},
		{"fractional from rounds up", moneyT0.Add(500 * time.Millisecond), moneyT0.Add(2 * time.Hour), moneyT0.Unix() + 1, moneyT0.Add(2 * time.Hour).Unix()},
		{"fractional to rounds up", moneyT0, moneyT0.Add(2*time.Hour + time.Nanosecond), moneyT0.Unix(), moneyT0.Add(2*time.Hour).Unix() + 1},
		{"before the epoch second", moneyT0.Add(-time.Nanosecond), moneyT0.Add(-time.Nanosecond), moneyT0.Unix(), moneyT0.Unix()},
	} {
		ms, err := p.MoneyMovements(context.Background(), tc.from, tc.to)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Get("created[gte]") != fmt.Sprint(tc.gte) || got.Get("created[lt]") != fmt.Sprint(tc.lt) {
			t.Errorf("%s: created[gte]=%s created[lt]=%s, want %d %d", tc.name, got.Get("created[gte]"), got.Get("created[lt]"), tc.gte, tc.lt)
		}
		var ids []string
		for _, m := range ms {
			ids = append(ids, m.ID)
		}
		if !slices.Equal(ids, []string{"txn_0", "txn_a", "txn_b", "txn_c"}) {
			t.Errorf("%s: order %v", tc.name, ids)
		}
	}
	// A second boundary, checked against unixCeil directly: a time exactly
	// on a second is that second; any fraction past it is the next.
	for _, tc := range []struct {
		at   time.Time
		want int64
	}{
		{moneyT0, moneyT0.Unix()},
		{moneyT0.Add(time.Nanosecond), moneyT0.Unix() + 1},
		{moneyT0.Add(999_999_999), moneyT0.Unix() + 1},
		{time.Unix(-1, 500_000_000), 0},
	} {
		if got := unixCeil(tc.at); got != tc.want {
			t.Errorf("unixCeil(%v) = %d, want %d", tc.at, got, tc.want)
		}
	}
}

func TestMoneyMovementKinds(t *testing.T) {
	for typ, want := range map[string]billing.MovementKind{
		"charge": billing.MovementCharge, "payment": billing.MovementCharge,
		"refund": billing.MovementRefund, "payment_refund": billing.MovementRefund,
		"refund_failure": billing.MovementRefundFailure, "payment_failure_refund": billing.MovementPaymentFailure,
		"stripe_fee": billing.MovementFee, "tax_fee": billing.MovementFee, "stripe_fx_fee": billing.MovementFee,
		"payout": billing.MovementOther, "adjustment": billing.MovementOther, "": billing.MovementOther,
	} {
		if got := movementKindOf(typ); got != want {
			t.Errorf("%q: %s, want %s", typ, got, want)
		}
	}
}

func TestMoneyMovementsIncomplete(t *testing.T) {
	ls := &listServer{t: t}
	for i := 0; i < billing.MaxListPages*100+1; i++ {
		id := fmt.Sprintf("txn_%05d", i)
		ls.ids = append(ls.ids, id)
		ls.objects = append(ls.objects, txnJSON(id, "charge", 100, 0, "eur", moneyT0, `{"id":"ch_1","object":"charge"}`))
	}
	srv := httptest.NewServer(ls)
	defer srv.Close()
	ms, err := prepProvider(t, srv.URL, nil).MoneyMovements(context.Background(), moneyT0, moneyT0.Add(time.Hour))
	if !errors.Is(err, billing.ErrIncomplete) || ms != nil {
		t.Fatalf("ms = %d, err = %v; want ErrIncomplete", len(ms), err)
	}
	if ls.requests() != billing.MaxListPages {
		t.Errorf("%d requests, want %d", ls.requests(), billing.MaxListPages)
	}
}

func TestMoneyMovementsRefusesMalformed(t *testing.T) {
	for name, obj := range map[string]string{
		"no id":                      `{"object":"balance_transaction","type":"charge","amount":1,"currency":"eur","created":1}`,
		"bad id":                     `{"id":"txn 1","type":"charge","amount":1,"currency":"eur","created":1}`,
		"no created":                 `{"id":"txn_1","type":"charge","amount":1,"currency":"eur"}`,
		"null":                       `null`,
		"refund source unexpanded":   txnJSON("txn_1", "refund", -1, 0, "eur", moneyT0, `"re_1"`),
		"refund source null":         txnJSON("txn_1", "refund", -1, 0, "eur", moneyT0, `null`),
		"refund source no charge":    txnJSON("txn_1", "refund", -1, 0, "eur", moneyT0, `{"id":"re_1","object":"refund"}`),
		"refund source null charge":  txnJSON("txn_1", "refund", -1, 0, "eur", moneyT0, `{"id":"re_1","object":"refund","charge":null}`),
		"refund source bad charge":   txnJSON("txn_1", "refund", -1, 0, "eur", moneyT0, `{"id":"re_1","object":"refund","charge":"ch/1"}`),
		"failure source unexpanded":  txnJSON("txn_1", "refund_failure", 1, 0, "eur", moneyT0, `"re_1"`),
		"failure source no charge":   txnJSON("txn_1", "payment_failure_refund", 1, 0, "eur", moneyT0, `{"id":"re_1"}`),
		"payment failure unexpanded": txnJSON("txn_1", "payment_failure_refund", -1, 0, "eur", moneyT0, `"py_1"`),
		"payment failure null":       txnJSON("txn_1", "payment_failure_refund", -1, 0, "eur", moneyT0, `null`),
		"payment failure bad charge": txnJSON("txn_1", "payment_failure_refund", -1, 0, "eur", moneyT0, `{"id":"py 1","object":"charge"}`),
		"charge source null":         txnJSON("txn_1", "charge", 1, 0, "eur", moneyT0, `null`),
		// A good movement first: a later bad one still fails the whole list.
		"bad after good": txnJSON("txn_0", "charge", 1, 0, "eur", moneyT0, `"ch_1"`) + "," +
			txnJSON("txn_1", "refund", -1, 0, "eur", moneyT0, `"re_1"`),
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"data":[%s],"has_more":false}`, obj)
		}))
		if ms, err := prepProvider(t, srv.URL, nil).MoneyMovements(context.Background(), moneyT0, moneyT0.Add(time.Hour)); err == nil || ms != nil {
			t.Errorf("%s: accepted (%v)", name, ms)
		}
		srv.Close()
	}
}

// A refused movement reaches the log with its id and the reason, not a
// bare decode_error: the error keeps the decoder's cause.
func TestMoneyMovementsRefusalNamesTheMovement(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"data":[%s],"has_more":false}`,
			txnJSON("txn_9", "refund", -1, 0, "eur", moneyT0, `{"id":"re_1","object":"refund"}`))
	}))
	defer srv.Close()
	_, err := prepProvider(t, srv.URL, nil).MoneyMovements(context.Background(), moneyT0, moneyT0.Add(time.Hour))
	var se *Error
	if !errors.As(err, &se) || se.Code != CodeDecodeError || se.Cause == nil {
		t.Fatalf("err = %#v, want a decode error with its cause", err)
	}
	for _, want := range []string{"txn_9", "refund movement names no charge"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}
}

// chargeServer serves one charge and, optionally, its refunds list.
type chargeServer struct {
	t       *testing.T
	mu      sync.Mutex
	charge  string // JSON, served at /v1/charges/ch_1
	refunds *listServer
	queries map[string][]url.Values
}

func (s *chargeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.queries == nil {
		s.queries = map[string][]url.Values{}
	}
	s.queries[r.URL.Path] = append(s.queries[r.URL.Path], r.URL.Query())
	s.mu.Unlock()
	if r.Method != http.MethodGet {
		s.t.Errorf("method %s", r.Method)
	}
	switch {
	case r.URL.Path == "/v1/charges/ch_1" && s.charge != "":
		fmt.Fprint(w, s.charge)
	case r.URL.Path == "/v1/refunds" && s.refunds != nil:
		s.refunds.ServeHTTP(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":{"type":"invalid_request_error","code":"resource_missing"}}`)
	}
}

type chargeFixture struct {
	currency       string
	amount         int64
	captured       bool
	txn            string // "" null
	failure        string // the charge's failure_balance_transaction; "" null
	invoice        string // "" null
	refunds        []string
	refundsHasMore bool
}

func (f chargeFixture) json() string {
	txn, inv, failure := f.txn, f.invoice, f.failure
	if txn == "" {
		txn = "null"
	}
	if failure == "" {
		failure = "null"
	}
	if inv == "" {
		inv = "null"
	}
	return fmt.Sprintf(`{"id":"ch_1","object":"charge","livemode":false,"amount":%d,"amount_captured":%d,"currency":%q,"captured":%v,`+
		`"customer":"cus_1","payment_intent":"pi_1","created":%d,"balance_transaction":%s,"failure_balance_transaction":%s,"invoice":%s,`+
		`"refunds":{"object":"list","data":[%s],"has_more":%v}}`,
		f.amount, f.amount, f.currency, f.captured, moneyT0.Unix(), txn, failure, inv, strings.Join(f.refunds, ","), f.refundsHasMore)
}

func invoiceJSON(reason string, tax int64, sub string) string {
	return fmt.Sprintf(`{"id":"in_1","object":"invoice","billing_reason":%q,"tax":%d,"subscription":%q}`, reason, tax, sub)
}

func refundJSON(id string, amount int64, status, txn, failure string) string {
	if txn == "" {
		txn = "null"
	}
	if failure == "" {
		failure = "null"
	}
	return fmt.Sprintf(`{"id":%q,"object":"refund","amount":%d,"charge":"ch_1","currency":"eur","status":%q,"balance_transaction":%s,"failure_balance_transaction":%s}`,
		id, amount, status, txn, failure)
}

func chargePayments(t *testing.T, cs *chargeServer) (billing.ChargeRecord, error) {
	t.Helper()
	srv := httptest.NewServer(cs)
	t.Cleanup(srv.Close)
	return prepProvider(t, srv.URL, nil).ChargePayments(context.Background(), "ch_1")
}

func TestChargePaymentsSubscriptionFirst(t *testing.T) {
	cs := &chargeServer{t: t, charge: chargeFixture{
		currency: "usd", amount: 2800, captured: true,
		txn:     txnJSON("txn_ch", "charge", 2610, 106, "eur", moneyT0.Add(time.Minute), `"ch_1"`),
		invoice: invoiceJSON("subscription_create", 0, "sub_1"),
	}.json()}
	rec, err := chargePayments(t, cs)
	if err != nil {
		t.Fatal(err)
	}
	want := billing.Payment{
		Movement: "txn_ch", Source: "ch_1", Kind: billing.PaymentSubscription, Reason: billing.ReasonFirst,
		Customer: "cus_1", Subscription: "sub_1", PaymentIntent: "pi_1", Charge: "ch_1",
		Amount: 2800, Tax: 0, Currency: "usd", Settled: 2610, Fee: 106, SettledTax: 0, SettledCurrency: "eur",
		At: moneyT0.Add(time.Minute),
	}
	if !rec.Captured || rec.Charge != want || len(rec.Refunds) != 0 {
		t.Errorf("record %+v\nwant charge %+v", rec, want)
	}
	q := cs.queries["/v1/charges/ch_1"][0]
	wantExpand := []string{"balance_transaction", "failure_balance_transaction", "invoice", "refunds", "refunds.data.balance_transaction", "refunds.data.failure_balance_transaction"}
	if got := slices.Sorted(slices.Values(q["expand[]"])); !slices.Equal(got, wantExpand) {
		t.Errorf("expand %v", got)
	}

	cs.charge = chargeFixture{
		currency: "usd", amount: 2800, captured: true,
		txn:     txnJSON("txn_ch", "charge", 2610, 106, "eur", moneyT0, `"ch_1"`),
		invoice: invoiceJSON("subscription_cycle", 0, "sub_1"),
	}.json()
	rec, err = chargePayments(t, cs)
	if err != nil || rec.Charge.Kind != billing.PaymentSubscription || rec.Charge.Reason != billing.ReasonRenewal {
		t.Errorf("cycle: %+v %v", rec.Charge, err)
	}
}

func TestChargePaymentsTaxAndRefund(t *testing.T) {
	cs := &chargeServer{t: t, charge: chargeFixture{
		currency: "eur", amount: 2904, captured: true,
		txn:     txnJSON("txn_ch", "charge", 2904, 60, "eur", moneyT0, `"ch_1"`),
		invoice: invoiceJSON("subscription_create", 504, "sub_1"),
		refunds: []string{refundJSON("re_1", 2904, "succeeded", txnJSON("txn_re", "refund", -2904, 0, "eur", moneyT0.Add(time.Hour), `"re_1"`), "")},
	}.json()}
	rec, err := chargePayments(t, cs)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Charge.Tax != 504 || rec.Charge.SettledTax != 504 {
		t.Errorf("charge %+v", rec.Charge)
	}
	if len(rec.Refunds) != 1 {
		t.Fatalf("refunds %+v", rec.Refunds)
	}
	r := rec.Refunds[0]
	want := billing.Payment{
		Movement: "txn_re", Source: "re_1", Kind: billing.PaymentRefund, Reason: billing.ReasonOther,
		Customer: "cus_1", Subscription: "sub_1", PaymentIntent: "pi_1", Charge: "ch_1",
		Amount: -2904, Tax: -504, Currency: "eur", Settled: -2904, SettledTax: -504, SettledCurrency: "eur",
		At: moneyT0.Add(time.Hour),
	}
	if r != want {
		t.Errorf("refund\n got %+v\nwant %+v", r, want)
	}
	if net := (rec.Charge.Settled - rec.Charge.SettledTax) + (r.Settled - r.SettledTax); net != 0 {
		t.Errorf("charge plus full refund nets %d revenue", net)
	}
}

func TestChargePaymentsFailedRefund(t *testing.T) {
	cs := &chargeServer{t: t, charge: chargeFixture{
		currency: "eur", amount: 2904, captured: true,
		txn:     txnJSON("txn_ch", "charge", 2904, 60, "eur", moneyT0, `"ch_1"`),
		invoice: invoiceJSON("subscription_cycle", 504, "sub_1"),
		refunds: []string{refundJSON("re_1", 2904, "failed",
			txnJSON("txn_re", "refund", -2904, 0, "eur", moneyT0.Add(time.Hour), `"re_1"`),
			txnJSON("txn_rf", "refund_failure", 2904, 0, "eur", moneyT0.Add(2*time.Hour), `"re_1"`))},
	}.json()}
	rec, err := chargePayments(t, cs)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Refunds) != 2 {
		t.Fatalf("refunds %+v", rec.Refunds)
	}
	d, v := rec.Refunds[0], rec.Refunds[1]
	if d.Movement != "txn_re" || d.Kind != billing.PaymentRefund || d.Reason == billing.ReasonReversed || d.Amount != -2904 || d.Tax != -504 || d.SettledTax != -504 {
		t.Errorf("debit %+v", d)
	}
	if v.Movement != "txn_rf" || v.Source != "re_1" || v.Kind != billing.PaymentRefund || v.Reason != billing.ReasonReversed ||
		v.Amount != 2904 || v.Tax != 504 || v.Settled != 2904 || v.SettledTax != 504 || v.At != moneyT0.Add(2*time.Hour) || v.Charge != "ch_1" {
		t.Errorf("reversal %+v", v)
	}
	if d.Amount+v.Amount != 0 || d.Tax+v.Tax != 0 || d.Settled+v.Settled != 0 || d.SettledTax+v.SettledTax != 0 {
		t.Errorf("debit and reversal do not cancel: %+v %+v", d, v)
	}

	// A refund with no movement yet, or canceled before one, gives nothing.
	cs.charge = chargeFixture{
		currency: "eur", amount: 2904, captured: true,
		txn:     txnJSON("txn_ch", "charge", 2904, 60, "eur", moneyT0, `"ch_1"`),
		refunds: []string{refundJSON("re_2", 100, "pending", "", ""), refundJSON("re_3", 100, "canceled", "", "")},
	}.json()
	rec, err = chargePayments(t, cs)
	if err != nil || len(rec.Refunds) != 0 {
		t.Errorf("movementless refunds: %+v %v", rec.Refunds, err)
	}
}

// A delayed payment method (a bank debit) failing after the charge
// succeeded: the charge's own failure_balance_transaction takes the money
// back, recorded as a refund row with reason payment_failed that cancels
// the charge, tax and all.
func TestChargePaymentsPaymentFailed(t *testing.T) {
	cs := &chargeServer{t: t, charge: chargeFixture{
		currency: "eur", amount: 2904, captured: true,
		txn:     txnJSON("txn_ch", "payment", 2904, 60, "eur", moneyT0, `"ch_1"`),
		failure: txnJSON("txn_pf", "payment_failure_refund", -2904, 0, "eur", moneyT0.Add(72*time.Hour), `"ch_1"`),
		invoice: invoiceJSON("subscription_cycle", 504, "sub_1"),
	}.json()}
	rec, err := chargePayments(t, cs)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Refunds) != 1 {
		t.Fatalf("refunds %+v; want the payment failure", rec.Refunds)
	}
	want := billing.Payment{
		Movement: "txn_pf", Source: "ch_1", Kind: billing.PaymentRefund, Reason: billing.ReasonPaymentFailed,
		Customer: "cus_1", Subscription: "sub_1", PaymentIntent: "pi_1", Charge: "ch_1",
		Amount: -2904, Tax: -504, Currency: "eur", Settled: -2904, SettledTax: -504, SettledCurrency: "eur",
		At: moneyT0.Add(72 * time.Hour),
	}
	if got := rec.Refunds[0]; got != want {
		t.Errorf("payment failure\n got %+v\nwant %+v", got, want)
	}
	c, f := rec.Charge, rec.Refunds[0]
	if c.Amount+f.Amount != 0 || c.Tax+f.Tax != 0 || c.Settled+f.Settled != 0 || c.SettledTax+f.SettledTax != 0 {
		t.Errorf("charge and failure do not cancel: %+v %+v", c, f)
	}
	// An unexpanded failure transaction is refused, not read as none.
	cs.charge = chargeFixture{currency: "eur", amount: 1, captured: true,
		txn: txnJSON("txn_ch", "charge", 1, 0, "eur", moneyT0, `"ch_1"`), failure: `"txn_pf"`}.json()
	if _, err := chargePayments(t, cs); err == nil {
		t.Error("unexpanded failure transaction accepted")
	}
}

func TestChargePaymentsUpdateIsOnceOff(t *testing.T) {
	cs := &chargeServer{t: t, charge: chargeFixture{
		currency: "eur", amount: 1200, captured: true,
		txn:     txnJSON("txn_ch", "charge", 1200, 30, "eur", moneyT0, `"ch_1"`),
		invoice: invoiceJSON("subscription_update", 200, "sub_1"),
	}.json()}
	rec, err := chargePayments(t, cs)
	if err != nil || rec.Charge.Kind != billing.PaymentOnceOff || rec.Charge.Reason != billing.ReasonChange ||
		rec.Charge.Tax != 200 || rec.Charge.Subscription != "sub_1" {
		t.Errorf("update: %+v %v", rec.Charge, err)
	}

	cs.charge = chargeFixture{
		currency: "eur", amount: 1200, captured: true,
		txn:     txnJSON("txn_ch", "charge", 1200, 30, "eur", moneyT0, `"ch_1"`),
		invoice: invoiceJSON("manual", 200, ""),
	}.json()
	rec, err = chargePayments(t, cs)
	if err != nil || rec.Charge.Kind != billing.PaymentOnceOff || rec.Charge.Reason != billing.ReasonOther {
		t.Errorf("manual invoice: %+v %v", rec.Charge, err)
	}

	cs.charge = chargeFixture{
		currency: "eur", amount: 1200, captured: true,
		txn: txnJSON("txn_ch", "charge", 1200, 30, "eur", moneyT0, `"ch_1"`),
	}.json()
	rec, err = chargePayments(t, cs)
	if err != nil || rec.Charge.Kind != billing.PaymentOnceOff || rec.Charge.Reason != billing.ReasonOther ||
		rec.Charge.Tax != 0 || rec.Charge.SettledTax != 0 || rec.Charge.Subscription != "" {
		t.Errorf("no invoice: %+v %v", rec.Charge, err)
	}
}

func TestChargePaymentsUncaptured(t *testing.T) {
	cs := &chargeServer{t: t, charge: chargeFixture{currency: "eur", amount: 1200, captured: false}.json()}
	rec, err := chargePayments(t, cs)
	if err != nil || rec.Captured || rec.Charge != (billing.Payment{}) || len(rec.Refunds) != 0 {
		t.Errorf("uncaptured: %+v %v", rec, err)
	}
	// Captured but with no balance transaction: no money moved.
	cs.charge = chargeFixture{currency: "eur", amount: 1200, captured: true}.json()
	if rec, err := chargePayments(t, cs); err != nil || rec.Captured {
		t.Errorf("no movement: %+v %v", rec, err)
	}
	cs.charge = ""
	if _, err := chargePayments(t, cs); !errors.Is(err, billing.ErrNotFound) {
		t.Errorf("404: %v", err)
	}
	// An unusable id is refused before any request.
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests++ }))
	defer srv.Close()
	for _, id := range []string{"../ch_1", "", "ch 1", "ch_1?expand[]=x"} {
		_, err := prepProvider(t, srv.URL, nil).ChargePayments(context.Background(), id)
		var se *Error
		if !errors.As(err, &se) || se.Code != CodeInvalidID {
			t.Errorf("bad id %q: %v, want %s", id, err, CodeInvalidID)
		}
	}
	if requests != 0 {
		t.Errorf("bad ids made %d requests", requests)
	}
}

func TestChargePaymentsRefusesMalformed(t *testing.T) {
	for name, body := range map[string]string{
		"null":               `null`,
		"no livemode":        `{"id":"ch_1","captured":true}`,
		"other charge":       strings.Replace(chargeFixture{currency: "eur", amount: 1, captured: true, txn: txnJSON("txn_ch", "charge", 1, 0, "eur", moneyT0, `"ch_1"`)}.json(), `"id":"ch_1"`, `"id":"ch_2"`, 1),
		"txn unexpanded":     chargeFixture{currency: "eur", amount: 1, captured: true, txn: `"txn_ch"`}.json(),
		"invoice unexpanded": chargeFixture{currency: "eur", amount: 1, captured: true, txn: txnJSON("txn_ch", "charge", 1, 0, "eur", moneyT0, `"ch_1"`), invoice: `"in_1"`}.json(),
	} {
		cs := &chargeServer{t: t, charge: body}
		if _, err := chargePayments(t, cs); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestChargePaymentsRefundPages(t *testing.T) {
	ls := &listServer{t: t}
	for i := 0; i < 150; i++ {
		id := fmt.Sprintf("re_%04d", i)
		ls.ids = append(ls.ids, id)
		ls.objects = append(ls.objects, refundJSON(id, 10, "succeeded",
			txnJSON(fmt.Sprintf("txn_%04d", i), "refund", -10, 0, "eur", moneyT0.Add(time.Hour), fmt.Sprintf("%q", id)), ""))
	}
	// The charge carries the first refunds only.
	cs := &chargeServer{t: t, refunds: ls, charge: chargeFixture{
		currency: "eur", amount: 5000, captured: true,
		txn:            txnJSON("txn_ch", "charge", 5000, 100, "eur", moneyT0, `"ch_1"`),
		refunds:        ls.objects[:10],
		refundsHasMore: true,
	}.json()}
	rec, err := chargePayments(t, cs)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Refunds) != 150 {
		t.Fatalf("%d refunds, want 150", len(rec.Refunds))
	}
	seen := map[string]bool{}
	for _, r := range rec.Refunds {
		if seen[r.Movement] {
			t.Errorf("movement %s twice", r.Movement)
		}
		seen[r.Movement] = true
	}
	qs := cs.queries["/v1/refunds"]
	if len(qs) != 2 {
		t.Fatalf("%d refund list requests, want 2", len(qs))
	}
	for _, q := range qs {
		if q.Get("charge") != "ch_1" || !slices.Equal(slices.Sorted(slices.Values(q["expand[]"])), []string{"data.balance_transaction", "data.failure_balance_transaction"}) {
			t.Errorf("refund list query %v", q)
		}
	}
}
