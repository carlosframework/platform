package console

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
)

// opsFixture is a billing fixture with a synced Personal subscription, the
// Fake's monotonic clock wired into the console's recorders, the in-handler
// backoff replaced by a monotonic advance, and the Fake's counters reset, so
// tests assert CallsBy exactly.
type opsFixture struct {
	*billingFixture
	ctx   context.Context // a request's context, with its recorder
	owner *http.Client
	csrf  string
}

func newOpsFixture(t *testing.T, packs map[string]int64) *opsFixture {
	t.Helper()
	bf := newBillingFixture(t)
	bf.srv.billing.ready.Store(true)
	o := &opsFixture{billingFixture: bf}
	o.wire()
	bf.put(bf.personalSub("sub_1", "active", packs))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	o.reset()
	return o
}

// wire points the server's clocks at the Fake and makes the handler backoff
// an advance of the Fake's monotonic clock, then opens a request context.
func (o *opsFixture) wire() {
	o.srv.billing.monotonic = o.fake.Monotonic
	o.srv.billing.wait = func(_ context.Context, d time.Duration) { o.fake.AdvanceMonotonic(d) }
	o.ctx = o.srv.billingClock(context.Background())
}

// fresh is a new request context: an empty recorder.
func (o *opsFixture) fresh() { o.ctx = o.srv.billingClock(context.Background()) }

func (o *opsFixture) reset() {
	o.fake.Lock()
	defer o.fake.Unlock()
	o.fake.Calls = 0
	o.fake.CallsBy = map[string]int{}
	o.fake.Sent = nil
	o.fake.PageLog = nil
}

func (o *opsFixture) counts() map[string]int {
	o.fake.Lock()
	defer o.fake.Unlock()
	out := map[string]int{}
	for k, v := range o.fake.CallsBy {
		if v != 0 {
			out[k] = v
		}
	}
	return out
}

func (o *opsFixture) sent() []billing.Prepared {
	o.fake.Lock()
	defer o.fake.Unlock()
	return slices.Clone(o.fake.Sent)
}

func (o *opsFixture) providerClock() time.Time {
	o.fake.Lock()
	defer o.fake.Unlock()
	return o.fake.ProviderClock
}

// observe is the read that precedes a send in a request: the recorder sees
// the provider's Date without a counted request.
func (o *opsFixture) observe() { billing.ObserveDate(o.ctx, o.providerClock()) }

// sub is a copy of the Fake's subscription, read without a request.
func (o *opsFixture) sub(id string) *billing.Subscription {
	o.fake.Lock()
	defer o.fake.Unlock()
	s := *o.fake.Subs[id]
	s.Items = slices.Clone(s.Items)
	return &s
}

// setQuantity moves a pack item's quantity at the provider, as a change the
// console did not make (or a late apply).
func (o *opsFixture) setQuantity(subID, priceID string, q int64) {
	o.fake.Lock()
	defer o.fake.Unlock()
	s := o.fake.Subs[subID]
	for i := range s.Items {
		if s.Items[i].PriceID == priceID {
			s.Items[i].Quantity = q
		}
	}
}

func (o *opsFixture) packItem(t *testing.T, subID, name string) billing.Item {
	t.Helper()
	price := testPriceID("example-v1/pack/" + name + "/usd")
	for _, it := range o.sub(subID).Items {
		if it.PriceID == price {
			return it
		}
	}
	t.Fatalf("no %s item on %s", name, subID)
	return billing.Item{}
}

// packOp prepares a quantity change of the subscription's pack item through
// the Fake, exactly as a change handler will: the proration timestamp is
// provider time and the key is op:<id>.
func (o *opsFixture) packOp(t *testing.T, id, subID, name string, qty int64, pr billing.Proration, kind string) billingOp {
	t.Helper()
	it := o.packItem(t, subID, name)
	// The proration timestamp is the request's provider time: the recorder's
	// observation when it has one, else (for a test that has made no read)
	// the provider's clock, without a counted probe.
	pnow, err := billing.ClockFrom(o.ctx).Now()
	if err != nil {
		pnow = o.providerClock()
	}
	p, err := o.fake.PrepareChange(billing.ChangeRequest{Subscription: subID, Items: []billing.ItemChange{{ItemID: it.ItemID, Quantity: qty}},
		Proration: pr, ProrationDate: pnow, IdempotencyKey: "op:" + id})
	if err != nil {
		t.Fatal(err)
	}
	sub := o.sub(subID)
	return billingOp{ID: id, Subscription: subID, Kind: kind, AccountID: o.accountOf(t, subID), PeriodEnd: sub.PeriodEnd,
		Target: opTarget{Quantities: map[string]int64{it.PriceID: qty}}, Prepared: p, StartQuantity: knownStart(it.Quantity)}
}

func (o *opsFixture) accountOf(t *testing.T, subID string) int64 {
	t.Helper()
	b, err := o.st.BillingAccountBySubscription(subID)
	if err != nil || b == nil {
		t.Fatalf("no billing row records %s: %v", subID, err)
	}
	return b.AccountID
}

func (o *opsFixture) renewalOp(t *testing.T, id, subID string, renew bool) billingOp {
	t.Helper()
	p, err := o.fake.PrepareRenewal(subID, renew, "op:"+id)
	if err != nil {
		t.Fatal(err)
	}
	sub := o.sub(subID)
	return billingOp{ID: id, Subscription: subID, Kind: opRenewal, AccountID: o.accountOf(t, subID), PeriodEnd: sub.PeriodEnd,
		Target: opTarget{Renewal: true, CancelAtPeriodEnd: !renew}, Prepared: p}
}

// unresolved stores op as sent once at the provider's current time and left
// unresolved: a recovery's starting point, with no request counted.
func (o *opsFixture) unresolved(t *testing.T, op billingOp) {
	t.Helper()
	op.FirstSentAt, op.LastSentAt, op.State = o.providerClock(), o.providerClock(), opSending
	if err := o.st.BeginBillingOp(op); err != nil {
		t.Fatal(err)
	}
	if err := o.st.PutBillingOpState(op.ID, opUnresolved, false, billingNow); err != nil {
		t.Fatal(err)
	}
}

func (o *opsFixture) hold() (billingHold, func()) {
	h, release, err := o.srv.holdBilling(o.acct)
	if err != nil {
		panic(err)
	}
	return h, release
}

func (o *opsFixture) send(t *testing.T, op billingOp) (opOutcome, *billing.Subscription, error) {
	t.Helper()
	h, release := o.hold()
	defer release()
	return o.srv.sendOpLocked(h, o.ctx, op, billingNow)
}

func (o *opsFixture) finish(t *testing.T, opID string) (opOutcome, error) {
	t.Helper()
	op := o.op(t, opID)
	h, release := o.hold()
	defer release()
	return o.srv.finishOpLocked(h, o.ctx, o.acct, op, billingNow)
}

func (o *opsFixture) op(t *testing.T, id string) *billingOp {
	t.Helper()
	op, err := o.st.BillingOp(id)
	if err != nil || op == nil {
		t.Fatalf("op %s: %v", id, err)
	}
	return op
}

// restart discards the server and builds another on the same store and
// Fake: the recorder's monotonic readings are gone with the process.
func (o *opsFixture) restart(t *testing.T) {
	t.Helper()
	srv, err := NewServer(o.srv.cfg, o.st)
	if err != nil {
		t.Fatal(err)
	}
	srv.billing.ready.Store(true)
	o.srv = srv
	o.wire()
}

func (o *opsFixture) pass(now time.Time) { o.srv.billingSyncPass(context.Background(), now) }

func (o *opsFixture) openProblems(t *testing.T) []string {
	t.Helper()
	open, err := o.st.BillingProblems(false)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range open {
		out = append(out, p.Reason)
	}
	sort0(out)
	return out
}

func sort0(s []string) { slices.Sort(s) }

// signInOwner signs the fixture account's owner in through the front door.
func (o *opsFixture) signInOwner(t *testing.T) {
	t.Helper()
	o.setUser("owner" + o.acct.Sqid + "@example.com")
	c := newBrowser(t)
	signUp(t, o.consoleFixture, c, "code-ops-"+o.acct.Sqid)
	o.owner, o.csrf = c, sessionToken(t, o.consoleFixture, c)
}

// confirm is the owner's Confirm now, served by the current server (which
// may be a restarted one, so the request goes straight to ServeHTTP with the
// browser's cookies).
func (o *opsFixture) confirm(t *testing.T) (status int, loc string) {
	t.Helper()
	if o.owner == nil {
		o.signInOwner(t)
	}
	form := url.Values{"csrf": {o.csrf}}
	req := httptest.NewRequest(http.MethodPost, o.ts.URL+"/a/"+o.acct.Sqid+"/billing/confirm", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	u, _ := url.Parse(o.ts.URL)
	for _, ck := range o.owner.Jar.Cookies(u) {
		req.AddCookie(ck)
	}
	rr := httptest.NewRecorder()
	o.srv.ServeHTTP(rr, req)
	return rr.Code, rr.Header().Get("Location")
}

// stripDates wraps the Fake so chosen reads arrive with no Date header: the
// request is counted, the state is served, but nothing is observed. decoy,
// when set, receives the observations instead (a page count that advances
// the monotonic clock models slow pagination).
type stripDates struct {
	billing.Provider
	reads, invoices bool
	decoy           *billing.ClockRecorder
	decoyFor        string // the subscription whose invoice pages observe into decoy
}

func (p stripDates) bare(subscription string) context.Context {
	if p.decoy != nil && subscription == p.decoyFor {
		return billing.WithClock(context.Background(), p.decoy)
	}
	return context.Background()
}

func (p stripDates) Subscription(ctx context.Context, id string) (*billing.Subscription, error) {
	if !p.reads {
		return p.Provider.Subscription(ctx, id)
	}
	s, err := p.Provider.Subscription(context.Background(), id)
	if s != nil {
		s.ProviderTime = time.Time{}
	}
	return s, err
}

func (p stripDates) RenewalInvoice(ctx context.Context, subscription string, periodStart time.Time) (billing.InvoiceQuantities, error) {
	if !p.invoices {
		return p.Provider.RenewalInvoice(ctx, subscription, periodStart)
	}
	return p.Provider.RenewalInvoice(p.bare(subscription), subscription, periodStart)
}

func (o *opsFixture) headerlessReads(invoices bool) {
	o.srv.billing.cfg.Provider = stripDates{Provider: o.fake, reads: true, invoices: invoices}
}

func wantCounts(t *testing.T, got, want map[string]int) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("CallsBy = %v, want %v", got, want)
	}
}

// ---- the hold, refresh and allowance ---------------------------------------

func TestSyncSubscriptionLockedSharesTheLock(t *testing.T) {
	o := newOpsFixture(t, nil)
	h, release := o.hold()
	done := make(chan error, 1)
	go func() { done <- o.srv.syncSubscription(context.Background(), "sub_1", billingNow) }()
	select {
	case err := <-done:
		t.Fatalf("syncSubscription ran under another holder's hold: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	// The locked form runs for the holder without taking the lock again.
	if err := o.srv.syncSubscriptionLocked(h, o.ctx, o.acct, "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("syncSubscription never got the lock back")
	}
}

func TestRefreshHasNoPeriodCheck(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	b, _ := o.st.BillingAccount(o.acct.ID)
	b.PaidPeriodEnd = periodEnd.AddDate(-1, 0, 0) // the row lags the provider by a period
	if err := o.st.PutBillingState(*b); err != nil {
		t.Fatal(err)
	}
	h, release := o.hold()
	defer release()
	got, sub, err := o.srv.refreshLocked(h, o.ctx, o.acct, billingNow)
	if err != nil || sub == nil || sub.ID != "sub_1" {
		t.Fatalf("refresh = %+v %v", sub, err)
	}
	if !got.PaidPeriodEnd.Equal(periodEnd) {
		t.Fatalf("the refresh did not follow the read: paid period %v", got.PaidPeriodEnd)
	}
	// An unrecognised subscription still refreshes without error: refresh is
	// the plain sync, with no period requirement.
	s := o.sub("sub_1")
	s.Items = append(s.Items, billing.Item{PriceID: "price_unknown", Quantity: 1, Currency: "usd"})
	o.put(s)
	if _, sub, err := o.srv.refreshLocked(h, o.ctx, o.acct, billingNow); err != nil || sub == nil {
		t.Fatalf("refresh of an unrecognised subscription = %+v %v", sub, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2})
}

func TestAllowanceAppliesDelayedRenewal(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 2})
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	h, release := o.hold()
	defer release()
	b, sub, purchase, err := o.srv.allowanceLocked(h, o.ctx, o.acct, billingNow)
	if err != nil {
		t.Fatalf("allowance after a renewal the console had not seen: %v", err)
	}
	if !sub.PeriodEnd.Equal(periodEnd.AddDate(1, 0, 0)) || !b.PaidPeriodEnd.Equal(sub.PeriodEnd) || purchase.Plan != "personal" || purchase.Packs["apps"] != 2 {
		t.Fatalf("allowance = row %+v sub period %v purchase %+v", b, sub.PeriodEnd, purchase)
	}
}

func TestAllowanceRefusesEndedOrMismatched(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	h, release := o.hold()
	defer release()
	s := o.sub("sub_1")
	s.Items = append(s.Items, billing.Item{PriceID: "price_unknown", Quantity: 1, Currency: "usd"})
	o.put(s)
	var refusal billingRefusal
	if _, _, _, err := o.srv.allowanceLocked(h, o.ctx, o.acct, billingNow); !errors.As(err, &refusal) {
		t.Fatalf("mismatched allowance = %v, want a refusal", err)
	}
	o.put(o.personalSub("sub_1", "canceled", map[string]int64{"apps": 1}))
	if _, _, _, err := o.srv.allowanceLocked(h, o.ctx, o.acct, billingNow); !errors.As(err, &refusal) {
		t.Fatalf("ended allowance = %v, want a refusal", err)
	}
	if o.fake.Writes() != 0 {
		t.Fatal("a refused allowance wrote to the provider")
	}
}

func TestQuantityPlan(t *testing.T) {
	for _, c := range []struct{ cur, target, paid, restore, charge int64 }{
		{1, 3, 1, 0, 3},
		{1, 3, 3, 3, 0},
		{1, 4, 3, 3, 4},
		{0, 4, 3, 3, 4},
		{2, 2, 5, 0, 0},
		{3, 1, 5, 0, 0},
	} {
		r, ch := quantityPlan(c.cur, c.target, c.paid)
		if r != c.restore || ch != c.charge {
			t.Errorf("quantityPlan(%d, %d, %d) = restore %d charge %d, want %d %d", c.cur, c.target, c.paid, r, ch, c.restore, c.charge)
		}
	}
}

// ---- sending -----------------------------------------------------------------

func TestPreparedPersistedBeforeSend(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.CrashBeforeSend = true
	_, _, err := o.send(t, op)
	if !errors.Is(err, billingtest.ErrCrash) {
		t.Fatalf("crash before send: err = %v", err)
	}
	row := o.op(t, "op_1")
	if row.State != opSending || !samePrepared(&row.Prepared, &op.Prepared) || !row.FirstSentAt.Equal(o.providerClock()) {
		t.Fatalf("row after the crash = %+v", row)
	}
	if len(o.sent()) != 0 || len(o.counts()) != 0 {
		t.Fatalf("the provider saw something: %v %v", o.sent(), o.counts())
	}
}

func TestHandlerRetryReadsThenResendsVerbatim(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.CompleteLater(1) // lands once the retry's read has been answered: a negative read, then a replay
	out, sub, err := o.send(t, op)
	if err != nil || out.State != opApplied || !out.Replayed {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Send": 2, "Subscription": 1})
	sent := o.sent()
	if !samePrepared(&sent[0], &sent[1]) || !samePrepared(&sent[0], &op.Prepared) {
		t.Fatalf("the resend differed from the first send: %+v %+v", sent[0], sent[1])
	}
	if sub == nil || o.op(t, "op_1").State != opApplied || o.packItem(t, "sub_1", "apps").Quantity != 3 {
		t.Fatalf("not applied: %+v", o.op(t, "op_1"))
	}
}

func TestTimeoutStillProcessingIsNotReleasedByANegativeRead(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	// Still processing through every retry (three reads and three resends),
	// and landing only as the next pass's second read (6a's sync reads
	// twice: a lookup, then the deciding read under the hold) is answered.
	o.fake.CompleteLater(9)
	out, _, err := o.send(t, op)
	if err != nil || out.State != opUnresolved || out.Indeterminate {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Send": 4, "Subscription": 3})
	if row := o.op(t, "op_1"); row.State != opUnresolved {
		t.Fatalf("a negative read released the op: %+v", row)
	}
	// The pass reads it (negative, and the request lands as that read ends):
	// still unresolved, no problem, no write.
	o.pass(billingNow)
	if row := o.op(t, "op_1"); row.State != opUnresolved {
		t.Fatalf("after the pass: %+v", row)
	}
	if got := o.openProblems(t); len(got) != 0 {
		t.Fatalf("problems = %v", got)
	}
	// The next read shows the target: applied, from a pass, with no send.
	o.pass(billingNow.Add(time.Hour))
	if row := o.op(t, "op_1"); row.State != opApplied {
		t.Fatalf("a positive read did not settle: %+v", row)
	}
	if o.fake.Writes() != 4 {
		t.Fatalf("writes = %d, want the handler's 4", o.fake.Writes())
	}
}

func TestInFlightWaitsAndResends(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.InFlight(1)
	out, _, err := o.send(t, op)
	if err != nil || out.State != opApplied {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Send": 2, "Subscription": 1})
}

func TestRateLimitResends(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.RateLimit = 2
	out, _, err := o.send(t, op)
	if err != nil || out.State != opApplied {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Send": 3, "Subscription": 2})
}

func TestCached500GoesToTheOperator(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.Cached500Before = true
	out, _, err := o.send(t, op)
	if err != nil || out.State != opUnresolved || !out.Indeterminate {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Send": 1})
	if row := o.op(t, "op_1"); row.State != opUnresolved || !row.Indeterminate {
		t.Fatalf("row = %+v", row)
	}
	o.pass(billingNow)
	if got := o.openProblems(t); !slices.Equal(got, []string{problemOperationUnresolved}) {
		t.Fatalf("problems = %v", got)
	}
	if o.fake.Writes() != 1 {
		t.Fatalf("the pass wrote: writes = %d", o.fake.Writes())
	}
}

func TestCached500LaterSeenApplied(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.Cached500After = true
	if out, _, err := o.send(t, op); err != nil || out.State != opUnresolved || !out.Indeterminate {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	o.pass(billingNow)
	if row := o.op(t, "op_1"); row.State != opApplied {
		t.Fatalf("the pass's read did not settle it: %+v", row)
	}
	if got := o.openProblems(t); len(got) != 0 {
		t.Fatalf("problems = %v", got)
	}
	if o.fake.Writes() != 1 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
}

func TestWindowClosesToOperator(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.FailBeforeDelivery = 4
	if out, _, err := o.send(t, op); err != nil || out.State != opUnresolved || out.Indeterminate {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Send": 4, "Subscription": 3})
	o.pass(billingNow)
	if got := o.openProblems(t); len(got) != 0 {
		t.Fatalf("escalated inside the window: %v", got)
	}
	o.fake.AdvanceProvider(23 * time.Hour)
	o.pass(billingNow.Add(time.Hour))
	if got := o.openProblems(t); !slices.Equal(got, []string{problemOperationUnresolved}) {
		t.Fatalf("problems = %v", got)
	}
	if o.fake.Writes() != 4 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
}

func TestNoResendAfterKeyLifetime(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.unresolved(t, op)
	o.fake.AdvanceProvider(resendLifetime + time.Minute)
	o.fresh()
	if out, err := o.finish(t, "op_1"); err != nil || out.State != opUnresolved {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1})
	// Just inside the lifetime it is still resent.
	o.fake.AdvanceProvider(-2 * time.Minute)
	o.fresh()
	if out, err := o.finish(t, "op_1"); err != nil || out.State != opApplied {
		t.Fatalf("outcome inside the window = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2, "Send": 1})
}

func TestNoResendAfterPeriodMargin(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	s := o.sub("sub_1")
	s.PeriodEnd = o.providerClock().Add(30 * time.Minute)
	o.put(s)
	if err := o.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	o.reset()
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.FailBeforeDelivery = 1
	out, _, err := o.send(t, op)
	if err != nil || out.State != opUnresolved {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Send": 1, "Subscription": 1})
}

func TestNoProviderTimeNoSend(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.unresolved(t, op)
	o.headerlessReads(false)
	o.fake.Headerless = true // the probe answers with no Date either
	o.fresh()
	if out, err := o.finish(t, "op_1"); err != nil || out.State != opUnresolved {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1, "ClockProbe": 1})
	if row := o.op(t, "op_1"); row.State != opUnresolved {
		t.Fatalf("row = %+v", row)
	}
}

func TestPendingNeverEscalates(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.FailPayment = 1
	if out, _, err := o.send(t, op); err != nil || out.State != opPending {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	o.fake.AdvanceProvider(20 * time.Hour)
	o.pass(billingNow)
	if got := o.openProblems(t); len(got) != 0 {
		t.Fatalf("a pending payment escalated: %v", got)
	}
	if row := o.op(t, "op_1"); row.State != opPending {
		t.Fatalf("row = %+v", row)
	}
	if err := o.fake.PayPending("sub_1"); err != nil {
		t.Fatal(err)
	}
	o.pass(billingNow.Add(time.Hour))
	if row := o.op(t, "op_1"); row.State != opApplied {
		t.Fatalf("paid later, row = %+v", row)
	}
	if o.fake.Writes() != 1 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
}

func TestPendingExpiryAbandons(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.FailPayment = 1
	if out, _, err := o.send(t, op); err != nil || out.State != opPending {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	if err := o.fake.ExpirePending("sub_1"); err != nil {
		t.Fatal(err)
	}
	o.pass(billingNow)
	if row := o.op(t, "op_1"); row.State != opAbandoned || row.SettledAt.IsZero() {
		t.Fatalf("row = %+v", row)
	}
	if got := o.openProblems(t); len(got) != 0 {
		t.Fatalf("problems = %v", got)
	}
	// Abandoned is terminal: a new change may begin.
	if err := o.st.BeginBillingOp(o.packOp(t, "op_2", "sub_1", "apps", 2, billing.ProrateNone, opPack)); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorCloseNeedsEvidence(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.Cached500Before = true
	if out, _, err := o.send(t, op); err != nil || out.State != opUnresolved {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	o.pass(billingNow)
	open, _ := o.st.BillingProblems(false)
	if len(open) != 1 || open[0].Reason != problemOperationUnresolved {
		t.Fatalf("problems = %+v", open)
	}
	operator := planOperatorToken(t, o.consoleFixture, "ops@keymail.dev", "code-billing-evidence")
	closeURL := billingCloseURL(o.consoleFixture, open[0].ID)
	if status, out := postJSON(t, closeURL, map[string]any{"note": "looked at it"}, operator); status != http.StatusConflict || out["error"] != billingCopyOpEvidence {
		t.Fatalf("a note without evidence: %d %v", status, out)
	}
	if status, out := postJSON(t, closeURL, map[string]any{"note": "executed per the request log"}, operator); status != http.StatusConflict || out["error"] != billingCopyOpExecutedUnseen {
		t.Fatalf("executed but not visible: %d %v", status, out)
	}
	if row := o.op(t, "op_1"); row.State != opUnresolved {
		t.Fatalf("a refused close changed the op: %+v", row)
	}
	if status, _ := postJSON(t, closeURL, map[string]any{"note": "not-executed per the request log"}, operator); status != http.StatusOK {
		t.Fatalf("not-executed: %d", status)
	}
	if row := o.op(t, "op_1"); row.State != opAbandoned {
		t.Fatalf("row after not-executed = %+v", row)
	}
	if got := o.openProblems(t); len(got) != 0 {
		t.Fatalf("problems = %v", got)
	}

	// A fresh read showing the target settles and closes, whatever the note.
	o.observe()
	op2 := o.packOp(t, "op_2", "sub_1", "apps", 4, billing.ProrateNow, opPack)
	o.fake.Cached500After = true
	if out, _, err := o.send(t, op2); err != nil || out.State != opUnresolved {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	if _, err := o.st.OpenBillingProblem(o.acct.ID, "sub_1", problemOperationUnresolved, "test", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ = o.st.BillingProblems(false)
	if status, _ := postJSON(t, billingCloseURL(o.consoleFixture, open[0].ID), map[string]any{"note": "checked"}, operator); status != http.StatusOK {
		t.Fatalf("close with the target visible: %d", status)
	}
	if row := o.op(t, "op_2"); row.State != opApplied {
		t.Fatalf("row after the evidenced close = %+v", row)
	}
	if o.fake.Writes() != 2 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
}

func TestOneOutstandingPerSubscription(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	first := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	first.FirstSentAt, first.State = o.providerClock(), opSending
	if err := o.st.BeginBillingOp(first); err != nil {
		t.Fatal(err)
	}
	second := o.packOp(t, "op_2", "sub_1", "apps", 2, billing.ProrateNone, opPack)
	for _, state := range []string{opSending, opUnresolved, opPending} {
		if err := o.st.PutBillingOpState("op_1", state, false, billingNow); err != nil && state != opSending {
			t.Fatal(err)
		}
		if err := o.st.BeginBillingOp(second); !errors.Is(err, ErrOpOutstanding) {
			t.Fatalf("with op_1 %s: BeginBillingOp = %v, want ErrOpOutstanding", state, err)
		}
	}
	if _, _, err := o.send(t, second); !errors.Is(err, ErrOpOutstanding) {
		t.Fatalf("sendOpLocked with an outstanding op = %v", err)
	}
	if len(o.sent()) != 0 {
		t.Fatal("a refused op was sent")
	}
	if err := o.st.PutBillingOpState("op_1", opFailed, false, billingNow); err != nil {
		t.Fatal(err)
	}
	if err := o.st.BeginBillingOp(second); err != nil {
		t.Fatalf("after op_1 failed: %v", err)
	}
	// FirstSentAt is write-once: no later write moves it.
	if err := o.st.NoteOpSent("op_2", o.providerClock().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if row := o.op(t, "op_2"); !row.FirstSentAt.Equal(second.FirstSentAt) || !row.LastSentAt.Equal(o.providerClock().Add(time.Hour)) {
		t.Fatalf("row = %+v", row)
	}
	// applied only through MarkOpApplied.
	if err := o.st.PutBillingOpState("op_2", opApplied, false, billingNow); err == nil {
		t.Fatal("PutBillingOpState wrote applied")
	}
}

func TestReorderedWebhooksSettleOnce(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.unresolved(t, op)
	item := o.packItem(t, "sub_1", "apps")
	o.setQuantity("sub_1", item.PriceID, 3) // the provider applied it; the console never heard
	for i, now := range []time.Time{billingNow, billingNow.Add(time.Hour), billingNow.Add(2 * time.Hour)} {
		if err := o.srv.syncSubscription(context.Background(), "sub_1", now); err != nil {
			t.Fatal(err)
		}
		row := o.op(t, "op_1")
		if row.State != opApplied || !row.SettledAt.Equal(billingNow) || !row.AppliedPeriodEnd.Equal(periodEnd) {
			t.Fatalf("delivery %d: row = %+v", i, row)
		}
	}
	if o.fake.Writes() != 0 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
}

// ---- crashes and recovery ------------------------------------------------------

func TestCrashBeforeSendRecovered(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.CrashBeforeSend = true
	if _, _, err := o.send(t, op); !errors.Is(err, billingtest.ErrCrash) {
		t.Fatalf("err = %v", err)
	}
	if row := o.op(t, "op_1"); row.State != opSending {
		t.Fatalf("row = %+v", row)
	}
	if len(o.counts()) != 0 {
		t.Fatalf("the Fake saw %v", o.counts())
	}
	o.restart(t)
	o.pass(billingNow)
	if row := o.op(t, "op_1"); row.State != opUnresolved {
		t.Fatalf("the pass did not adopt the orphan: %+v", row)
	}
	if o.fake.Writes() != 0 {
		t.Fatalf("the pass wrote: %d", o.fake.Writes())
	}
	if got := o.openProblems(t); len(got) != 0 {
		t.Fatalf("problems = %v", got)
	}
	o.reset()
	if status, loc := o.confirm(t); status != http.StatusSeeOther || loc != "/a/"+o.acct.Sqid+"/billing" {
		t.Fatalf("confirm = %d %q", status, loc)
	}
	sent := o.sent()
	if len(sent) != 1 || !samePrepared(&sent[0], &op.Prepared) {
		t.Fatalf("sent = %+v, want the stored bytes once", sent)
	}
	if row := o.op(t, "op_1"); row.State != opApplied {
		t.Fatalf("row = %+v", row)
	}
	// Confirm now's budget for an unresolved op: F (a read, then one resend)
	// + S (the refresh's read).
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2, "Send": 1})
}

// A quantity change that never recorded the quantity it starts from is
// refused before anything is written or sent, so a handler cannot forget
// it; a change with no quantities (a renewal) needs none.
func TestSendRefusesAnUnknownStart(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	op.StartQuantity = nil
	if _, _, err := o.send(t, op); !errors.Is(err, errStartUnknown) {
		t.Fatalf("err = %v, want errStartUnknown", err)
	}
	if row, err := o.st.BillingOp("op_1"); err != nil || row != nil {
		t.Fatalf("an op was written: %+v %v", row, err)
	}
	if len(o.counts()) != 0 {
		t.Fatalf("calls = %v, want none", o.counts())
	}
	if out, _, err := o.send(t, o.renewalOp(t, "op_2", "sub_1", false)); err != nil || out.State != opApplied {
		t.Fatalf("renewal with no start: %+v %v", out, err)
	}
	if _, _, err := o.send(t, o.packOp(t, "op_3", "sub_1", "apps", 3, billing.ProrateNow, opPack)); err != nil {
		t.Fatalf("with a start: %v", err)
	}
}

// A problem whose account is gone is closed without a hold, and nothing is
// decided about an operation there: an operation_unresolved close with no
// account is refused and the operation is left as it is. Other reasons
// still close.
func TestOperatorCloseWithNoAccount(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.unresolved(t, o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack))
	const gone = 999999
	if _, err := o.st.OpenBillingProblem(gone, "sub_1", problemOperationUnresolved, "test", billingNow); err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.OpenBillingProblem(0, "sub_unknown", problemUnknownCustomer, "test", billingNow); err != nil {
		t.Fatal(err)
	}
	open, err := o.st.BillingProblems(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range open {
		status, msg := o.srv.closeBillingProblem(context.Background(), &p, "ops@keymail.dev", "not-executed", billingNow)
		switch p.Reason {
		case problemOperationUnresolved:
			if status != http.StatusInternalServerError || msg != billingCopyFailed {
				t.Fatalf("operation_unresolved with no account: %d %q", status, msg)
			}
		case problemUnknownCustomer:
			if status != http.StatusOK {
				t.Fatalf("unknown_customer with no account: %d %q", status, msg)
			}
		}
	}
	if row := o.op(t, "op_1"); row.State != opUnresolved {
		t.Fatalf("row = %+v", row)
	}
	got := o.openProblems(t)
	if !slices.Contains(got, problemOperationUnresolved) || slices.Contains(got, problemUnknownCustomer) {
		t.Fatalf("problems = %v", got)
	}
}

// The provider no longer has the subscription: no read can show the target,
// so the operation_unresolved close still needs the operator's evidence.
func TestOperatorCloseOfMissingSubscriptionNeedsEvidence(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.unresolved(t, op)
	o.fake.Lock()
	delete(o.fake.Subs, "sub_1")
	o.fake.Unlock()
	if _, err := o.st.OpenBillingProblem(o.acct.ID, "sub_1", problemOperationUnresolved, "test", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ := o.st.BillingProblems(false)
	operator := planOperatorToken(t, o.consoleFixture, "ops@keymail.dev", "code-billing-missing-evidence")
	closeURL := billingCloseURL(o.consoleFixture, open[0].ID)
	if status, out := postJSON(t, closeURL, map[string]any{"note": "checked"}, operator); status != http.StatusConflict || out["error"] != billingCopyOpEvidence {
		t.Fatalf("no evidence: %d %v", status, out)
	}
	if status, out := postJSON(t, closeURL, map[string]any{"note": "executed"}, operator); status != http.StatusConflict || out["error"] != billingCopyOpExecutedUnseen {
		t.Fatalf("executed, nothing to show it: %d %v", status, out)
	}
	if row := o.op(t, "op_1"); row.State != opUnresolved {
		t.Fatalf("row = %+v", row)
	}
	if status, _ := postJSON(t, closeURL, map[string]any{"note": "not-executed"}, operator); status != http.StatusOK {
		t.Fatalf("not-executed: %d", status)
	}
	if row := o.op(t, "op_1"); row.State != opAbandoned {
		t.Fatalf("row = %+v", row)
	}
	if got := o.openProblems(t); slices.Contains(got, problemOperationUnresolved) {
		t.Fatalf("problems = %v", got)
	}
}

func TestCrashAfterSendRecovered(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.CrashAfterSend = true
	if _, _, err := o.send(t, op); !errors.Is(err, billingtest.ErrCrash) {
		t.Fatalf("err = %v", err)
	}
	if row := o.op(t, "op_1"); row.State != opSending {
		t.Fatalf("row = %+v", row)
	}
	if o.packItem(t, "sub_1", "apps").Quantity != 3 {
		t.Fatal("the Fake did not apply the request")
	}
	o.restart(t)
	if status, _ := o.confirm(t); status != http.StatusSeeOther {
		t.Fatalf("confirm = %d", status)
	}
	if row := o.op(t, "op_1"); row.State != opApplied {
		t.Fatalf("row = %+v", row)
	}
	if o.fake.Writes() != 1 {
		t.Fatalf("resent an applied request: writes = %d", o.fake.Writes())
	}
}

func TestOrphanedSendingEscalates(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.CrashBeforeSend = true
	if _, _, err := o.send(t, op); !errors.Is(err, billingtest.ErrCrash) {
		t.Fatalf("err = %v", err)
	}
	o.restart(t)
	o.fake.AdvanceProvider(resendLifetime + time.Hour)
	o.pass(billingNow)
	if row := o.op(t, "op_1"); row.State != opUnresolved {
		t.Fatalf("row = %+v", row)
	}
	if got := o.openProblems(t); !slices.Equal(got, []string{problemOperationUnresolved}) {
		t.Fatalf("problems = %v", got)
	}
	if o.fake.Writes() != 0 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
}

// ---- provider time ----------------------------------------------------------

func TestHeaderlessReadCostsOneProbe(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.unresolved(t, op)
	o.headerlessReads(false)
	o.fresh()
	if out, err := o.finish(t, "op_1"); err != nil || out.State != opApplied {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1, "ClockProbe": 1, "Send": 1})
}

func TestStaleObservationCostsOneProbe(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.headerlessReads(false)
	o.srv.billing.wait = func(context.Context, time.Duration) { o.fake.AdvanceMonotonic(61 * time.Second) }
	o.observe()
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.fake.FailBeforeDelivery = 2
	if out, _, err := o.send(t, op); err != nil || out.State != opApplied {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	// 1 + N x (2 + P): two retries, each a read, a probe and a resend.
	wantCounts(t, o.counts(), map[string]int{"Send": 3, "Subscription": 2, "ClockProbe": 2})
}

func TestFailedProbeSendsNothing(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.unresolved(t, op)
	o.headerlessReads(false)
	o.fake.ProbeErr = errors.New("probe down")
	o.fresh()
	if out, err := o.finish(t, "op_1"); err != nil || out.State != opUnresolved {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1, "ClockProbe": 1})
}

func TestObservationOlderThan60sIsNotUsed(t *testing.T) {
	o := newOpsFixture(t, nil)
	o.observe()
	o.fake.AdvanceMonotonic(30 * time.Second)
	got, err := o.srv.providerNow(o.ctx)
	if err != nil || !got.Equal(o.providerClock().Add(30*time.Second)) || len(o.counts()) != 0 {
		t.Fatalf("within 60 s: %v %v calls %v", got, err, o.counts())
	}
	o.fake.AdvanceMonotonic(31 * time.Second)
	got, err = o.srv.providerNow(o.ctx)
	if err != nil || !got.Equal(o.providerClock()) {
		t.Fatalf("past 60 s: %v %v", got, err)
	}
	wantCounts(t, o.counts(), map[string]int{"ClockProbe": 1})
	// A failed probe is no provider time at all.
	o.fake.AdvanceMonotonic(61 * time.Second)
	o.fake.ProbeErr = errors.New("probe down")
	if _, err := o.srv.providerNow(o.ctx); !errors.Is(err, billing.ErrNoProviderTime) {
		t.Fatalf("failed probe: err = %v", err)
	}
}

func TestRestoreNeedsProviderTime(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 3})
	item := o.packItem(t, "sub_1", "apps")
	o.setQuantity("sub_1", item.PriceID, 1)
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNone, opRestore)
	o.fresh()
	o.fake.ProbeErr = errors.New("probe down")
	var refusal billingRefusal
	_, _, err := o.send(t, op)
	if !errors.As(err, &refusal) || refusal.Key != "change.clock" {
		t.Fatalf("err = %v, want the change.clock refusal", err)
	}
	wantCounts(t, o.counts(), map[string]int{"ClockProbe": 1})
	if row, err := o.st.BillingOp("op_1"); err != nil || row != nil {
		t.Fatalf("an op was written without provider time: %+v %v", row, err)
	}
	if _, ok := billingCopy["change.clock"]; !ok {
		t.Fatal("change.clock has no copy")
	}
}

// The console's wall clock is 3 h off provider time: a change's
// proration_date and a Checkout's expires_at both follow provider time (the
// expires_at half is Task 9's, Ruling R2).
func TestExpiresAtAndProrationDateUseProviderTime(t *testing.T) {
	t.Run("proration_date", func(t *testing.T) {
		o := newOpsFixture(t, map[string]int64{"apps": 1})
		o.fake.SetConsoleClock(o.providerClock().Add(3 * time.Hour))
		o.observe()
		op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
		var body struct {
			ProrationDate int64 `json:"proration_date"`
		}
		if err := json.Unmarshal(op.Prepared.Body, &body); err != nil {
			t.Fatal(err)
		}
		if body.ProrationDate != o.providerClock().Unix() {
			t.Fatalf("proration_date = %d, want provider time %d", body.ProrationDate, o.providerClock().Unix())
		}
		if body.ProrationDate == o.fake.ConsoleNow().Unix() {
			t.Fatal("proration_date followed the console's wall clock")
		}
	})
	t.Run("expires_at", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		// The handler's wall clock is the process's; provider time runs 3 h
		// behind it.
		o.fake.SetProviderClock(time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second))
		wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
		ci := o.intent(t)
		var body struct {
			ExpiresAt int64 `json:"expires_at"`
		}
		if err := json.Unmarshal(ci.Prepared.Body, &body); err != nil {
			t.Fatal(err)
		}
		want := o.providerClock().Add(checkoutLifetime)
		if body.ExpiresAt != want.Unix() || !ci.ExpiresAt.Equal(want) || !ci.FirstSentAt.Equal(o.providerClock()) {
			t.Fatalf("expires_at = %d (intent %v, first sent %v), want provider time + 1 h = %v", body.ExpiresAt, ci.ExpiresAt, ci.FirstSentAt, want)
		}
		if d := time.Until(time.Unix(body.ExpiresAt, 0)); d > 30*time.Minute {
			t.Fatalf("expires_at followed the console's wall clock: %v from now", d)
		}
	})
}

func TestFirstSendUnderSkewThenLateRecoveryRefused(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.fake.SetConsoleClock(o.providerClock().Add(3 * time.Hour))
	consoleNow := o.fake.ConsoleNow()
	o.observe()
	op := o.renewalOp(t, "op_1", "sub_1", false)
	o.fake.FailBeforeDelivery = 1
	o.fake.BeforeSubscription = func(string) error { return errors.New("read failed") } // the retry's read fails: stop, unresolved
	h, release := o.hold()
	out, _, err := o.srv.sendOpLocked(h, o.ctx, op, consoleNow)
	release()
	if err != nil || out.State != opUnresolved {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	o.fake.BeforeSubscription = nil
	if row := o.op(t, "op_1"); !row.FirstSentAt.Equal(o.providerClock()) || row.FirstSentAt.Equal(consoleNow) {
		t.Fatalf("FirstSentAt = %v, want the provider's %v", row.FirstSentAt, o.providerClock())
	}
	if o.fake.Writes() != 1 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
	o.fake.SetConsoleClock(o.providerClock()) // the wall clock is corrected
	o.restart(t)
	o.fake.AdvanceProvider(24*time.Hour + 30*time.Minute)
	if status, _ := o.confirm(t); status != http.StatusSeeOther {
		t.Fatalf("confirm = %d", status)
	}
	if o.fake.Writes() != 1 {
		t.Fatalf("resent past the lifetime: writes = %d", o.fake.Writes())
	}
	o.pass(o.fake.ConsoleNow())
	if got := o.openProblems(t); !slices.Equal(got, []string{problemOperationUnresolved}) {
		t.Fatalf("problems = %v", got)
	}
}

func TestFirstSendUnderSkewRecoveryInsideWindow(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.fake.SetConsoleClock(o.providerClock().Add(3 * time.Hour))
	o.observe()
	op := o.renewalOp(t, "op_1", "sub_1", false)
	o.fake.FailBeforeDelivery = 1
	o.fake.BeforeSubscription = func(string) error { return errors.New("read failed") }
	h, release := o.hold()
	out, _, err := o.srv.sendOpLocked(h, o.ctx, op, o.fake.ConsoleNow())
	release()
	if err != nil || out.State != opUnresolved {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	o.fake.BeforeSubscription = nil
	o.fake.SetConsoleClock(o.providerClock().Add(-5 * 24 * time.Hour)) // and now far behind: irrelevant both ways
	o.restart(t)
	o.fake.AdvanceProvider(21 * time.Hour)
	if status, _ := o.confirm(t); status != http.StatusSeeOther {
		t.Fatalf("confirm = %d", status)
	}
	if o.fake.Writes() != 2 {
		t.Fatalf("writes = %d, want the resend", o.fake.Writes())
	}
	if row := o.op(t, "op_1"); row.State != opApplied || !o.sub("sub_1").CancelAtPeriodEnd {
		t.Fatalf("row = %+v sub cancel %v", row, o.sub("sub_1").CancelAtPeriodEnd)
	}
}

// TestQuietCustomerRecoveryUsesProbe: a first purchase's customer create
// gets no answer; eleven quiet minutes later the next Checkout has no customer
// to list and an empty recorder, so one probe gives the gate its provider time,
// and the stored bytes go once (Ruling R2: written with the customer create).
func TestQuietCustomerRecoveryUsesProbe(t *testing.T) {
	o := newCheckoutFixture(t, false)
	o.fake.FailBeforeDelivery = 1 + handlerRetries
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.uncertain"])
	wantCounts(t, o.counts(), map[string]int{"ClockProbe": 1, "Send": 1 + handlerRetries})
	b, _ := o.st.BillingAccount(o.acct.ID)
	if b == nil || b.Customer != "" || b.CustomerPrepared == nil || b.CustomerFirstSentAt.IsZero() {
		t.Fatalf("billing row = %+v", b)
	}
	stored := *b.CustomerPrepared
	o.fake.Elapse(11 * time.Minute)
	o.reset()
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	wantCounts(t, o.counts(), map[string]int{"ClockProbe": 1, "Send": 2})
	if sent := o.sent(); !reflect.DeepEqual(sent[0], stored) || sent[1].Kind != billing.PreparedCheckout {
		t.Fatalf("sent %+v, want the stored customer create then the Checkout", sent)
	}
	if b, _ := o.st.BillingAccount(o.acct.ID); b.Customer == "" || b.CustomerAttempt != 1 {
		t.Fatalf("billing row = %+v", b)
	}
}

// TestHeaderlessTimeoutRecoveredThroughProbe: the customer create times out
// before any header arrives; Confirm now two minutes later (no observation
// at most 60 s old) probes, resends and binds (Ruling R2).
func TestHeaderlessTimeoutRecoveredThroughProbe(t *testing.T) {
	o := newCheckoutFixture(t, false)
	o.armOnce(billing.PreparedCustomer, func(f *billingtest.Fake) { f.HeaderlessTimeout = 1 + handlerRetries })
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.uncertain"])
	o.disarm()
	o.fake.Elapse(2 * time.Minute)
	o.reset()
	if status, loc := o.confirm(t); status != http.StatusSeeOther || loc != o.billingBase() {
		t.Fatalf("confirm = %d %q", status, loc)
	}
	wantCounts(t, o.counts(), map[string]int{"ClockProbe": 1, "Send": 1})
	b, _ := o.st.BillingAccount(o.acct.ID)
	if b == nil || b.Customer == "" || b.CustomerAttempt != 1 {
		t.Fatalf("billing row = %+v", b)
	}
	if sent := o.sent(); !reflect.DeepEqual(sent[0], *b.CustomerPrepared) {
		t.Fatalf("sent %+v, want the stored bytes", sent)
	}
}

// ---- passes ------------------------------------------------------------------

func TestPassesNeverWrite(t *testing.T) {
	if found := passSourceWrites(t); len(found) != 0 {
		t.Fatalf("billingpass.go writes to the provider: %v", found)
	}
	o := newOpsFixture(t, map[string]int64{"apps": 3})
	item := o.packItem(t, "sub_1", "apps")
	o.setQuantity("sub_1", item.PriceID, 1)
	if err := o.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	o.observe()
	restore := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNone, opRestore)
	o.fake.ApplyAfterRenewal(restore.Prepared.Key)
	if out, _, err := o.send(t, restore); err != nil || out.State != opUnresolved {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	before := o.fake.Writes()
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		o.pass(billingNow.Add(time.Duration(i) * time.Hour))
	}
	if o.fake.Writes() != before {
		t.Fatalf("the pass wrote: %d, was %d", o.fake.Writes(), before)
	}
}

func TestReadinessBackoff(t *testing.T) {
	want := map[int]time.Duration{0: time.Second, 1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 4: 8 * time.Second,
		5: 16 * time.Second, 6: 30 * time.Minute, 7: 30 * time.Minute, 100: 30 * time.Minute}
	for failures, d := range want {
		if got := billingCheckDelay(failures); got != d {
			t.Errorf("billingCheckDelay(%d) = %v, want %v", failures, got, d)
		}
	}
}

// ---- the Confirm now door -------------------------------------------------------

func TestBillingConfirmDoor(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.signInOwner(t)
	// Billing off: 404.
	off := newConsoleFixture(t)
	c := signInPaul(t, off)
	if status, _, _ := postForm(t, c, off.u("/billing/confirm"), url.Values{"csrf": {sessionToken(t, off, c)}}); status != http.StatusNotFound {
		t.Fatalf("billing off: %d, want 404", status)
	}
	// A member, not an owner: 404.
	if err := o.st.AddMember(o.acct.ID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	kim := newBrowser(t)
	o.setUser("kim@keymail.dev")
	signUp(t, o.consoleFixture, kim, "code-kim-confirm")
	if status, _, _ := postForm(t, kim, o.ts.URL+"/a/"+o.acct.Sqid+"/billing/confirm", url.Values{"csrf": {sessionToken(t, o.consoleFixture, kim)}}); status != http.StatusNotFound {
		t.Fatalf("member: %d, want 404", status)
	}
	// The owner without CSRF: 403.
	if status, _, _ := postForm(t, o.owner, o.ts.URL+"/a/"+o.acct.Sqid+"/billing/confirm", url.Values{}); status != http.StatusForbidden {
		t.Fatalf("no csrf: %d, want 403", status)
	}
	// The owner, nothing outstanding: a refresh, then back to the page.
	o.reset()
	status, loc, _ := postForm(t, o.owner, o.ts.URL+"/a/"+o.acct.Sqid+"/billing/confirm", url.Values{"csrf": {o.csrf}})
	if status != http.StatusSeeOther || loc != "/a/"+o.acct.Sqid+"/billing" {
		t.Fatalf("owner: %d %q", status, loc)
	}
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1})
	// With an unresolved op: F + S, and the flash says it is done.
	op := o.packOp(t, "op_1", "sub_1", "apps", 3, billing.ProrateNow, opPack)
	o.unresolved(t, op)
	o.reset()
	status, loc, _ = postForm(t, o.owner, o.ts.URL+"/a/"+o.acct.Sqid+"/billing/confirm", url.Values{"csrf": {o.csrf}})
	if status != http.StatusSeeOther || loc != "/a/"+o.acct.Sqid+"/billing" {
		t.Fatalf("owner with an op: %d %q", status, loc)
	}
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2, "Send": 1})
	if row := o.op(t, "op_1"); row.State != opApplied {
		t.Fatalf("row = %+v", row)
	}
	if !reflect.DeepEqual(o.sent()[0], op.Prepared) {
		t.Fatalf("sent %+v, want the stored bytes", o.sent()[0])
	}
}
