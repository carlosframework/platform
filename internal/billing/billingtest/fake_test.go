package billingtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func newFake(t *testing.T) *Fake {
	t.Helper()
	f := New()
	f.SetProviderClock(t0)
	return f
}

// seedSub puts a live, paid subscription with a plan item and two apps
// packs on the Fake, its period ending six months after t0.
func seedSub(f *Fake, id, customer string) *billing.Subscription {
	s := &billing.Subscription{
		ID: id, Customer: customer, Account: "bab", ProviderStatus: "active",
		State: billing.StatePaid, Live: true, Currency: "usd", PeriodEnd: t0.AddDate(0, 6, 0),
		ItemsComplete: true,
		Items: []billing.Item{
			{ItemID: "si_plan", PriceID: "price_plan", Quantity: 1, Currency: "usd"},
			{ItemID: "si_apps", PriceID: "price_apps", Quantity: 2, Currency: "usd"},
		},
	}
	f.Subs[id] = s
	return s
}

func prepareApps(t *testing.T, f *Fake, sub string, qty int64, pr billing.Proration, key string) billing.Prepared {
	t.Helper()
	p, err := f.PrepareChange(billing.ChangeRequest{
		Subscription: sub, Proration: pr, ProrationDate: t0, IdempotencyKey: key,
		Items: []billing.ItemChange{{ItemID: "si_apps", Quantity: qty}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func appsQty(t *testing.T, f *Fake, sub string) int64 {
	t.Helper()
	f.Lock()
	defer f.Unlock()
	for _, it := range f.Subs[sub].Items {
		if it.ItemID == "si_apps" {
			return it.Quantity
		}
	}
	t.Fatalf("%s has no apps item", sub)
	return 0
}

func resultApps(t *testing.T, r billing.Result) int64 {
	t.Helper()
	if r.Subscription == nil {
		t.Fatal("result has no subscription")
	}
	for _, it := range r.Subscription.Items {
		if it.ItemID == "si_apps" {
			return it.Quantity
		}
	}
	t.Fatal("result has no apps item")
	return 0
}

func TestFakePreparedIdempotency(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	ctx := context.Background()

	p := prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1")
	again := prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1")
	if !bytes.Equal(p.Body, again.Body) || p.Path != again.Path || p.Method != again.Method || p.Key != "op:1" || p.Kind != billing.PreparedChange {
		t.Fatalf("Prepare is not canonical: %+v vs %+v", p, again)
	}

	r, err := f.Send(ctx, p)
	if err != nil || r.Replayed || resultApps(t, r) != 3 || !r.ProviderTime.Equal(t0) {
		t.Fatalf("first send = %+v, %v", r, err)
	}
	// Something else moves the item; a resend replays the stored answer and
	// applies nothing.
	f.Lock()
	f.Subs["sub_1"].Items[1].Quantity = 5
	f.Unlock()
	r, err = f.Send(ctx, p)
	if err != nil || !r.Replayed || resultApps(t, r) != 3 {
		t.Fatalf("resend = %+v, %v", r, err)
	}
	if got := appsQty(t, f, "sub_1"); got != 5 {
		t.Fatalf("a replay re-applied: apps = %d", got)
	}

	// The same key with other bytes is an idempotency error, nothing applied.
	other := prepareApps(t, f, "sub_1", 4, billing.ProrateNone, "op:1")
	if _, err := f.Send(ctx, other); !errors.Is(err, billing.ErrIdempotencyMismatch) || !errors.Is(err, ErrKeyReused) || errors.Is(err, billing.ErrRefused) {
		t.Fatalf("other body under the key: err = %v, want ErrIdempotencyMismatch and not ErrRefused", err)
	}
	if got := appsQty(t, f, "sub_1"); got != 5 {
		t.Fatalf("a mismatch applied: apps = %d", got)
	}
	if f.CallsBy["Send"] != 3 || len(f.Sent) != 3 || !bytes.Equal(f.Sent[2].Body, other.Body) {
		t.Fatalf("CallsBy = %v, Sent = %d", f.CallsBy, len(f.Sent))
	}

	if _, err := f.PrepareChange(billing.ChangeRequest{Subscription: "sub_1", Proration: billing.ProrateNone,
		Items: []billing.ItemChange{{ItemID: "si_apps", Quantity: 1}}}); err == nil {
		t.Error("a change with no key was prepared")
	}
	if _, err := f.PrepareChange(billing.ChangeRequest{Subscription: "sub_1", Proration: "sometime", IdempotencyKey: "op:2",
		Items: []billing.ItemChange{{ItemID: "si_apps", Quantity: 1}}}); err == nil {
		t.Error("a change with an unknown proration was prepared")
	}
}

func TestFakeCompleteLater(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	rec := f.Recorder()
	ctx := billing.WithClock(context.Background(), rec)

	// The write lands after one more call: the read straight after the
	// uncertain return is negative, the next is positive.
	f.CompleteLater(1)
	p := prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1")
	if _, err := f.Send(ctx, p); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("send: err = %v, want ErrNoResponse", err)
	}
	if _, err := rec.Now(); !errors.Is(err, billing.ErrNoProviderTime) {
		t.Fatalf("a lost response gave a Date: %v", err)
	}
	s, err := f.Subscription(ctx, "sub_1")
	if err != nil || s.Items[1].Quantity != 2 {
		t.Fatalf("first read = %+v, %v; want the old quantity", s, err)
	}
	if s, _ := f.Subscription(ctx, "sub_1"); s.Items[1].Quantity != 3 {
		t.Fatalf("second read: apps = %d, want 3", s.Items[1].Quantity)
	}
	r, err := f.Send(ctx, p)
	if err != nil || !r.Replayed {
		t.Fatalf("resend after landing = %+v, %v", r, err)
	}

	// While it is still executing, a resend under the key is a 409.
	f.CompleteLater(2)
	p2 := prepareApps(t, f, "sub_1", 4, billing.ProrateNone, "op:2")
	if _, err := f.Send(ctx, p2); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("send 2: %v", err)
	}
	if _, err := f.Send(ctx, p2); !errors.Is(err, billing.ErrInFlight) {
		t.Fatalf("resend while executing: err = %v, want ErrInFlight", err)
	}
	if s, _ := f.Subscription(ctx, "sub_1"); s.Items[1].Quantity != 3 {
		t.Fatalf("landed early: apps = %d", s.Items[1].Quantity)
	}
	if s, _ := f.Subscription(ctx, "sub_1"); s.Items[1].Quantity != 4 {
		t.Fatalf("never landed: apps = %d", s.Items[1].Quantity)
	}
	if r, err := f.Send(ctx, p2); err != nil || !r.Replayed {
		t.Fatalf("resend 2 = %+v, %v", r, err)
	}
}

func TestFakeCached500(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	rec := f.Recorder()
	ctx := billing.WithClock(context.Background(), rec)

	f.Cached500Before = true
	p := prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1")
	if _, err := f.Send(ctx, p); !errors.Is(err, billing.ErrIndeterminate) {
		t.Fatalf("500 before: err = %v", err)
	}
	if _, err := rec.Now(); err != nil {
		t.Fatalf("a 500 is a response with a Date: %v", err)
	}
	r, err := f.Send(ctx, p)
	if !errors.Is(err, billing.ErrIndeterminate) || !r.Replayed {
		t.Fatalf("resend after a cached 500 = %+v, %v; want the 500 again, replayed", r, err)
	}
	if got := appsQty(t, f, "sub_1"); got != 2 {
		t.Fatalf("500 before applied: apps = %d", got)
	}
	if f.Cached500Before {
		t.Error("Cached500Before is one-shot")
	}

	f.Cached500After = true
	p2 := prepareApps(t, f, "sub_1", 4, billing.ProrateNone, "op:2")
	if _, err := f.Send(ctx, p2); !errors.Is(err, billing.ErrIndeterminate) {
		t.Fatalf("500 after: err = %v", err)
	}
	if got := appsQty(t, f, "sub_1"); got != 4 {
		t.Fatalf("500 after did not apply: apps = %d", got)
	}
	if r, err := f.Send(ctx, p2); !errors.Is(err, billing.ErrIndeterminate) || !r.Replayed {
		t.Fatalf("resend after 500 after = %+v, %v", r, err)
	}
}

func TestFakeInFlightAndRateLimit(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	rec := f.Recorder()
	ctx := billing.WithClock(context.Background(), rec)

	f.RateLimit = 2
	p := prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1")
	for i := range 2 {
		if _, err := f.Send(ctx, p); !errors.Is(err, billing.ErrNotExecuted) {
			t.Fatalf("429 %d: err = %v", i, err)
		}
		if got := appsQty(t, f, "sub_1"); got != 2 {
			t.Fatalf("a 429 applied: apps = %d", got)
		}
	}
	if _, err := rec.Now(); err != nil {
		t.Fatalf("a 429 carries a Date: %v", err)
	}
	if r, err := f.Send(ctx, p); err != nil || r.Replayed || resultApps(t, r) != 3 {
		t.Fatalf("after the 429s = %+v, %v; want a first execution", r, err)
	}

	f.InFlight(1)
	p2 := prepareApps(t, f, "sub_1", 4, billing.ProrateNone, "op:2")
	if _, err := f.Send(ctx, p2); !errors.Is(err, billing.ErrInFlight) {
		t.Fatalf("409: err = %v", err)
	}
	if got := appsQty(t, f, "sub_1"); got != 3 {
		t.Fatalf("a 409 applied: apps = %d", got)
	}
	if r, err := f.Send(ctx, p2); err != nil || r.Replayed || resultApps(t, r) != 4 {
		t.Fatalf("after the 409 = %+v, %v", r, err)
	}
	if f.CallsBy["Send"] != 5 {
		t.Fatalf("CallsBy[Send] = %d, want 5", f.CallsBy["Send"])
	}
}

func TestFakePrune(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	ctx := context.Background()
	p := prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1")
	if _, err := f.Send(ctx, p); err != nil {
		t.Fatal(err)
	}
	f.Lock()
	f.Subs["sub_1"].Items[1].Quantity = 5
	f.Unlock()

	f.AdvanceProvider(23 * time.Hour)
	f.PruneKeysOlderThan(24 * time.Hour)
	if r, err := f.Send(ctx, p); err != nil || !r.Replayed || appsQty(t, f, "sub_1") != 5 {
		t.Fatalf("inside the window: %+v, %v, apps %d", r, err, appsQty(t, f, "sub_1"))
	}

	// Past 24 h the key may be gone: the same bytes execute anew.
	f.AdvanceProvider(2 * time.Hour)
	f.PruneKeysOlderThan(24 * time.Hour)
	if r, err := f.Send(ctx, p); err != nil || r.Replayed || appsQty(t, f, "sub_1") != 3 {
		t.Fatalf("after pruning: %+v, %v, apps %d; want a new execution", r, err, appsQty(t, f, "sub_1"))
	}
	// And a pruned key takes other bytes without complaint.
	f.AdvanceProvider(25 * time.Hour)
	f.PruneKeysOlderThan(24 * time.Hour)
	if _, err := f.Send(ctx, prepareApps(t, f, "sub_1", 6, billing.ProrateNone, "op:1")); err != nil {
		t.Fatalf("other bytes under a pruned key: %v", err)
	}
}

func TestFakePendingPayLaterExpire(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	ctx := context.Background()

	// A declined charge leaves a pending update: nothing granted.
	f.FailPayment = 1
	r, err := f.Send(ctx, prepareApps(t, f, "sub_1", 3, billing.ProrateNow, "op:1"))
	if err != nil {
		t.Fatalf("soft decline: %v", err)
	}
	s := r.Subscription
	if !s.PendingUpdate || !s.Collecting || resultApps(t, r) != 2 || !s.PendingExpires.Equal(t0.Add(23*time.Hour)) {
		t.Fatalf("pending = %+v", s)
	}
	if got, _ := f.Subscription(ctx, "sub_1"); !got.PendingUpdate {
		t.Fatal("a read does not show the pending update")
	}

	// Paid later: applied.
	if err := f.PayPending("sub_1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Subscription(ctx, "sub_1"); got.PendingUpdate || got.Collecting || got.Items[1].Quantity != 3 {
		t.Fatalf("after paying = %+v", got)
	}

	// Expired: dropped.
	f.FailPayment = 1
	if _, err := f.Send(ctx, prepareApps(t, f, "sub_1", 4, billing.ProrateNow, "op:2")); err != nil {
		t.Fatal(err)
	}
	if err := f.ExpirePending("sub_1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Subscription(ctx, "sub_1"); got.PendingUpdate || got.Items[1].Quantity != 3 {
		t.Fatalf("after expiry = %+v", got)
	}

	// It expires on its own once provider time passes PendingExpires.
	f.FailPayment = 1
	if _, err := f.Send(ctx, prepareApps(t, f, "sub_1", 5, billing.ProrateNow, "op:3")); err != nil {
		t.Fatal(err)
	}
	f.AdvanceProvider(23 * time.Hour)
	if got, _ := f.Subscription(ctx, "sub_1"); got.PendingUpdate || got.Items[1].Quantity != 3 {
		t.Fatalf("after 23 h = %+v", got)
	}
	if err := f.PayPending("sub_1"); err == nil {
		t.Error("paid an expired pending update")
	}

	// Within 23 hours of the period end, it expires at the period end.
	s2 := seedSub(f, "sub_2", "cus_2")
	f.Lock()
	s2.PeriodEnd = f.ProviderClock.Add(5 * time.Hour)
	f.FailPayment = 1
	f.Unlock()
	r, err = f.Send(ctx, prepareApps(t, f, "sub_2", 3, billing.ProrateNow, "op:4"))
	if err != nil || !r.Subscription.PendingExpires.Equal(s2.PeriodEnd) {
		t.Fatalf("near the period end = %+v, %v", r.Subscription, err)
	}

	// A hard decline is definite: nothing applied, and the answer is stored.
	f.DeclineHard = 1
	p := prepareApps(t, f, "sub_1", 6, billing.ProrateNow, "op:5")
	if _, err := f.Send(ctx, p); !errors.Is(err, billing.ErrPaymentFailed) {
		t.Fatalf("hard decline: err = %v", err)
	}
	if r, err := f.Send(ctx, p); !errors.Is(err, billing.ErrPaymentFailed) || !r.Replayed {
		t.Fatalf("resend of a decline = %+v, %v", r, err)
	}
	if got := appsQty(t, f, "sub_1"); got != 3 {
		t.Fatalf("a decline applied: apps = %d", got)
	}

	// A paid charge applies at once and writes a proration invoice.
	r, err = f.Send(ctx, prepareApps(t, f, "sub_1", 7, billing.ProrateNow, "op:6"))
	if err != nil || resultApps(t, r) != 7 || r.Subscription.PendingUpdate {
		t.Fatalf("paid charge = %+v, %v", r, err)
	}
}

func TestFakeFailBeforeDeliveryAndLostResponse(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	rec := f.Recorder()
	ctx := billing.WithClock(context.Background(), rec)

	f.FailBeforeDelivery = 1
	p := prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1")
	if _, err := f.Send(ctx, p); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("before delivery: err = %v", err)
	}
	if got := appsQty(t, f, "sub_1"); got != 2 {
		t.Fatalf("an undelivered request applied: apps = %d", got)
	}
	if _, err := rec.Now(); !errors.Is(err, billing.ErrNoProviderTime) {
		t.Fatalf("no response gave a Date: %v", err)
	}
	if r, err := f.Send(ctx, p); err != nil || r.Replayed {
		t.Fatalf("resend after an undelivered request = %+v, %v; want a first execution", r, err)
	}

	f.LoseNextResponse = true
	p2 := prepareApps(t, f, "sub_1", 4, billing.ProrateNone, "op:2")
	if _, err := f.Send(ctx, p2); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("lost response: err = %v", err)
	}
	if got := appsQty(t, f, "sub_1"); got != 4 {
		t.Fatalf("a lost response did not apply: apps = %d", got)
	}
	if r, err := f.Send(ctx, p2); err != nil || !r.Replayed {
		t.Fatalf("resend after a lost response = %+v, %v", r, err)
	}
}

func TestFakeProviderClock(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	console := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	f.SetConsoleClock(console)
	rec := f.Recorder()
	ctx := billing.WithClock(context.Background(), rec)

	s, err := f.Subscription(ctx, "sub_1")
	if err != nil || !s.ProviderTime.Equal(t0) {
		t.Fatalf("read = %+v, %v", s, err)
	}
	f.AdvanceMonotonic(30 * time.Second)
	if now, err := rec.Now(); err != nil || !now.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("Now = %v, %v", now, err)
	}
	f.AdvanceMonotonic(31 * time.Second)
	if _, err := rec.Now(); !errors.Is(err, billing.ErrNoProviderTime) {
		t.Fatalf("stale: %v", err)
	}
	// The three clocks move apart.
	f.AdvanceProvider(time.Hour)
	if !f.ConsoleNow().Equal(console) || f.Monotonic() != 61*time.Second {
		t.Fatalf("console %v mono %v moved with the provider", f.ConsoleNow(), f.Monotonic())
	}
	f.Elapse(10 * time.Second)
	if !f.ConsoleNow().Equal(console.Add(10*time.Second)) || f.Monotonic() != 71*time.Second ||
		!f.ProviderClock.Equal(t0.Add(time.Hour+10*time.Second)) {
		t.Fatal("Elapse moves all three clocks")
	}

	// The probe observes the clock and is counted.
	if err := f.ClockProbe(ctx); err != nil {
		t.Fatal(err)
	}
	if now, err := rec.Now(); err != nil || !now.Equal(f.ProviderClock) {
		t.Fatalf("after the probe: %v, %v", now, err)
	}

	// Headerless: answers, but no Date and no ProviderTime.
	rec2 := f.Recorder()
	ctx2 := billing.WithClock(context.Background(), rec2)
	f.Headerless = true
	if err := f.ClockProbe(ctx2); err != nil {
		t.Fatal(err)
	}
	s, _ = f.Subscription(ctx2, "sub_1")
	r, _ := f.Send(ctx2, prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1"))
	if _, err := rec2.Now(); !errors.Is(err, billing.ErrNoProviderTime) || !s.ProviderTime.IsZero() || !r.ProviderTime.IsZero() {
		t.Fatalf("headerless gave provider time: %v %v %v", err, s.ProviderTime, r.ProviderTime)
	}
	f.Headerless = false

	// A timeout before the headers: an error and no Date.
	f.HeaderlessTimeout = 2
	if _, err := f.Subscription(ctx2, "sub_1"); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("headerless timeout on a read: %v", err)
	}
	if err := f.ClockProbe(ctx2); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("headerless timeout on the probe: %v", err)
	}
	if _, err := rec2.Now(); !errors.Is(err, billing.ErrNoProviderTime) {
		t.Fatal("a headerless timeout gave a Date")
	}
	f.ProbeErr = errors.New("probe refused")
	if err := f.ClockProbe(ctx2); err == nil {
		t.Fatal("ProbeErr did not fail the probe")
	}
	if _, err := rec2.Now(); !errors.Is(err, billing.ErrNoProviderTime) {
		t.Fatal("a failed probe gave a Date")
	}
	if f.CallsBy["ClockProbe"] != 4 {
		t.Fatalf("CallsBy[ClockProbe] = %d, want 4", f.CallsBy["ClockProbe"])
	}
}

func TestFakeRenewWritesInvoice(t *testing.T) {
	f := newFake(t)
	s := seedSub(f, "sub_1", "cus_1")
	ctx := context.Background()
	oldEnd := s.PeriodEnd

	f.FailPayment = 1
	if _, err := f.Send(ctx, prepareApps(t, f, "sub_1", 3, billing.ProrateNow, "op:1")); err != nil {
		t.Fatal(err)
	}
	if err := f.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	got, _ := f.Subscription(ctx, "sub_1")
	if !got.PeriodEnd.Equal(oldEnd.AddDate(1, 0, 0)) || got.PendingUpdate || got.Items[1].Quantity != 2 || len(got.Items) != 2 {
		t.Fatalf("after renewal = %+v", got)
	}

	// A later proration invoice does not hide the renewal one.
	if _, err := f.Send(ctx, prepareApps(t, f, "sub_1", 4, billing.ProrateNow, "op:2")); err != nil {
		t.Fatal(err)
	}
	inv, err := f.RenewalInvoice(ctx, "sub_1", oldEnd)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Invoice == "" || !inv.PeriodStart.Equal(oldEnd) || inv.ByPrice["price_plan"] != 1 || inv.ByPrice["price_apps"] != 2 || len(inv.ByPrice) != 2 {
		t.Fatalf("renewal invoice = %+v", inv)
	}
	if f.CallsBy["RenewalInvoice"] != 1 || f.CallsBy["RenewalInvoiceLines"] != 1 {
		t.Fatalf("CallsBy = %v", f.CallsBy)
	}
	if _, err := f.RenewalInvoice(ctx, "sub_1", oldEnd.AddDate(1, 0, 0)); !errors.Is(err, billing.ErrNotFound) {
		t.Fatalf("no invoice for that period: err = %v", err)
	}

	// Read failures, then a success.
	f.InvoiceReadFails(2)
	for range 2 {
		if _, err := f.RenewalInvoice(ctx, "sub_1", oldEnd); !errors.Is(err, ErrInjected) {
			t.Fatalf("injected failure: err = %v", err)
		}
	}
	if _, err := f.RenewalInvoice(ctx, "sub_1", oldEnd); err != nil {
		t.Fatal(err)
	}

	// A subscription set to stop renewing ends instead.
	f.Lock()
	f.Subs["sub_1"].CancelAtPeriodEnd = true
	f.Unlock()
	if err := f.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Subscription(ctx, "sub_1"); got.Live || got.State != billing.StateEnded {
		t.Fatalf("a cancelling subscription renewed: %+v", got)
	}
}

func TestFakeApplyAfterRenewal(t *testing.T) {
	f := newFake(t)
	s := seedSub(f, "sub_1", "cus_1")
	ctx := context.Background()
	oldEnd := s.PeriodEnd

	f.ApplyAfterRenewal("op:9")
	p := prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:9")
	if _, err := f.Send(ctx, p); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("held send: err = %v", err)
	}
	if got := appsQty(t, f, "sub_1"); got != 2 {
		t.Fatalf("a held send applied before the renewal: apps = %d", got)
	}
	if _, err := f.Send(ctx, p); !errors.Is(err, billing.ErrInFlight) {
		t.Fatalf("resend of a held send: err = %v", err)
	}
	if err := f.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	got, _ := f.Subscription(ctx, "sub_1")
	if got.Items[1].Quantity != 3 || !got.PeriodEnd.Equal(oldEnd.AddDate(1, 0, 0)) {
		t.Fatalf("after renewal = %+v", got)
	}
	inv, err := f.RenewalInvoice(ctx, "sub_1", oldEnd)
	if err != nil || inv.ByPrice["price_apps"] != 2 {
		t.Fatalf("the renewal billed %+v, %v; want the pre-restore 2", inv, err)
	}
	if r, err := f.Send(ctx, p); err != nil || !r.Replayed {
		t.Fatalf("resend after it applied = %+v, %v", r, err)
	}
}

func TestFakePagesLikeStripe(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	ctx := context.Background()
	start := t0.AddDate(-300, 0, 0)
	for i := range 250 {
		f.AddInvoice(&Invoice{Subscription: "sub_1", Reason: ReasonCycle, PeriodStart: start.AddDate(i, 0, 0),
			Lines: []billing.Item{{PriceID: "price_plan", Quantity: 1}}})
	}
	if _, err := f.RenewalInvoice(ctx, "sub_1", start.AddDate(17, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if f.CallsBy["RenewalInvoice"] != 3 || f.CallsBy["RenewalInvoiceLines"] != 1 {
		t.Fatalf("CallsBy = %v; want 3 invoice pages and 1 line page", f.CallsBy)
	}
	var invPages []PageRequest
	for _, pg := range f.PageLog {
		if pg.Method == "RenewalInvoice" {
			invPages = append(invPages, pg)
		}
	}
	if len(invPages) != 3 {
		t.Fatalf("page log = %+v", invPages)
	}
	wantHasMore := []bool{true, true, false}
	wantN := []int{100, 100, 50}
	for i, pg := range invPages {
		if pg.Limit != 100 || pg.HasMore != wantHasMore[i] || len(pg.IDs) != wantN[i] {
			t.Errorf("page %d = limit %d has_more %v n %d", i, pg.Limit, pg.HasMore, len(pg.IDs))
		}
		if i == 0 && pg.StartingAfter != "" {
			t.Errorf("first page starts after %q", pg.StartingAfter)
		}
		if i > 0 && pg.StartingAfter != invPages[i-1].IDs[len(invPages[i-1].IDs)-1] {
			t.Errorf("page %d starts after %q, want the last id of page %d", i, pg.StartingAfter, i-1)
		}
	}

	// No invoices: one page, empty, and the invoice is not found.
	g := newFake(t)
	seedSub(g, "sub_1", "cus_1")
	if _, err := g.RenewalInvoice(ctx, "sub_1", start); !errors.Is(err, billing.ErrNotFound) {
		t.Fatalf("no invoices: err = %v", err)
	}
	if g.CallsBy["RenewalInvoice"] != 1 || g.CallsBy["RenewalInvoiceLines"] != 0 {
		t.Fatalf("no invoices: CallsBy = %v", g.CallsBy)
	}

	// Subscriptions page the same way, examined in every status.
	h := newFake(t)
	for i := range 250 {
		s := seedSub(h, fmt.Sprintf("sub_%03d", i), "cus_1")
		s.Live = i%5 != 0
	}
	seedSub(h, "sub_other", "cus_2")
	live, err := h.LiveSubscriptions(ctx, "cus_1")
	if err != nil || len(live) != 200 || h.CallsBy["LiveSubscriptions"] != 3 {
		t.Fatalf("LiveSubscriptions = %d ids, %v, %d pages", len(live), err, h.CallsBy["LiveSubscriptions"])
	}
	if ids, err := h.LiveSubscriptions(ctx, "cus_none"); err != nil || len(ids) != 0 || h.CallsBy["LiveSubscriptions"] != 4 {
		t.Fatalf("no subscriptions: %v, %v, %d pages", ids, err, h.CallsBy["LiveSubscriptions"])
	}
}

func TestFakePagingAndIncomplete(t *testing.T) {
	ctx := context.Background()
	f := newFake(t)
	f.PageSize = 2
	for i := range 20 {
		seedSub(f, fmt.Sprintf("sub_%02d", i), "cus_1")
	}
	if ids, err := f.LiveSubscriptions(ctx, "cus_1"); err != nil || len(ids) != 20 || f.CallsBy["LiveSubscriptions"] != 10 {
		t.Fatalf("10 full pages: %d ids, %v, %d pages", len(ids), err, f.CallsBy["LiveSubscriptions"])
	}
	seedSub(f, "sub_20", "cus_1")
	if _, err := f.LiveSubscriptions(ctx, "cus_1"); !errors.Is(err, billing.ErrIncomplete) {
		t.Fatalf("an 11th page: err = %v, want ErrIncomplete", err)
	}
	if f.CallsBy["LiveSubscriptions"] != 20 {
		t.Fatalf("ErrIncomplete read %d pages, want 10 more", f.CallsBy["LiveSubscriptions"]-10)
	}

	// A page is never more than 100.
	g := newFake(t)
	g.PageSize = 500
	for i := range 101 {
		seedSub(g, fmt.Sprintf("sub_%03d", i), "cus_1")
	}
	if _, err := g.LiveSubscriptions(ctx, "cus_1"); err != nil || g.CallsBy["LiveSubscriptions"] != 2 {
		t.Fatalf("101 at PageSize 500: %v, %d pages", err, g.CallsBy["LiveSubscriptions"])
	}

	// Sessions: filtered by customer and creation time, then paged.
	h := newFake(t)
	h.PageSize = 3
	for i := range 7 {
		h.AddSession(&Session{CheckoutInfo: billing.CheckoutInfo{Customer: "cus_1", IntentID: fmt.Sprintf("in_%d", i),
			State: billing.CheckoutOpen, ExpiresAt: t0.Add(time.Hour)}, Created: t0.Add(time.Duration(i) * time.Minute)})
	}
	h.AddSession(&Session{CheckoutInfo: billing.CheckoutInfo{Customer: "cus_2", State: billing.CheckoutOpen}, Created: t0})
	got, err := h.CustomerCheckouts(ctx, "cus_1", t0.Add(90*time.Second))
	if err != nil || len(got) != 5 || h.CallsBy["CustomerCheckouts"] != 2 {
		t.Fatalf("CustomerCheckouts = %d, %v, %d pages", len(got), err, h.CallsBy["CustomerCheckouts"])
	}
	for _, c := range got {
		if c.IntentID == "in_0" || c.IntentID == "in_1" || c.Customer != "cus_1" {
			t.Errorf("returned %+v", c)
		}
	}
	h.PageSize = 0
	for i := range 1000 {
		h.AddSession(&Session{CheckoutInfo: billing.CheckoutInfo{Customer: "cus_1", State: billing.CheckoutExpired}, Created: t0.Add(time.Duration(i) * time.Second)})
	}
	if _, err := h.CustomerCheckouts(ctx, "cus_1", t0.Add(-time.Hour)); !errors.Is(err, billing.ErrIncomplete) {
		t.Fatalf("1007 sessions: err = %v, want ErrIncomplete", err)
	}

	// Every request is counted once: CallsBy sums to Calls.
	sum := 0
	for _, n := range h.CallsBy {
		sum += n
	}
	if sum != h.Calls {
		t.Fatalf("CallsBy sums to %d, Calls = %d", sum, h.Calls)
	}
}

func TestFakeCrashHooks(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	ctx := context.Background()

	f.CrashBeforeSend = true
	p := prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1")
	if _, err := f.Send(ctx, p); !errors.Is(err, ErrCrash) {
		t.Fatalf("crash before send: err = %v", err)
	}
	if f.CallsBy["Send"] != 0 || len(f.Sent) != 0 || appsQty(t, f, "sub_1") != 2 || f.CrashBeforeSend {
		t.Fatalf("crash before send reached the provider: %v, %d sent", f.CallsBy, len(f.Sent))
	}
	if r, err := f.Send(ctx, p); err != nil || r.Replayed {
		t.Fatalf("after a crash before send, the resend is a first execution: %+v, %v", r, err)
	}

	f.CrashAfterSend = true
	p2 := prepareApps(t, f, "sub_1", 4, billing.ProrateNone, "op:2")
	if _, err := f.Send(ctx, p2); !errors.Is(err, ErrCrash) {
		t.Fatalf("crash after send: err = %v", err)
	}
	if f.CallsBy["Send"] != 2 || appsQty(t, f, "sub_1") != 4 || f.CrashAfterSend {
		t.Fatalf("crash after send did not apply: %v", f.CallsBy)
	}
	if r, err := f.Send(ctx, p2); err != nil || !r.Replayed {
		t.Fatalf("after a crash after send, the resend replays: %+v, %v", r, err)
	}
	// ErrCrash is not one of the outcome classes.
	for _, cls := range []error{billing.ErrNoResponse, billing.ErrIndeterminate, billing.ErrRefused, billing.ErrNotExecuted, billing.ErrInFlight, billing.ErrPaymentFailed} {
		if errors.Is(ErrCrash, cls) {
			t.Errorf("ErrCrash is %v", cls)
		}
	}
}

func TestFakeCheckoutRaces(t *testing.T) {
	f := newFake(t)
	rec := f.Recorder()
	ctx := billing.WithClock(context.Background(), rec)

	pc, err := f.PrepareCustomer("bab", "customer:bab:1")
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.Send(ctx, pc)
	if err != nil || r.Customer == "" || f.Customers[r.Customer] == nil || f.Customers[r.Customer].Account != "bab" {
		t.Fatalf("customer = %+v, %v", r, err)
	}
	cus := r.Customer

	newSession := func(intent string) billing.CheckoutInfo {
		t.Helper()
		p, err := f.PrepareCheckout(billing.CheckoutRequest{
			Customer: cus, AccountSqid: "bab", IntentID: intent, Book: "example-v1", Currency: "usd",
			Items:      []billing.CheckoutItem{{PriceID: "price_plan", Quantity: 1}, {PriceID: "price_apps", Quantity: 2}},
			SuccessURL: "https://console.example.com/ok", CancelURL: "https://console.example.com/no",
			ExpiresAt: f.ProviderClock.Add(time.Hour), IdempotencyKey: "checkout:" + intent,
		})
		if err != nil {
			t.Fatal(err)
		}
		r, err := f.Send(ctx, p)
		if err != nil || r.Checkout == nil || r.Checkout.State != billing.CheckoutOpen || r.Checkout.URL == "" || r.Checkout.IntentID != intent {
			t.Fatalf("checkout = %+v, %v", r, err)
		}
		return *r.Checkout
	}

	// The buyer pays, then the console's expiry lands: refused.
	s1 := newSession("in_1")
	if got, err := f.Checkout(ctx, s1.ID); err != nil || got.State != billing.CheckoutOpen {
		t.Fatalf("read = %+v, %v", got, err)
	}
	if list, err := f.CustomerCheckouts(ctx, cus, t0.Add(-time.Minute)); err != nil || len(list) != 1 || list[0].IntentID != "in_1" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	subID, err := f.CompleteCheckout(s1.ID)
	if err != nil {
		t.Fatal(err)
	}
	pe, _ := f.PrepareExpire(s1.ID, "expire:in_1")
	if _, err := f.Send(ctx, pe); !errors.Is(err, billing.ErrRefused) {
		t.Fatalf("expiring a completed session: err = %v", err)
	}
	if got, _ := f.Checkout(ctx, s1.ID); got.State != billing.CheckoutComplete || got.Subscription != subID {
		t.Fatalf("completed session = %+v", got)
	}
	if got, _ := f.CheckoutSubscription(ctx, s1.ID); got != subID {
		t.Fatalf("CheckoutSubscription = %q", got)
	}
	sub, err := f.Subscription(ctx, subID)
	if err != nil || !sub.Live || sub.Account != "bab" || sub.Customer != cus || len(sub.Items) != 2 || sub.Items[0].ItemID == "" ||
		!sub.PeriodEnd.Equal(f.ProviderClock.AddDate(1, 0, 0)) {
		t.Fatalf("checkout subscription = %+v, %v", sub, err)
	}
	if live, _ := f.LiveSubscriptions(ctx, cus); len(live) != 1 || live[0] != subID {
		t.Fatalf("live = %v", live)
	}

	// The console expires first; the buyer is too late.
	s2 := newSession("in_2")
	pe2, _ := f.PrepareExpire(s2.ID, "expire:in_2")
	r, err = f.Send(ctx, pe2)
	if err != nil || r.Checkout.State != billing.CheckoutExpired {
		t.Fatalf("expire = %+v, %v", r, err)
	}
	if _, err := f.CompleteCheckout(s2.ID); err == nil {
		t.Fatal("completed an expired session")
	}

	// The buyer pays in the instant before the expiry arrives.
	s3 := newSession("in_3")
	f.BeforeSend = func(p billing.Prepared) error {
		if p.Kind == billing.PreparedExpire {
			if _, err := f.CompleteCheckout(s3.ID); err != nil {
				t.Errorf("race completion: %v", err)
			}
		}
		return nil
	}
	pe3, _ := f.PrepareExpire(s3.ID, "expire:in_3")
	if _, err := f.Send(ctx, pe3); !errors.Is(err, billing.ErrRefused) {
		t.Fatalf("expiry after a racing completion: err = %v", err)
	}
	f.BeforeSend = nil

	// A session left open past its expiry expires at the provider.
	s4 := newSession("in_4")
	f.AdvanceProvider(time.Hour)
	if got, _ := f.Checkout(ctx, s4.ID); got.State != billing.CheckoutExpired {
		t.Fatalf("session past expires_at = %+v", got)
	}
	if _, err := f.CompleteCheckout(s4.ID); err == nil {
		t.Fatal("completed a session past expires_at")
	}

	// A create whose expires_at has already passed is refused, and the
	// refusal is not stored: a validation error.
	stale, _ := f.PrepareCheckout(billing.CheckoutRequest{Customer: cus, AccountSqid: "bab", IntentID: "in_5",
		Currency: "usd", Items: []billing.CheckoutItem{{PriceID: "price_plan", Quantity: 1}},
		ExpiresAt: f.ProviderClock.Add(-time.Minute), IdempotencyKey: "checkout:in_5"})
	for range 2 {
		if r, err := f.Send(ctx, stale); !errors.Is(err, billing.ErrRefused) || r.Replayed {
			t.Fatalf("stale create = %+v, %v", r, err)
		}
	}

	// A create that lands after its lost response: a late session.
	f.CompleteLater(0)
	p, _ := f.PrepareCheckout(billing.CheckoutRequest{Customer: cus, AccountSqid: "bab", IntentID: "in_6",
		Currency: "usd", Items: []billing.CheckoutItem{{PriceID: "price_plan", Quantity: 1}},
		ExpiresAt: f.ProviderClock.Add(time.Hour), IdempotencyKey: "checkout:in_6"})
	if _, err := f.Send(ctx, p); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("late create: err = %v", err)
	}
	list, _ := f.CustomerCheckouts(ctx, cus, t0.Add(-time.Minute))
	found := false
	for _, c := range list {
		found = found || c.IntentID == "in_6"
	}
	if !found {
		t.Fatal("the late session is not listed")
	}
	if _, err := f.Checkout(ctx, "cs_nope"); !errors.Is(err, billing.ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
}

func TestFakePortalAndWrites(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	ctx := context.Background()
	u, err := f.PortalURL(ctx, "cus_1", "https://console.example.com/billing", "portal:cus_1:00")
	if err != nil || u == "" {
		t.Fatalf("portal = %q, %v", u, err)
	}
	if _, err := f.Subscription(ctx, "sub_1"); err != nil {
		t.Fatal(err)
	}
	if f.Writes() != 1 {
		t.Fatalf("Writes = %d, want 1 (the portal)", f.Writes())
	}
	if _, err := f.Send(ctx, prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1")); err != nil {
		t.Fatal(err)
	}
	if f.Writes() != 2 {
		t.Fatalf("Writes = %d, want 2", f.Writes())
	}
}

// Seeded items without ids get stable ones the first time they are served.
func TestFakeAssignsItemIDs(t *testing.T) {
	f := newFake(t)
	f.Subs["sub_1"] = &billing.Subscription{ID: "sub_1", Customer: "cus_1", Live: true, Currency: "usd", ItemsComplete: true,
		Items: []billing.Item{{PriceID: "price_plan", Quantity: 1}}}
	a, _ := f.Subscription(context.Background(), "sub_1")
	b, _ := f.Subscription(context.Background(), "sub_1")
	if a.Items[0].ItemID == "" || a.Items[0].ItemID != b.Items[0].ItemID {
		t.Fatalf("item ids %q, %q", a.Items[0].ItemID, b.Items[0].ItemID)
	}
	// Copies on read: editing a returned value changes nothing.
	a.Items[0].Quantity = 9
	if c, _ := f.Subscription(context.Background(), "sub_1"); c.Items[0].Quantity != 1 {
		t.Fatal("a read shares its items with the Fake")
	}
}

// Review fix round 1.

// An unreachable provider is no response on Send, never a crash-like raw
// error; reads keep returning Err as it is.
func TestFakeErrOnSendIsNoResponse(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	down := errors.New("network down")
	f.Err = down
	_, err := f.Send(context.Background(), prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1"))
	if !errors.Is(err, billing.ErrNoResponse) || !errors.Is(err, down) || errors.Is(err, ErrCrash) {
		t.Fatalf("Send under Err: err = %v, want ErrNoResponse wrapping Err", err)
	}
	if _, err := f.Subscription(context.Background(), "sub_1"); err != down {
		t.Fatalf("read under Err: err = %v, want Err itself", err)
	}
}

// A session created at exactly the bound is listed: whole-second clocks
// make equality the common case.
func TestFakeCustomerCheckoutsInclusiveBound(t *testing.T) {
	f := newFake(t)
	f.AddSession(&Session{CheckoutInfo: billing.CheckoutInfo{Customer: "cus_1", IntentID: "in_eq", State: billing.CheckoutOpen}, Created: t0})
	f.AddSession(&Session{CheckoutInfo: billing.CheckoutInfo{Customer: "cus_1", IntentID: "in_before", State: billing.CheckoutOpen}, Created: t0.Add(-time.Second)})
	got, err := f.CustomerCheckouts(context.Background(), "cus_1", t0)
	if err != nil || len(got) != 1 || got[0].IntentID != "in_eq" {
		t.Fatalf("CustomerCheckouts at the bound = %+v, %v", got, err)
	}
}

// A key ages from the request that began execution, not from when a late
// request landed (fact 6).
func TestFakeLateKeyAgesFromFirstRequest(t *testing.T) {
	f := newFake(t)
	seedSub(f, "sub_1", "cus_1")
	ctx := context.Background()
	f.CompleteLater(1)
	p := prepareApps(t, f, "sub_1", 3, billing.ProrateNone, "op:1")
	if _, err := f.Send(ctx, p); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatal(err)
	}
	f.AdvanceProvider(2 * time.Hour)
	if _, err := f.Subscription(ctx, "sub_1"); err != nil { // it lands now, 2 h later
		t.Fatal(err)
	}
	f.AdvanceProvider(23 * time.Hour) // 25 h after the first request, 23 h after landing
	f.PruneKeysOlderThan(24 * time.Hour)
	f.Lock()
	f.Subs["sub_1"].Items[1].Quantity = 5
	f.Unlock()
	if r, err := f.Send(ctx, p); err != nil || r.Replayed || appsQty(t, f, "sub_1") != 3 {
		t.Fatalf("resend 25 h after the first request = %+v, %v; want the key pruned and a new execution", r, err)
	}
}

// Renew brings the provider clock up to the old period end.
func TestFakeRenewAdvancesProviderClock(t *testing.T) {
	f := newFake(t)
	s := seedSub(f, "sub_1", "cus_1")
	oldEnd := s.PeriodEnd
	if err := f.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	if !f.ProviderClock.Equal(oldEnd) {
		t.Fatalf("ProviderClock = %v, want the old period end %v", f.ProviderClock, oldEnd)
	}
	// A clock already past the period end is not moved back.
	later := f.ProviderClock.AddDate(2, 0, 0)
	f.SetProviderClock(later)
	if err := f.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	if !f.ProviderClock.Equal(later) {
		t.Fatalf("Renew moved the clock back: %v", f.ProviderClock)
	}
}

func TestFakeCheckHonoursHeaderlessTimeout(t *testing.T) {
	f := newFake(t)
	f.HeaderlessTimeout = 1
	if err := f.Check(context.Background(), nil, billing.PriceMap{}); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("Check under HeaderlessTimeout: err = %v", err)
	}
	if err := f.Check(context.Background(), nil, billing.PriceMap{}); err != nil {
		t.Fatalf("Check after: %v", err)
	}
}

func TestCustomerCheckoutsIncludesPaymentReferences(t *testing.T) {
	ctx := context.Background()
	f := newFake(t)
	f.PageSize = 1
	f.AddSession(&Session{CheckoutInfo: billing.CheckoutInfo{ID: "cs_sub", Customer: "cus_1", IntentID: "ci_subscription", State: billing.CheckoutOpen}, Created: t0})
	prepared, err := f.PreparePaymentCheckout(billing.PaymentCheckoutRequest{
		AccountSqid: "bab", Customer: "cus_1", Currency: "usd", Amount: 1500, Description: "shop.com", Reference: "dp_purchase", Key: "dp_purchase", ExpiresAt: t0.Add(time.Hour),
		SuccessURL: "https://example.test/ok", CancelURL: "https://example.test/back",
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.Send(ctx, prepared)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.CompletePaymentCheckout(result.Payment.SessionID); err != nil {
		t.Fatal(err)
	}
	listed, err := f.CustomerCheckouts(ctx, "cus_1", t0)
	if err != nil || len(listed) != 2 || f.CallsBy["CustomerCheckouts"] != 2 {
		t.Fatalf("list=%+v err=%v pages=%d", listed, err, f.CallsBy["CustomerCheckouts"])
	}
	payment := listed[0]
	if payment.ID != result.Payment.SessionID || payment.Reference != "dp_purchase" || payment.IntentID != "" || payment.State != billing.CheckoutComplete || !payment.ExpiresAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("payment=%+v", payment)
	}
	if listed[1].IntentID != "ci_subscription" || listed[1].Reference != "" {
		t.Fatalf("subscription=%+v", listed[1])
	}
	for _, query := range []struct {
		customer string
		after    time.Time
	}{{"cus_other", t0}, {"cus_1", t0.Add(time.Second)}} {
		listed, err := f.CustomerCheckouts(ctx, query.customer, query.after)
		if err != nil || len(listed) != 0 {
			t.Fatalf("filtered list=%+v err=%v", listed, err)
		}
	}
}
