package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
)

// newRestoreFixture is an ops fixture whose account paid for three apps
// packs this period and now holds one: a restore to 3 is free (Invariant 4).
func newRestoreFixture(t *testing.T) *opsFixture {
	t.Helper()
	o := newOpsFixture(t, map[string]int64{"apps": 3})
	o.setQuantity("sub_1", o.packItem(t, "sub_1", "apps").PriceID, 1)
	if err := o.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	o.reset()
	return o
}

func (o *opsFixture) restoreOp(t *testing.T, id, subID string) billingOp {
	t.Helper()
	return o.packOp(t, id, subID, "apps", 3, billing.ProrateNone, opRestore)
}

func (o *opsFixture) check(t *testing.T, opID string) *restoreCheck {
	t.Helper()
	c, err := o.st.RestoreCheck(opID)
	if err != nil || c == nil {
		t.Fatalf("restore check %s: %v", opID, err)
	}
	return c
}

// heldRestore sends a restore the provider will only apply at the next
// renewal (Risk R1): the handler's send and retries end unresolved.
func (o *opsFixture) heldRestore(t *testing.T, id, subID string) billingOp {
	t.Helper()
	o.observe()
	op := o.restoreOp(t, id, subID)
	o.fake.ApplyAfterRenewal(op.Prepared.Key)
	acct, err := o.st.AccountBySqid(o.sqidOf(t, subID))
	if err != nil || acct == nil {
		t.Fatalf("account of %s: %v", subID, err)
	}
	h, release, err := o.srv.holdBilling(acct)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := o.srv.sendOpLocked(h, o.ctx, op, billingNow)
	release()
	if err != nil || out.State != opUnresolved {
		t.Fatalf("held restore: outcome %+v %v", out, err)
	}
	return op
}

func (o *opsFixture) sqidOf(t *testing.T, subID string) string {
	t.Helper()
	a, err := o.st.AccountByID(o.accountOf(t, subID))
	if err != nil || a == nil {
		t.Fatal(err)
	}
	return a.Sqid
}

// secondAccount is another account, bound to cus_2 with sub_2 in the same
// shape as the fixture's: paid for three apps packs, holding one.
func (o *opsFixture) secondAccount(t *testing.T) *Account {
	t.Helper()
	acct := planAccount(t, o.consoleFixture, 502)
	if err := o.st.SetBillingCustomer(acct.ID, "cus_2", billingNow); err != nil {
		t.Fatal(err)
	}
	o.put(testPersonalSub("sub_2", "cus_2", acct.Sqid, "active", map[string]int64{"apps": 3}))
	if err := o.srv.syncSubscription(context.Background(), "sub_2", billingNow); err != nil {
		t.Fatal(err)
	}
	o.setQuantity("sub_2", o.packItem(t, "sub_2", "apps").PriceID, 1)
	if err := o.srv.syncSubscription(context.Background(), "sub_2", billingNow); err != nil {
		t.Fatal(err)
	}
	o.reset()
	return acct
}

func (o *opsFixture) invoiceLookups() (int, int) {
	c := o.counts()
	return c["RenewalInvoice"], c["RenewalInvoiceLines"]
}

func TestRestoreCheckClearsWhenAppliedInPeriod(t *testing.T) {
	o := newRestoreFixture(t)
	o.observe()
	op := o.restoreOp(t, "op_1", "sub_1")
	out, sub, err := o.send(t, op)
	if err != nil || out.State != opApplied || sub == nil || !sub.PeriodEnd.Equal(periodEnd) {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	if c := o.check(t, "op_1"); c.State != restoreClear || c.Price != o.packItem(t, "sub_1", "apps").PriceID || c.Target != 3 || !c.PeriodEnd.Equal(periodEnd) {
		t.Fatalf("obligation = %+v", c)
	}
	wantCounts(t, o.counts(), map[string]int{"Send": 1})
	if row := o.op(t, "op_1"); !row.AppliedPeriodEnd.Equal(periodEnd) {
		t.Fatalf("row = %+v", row)
	}
}

// Review Focus 5: a restore that first applies after renewal is detected as
// restore_after_renewal, with no provider write.
func TestLateRestoreDetected(t *testing.T) {
	t.Run("held_until_renewal", func(t *testing.T) {
		o := newRestoreFixture(t)
		op := o.heldRestore(t, "op_1", "sub_1")
		wantCounts(t, o.counts(), map[string]int{"Send": 4, "Subscription": 3})
		if c := o.check(t, "op_1"); c.State != restoreOpen {
			t.Fatalf("obligation = %+v", c)
		}
		if err := o.fake.Renew("sub_1"); err != nil { // the invoice bills 1; then the held request applies
			t.Fatal(err)
		}
		if o.packItem(t, "sub_1", "apps").Quantity != 3 {
			t.Fatal("the Fake did not apply the held restore")
		}
		o.pass(billingNow)
		c := o.check(t, "op_1")
		if c.State != restoreFlagged || c.Baseline[c.Price] != 1 {
			t.Fatalf("obligation = %+v", c)
		}
		open, _ := o.st.BillingProblems(false)
		var detail string
		for _, p := range open {
			if p.Reason == problemRestoreAfterRenewal {
				detail = p.Detail
			}
		}
		if want := fmt.Sprintf("item %s is at 3, the renewal billed 1", o.packItem(t, "sub_1", "apps").ItemID); detail != want {
			t.Fatalf("problems = %+v, want %q", open, want)
		}
		if v, l := o.invoiceLookups(); v != 1 || l != 1 {
			t.Fatalf("invoice lookups = %d pages, %d line pages, want one lookup", v, l)
		}
		if o.fake.Writes() != 4 {
			t.Fatalf("writes = %d, want the handler's", o.fake.Writes())
		}
		// Later observations neither re-read the invoice nor re-flag.
		o.pass(billingNow.Add(time.Hour))
		if v, l := o.invoiceLookups(); v != 1 || l != 1 {
			t.Fatalf("a flagged obligation was read again: %d %d", v, l)
		}
		_ = op
	})
	t.Run("applies_after_first_observation", func(t *testing.T) {
		o := newRestoreFixture(t)
		o.observe()
		op := o.restoreOp(t, "op_1", "sub_1")
		// Lost, and still processing through three retries (six requests);
		// it lands as the first observation's last request (two sync reads,
		// an invoice page and a line page) is answered.
		o.fake.CompleteLater(10)
		if out, _, err := o.send(t, op); err != nil || out.State != opUnresolved {
			t.Fatalf("outcome = %+v %v", out, err)
		}
		if err := o.fake.Renew("sub_1"); err != nil {
			t.Fatal(err)
		}
		o.pass(billingNow)
		c := o.check(t, "op_1")
		if c.State != restoreOpen || c.Baseline[c.Price] != 1 {
			t.Fatalf("after the first observation: %+v", c)
		}
		if o.packItem(t, "sub_1", "apps").Quantity != 3 {
			t.Fatal("the delayed apply did not land")
		}
		o.pass(billingNow.Add(time.Hour))
		if c := o.check(t, "op_1"); c.State != restoreFlagged {
			t.Fatalf("after the delayed apply: %+v", c)
		}
		if got := o.openProblems(t); !slices.Contains(got, problemRestoreAfterRenewal) {
			t.Fatalf("problems = %v", got)
		}
		if v, l := o.invoiceLookups(); v != 1 || l != 1 {
			t.Fatalf("invoice lookups = %d %d", v, l)
		}
		if o.fake.Writes() != 4 {
			t.Fatalf("writes = %d", o.fake.Writes())
		}
	})
}

func TestRestoreCheckSurvivesInvoiceReadFailure(t *testing.T) {
	o := newRestoreFixture(t)
	o.heldRestore(t, "op_1", "sub_1")
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	o.fake.InvoiceReadFails(2)
	for i := 1; i <= 2; i++ {
		o.pass(billingNow.Add(time.Duration(i) * time.Hour))
		c := o.check(t, "op_1")
		if c.State != restoreOpen || c.Attempts != i || c.LastError == "" || c.Baseline != nil {
			t.Fatalf("observation %d: %+v", i, c)
		}
	}
	o.pass(billingNow.Add(3 * time.Hour))
	if c := o.check(t, "op_1"); c.State != restoreFlagged || c.Attempts != 2 {
		t.Fatalf("third observation: %+v", c)
	}
	if v, l := o.invoiceLookups(); v != 3 || l != 1 {
		t.Fatalf("invoice lookups = %d %d", v, l)
	}
}

func TestRestoreCheckSurvivesCrashAfterSync(t *testing.T) {
	o := newRestoreFixture(t)
	o.heldRestore(t, "op_1", "sub_1")
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	// The read is applied and saved (the row now records the new period),
	// then the console dies before the check.
	prev, _ := o.st.BillingAccount(o.acct.ID)
	sub, err := o.fake.Subscription(context.Background(), "sub_1")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.srv.applyBillingRead(context.Background(), o.acct, prev, sub, billingNow); err != nil {
		t.Fatal(err)
	}
	if b, _ := o.st.BillingAccount(o.acct.ID); !b.PaidPeriodEnd.Equal(sub.PeriodEnd) {
		t.Fatalf("row = %+v", b)
	}
	if c := o.check(t, "op_1"); c.State != restoreOpen || c.Baseline != nil {
		t.Fatalf("obligation before the crash: %+v", c)
	}
	o.restart(t)
	// The restore pass selects open obligations, not period changes.
	o.srv.billingRestorePass(o.srv.billingClock(context.Background()), billingNow.Add(time.Hour), map[string]bool{})
	if c := o.check(t, "op_1"); c.State != restoreFlagged {
		t.Fatalf("after the restart: %+v", c)
	}
}

func TestRestoreCheckBaselineIgnoresLaterInvoices(t *testing.T) {
	t.Run("stored_baseline", func(t *testing.T) {
		o := newRestoreFixture(t)
		op := o.restoreOp(t, "op_1", "sub_1")
		o.unresolved(t, op)
		if err := o.fake.Renew("sub_1"); err != nil {
			t.Fatal(err)
		}
		o.pass(billingNow)
		c := o.check(t, "op_1")
		if c.State != restoreOpen || c.Baseline[c.Price] != 1 {
			t.Fatalf("after the first observation: %+v", c)
		}
		// A proration invoice replaces the latest invoice, and the request
		// lands late.
		o.fake.AddInvoice(&billingtest.Invoice{Subscription: "sub_1", Reason: billingtest.ReasonUpdate, PeriodStart: o.providerClock(),
			Lines: []billing.Item{{PriceID: c.Price, Quantity: 3}}})
		o.setQuantity("sub_1", c.Price, 3)
		o.pass(billingNow.Add(time.Hour))
		c = o.check(t, "op_1")
		if c.State != restoreFlagged || c.Baseline[c.Price] != 1 {
			t.Fatalf("after the late apply: %+v", c)
		}
		if v, l := o.invoiceLookups(); v != 1 || l != 1 {
			t.Fatalf("invoice lookups = %d %d, want the baseline read only", v, l)
		}
	})
	t.Run("explained_by_a_new_period_op", func(t *testing.T) {
		// The restore lands late (1 -> 3, the renewal billed 1) and the
		// baseline read fails at that observation, so the obligation stays
		// open with the operation applied in the new period. The owner then
		// reduces to 1 and buys 4: the charge started at the baseline and
		// reaches the quantity, so it explains the raise and nothing is free.
		o := newRestoreFixture(t)
		o.heldRestore(t, "op_1", "sub_1")
		if err := o.fake.Renew("sub_1"); err != nil {
			t.Fatal(err)
		}
		o.fake.InvoiceReadFails(1)
		o.pass(billingNow)
		if c := o.check(t, "op_1"); c.State != restoreOpen || c.Attempts != 1 || o.op(t, "op_1").State != opApplied {
			t.Fatalf("after the failed baseline read: %+v op %+v", c, o.op(t, "op_1"))
		}
		o.fresh()
		o.observe()
		if out, _, err := o.send(t, o.packOp(t, "op_2", "sub_1", "apps", 1, billing.ProrateNone, opPack)); err != nil || out.State != opApplied {
			t.Fatalf("reduction = %+v %v", out, err)
		}
		o.observe()
		if out, _, err := o.send(t, o.packOp(t, "op_3", "sub_1", "apps", 4, billing.ProrateNow, opPack)); err != nil || out.State != opApplied {
			t.Fatalf("charge = %+v %v", out, err)
		}
		if row := o.op(t, "op_3"); row.StartQuantity == nil || *row.StartQuantity != 1 {
			t.Fatalf("op_3 started at %v, want 1", row.StartQuantity)
		}
		o.pass(billingNow.Add(time.Hour))
		if c := o.check(t, "op_1"); c.State != restoreClear || c.Baseline[c.Price] != 1 {
			t.Fatalf("explained raise flagged: %+v", c)
		}
		if got := o.openProblems(t); slices.Contains(got, problemRestoreAfterRenewal) {
			t.Fatalf("problems = %v", got)
		}
	})
}

// The reviewer's sequence: the restore lands late (1 -> 3) after the
// renewal billed 1, the baseline read fails at that observation, and the
// owner then buys one more (3 -> 4). The charge started above the baseline,
// so it explains only its own step: the late restore under it is flagged.
func TestLateRestoreThenChargeStillFlags(t *testing.T) {
	o := newRestoreFixture(t)
	o.heldRestore(t, "op_1", "sub_1")
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	o.fake.InvoiceReadFails(1)
	o.pass(billingNow)
	if c := o.check(t, "op_1"); c.State != restoreOpen || c.Attempts != 1 {
		t.Fatalf("after the failed baseline read: %+v", c)
	}
	o.fresh()
	o.observe()
	if out, _, err := o.send(t, o.packOp(t, "op_2", "sub_1", "apps", 4, billing.ProrateNow, opPack)); err != nil || out.State != opApplied {
		t.Fatalf("charge = %+v %v", out, err)
	}
	if row := o.op(t, "op_2"); row.StartQuantity == nil || *row.StartQuantity != 3 {
		t.Fatalf("op_2 started at %v, want 3", row.StartQuantity)
	}
	o.pass(billingNow.Add(time.Hour))
	c := o.check(t, "op_1")
	if c.State != restoreFlagged || c.Baseline[c.Price] != 1 {
		t.Fatalf("obligation = %+v", c)
	}
	open, _ := o.st.BillingProblems(false)
	want := fmt.Sprintf("item %s is at 4, the renewal billed 1", o.packItem(t, "sub_1", "apps").ItemID)
	found := false
	for _, p := range open {
		found = found || (p.Reason == problemRestoreAfterRenewal && p.Detail == want)
	}
	if !found {
		t.Fatalf("problems = %+v, want %q", open, want)
	}
}

// dropStartColumn turns the store back into one created before
// start_quantity existed, then runs the migration again, so every row
// present gets the column's default as an old store would.
func dropStartColumn(t *testing.T, st *Store) {
	t.Helper()
	if _, err := st.db.Exec(`ALTER TABLE billing_operations DROP COLUMN start_quantity`); err != nil {
		t.Fatal(err)
	}
	if err := st.migrateBillingOperations(); err != nil {
		t.Fatal(err)
	}
}

// The re-review's case: a charge from 3 to 4 applied over a renewal that
// billed 1, on a store migrated after the charge was recorded. Its start is
// unknown, and an unknown start explains nothing: the late restore under it
// is flagged.
func TestMigratedStartNeverExplains(t *testing.T) {
	o := newRestoreFixture(t)
	o.heldRestore(t, "op_1", "sub_1")
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	o.fake.InvoiceReadFails(1)
	o.pass(billingNow)
	if c := o.check(t, "op_1"); c.State != restoreOpen || c.Attempts != 1 {
		t.Fatalf("after the failed baseline read: %+v", c)
	}
	o.fresh()
	o.observe()
	if out, _, err := o.send(t, o.packOp(t, "op_2", "sub_1", "apps", 4, billing.ProrateNow, opPack)); err != nil || out.State != opApplied {
		t.Fatalf("charge = %+v %v", out, err)
	}
	dropStartColumn(t, o.st)
	if row := o.op(t, "op_2"); row.StartQuantity != nil {
		t.Fatalf("migrated start = %d, want unknown", *row.StartQuantity)
	}
	o.pass(billingNow.Add(time.Hour))
	if c := o.check(t, "op_1"); c.State != restoreFlagged || c.Baseline[c.Price] != 1 {
		t.Fatalf("obligation = %+v", c)
	}
	if got := o.openProblems(t); !slices.Contains(got, problemRestoreAfterRenewal) {
		t.Fatalf("problems = %v", got)
	}
}

// An applied operation explains a raise above the baseline only with a
// recorded start at or below it; a recorded 0 (a new item) is evidence, an
// unknown start never is.
func TestRaiseExplainedNeedsAKnownStart(t *testing.T) {
	o := newRestoreFixture(t)
	cases := []struct {
		name            string
		start           *int64
		baseline, after int64
		want            bool
	}{
		{"recorded zero, a new item", knownStart(0), 0, 4, true},
		{"recorded zero under the baseline", knownStart(0), 1, 4, true},
		{"recorded at the baseline", knownStart(1), 1, 4, true},
		{"recorded above the baseline", knownStart(3), 1, 4, false},
		{"unknown", nil, 1, 4, false},
		{"unknown, baseline zero", nil, 0, 4, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sub := fmt.Sprintf("sub_raise_%d", i)
			op := billingOp{ID: "op_" + sub, AccountID: o.acct.ID, Subscription: sub, Kind: opPack, PeriodEnd: periodEnd.AddDate(1, 0, 0),
				Target: opTarget{Quantities: map[string]int64{"price_x": tc.after}}, StartQuantity: tc.start,
				Prepared:    billing.Prepared{Kind: billing.PreparedChange, Method: "POST", Path: "/x", Key: "op:" + sub},
				FirstSentAt: periodEnd.Add(time.Hour), CreatedAt: billingNow, State: opApplied}
			if err := o.st.BeginBillingOp(op); err != nil {
				t.Fatal(err)
			}
			got, err := o.srv.raiseExplained(sub, "price_x", periodEnd, tc.baseline, tc.after)
			if err != nil || got != tc.want {
				t.Fatalf("explained = %v %v, want %v", got, err, tc.want)
			}
		})
	}
}

// The column's default is the unknown start, for a new store's rows written
// without one and for an old store's rows on migration; a recorded 0 reads
// back as 0.
func TestStartQuantityColumnDefaultsToUnknown(t *testing.T) {
	o := newRestoreFixture(t)
	if _, err := o.st.db.Exec(`INSERT INTO billing_operations (id, account_id, subscription, kind, period_end, target, prepared, state, created_at)
 VALUES ('op_raw', ?, 'sub_raw', 'pack', 0, '{}', '{}', 'applied', 0)`, o.acct.ID); err != nil {
		t.Fatal(err)
	}
	zero := billingOp{ID: "op_zero", AccountID: o.acct.ID, Subscription: "sub_zero", Kind: opPack,
		Target: opTarget{Quantities: map[string]int64{"price_x": 2}}, StartQuantity: knownStart(0),
		Prepared: billing.Prepared{Kind: billing.PreparedChange, Method: "POST", Path: "/x", Key: "op:zero"}, State: opApplied}
	if err := o.st.BeginBillingOp(zero); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		if row := o.op(t, "op_raw"); row.StartQuantity != nil {
			t.Fatalf("%s: a row written without a start reads %d, want unknown", when, *row.StartQuantity)
		}
		if row := o.op(t, "op_zero"); row.StartQuantity == nil || *row.StartQuantity != 0 {
			t.Fatalf("%s: a recorded 0 reads %v", when, row.StartQuantity)
		}
	}
	check("new store")
	dropStartColumn(t, o.st)
	if row := o.op(t, "op_zero"); row.StartQuantity != nil {
		t.Fatalf("after migration: start = %d, want unknown (the old store had no column)", *row.StartQuantity)
	}
	if row := o.op(t, "op_raw"); row.StartQuantity != nil {
		t.Fatalf("after migration: start = %d, want unknown", *row.StartQuantity)
	}
}

// Invariant 4's backstop: sendOpLocked refuses a restore's first send inside
// the margin, writing and sending nothing.
func TestRestoreRefusedNearRenewalInSend(t *testing.T) {
	o := newRestoreFixture(t)
	s := o.sub("sub_1")
	s.PeriodEnd = o.providerClock().Add(restoreMargin - time.Hour)
	o.put(s)
	if err := o.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	o.reset()
	o.observe()
	op := o.restoreOp(t, "op_1", "sub_1")
	var refusal billingRefusal
	_, _, err := o.send(t, op)
	if !errors.As(err, &refusal) || refusal.Key != "change.near_renewal" {
		t.Fatalf("err = %v, want the change.near_renewal refusal", err)
	}
	if row, err := o.st.BillingOp("op_1"); err != nil || row != nil {
		t.Fatalf("an op was written: %+v %v", row, err)
	}
	if len(o.counts()) != 0 {
		t.Fatalf("calls = %v, want none", o.counts())
	}
	// Just outside the margin it goes.
	s.PeriodEnd = o.providerClock().Add(restoreMargin + time.Hour)
	o.put(s)
	if err := o.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	o.observe()
	if out, _, err := o.send(t, o.restoreOp(t, "op_2", "sub_1")); err != nil || out.State != opApplied {
		t.Fatalf("outside the margin: %+v %v", out, err)
	}
}

// R1's deadline is unconditional: an obligation whose period never moves
// (the subscription ended at its period end) still stalls.
func TestRestoreStallsWhenPeriodNeverMoves(t *testing.T) {
	o := newRestoreFixture(t)
	o.unresolved(t, o.restoreOp(t, "op_1", "sub_1"))
	s := o.sub("sub_1")
	s.CancelAtPeriodEnd = true
	o.put(s)
	if err := o.fake.Renew("sub_1"); err != nil { // ends instead of renewing
		t.Fatal(err)
	}
	o.pass(billingNow)
	if p := o.plan(t); p != "free" {
		t.Fatalf("plan after the end = %q", p)
	}
	if c := o.check(t, "op_1"); c.State != restoreOpen || !c.StalledAt.IsZero() {
		t.Fatalf("stalled early: %+v", c)
	}
	o.fake.AdvanceProvider(restoreStallAfter + time.Minute)
	o.pass(billingNow.Add(time.Hour))
	if got := o.openProblems(t); !slices.Contains(got, problemRestoreCheckStalled) {
		t.Fatalf("problems = %v", got)
	}
	if c := o.check(t, "op_1"); c.State != restoreOpen || !c.StalledAt.Equal(o.providerClock()) {
		t.Fatalf("obligation = %+v, want stalled_at at provider time %v", c, o.providerClock())
	}
	// The problem is stamped with the console's clock, as every problem is;
	// only stalled_at carries provider time.
	all, _ := o.st.BillingProblems(false)
	for _, p := range all {
		if p.Reason == problemRestoreCheckStalled && !p.OpenedAt.Equal(billingNow.Add(time.Hour)) {
			t.Fatalf("stall problem opened_at = %v, want the console's %v", p.OpenedAt, billingNow.Add(time.Hour))
		}
	}
	if o.fake.Writes() != 0 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
}

// And one whose subscription the provider no longer has.
func TestRestoreStallsWhenSubscriptionMissing(t *testing.T) {
	o := newRestoreFixture(t)
	o.unresolved(t, o.restoreOp(t, "op_1", "sub_1"))
	o.fake.Lock()
	delete(o.fake.Subs, "sub_1")
	o.fake.Unlock()
	o.fake.SetProviderClock(periodEnd.Add(restoreStallAfter - time.Hour))
	o.pass(billingNow)
	got := o.openProblems(t)
	if !slices.Contains(got, problemSubscriptionMissing) || slices.Contains(got, problemRestoreCheckStalled) {
		t.Fatalf("problems = %v", got)
	}
	o.fake.SetProviderClock(periodEnd.Add(restoreStallAfter + time.Minute))
	o.pass(billingNow.Add(time.Hour))
	if got := o.openProblems(t); !slices.Contains(got, problemRestoreCheckStalled) {
		t.Fatalf("problems = %v", got)
	}
	if c := o.check(t, "op_1"); c.State != restoreOpen || !c.StalledAt.Equal(o.providerClock()) {
		t.Fatalf("obligation = %+v", c)
	}
}

// The restore pass pages its obligations.
func TestRestorePassPagesObligations(t *testing.T) {
	o := newRestoreFixture(t)
	o.secondAccount(t)
	old := billingSyncBatch
	billingSyncBatch = 1
	t.Cleanup(func() { billingSyncBatch = old })
	for _, id := range []string{"sub_1", "sub_2"} {
		o.unresolved(t, o.restoreOp(t, "op_"+id, id))
		if err := o.fake.Renew(id); err != nil {
			t.Fatal(err)
		}
	}
	o.srv.billingRestorePass(o.srv.billingClock(context.Background()), billingNow, map[string]bool{})
	for _, id := range []string{"op_sub_1", "op_sub_2"} {
		if c := o.check(t, id); c.Baseline == nil {
			t.Fatalf("%s not checked: %+v", id, c)
		}
	}
}

func TestRestoreCheckStalls(t *testing.T) {
	o := newRestoreFixture(t)
	o.heldRestore(t, "op_1", "sub_1")
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	o.fake.InvoiceReadFails(100)
	o.fake.AdvanceProvider(6 * 24 * time.Hour)
	o.pass(billingNow)
	if got := o.openProblems(t); slices.Contains(got, problemRestoreCheckStalled) {
		t.Fatalf("stalled early: %v", got)
	}
	o.fake.AdvanceProvider(24*time.Hour + time.Minute)
	o.pass(billingNow.Add(time.Hour))
	if got := o.openProblems(t); !slices.Contains(got, problemRestoreCheckStalled) {
		t.Fatalf("problems = %v", got)
	}
	c := o.check(t, "op_1")
	if c.State != restoreOpen || !c.StalledAt.Equal(o.providerClock()) || c.Attempts != 2 {
		t.Fatalf("obligation = %+v", c)
	}
	// Still retried: the next observation reads the invoice again.
	o.pass(billingNow.Add(2 * time.Hour))
	if c := o.check(t, "op_1"); c.Attempts != 3 || c.State != restoreOpen {
		t.Fatalf("obligation = %+v", c)
	}
}

func TestRestoreStallUsesProviderTime(t *testing.T) {
	o := newRestoreFixture(t)
	o.secondAccount(t)
	o.heldRestore(t, "op_1", "sub_1")
	o.heldRestore(t, "op_2", "sub_2")
	for _, id := range []string{"sub_1", "sub_2"} {
		if err := o.fake.Renew(id); err != nil {
			t.Fatal(err)
		}
	}
	o.fake.InvoiceReadFails(100)
	deadline := periodEnd.Add(7 * 24 * time.Hour)
	behind := func() time.Time { return o.providerClock().Add(-14 * 24 * time.Hour) }
	ahead := func() time.Time { return o.providerClock().Add(14 * 24 * time.Hour) }
	observe := func(now1, now2 time.Time) {
		if err := o.srv.syncSubscription(context.Background(), "sub_1", now1); err != nil {
			t.Fatal(err)
		}
		if err := o.srv.syncSubscription(context.Background(), "sub_2", now2); err != nil {
			t.Fatal(err)
		}
	}
	o.fake.AdvanceProvider(6 * 24 * time.Hour)
	observe(behind(), ahead())
	if got := o.openProblems(t); slices.Contains(got, problemRestoreCheckStalled) {
		t.Fatalf("a console clock 14 days ahead stalled early: %v", got)
	}
	// The clock is corrected and the console restarted: the deadline is the
	// provider's and does not move.
	o.restart(t)
	o.fake.AdvanceProvider(23 * time.Hour)
	observe(o.providerClock(), o.providerClock())
	if got := o.openProblems(t); slices.Contains(got, problemRestoreCheckStalled) {
		t.Fatalf("stalled before the provider deadline: %v", got)
	}
	o.fake.AdvanceProvider(time.Hour + time.Minute)
	observe(behind(), ahead())
	open, _ := o.st.BillingProblems(false)
	stalled := 0
	for _, p := range open {
		if p.Reason == problemRestoreCheckStalled {
			stalled++
		}
	}
	if stalled != 2 {
		t.Fatalf("stalled problems = %d of %+v", stalled, open)
	}
	for _, id := range []string{"op_1", "op_2"} {
		if c := o.check(t, id); !c.StalledAt.After(deadline) || c.StalledAt.Sub(deadline) > 2*time.Minute {
			t.Fatalf("%s stalled at %v, deadline %v", id, c.StalledAt, deadline)
		}
	}
}

func TestFlagAndProblemCommitTogether(t *testing.T) {
	o := newRestoreFixture(t)
	o.heldRestore(t, "op_1", "sub_1")
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.db.Exec(`CREATE TRIGGER fail_problem BEFORE INSERT ON billing_problems BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	o.pass(billingNow)
	if c := o.check(t, "op_1"); c.State != restoreOpen || c.Baseline[c.Price] != 1 {
		t.Fatalf("obligation with the problem write failing: %+v", c)
	}
	if got := o.openProblems(t); len(got) != 0 {
		t.Fatalf("problems = %v", got)
	}
	if _, err := o.st.db.Exec(`DROP TRIGGER fail_problem`); err != nil {
		t.Fatal(err)
	}
	o.restart(t)
	o.pass(billingNow.Add(time.Hour))
	if c := o.check(t, "op_1"); c.State != restoreFlagged {
		t.Fatalf("obligation = %+v", c)
	}
	if got := o.openProblems(t); !slices.Contains(got, problemRestoreAfterRenewal) {
		t.Fatalf("problems = %v", got)
	}
	if v, _ := o.invoiceLookups(); v != 1 {
		t.Fatalf("the baseline was read %d times", v)
	}
}

func TestLateRestoreNotFlaggedWhenBilled(t *testing.T) {
	o := newRestoreFixture(t)
	o.observe()
	op := o.restoreOp(t, "op_1", "sub_1")
	o.fake.CrashAfterSend = true // applied in this period; the console never recorded it
	if _, _, err := o.send(t, op); err == nil {
		t.Fatal("expected the crash")
	}
	if err := o.fake.Renew("sub_1"); err != nil { // the renewal bills 3
		t.Fatal(err)
	}
	o.restart(t)
	o.pass(billingNow)
	if row := o.op(t, "op_1"); row.State != opApplied || row.AppliedPeriodEnd.Equal(periodEnd) {
		t.Fatalf("row = %+v", row)
	}
	if c := o.check(t, "op_1"); c.State != restoreClear || c.Baseline[c.Price] != 3 {
		t.Fatalf("obligation = %+v", c)
	}
	if got := o.openProblems(t); len(got) != 0 {
		t.Fatalf("problems = %v", got)
	}
	if o.fake.Writes() != 1 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
}

// Three decisions on one account, all needing provider time, within 60 s of
// one probe: two stall decisions and one escalation.
func TestPassSharesAFreshObservation(t *testing.T) {
	o := newRestoreFixture(t)
	price := o.packItem(t, "sub_1", "apps").PriceID
	p2 := periodEnd.AddDate(1, 0, 0)
	for _, id := range []string{"op_a", "op_b"} {
		op := o.restoreOp(t, id, "sub_1")
		op.FirstSentAt, op.State = o.providerClock(), opSending
		if err := o.st.BeginBillingOp(op); err != nil {
			t.Fatal(err)
		}
		// Applied, but only seen in the next period: the obligation stays open.
		if err := o.st.MarkOpApplied(id, p2, billingNow); err != nil {
			t.Fatal(err)
		}
	}
	indeterminate := o.packOp(t, "op_c", "sub_1", "apps", 4, billing.ProrateNow, opPack)
	o.unresolved(t, indeterminate)
	if err := o.st.PutBillingOpState("op_c", opUnresolved, true, billingNow); err != nil {
		t.Fatal(err)
	}
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	o.setQuantity("sub_1", price, 1)
	o.fake.InvoiceReadFails(100)
	o.headerlessReads(true)
	o.pass(billingNow)
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2, "RenewalInvoice": 2, "ClockProbe": 1})
	if got := o.openProblems(t); !slices.Equal(got, []string{problemOperationUnresolved}) {
		t.Fatalf("problems = %v", got)
	}
	for _, id := range []string{"op_a", "op_b"} {
		if c := o.check(t, id); c.State != restoreOpen || c.Attempts != 1 {
			t.Fatalf("%s: %+v", id, c)
		}
	}
}

// The second account's invoice pages are slow and headerless: by its stall
// decision the round's observation is 80 s old, so it probes again.
func TestPassProbesAgainAfterExpiry(t *testing.T) {
	o := newRestoreFixture(t)
	o.secondAccount(t)
	for _, id := range []string{"sub_1", "sub_2"} {
		o.unresolved(t, o.restoreOp(t, "op_"+id, id))
		if err := o.fake.Renew(id); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 6; i++ {
		o.fake.AddInvoice(&billingtest.Invoice{Subscription: "sub_2", Reason: billingtest.ReasonUpdate, PeriodStart: o.providerClock().Add(time.Duration(i+1) * time.Hour)})
	}
	o.fake.PageSize = 1
	decoy := &billing.ClockRecorder{Monotonic: func() time.Duration { o.fake.AdvanceMonotonic(10 * time.Second); return o.fake.Monotonic() }}
	o.srv.billing.cfg.Provider = stripDates{Provider: o.fake, reads: true, invoices: true, decoy: decoy, decoyFor: "sub_2"}
	o.pass(billingNow)
	c := o.counts()
	if c["ClockProbe"] != 2 {
		t.Fatalf("CallsBy = %v, want two probes", c)
	}
	if c["RenewalInvoice"] != 8 || c["RenewalInvoiceLines"] != 4 {
		t.Fatalf("CallsBy = %v, want 1 + 7 invoice pages and two line pages per renewal invoice", c)
	}
	for _, id := range []string{"op_sub_1", "op_sub_2"} {
		if ch := o.check(t, id); ch.State != restoreOpen || ch.Baseline == nil {
			t.Fatalf("%s: %+v", id, ch)
		}
	}
}

// The restore_after_renewal and restore_check_stalled problems are closed
// while the subscription is live: the operator has fixed the quantity in the
// Dashboard.
func TestRestoreProblemsCloseWhileLive(t *testing.T) {
	o := newRestoreFixture(t)
	o.heldRestore(t, "op_1", "sub_1")
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	o.pass(billingNow)
	open, _ := o.st.BillingProblems(false)
	operator := planOperatorToken(t, o.consoleFixture, "ops@keymail.dev", "code-billing-restore-close")
	for _, p := range open {
		if p.Reason != problemRestoreAfterRenewal {
			continue
		}
		if status, out := postJSON(t, billingCloseURL(o.consoleFixture, p.ID), map[string]any{"note": "reduced in the dashboard"}, operator); status != http.StatusOK {
			t.Fatalf("close %s: %d %v", p.Reason, status, out)
		}
	}
	if got := o.openProblems(t); slices.Contains(got, problemRestoreAfterRenewal) {
		t.Fatalf("problems = %v", got)
	}
	if !strings.Contains(billingCopyStillLive, "live") {
		t.Fatal("copy drifted")
	}
}
