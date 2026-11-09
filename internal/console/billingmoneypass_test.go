package console

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
	"github.com/carlosframework/platform/internal/usage"
)

// windowSpy is the Fake with every MoneyMovements window recorded.
type windowSpy struct {
	*billingtest.Fake
	mu      sync.Mutex
	windows [][2]time.Time
}

func (w *windowSpy) MoneyMovements(ctx context.Context, from, to time.Time) ([]billing.Movement, error) {
	w.mu.Lock()
	w.windows = append(w.windows, [2]time.Time{from, to})
	w.mu.Unlock()
	return w.Fake.MoneyMovements(ctx, from, to)
}

// spyWindows puts a windowSpy in front of the fixture's Fake.
func (bf *billingFixture) spyWindows() *windowSpy {
	w := &windowSpy{Fake: bf.fake}
	bf.srv.billing.cfg.Provider = w
	return w
}

// testChargeRecord is a captured test-mode subscription charge on cus_1:
// amount eur with a sixth of it tax, settled in full, and its movement.
func testChargeRecord(charge string, at time.Time, amount int64) (billing.Movement, billing.ChargeRecord) {
	mv := "mv_" + charge
	m := billing.Movement{ID: mv, Kind: billing.MovementCharge, Type: "charge", Source: charge, Charge: charge,
		Amount: amount, Fee: -45, Currency: "eur", At: at}
	p := billing.Payment{
		Movement: mv, Source: charge, Kind: billing.PaymentSubscription, Reason: billing.ReasonRenewal,
		Customer: "cus_1", Subscription: "sub_1", PaymentIntent: "pi_" + charge, Charge: charge,
		Amount: amount, Tax: amount / 6, Currency: "eur",
		Settled: amount, Fee: 45, SettledTax: amount / 6, SettledCurrency: "eur", At: at,
	}
	return m, billing.ChargeRecord{Captured: true, Charge: p}
}

// seedCharge puts a charge and its movement on the Fake.
func (bf *billingFixture) seedCharge(charge string, at time.Time, amount int64) billing.ChargeRecord {
	m, rec := testChargeRecord(charge, at, amount)
	bf.fake.Lock()
	defer bf.fake.Unlock()
	bf.fake.Movements = append(bf.fake.Movements, m)
	if bf.fake.Charges == nil {
		bf.fake.Charges = map[string]billing.ChargeRecord{}
	}
	bf.fake.Charges[charge] = rec
	return rec
}

func (bf *billingFixture) seedMovement(m billing.Movement) {
	bf.fake.Lock()
	defer bf.fake.Unlock()
	bf.fake.Movements = append(bf.fake.Movements, m)
}

func (bf *billingFixture) setCharge(charge string, rec billing.ChargeRecord) {
	bf.fake.Lock()
	defer bf.fake.Unlock()
	if bf.fake.Charges == nil {
		bf.fake.Charges = map[string]billing.ChargeRecord{}
	}
	bf.fake.Charges[charge] = rec
}

func (bf *billingFixture) chargeReads() int {
	bf.fake.Lock()
	defer bf.fake.Unlock()
	return bf.fake.CallsBy["ChargePayments"]
}

func paymentRows(t *testing.T, s *Store) map[string]paymentRow {
	t.Helper()
	rows, _, err := s.Payments(paymentFilter{Kind: "all"})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]paymentRow{}
	for _, r := range rows {
		out[r.Movement] = r
	}
	return out
}

func setCursor(t *testing.T, s *Store, through time.Time) {
	t.Helper()
	if err := s.SetPaymentCursor(through); err != nil {
		t.Fatal(err)
	}
}

func wantCursor(t *testing.T, s *Store, want time.Time) {
	t.Helper()
	got, ok, err := s.PaymentCursor()
	if err != nil || !ok || !got.Equal(want) {
		t.Fatalf("cursor = %v, %v, %v; want %v", got, ok, err, want)
	}
}

func wantReconciled(t *testing.T, s *Store, want time.Time) {
	t.Helper()
	got, err := s.PaymentsReconciledAt()
	if err != nil || !got.Equal(want) {
		t.Fatalf("reconciled at %v, %v; want %v", got, err, want)
	}
}

// With no cursor the backfill starts at billingMoneyEpoch, before any
// provider account could have moved money, and reads to now in contiguous
// windows of billingMoneyWindow (the last cut short by now).
func TestReconcileBackfillsFromEpoch(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	for i, at := range []time.Time{billingMoneyEpoch, billingMoneyEpoch.Add(40 * 24 * time.Hour),
		time.Date(2015, 6, 1, 0, 0, 0, 0, time.UTC), now.Add(-60 * 24 * time.Hour), now.Add(-time.Hour)} {
		bf.seedCharge(fmt.Sprintf("ch_%d", i), at, 1200)
	}
	spy := bf.spyWindows()
	if err := bf.srv.reconcilePayments(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	rows := paymentRows(t, bf.st)
	if len(rows) != 5 {
		t.Fatalf("recorded %d rows, want 5: %v", len(rows), rows)
	}
	for mv, r := range rows {
		if r.AccountID != bf.acct.ID {
			t.Errorf("%s on account %d, want %d", mv, r.AccountID, bf.acct.ID)
		}
	}
	span := now.Sub(billingMoneyEpoch)
	wantWindows := int((span + billingMoneyWindow - 1) / billingMoneyWindow)
	if len(spy.windows) != wantWindows || !spy.windows[0][0].Equal(billingMoneyEpoch) || !spy.windows[len(spy.windows)-1][1].Equal(now) {
		t.Fatalf("%d windows from %v to %v; want %d from the epoch to now", len(spy.windows),
			spy.windows[0][0], spy.windows[len(spy.windows)-1][1], wantWindows)
	}
	for i := 1; i < len(spy.windows); i++ {
		if !spy.windows[i][0].Equal(spy.windows[i-1][1]) {
			t.Fatalf("windows %d and %d not contiguous", i-1, i)
		}
	}
	if got := spy.windows[0][1].Sub(spy.windows[0][0]); got != billingMoneyWindow {
		t.Fatalf("first window %v, want %v", got, billingMoneyWindow)
	}
	wantCursor(t, bf.st, now)
	wantReconciled(t, bf.st, now)
}

func TestReconcileFromCursor(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	bf.seedCharge("ch_before", now.Add(-4*time.Hour), 500)
	old := bf.seedCharge("ch_old", now.Add(-150*time.Minute), 1200)
	bf.seedCharge("ch_new", now.Add(-30*time.Minute), 1800)
	recordPayment(t, bf.st, old.Charge)
	setCursor(t, bf.st, now.Add(-2*time.Hour))
	spy := bf.spyWindows()
	if err := bf.srv.reconcilePayments(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if len(spy.windows) != 1 || !spy.windows[0][0].Equal(now.Add(-3*time.Hour)) || !spy.windows[0][1].Equal(now) {
		t.Fatalf("windows = %v; want one from 3 h ago (cursor less the overlap) to now", spy.windows)
	}
	if n := bf.chargeReads(); n != 1 {
		t.Fatalf("ChargePayments read %d times, want 1 (only ch_new)", n)
	}
	rows := paymentRows(t, bf.st)
	if _, ok := rows["mv_ch_new"]; !ok || len(rows) != 2 {
		t.Fatalf("rows = %v; want ch_old and ch_new", rows)
	}
	wantCursor(t, bf.st, now)
}

func TestReconcileHalvesWindowOnIncomplete(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	bf.fake.PageSize = 1
	// Twelve movements over 28 days: more than MaxListPages one-movement
	// pages in 31 days, at most seven in half that.
	for i := range 12 {
		bf.seedCharge(fmt.Sprintf("ch_%02d", i), now.Add(-time.Duration(i)*60*time.Hour-time.Hour), 100)
	}
	setCursor(t, bf.st, now.Add(-31*24*time.Hour+billingMoneyOverlap))
	spy := bf.spyWindows()
	if err := bf.srv.reconcilePayments(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if n := len(paymentRows(t, bf.st)); n != 12 {
		t.Fatalf("recorded %d, want 12", n)
	}
	if got := spy.windows[1][1].Sub(spy.windows[1][0]); !spy.windows[1][0].Equal(spy.windows[0][0]) || got != billingMoneyWindow/2 {
		t.Fatalf("windows = %v; want the same start retried with half the window", spy.windows)
	}
	wantCursor(t, bf.st, now)
	wantReconciled(t, bf.st, now)

	// More than a list holds within the smallest window: an error, and
	// the cursor stays.
	bf2 := newBillingFixture(t)
	bf2.fake.PageSize = 1
	from := now.Add(-48 * time.Hour)
	for i := range 11 {
		bf2.seedCharge(fmt.Sprintf("ch_%02d", i), from.Add(time.Duration(i)*time.Minute), 100)
	}
	setCursor(t, bf2.st, from.Add(billingMoneyOverlap))
	if err := bf2.srv.reconcilePayments(context.Background(), now); !errors.Is(err, billing.ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	wantCursor(t, bf2.st, from.Add(billingMoneyOverlap))
	wantReconciled(t, bf2.st, time.Time{})
	if n := len(paymentRows(t, bf2.st)); n != 0 {
		t.Fatalf("recorded %d, want none", n)
	}
}

func TestReconcileCursorHoldsOnError(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	cursor := now.Add(-40 * 24 * time.Hour)
	from := cursor.Add(-billingMoneyOverlap)
	bf.seedCharge("ch_1", from.Add(24*time.Hour), 1200)
	bf.seedCharge("ch_2", now.Add(-24*time.Hour), 1200)
	setCursor(t, bf.st, cursor)
	before := now.Add(-48 * time.Hour)
	if err := bf.st.SetPaymentsReconciled(before); err != nil {
		t.Fatal(err)
	}
	bf.fake.ChargeErr = map[string]error{"ch_2": billingtest.ErrInjected}
	if err := bf.srv.reconcilePayments(context.Background(), now); !errors.Is(err, billingtest.ErrInjected) {
		t.Fatalf("err = %v, want the charge read's", err)
	}
	wantCursor(t, bf.st, from.Add(billingMoneyWindow))
	wantReconciled(t, bf.st, before)
	if rows := paymentRows(t, bf.st); len(rows) != 1 {
		t.Fatalf("rows = %v; want ch_1 only", rows)
	}

	bf.fake.Lock()
	bf.fake.ChargeErr = nil
	bf.fake.Unlock()
	later := now.Add(time.Hour)
	if err := bf.srv.reconcilePayments(context.Background(), later); err != nil {
		t.Fatal(err)
	}
	if _, ok := paymentRows(t, bf.st)["mv_ch_2"]; !ok {
		t.Fatal("ch_2 not recorded once the failure cleared")
	}
	wantCursor(t, bf.st, later)
	wantReconciled(t, bf.st, later)
}

func TestReconcileRefundOfUnrecordedCharge(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	_, rec := testChargeRecord("ch_1", now.Add(-30*24*time.Hour), 1200)
	refundAt := now.Add(-30 * time.Minute)
	rec.Refunds = []billing.Payment{{
		Movement: "mv_re_1", Source: "re_1", Kind: billing.PaymentRefund, Reason: billing.ReasonOther,
		Charge: "ch_1", Amount: -600, Currency: "eur",
		Settled: -600, SettledCurrency: "eur", At: refundAt,
	}}
	bf.setCharge("ch_1", rec)
	bf.seedMovement(billing.Movement{ID: "mv_re_1", Kind: billing.MovementRefund, Source: "re_1", Charge: "ch_1",
		Amount: -600, Currency: "eur", At: refundAt})
	setCursor(t, bf.st, now.Add(-2*time.Hour))
	if err := bf.srv.reconcilePayments(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	rows := paymentRows(t, bf.st)
	ch, okc := rows["mv_ch_1"]
	re, okr := rows["mv_re_1"]
	if !okc || !okr || len(rows) != 2 {
		t.Fatalf("rows = %v; want the charge and its refund", rows)
	}
	if ch.AccountID != bf.acct.ID || re.AccountID != bf.acct.ID {
		t.Fatalf("charge on %d, refund on %d; want both on %d", ch.AccountID, re.AccountID, bf.acct.ID)
	}
	// Recorded after its charge, the refund (which names no tax) takes
	// the charge's share: 200 of 1200, so 100 of 600.
	if re.Tax != -100 || re.SettledTax != -100 {
		t.Fatalf("refund tax %d/%d; want -100/-100 from its charge", re.Tax, re.SettledTax)
	}
}

// A delayed payment method failing after its charge succeeded: the
// failure movement is read through its charge and recorded beside it, and
// the two cancel.
func TestReconcilePaymentFailure(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	chargeAt, failAt := now.Add(-50*time.Minute), now.Add(-20*time.Minute)
	m, rec := testChargeRecord("ch_1", chargeAt, 1200)
	rec.Refunds = []billing.Payment{{Movement: "mv_pf_1", Source: "ch_1", Kind: billing.PaymentRefund, Reason: billing.ReasonPaymentFailed,
		Customer: "cus_1", Subscription: "sub_1", PaymentIntent: "pi_ch_1", Charge: "ch_1", Amount: -1200, Tax: -200, Currency: "eur",
		Settled: -1200, SettledTax: -200, SettledCurrency: "eur", At: failAt}}
	bf.setCharge("ch_1", rec)
	bf.seedMovement(m)
	bf.seedMovement(billing.Movement{ID: "mv_pf_1", Kind: billing.MovementPaymentFailure, Source: "ch_1", Charge: "ch_1", Amount: -1200, Currency: "eur", At: failAt})
	setCursor(t, bf.st, now.Add(-2*time.Hour))
	if err := bf.srv.reconcilePayments(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	rows := paymentRows(t, bf.st)
	f, ok := rows["mv_pf_1"]
	if len(rows) != 2 || !ok {
		t.Fatalf("rows = %v; want the charge and its failure", rows)
	}
	if f.Reason != billing.ReasonPaymentFailed || f.AccountID != bf.acct.ID {
		t.Errorf("failure row %+v", f)
	}
	if c := rows["mv_ch_1"]; c.Settled-c.SettledTax+f.Settled-f.SettledTax != 0 {
		t.Errorf("charge and failure leave revenue %d", c.Settled-c.SettledTax+f.Settled-f.SettledTax)
	}

	// A failure movement its charge's read does not carry holds the window.
	bf2 := newBillingFixture(t)
	m2, rec2 := testChargeRecord("ch_2", chargeAt, 1200)
	bf2.setCharge("ch_2", rec2)
	bf2.seedMovement(m2)
	bf2.seedMovement(billing.Movement{ID: "mv_pf_2", Kind: billing.MovementPaymentFailure, Source: "ch_2", Charge: "ch_2", Amount: -1200, Currency: "eur", At: failAt})
	setCursor(t, bf2.st, now.Add(-2*time.Hour))
	if err := bf2.srv.reconcilePayments(context.Background(), now); err == nil || !strings.Contains(err.Error(), "mv_pf_2") {
		t.Fatalf("reconcile = %v; want the window held on mv_pf_2", err)
	}
	wantCursor(t, bf2.st, now.Add(-2*time.Hour))
}

func TestReconcileFailedRefundNeverRecorded(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	chargeAt := now.Add(-50 * time.Minute)
	m, rec := testChargeRecord("ch_1", chargeAt, 1200)
	debitAt, backAt := now.Add(-40*time.Minute), now.Add(-20*time.Minute)
	rec.Refunds = []billing.Payment{
		{Movement: "mv_re_1", Source: "re_1", Kind: billing.PaymentRefund, Reason: billing.ReasonOther,
			Charge: "ch_1", Amount: -1200, Tax: -200, Currency: "eur",
			Settled: -1200, SettledTax: -200, SettledCurrency: "eur", At: debitAt},
		{Movement: "mv_rf_1", Source: "re_1", Kind: billing.PaymentRefund, Reason: billing.ReasonReversed,
			Charge: "ch_1", Amount: 1200, Tax: 200, Currency: "eur",
			Settled: 1200, SettledTax: 200, SettledCurrency: "eur", At: backAt},
	}
	bf.setCharge("ch_1", rec)
	bf.seedMovement(m)
	bf.seedMovement(billing.Movement{ID: "mv_re_1", Kind: billing.MovementRefund, Source: "re_1", Charge: "ch_1", Amount: -1200, Currency: "eur", At: debitAt})
	bf.seedMovement(billing.Movement{ID: "mv_rf_1", Kind: billing.MovementRefundFailure, Source: "re_1", Charge: "ch_1", Amount: 1200, Currency: "eur", At: backAt})
	setCursor(t, bf.st, now.Add(-2*time.Hour))
	if err := bf.srv.reconcilePayments(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	rows := paymentRows(t, bf.st)
	if len(rows) != 3 {
		t.Fatalf("rows = %v; want charge, debit and reversal", rows)
	}
	var settled int64
	for _, mv := range []string{"mv_ch_1", "mv_re_1", "mv_rf_1"} {
		r, ok := rows[mv]
		if !ok {
			t.Fatalf("no row for %s", mv)
		}
		if r.AccountID != bf.acct.ID {
			t.Errorf("%s on account %d, want %d", mv, r.AccountID, bf.acct.ID)
		}
		settled += r.Settled
	}
	if settled != rows["mv_ch_1"].Settled {
		t.Fatalf("settled sums to %d, want the charge's %d", settled, rows["mv_ch_1"].Settled)
	}
	if rows["mv_rf_1"].Reason != billing.ReasonReversed {
		t.Errorf("reversal reason %q", rows["mv_rf_1"].Reason)
	}
	reads := bf.chargeReads()
	if reads != 1 {
		t.Fatalf("charge read %d times, want once for its three movements", reads)
	}
	if err := bf.srv.reconcilePayments(context.Background(), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := len(paymentRows(t, bf.st)); n != 3 || bf.chargeReads() != reads {
		t.Fatalf("second run: %d rows, %d charge reads; want 3 rows and no new read", n, bf.chargeReads()-reads)
	}
}

func TestReconcileFees(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	at := now.Add(-30 * time.Minute)
	bf.seedMovement(billing.Movement{ID: "mv_fee", Kind: billing.MovementFee, Type: "provider_fee", Amount: -45, Currency: "eur", At: at})
	bf.seedMovement(billing.Movement{ID: "mv_payout", Kind: billing.MovementOther, Type: "payout", Amount: -10000, Currency: "eur", At: at})
	bf.seedMovement(billing.Movement{ID: "mv_payout2", Kind: billing.MovementOther, Type: "payout", Amount: -10000, Currency: "eur", At: at})
	setCursor(t, bf.st, now.Add(-2*time.Hour))
	for run := range 2 {
		if err := bf.srv.reconcilePayments(context.Background(), now.Add(time.Duration(run)*time.Minute)); err != nil {
			t.Fatal(err)
		}
		rows := paymentRows(t, bf.st)
		fee, ok := rows["mv_fee"]
		if len(rows) != 1 || !ok {
			t.Fatalf("run %d: rows = %v; want the fee only", run, rows)
		}
		if fee.Kind != billing.PaymentFee || fee.Settled != -45 || fee.SettledCurrency != "eur" || fee.LiveMode {
			t.Fatalf("fee row = %+v", fee)
		}
	}
}

func TestReconcileSkipsOtherMode(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	rec := bf.seedCharge("ch_live", now.Add(-30*time.Minute), 1200)
	rec.Charge.LiveMode = true
	bf.setCharge("ch_live", rec)
	setCursor(t, bf.st, now.Add(-2*time.Hour))
	if err := bf.srv.reconcilePayments(context.Background(), now); err != nil {
		t.Fatalf("other mode: %v, want nil", err)
	}
	if rows := paymentRows(t, bf.st); len(rows) != 0 {
		t.Fatalf("rows = %v; want none", rows)
	}
}

func TestMoneyPassFailureDoesNotStopSync(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	// A storage sweep, so the plan transition's measure has what it needs
	// and the subscription sync on its own fails nothing.
	day := usage.DayOf(billingNow)
	putStoreJSON(t, bf.rel, usage.StorageDayKey(day), usage.StorageDay{V: 1, Date: day, Apps: map[string]usage.AppStorage{}})
	bf.put(bf.personalSub("sub_1", "active", nil))
	if err := bf.st.PutBillingState(billingAccount{AccountID: bf.acct.ID, Subscription: "sub_1", State: "pending", PaidPacks: map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	cursor := billingNow.Add(-2 * time.Hour)
	setCursor(t, bf.st, cursor)
	bf.fake.Lock()
	bf.fake.MoneyErr = errors.New("permission denied")
	bf.fake.Unlock()
	if err := bf.srv.jobs.Run(context.Background(), "StartBillingSyncPass", func(ctx context.Context) error {
		return bf.srv.billingRound(ctx, billingNow)
	}); err != nil {
		t.Fatalf("run returned %v", err)
	}
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("plan = %q; the subscription sync's write is gone", p)
	}
	job := func() JobStatus {
		for _, s := range bf.srv.jobs.Snapshot() {
			if s.Name == "StartBillingSyncPass" {
				return s
			}
		}
		return JobStatus{}
	}
	if st := job(); st.State != JobFailed || !strings.Contains(st.Err, "permission denied") {
		t.Fatalf("job = %+v; want failed with the money read's error", st)
	}
	bf.fake.Lock()
	listed := bf.fake.CallsBy["MoneyMovements"]
	bf.fake.Unlock()
	if listed != 1 {
		t.Fatalf("MoneyMovements called %d times, want the one failed list", listed)
	}
	wantReconciled(t, bf.st, time.Time{})
	wantCursor(t, bf.st, cursor)

	// With the money reads back, the same round succeeds.
	bf.fake.Lock()
	bf.fake.MoneyErr = nil
	bf.fake.Unlock()
	if err := bf.srv.jobs.Run(context.Background(), "StartBillingSyncPass", func(ctx context.Context) error {
		return bf.srv.billingRound(ctx, billingNow.Add(time.Minute))
	}); err != nil {
		t.Fatalf("run returned %v", err)
	}
	if st := job(); st.State != JobOK {
		t.Fatalf("job = %+v; want ok once the money reads work", st)
	}
	wantReconciled(t, bf.st, billingNow.Add(time.Minute))
}

func TestReconcileHoldsUnrecordedChargeMovement(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	cursor := now.Add(-2 * time.Hour)
	before := now.Add(-48 * time.Hour)
	setCursor(t, bf.st, cursor)
	if err := bf.st.SetPaymentsReconciled(before); err != nil {
		t.Fatal(err)
	}
	// ch_1's movement is listed, but its charge read is not found yet.
	m, rec := testChargeRecord("ch_1", now.Add(-90*time.Minute), 1200)
	bf.seedMovement(m)
	if err := bf.srv.reconcilePayments(context.Background(), now); err == nil || !strings.Contains(err.Error(), "mv_ch_1") {
		t.Fatalf("err = %v; want the unrecorded movement named", err)
	}
	wantCursor(t, bf.st, cursor)
	wantReconciled(t, bf.st, before)

	// The charge is found, but its read lacks a listed refund.
	refundAt := now.Add(-80 * time.Minute)
	bf.setCharge("ch_1", rec)
	bf.seedMovement(billing.Movement{ID: "mv_re_1", Kind: billing.MovementRefund, Source: "re_1", Charge: "ch_1",
		Amount: -600, Currency: "eur", At: refundAt})
	if err := bf.srv.reconcilePayments(context.Background(), now); err == nil || !strings.Contains(err.Error(), "mv_re_1") {
		t.Fatalf("err = %v; want the refund missing from the read named", err)
	}
	wantCursor(t, bf.st, cursor)
	wantReconciled(t, bf.st, before)
	if _, ok := paymentRows(t, bf.st)["mv_ch_1"]; !ok {
		t.Fatal("the charge itself was not recorded")
	}

	// The provider's read catches up: the next run records it and moves on.
	rec.Refunds = []billing.Payment{{Movement: "mv_re_1", Source: "re_1", Kind: billing.PaymentRefund, Reason: billing.ReasonOther,
		Charge: "ch_1", Amount: -600, Currency: "eur", Settled: -600, SettledCurrency: "eur", At: refundAt}}
	bf.setCharge("ch_1", rec)
	later := now.Add(time.Hour)
	if err := bf.srv.reconcilePayments(context.Background(), later); err != nil {
		t.Fatal(err)
	}
	if rows := paymentRows(t, bf.st); len(rows) != 2 {
		t.Fatalf("rows = %v; want the charge and its refund", rows)
	}
	wantCursor(t, bf.st, later)
	wantReconciled(t, bf.st, later)
}

func TestReconcileHoldsUncapturedChargeMovement(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	cursor := now.Add(-2 * time.Hour)
	setCursor(t, bf.st, cursor)
	rec := bf.seedCharge("ch_1", now.Add(-30*time.Minute), 1200)
	rec.Captured = false
	bf.setCharge("ch_1", rec)
	if err := bf.srv.reconcilePayments(context.Background(), now); err == nil {
		t.Fatal("a listed movement whose charge reads as not captured passed")
	}
	wantCursor(t, bf.st, cursor)
	wantReconciled(t, bf.st, time.Time{})
}
