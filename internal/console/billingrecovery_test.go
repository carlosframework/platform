package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// Astra finding 1: B's purchase events arrive before A's cancellation. The
// stored state says A is paid, but a fresh read under the lock says it has
// ended, so B is adopted rather than refused as a second subscription.
func TestReplacementSubscriptionBeforeOldCancellation(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_a", "active", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_a", billingNow); err != nil {
		t.Fatal(err)
	}
	bf.put(bf.personalSub("sub_a", "canceled", nil))
	bf.put(bf.personalSub("sub_b", "active", map[string]int64{"apps": 1}))
	if err := bf.srv.syncSubscription(context.Background(), "sub_b", billingNow); err != nil {
		t.Fatal(err)
	}
	b, _ := bf.st.BillingAccount(bf.acct.ID)
	row, _ := bf.st.AccountPlan(bf.acct.ID)
	if b.Subscription != "sub_b" || row.Plan != "personal" || row.Packs["apps"] != 1 {
		t.Fatalf("replacement not adopted: billing %+v plan %+v", b, row)
	}
	if open, _ := bf.st.BillingProblems(false); len(open) != 0 {
		t.Fatalf("problems opened: %+v", open)
	}
	// A's cancellation arrives late: an old subscription ending changes nothing.
	if err := bf.srv.syncSubscription(context.Background(), "sub_a", billingNow); err != nil {
		t.Fatal(err)
	}
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("late cancellation of the old subscription dropped the plan to %q", p)
	}
}

// The old subscription cannot be read just now: B stays retryable (an
// error, so the webhook answers 503 and the provider redelivers), and
// nothing is recorded or refused.
func TestReplacementWaitsForTheOldRead(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_a", "active", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_a", billingNow); err != nil {
		t.Fatal(err)
	}
	bf.put(bf.personalSub("sub_b", "active", nil))
	bf.fake.SubErr = map[string]error{"sub_a": errors.New("timeout")}
	if err := bf.srv.syncSubscription(context.Background(), "sub_b", billingNow); err == nil {
		t.Fatal("sync of B succeeded without settling A")
	}
	b, _ := bf.st.BillingAccount(bf.acct.ID)
	if b.Subscription != "sub_a" {
		t.Fatalf("billing row = %+v", b)
	}
	if open, _ := bf.st.BillingProblems(false); len(open) != 0 {
		t.Fatalf("problems opened: %+v", open)
	}
	// A really is still live: a second subscription, refused.
	bf.fake.SubErr = nil
	if err := bf.srv.syncSubscription(context.Background(), "sub_b", billingNow); err != nil {
		t.Fatal(err)
	}
	if open, _ := bf.st.BillingProblems(false); len(open) != 1 || open[0].Reason != problemSecondSubscription {
		t.Fatalf("problems = %+v", open)
	}
}

// Astra finding 2: the billing state and the plan change commit together.
// A plan write that fails leaves the billing row as it was, so the account
// stays on the hourly pass and the next pass finishes the change.
func TestSyncFailureBetweenWritesIsRetried(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	if _, err := bf.st.db.Exec(`CREATE TRIGGER fail_plan BEFORE UPDATE ON account_plans BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	bf.put(bf.personalSub("sub_1", "canceled", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow.Add(time.Hour)); err == nil {
		t.Fatal("a failed plan write was reported as success")
	}
	b, _ := bf.st.BillingAccount(bf.acct.ID)
	if b.State != billing.StatePaid || !b.SyncedAt.Equal(billingNow) {
		t.Fatalf("billing state committed without the plan change: %+v", b)
	}
	if _, err := bf.st.db.Exec(`DROP TRIGGER fail_plan`); err != nil {
		t.Fatal(err)
	}
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(2*time.Hour))
	if p := bf.plan(t); p != "free" {
		t.Fatalf("the next pass did not finish the change: plan %q", p)
	}
}

// Astra finding 3: the first purchase's events were all missed (billing
// was not ready while the provider retried). The pass finds the bound
// customer's subscription through the provider.
func TestSyncPassDiscoversAMissedFirstPurchase(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(time.Hour))
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("missed first purchase not found: plan %q", p)
	}
	// A customer bound longer ago than the discovery window is not asked about.
	old := planAccount(t, bf.consoleFixture, 502)
	if err := bf.st.SetBillingCustomer(old.ID, "cus_old", billingNow); err != nil {
		t.Fatal(err)
	}
	before := bf.liveListCalls()
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(billingDiscoveryWindow+time.Hour))
	if bf.liveListCalls() != before {
		t.Fatalf("discovery read %d pages for a customer past the window", bf.liveListCalls()-before)
	}
}

// Astra finding 4: the provider no longer knows a bound subscription. Paid
// limits are kept while an operator looks, through one deduplicated
// problem; closing it (the provider still answers not found) ends the
// subscription in the console and drops the account to the default plan.
func TestMissingSubscriptionOpensAProblemThenCloses(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	bf.fake.Lock()
	delete(bf.fake.Subs, "sub_1")
	bf.fake.Unlock()
	for i := 0; i < 2; i++ {
		if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
			t.Fatal(err)
		}
	}
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(time.Hour))
	open, _ := bf.st.BillingProblems(false)
	if len(open) != 1 || open[0].Reason != problemSubscriptionMissing || open[0].AccountID != bf.acct.ID || open[0].Subscription != "sub_1" {
		t.Fatalf("problems = %+v", open)
	}
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("limits not kept while the problem is open: %q", p)
	}
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-missing")
	if status, out := postJSON(t, billingCloseURL(bf.consoleFixture, open[0].ID), map[string]any{"note": "deleted in the dashboard by mistake; refunded"}, op); status != http.StatusOK {
		t.Fatalf("close: %d %v", status, out)
	}
	if p := bf.plan(t); p != "free" {
		t.Fatalf("closing the missing-subscription problem left plan %q", p)
	}
	if b, _ := bf.st.BillingAccount(bf.acct.ID); b.State != billing.StateEnded {
		t.Fatalf("billing state = %+v", b)
	}
	// A subscription the console never bound is only logged.
	if err := bf.srv.syncSubscription(context.Background(), "sub_stranger", billingNow); err != nil {
		t.Fatal(err)
	}
	if open, _ := bf.st.BillingProblems(false); len(open) != 0 {
		t.Fatalf("problems = %+v", open)
	}
}

// Astra round 2, finding 2: B is pending when the stored A is found to
// have ended. Adopting B must not keep A's paid limits: A's end applies
// (the default plan and a lapse mark) in the same commit as the adoption,
// and A's late cancellation event changes nothing afterwards.
func TestPendingReplacementAppliesTheOldEnd(t *testing.T) {
	bf, _ := billingLapseFixture(t)
	// More running things than free covers, so the lapse outlives the
	// sync's own re-converge.
	for i := 0; i < 2; i++ {
		lapseApp_(t, bf.consoleFixture, bf.acct, fmt.Sprintf("extra%d", i), at(-80+i))
	}
	bf.put(bf.personalSub("sub_1", "canceled", nil))
	bf.put(bf.personalSub("sub_2", "incomplete", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_2", planNow); err != nil {
		t.Fatal(err)
	}
	b, _ := bf.st.BillingAccount(bf.acct.ID)
	row, _ := bf.st.AccountPlan(bf.acct.ID)
	if b.Subscription != "sub_2" || b.State != billing.StatePending {
		t.Fatalf("billing row = %+v", b)
	}
	if row.Plan != "free" || len(row.Packs) != 0 || !row.LapseSince.Equal(planNow) {
		t.Fatalf("pending replacement kept the old paid limits: plan %q packs %v lapse %v", row.Plan, row.Packs, row.LapseSince)
	}
	// A's cancellation arrives late: an old subscription ending changes nothing.
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", planNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	after, _ := bf.st.AccountPlan(bf.acct.ID)
	b2, _ := bf.st.BillingAccount(bf.acct.ID)
	if after.Revision != row.Revision || after.Plan != "free" || !after.LapseSince.Equal(planNow) || b2.Subscription != "sub_2" {
		t.Fatalf("late cancellation changed state: plan %+v billing %+v", after, b2)
	}
	// B is paid later: Personal again, and the lapse ends.
	bf.put(bf.personalSub("sub_2", "active", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_2", planNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("paid replacement: plan %q", p)
	}
}

// Astra round 2, finding 1: one discovery candidate's failure keeps the
// customer's discovery outstanding, even when another candidate syncs and
// records a subscription; the next pass recovers the failed one.
func TestDiscoveryKeepsAFailedCandidate(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_a", "incomplete_expired", nil))
	bf.put(bf.personalSub("sub_b", "active", nil))
	bf.fake.SubErr = map[string]error{"sub_b": errors.New("timeout")}
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(time.Hour))
	if p := bf.plan(t); p == "personal" {
		t.Fatal("the failed candidate synced")
	}
	bf.fake.SubErr = nil
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(2*time.Hour))
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("second pass did not recover the failed candidate: plan %q", p)
	}
	b, _ := bf.st.BillingAccount(bf.acct.ID)
	if b.Subscription != "sub_b" || b.State != billing.StatePaid {
		t.Fatalf("billing row = %+v", b)
	}
	// Every candidate resolved: the customer is no longer asked about.
	before := bf.liveListCalls()
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(3*time.Hour))
	if bf.liveListCalls() != before {
		t.Fatalf("resolved customer still in discovery: %d calls", bf.liveListCalls()-before)
	}
}

// Astra round 2, finding 3: closing a missing-subscription problem races a
// sync. The close's first read says not found; before it acts, a sync reads
// the subscription as active and commits. The close must neither end the
// account nor close the problem as if it were still missing.
func TestCloseMissingRacingASyncKeepsTheSync(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	bf.fake.Lock()
	delete(bf.fake.Subs, "sub_1")
	bf.fake.Unlock()
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ := bf.st.BillingProblems(false)
	if len(open) != 1 || open[0].Reason != problemSubscriptionMissing {
		t.Fatalf("problems = %+v", open)
	}
	bf.put(bf.personalSub("sub_1", "active", map[string]int64{"apps": 1}))
	var once sync.Once
	bf.fake.Lock()
	bf.fake.BeforeSubscription = func(id string) error {
		var fire bool
		once.Do(func() { fire = true })
		if !fire {
			return nil
		}
		// The close's first read: a temporary not-found, and meanwhile a
		// sync reads the subscription as active and commits.
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = bf.srv.syncSubscription(context.Background(), "sub_1", billingNow.Add(time.Minute))
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		return billing.ErrNotFound
	}
	bf.fake.Unlock()
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-race")
	status, out := postJSON(t, billingCloseURL(bf.consoleFixture, open[0].ID), map[string]any{"note": "gone"}, op)
	if status == http.StatusOK {
		t.Fatalf("close succeeded over a newer sync: %v", out)
	}
	row, _ := bf.st.AccountPlan(bf.acct.ID)
	b, _ := bf.st.BillingAccount(bf.acct.ID)
	if row.Plan != "personal" || row.Packs["apps"] != 1 || b.State != billing.StatePaid {
		t.Fatalf("close overwrote the sync: plan %+v billing %+v", row, b)
	}
	if p, _ := bf.st.BillingProblem(open[0].ID); p.ClosedBy == "ops@keymail.dev" {
		t.Fatalf("problem closed by the operator as missing: %+v", p)
	}
}

// Astra round 3: the discovery marker is durable before any candidate
// commits. At the moment the second candidate is read (the first, a live
// past-due subscription, already committed), a console that stopped there
// would still find the customer on the discovery list.
func TestDiscoveryMarkerIsDurableBeforeACandidateCommits(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_a", "past_due", nil))
	bf.put(bf.personalSub("sub_b", "active", nil))
	pass := billingNow.Add(time.Hour)
	var checked bool
	bf.fake.Lock()
	bf.fake.BeforeSubscription = func(id string) error {
		if id != "sub_b" || checked {
			return nil
		}
		b, _ := bf.st.BillingAccount(bf.acct.ID)
		if b == nil || b.Subscription != "sub_a" {
			return nil // sub_a has not committed yet
		}
		checked = true
		list, err := bf.st.DiscoverableBillingAccounts(pass.Add(-billingDiscoveryWindow), 0, 10)
		if err != nil {
			t.Error(err)
		}
		found := false
		for _, x := range list {
			found = found || x.AccountID == bf.acct.ID
		}
		if !found {
			t.Error("after sub_a committed, a console stopping now would never discover the customer again")
		}
		return errors.New("console stops here")
	}
	bf.fake.Unlock()
	bf.srv.billingSyncPass(context.Background(), pass)
	if !checked {
		t.Fatal("the interruption point was never reached")
	}
	bf.fake.Lock()
	bf.fake.BeforeSubscription = nil
	bf.fake.Unlock()
	bf.srv.billingSyncPass(context.Background(), pass.Add(time.Hour))
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("the next pass did not recover: plan %q", p)
	}
}

// The marker cannot be written: the customer is skipped this pass, so no
// candidate commits without it, and the next pass finds the purchase.
func TestDiscoverySkipsACustomerWhoseMarkerCannotBeWritten(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_a", "incomplete_expired", nil))
	bf.put(bf.personalSub("sub_b", "active", nil))
	if _, err := bf.st.db.Exec(`CREATE TRIGGER fail_mark BEFORE UPDATE OF discover_retry ON billing_accounts
 WHEN NEW.discover_retry = 1 BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	before := bf.liveListCalls()
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(time.Hour))
	if bf.liveListCalls() != before {
		t.Fatalf("discovery listed the customer's subscriptions without its marker: %d calls", bf.liveListCalls()-before)
	}
	if b, _ := bf.st.BillingAccount(bf.acct.ID); b.Subscription != "" {
		t.Fatalf("a candidate committed without the marker: %+v", b)
	}
	if _, err := bf.st.db.Exec(`DROP TRIGGER fail_mark`); err != nil {
		t.Fatal(err)
	}
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(2*time.Hour))
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("the next pass did not find the purchase: plan %q", p)
	}
}

// A candidate that keeps failing is retried every pass and, after
// billingDiscoveryProblemAfter consecutive failed passes, opens one
// discovery_failing problem; a pass that succeeds resolves it.
func TestPersistentDiscoveryFailureOpensAProblem(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_b", "active", nil))
	bf.fake.SubErr = map[string]error{"sub_b": errors.New("timeout")}
	pass := billingNow
	for i := 1; i < billingDiscoveryProblemAfter; i++ {
		pass = pass.Add(time.Hour)
		bf.srv.billingSyncPass(context.Background(), pass)
	}
	if open, _ := bf.st.BillingProblems(false); len(open) != 0 {
		t.Fatalf("problem opened after %d failed passes: %+v", billingDiscoveryProblemAfter-1, open)
	}
	for i := 0; i < 2; i++ {
		pass = pass.Add(time.Hour)
		bf.srv.billingSyncPass(context.Background(), pass)
	}
	open, _ := bf.st.BillingProblems(false)
	if len(open) != 1 || open[0].Reason != problemDiscoveryFailing || open[0].AccountID != bf.acct.ID {
		t.Fatalf("problems = %+v", open)
	}
	bf.fake.SubErr = nil
	bf.srv.billingSyncPass(context.Background(), pass.Add(time.Hour))
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("recovery: plan %q", p)
	}
	if open, _ := bf.st.BillingProblems(false); len(open) != 0 {
		t.Fatalf("discovery_failing not resolved: %+v", open)
	}
}

// Astra round 4: a successful discovery clears its marker and resolves its
// discovery_failing problem in one commit. If resolving fails, the marker
// stays, so the next pass finishes the job rather than leaving the alert
// open for ever.
func TestDiscoverySuccessResolvesItsProblemWithTheMarker(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_b", "active", nil))
	bf.fake.SubErr = map[string]error{"sub_b": errors.New("timeout")}
	pass := billingNow
	for i := 0; i < billingDiscoveryProblemAfter; i++ {
		pass = pass.Add(time.Hour)
		bf.srv.billingSyncPass(context.Background(), pass)
	}
	if open, _ := bf.st.BillingProblems(false); len(open) != 1 || open[0].Reason != problemDiscoveryFailing {
		t.Fatalf("problems = %+v", open)
	}
	bf.fake.SubErr = nil
	if _, err := bf.st.db.Exec(`CREATE TRIGGER fail_resolve BEFORE UPDATE ON billing_problems BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	pass = pass.Add(time.Hour)
	bf.srv.billingSyncPass(context.Background(), pass)
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("the purchase did not sync: plan %q", p)
	}
	if _, err := bf.st.db.Exec(`DROP TRIGGER fail_resolve`); err != nil {
		t.Fatal(err)
	}
	bf.srv.billingSyncPass(context.Background(), pass.Add(time.Hour))
	if open, _ := bf.st.BillingProblems(false); len(open) != 0 {
		t.Fatalf("discovery_failing left open after a failed resolve: %+v", open)
	}
	before := bf.liveListCalls()
	bf.srv.billingSyncPass(context.Background(), pass.Add(2*time.Hour))
	if bf.liveListCalls() != before {
		t.Fatalf("customer still in discovery after both succeeded: %d calls", bf.liveListCalls()-before)
	}
}

// liveListCalls is the number of LiveSubscriptions pages discovery has
// asked the provider for.
func (bf *billingFixture) liveListCalls() int {
	bf.fake.Lock()
	defer bf.fake.Unlock()
	return bf.fake.CallsBy["LiveSubscriptions"]
}

// Invariant 3: discovery examines every one of the customer's
// subscriptions, so a live one behind more than a page of ended ones is
// still found. A list longer than billing.MaxListPages pages is logged and
// changes nothing: no candidate is synced and the discovery stays
// outstanding.
func TestDiscoveryUsesExhaustiveList(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	for i := 0; i < 150; i++ {
		bf.put(bf.personalSub(fmt.Sprintf("sub_a%04d", i), "canceled", nil))
	}
	bf.put(bf.personalSub("sub_z", "active", nil))
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(time.Hour))
	if p := bf.plan(t); p != "personal" {
		t.Fatalf("a live subscription behind 150 ended ones was not found: plan %q", p)
	}
	if n := bf.liveListCalls(); n != 2 {
		t.Errorf("discovery read %d pages, want 2", n)
	}

	// Past the page limit: incomplete, so nothing is adopted.
	bf2 := newBillingFixture(t)
	bf2.ready(t)
	for i := 0; i < billing.MaxListPages*100; i++ {
		bf2.put(bf2.personalSub(fmt.Sprintf("sub_a%05d", i), "canceled", nil))
	}
	bf2.put(bf2.personalSub("sub_z", "active", nil))
	bf2.srv.billingSyncPass(context.Background(), billingNow.Add(time.Hour))
	if p := bf2.plan(t); p == "personal" {
		t.Fatal("an incomplete list adopted a subscription")
	}
	if b, _ := bf2.st.BillingAccount(bf2.acct.ID); b.Subscription != "" {
		t.Fatalf("an incomplete list recorded a subscription: %+v", b)
	}
	before := bf2.liveListCalls()
	bf2.srv.billingSyncPass(context.Background(), billingNow.Add(billingDiscoveryWindow+2*time.Hour))
	if bf2.liveListCalls() == before {
		t.Error("an incomplete discovery was not kept outstanding for the next pass")
	}
}
