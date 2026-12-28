package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
	"github.com/carlosframework/platform/internal/plans"
)

var periodEnd = time.Date(2027, 10, 25, 0, 0, 0, 0, time.UTC)

func paidSub(id, status string, packs map[string]int64) *billing.Subscription {
	return &billing.Subscription{ID: id, Customer: "cus_1", Account: "bab", ProviderStatus: status, State: billingStateFor(status),
		Currency: "usd", PeriodEnd: periodEnd, ItemsComplete: true}
}

// billingLiveFor mirrors the Stripe adapter's settlement mapping.
func billingLiveFor(status string) bool {
	switch status {
	case "active", "trialing", "past_due", "incomplete", "unpaid":
		return true
	}
	return false
}

// billingBillableFor mirrors the Stripe adapter's billableOf for test
// fixtures.
func billingBillableFor(status string) bool { return status == "active" || status == "past_due" }

// billingStateFor mirrors the Stripe adapter's mapping for test fixtures.
func billingStateFor(status string) billing.State {
	switch status {
	case "active", "trialing", "past_due":
		return billing.StatePaid
	case "incomplete":
		return billing.StatePending
	}
	return billing.StateEnded
}

func decideIn(prev *billingAccount, sub *billing.Subscription, packs map[string]int) billingInput {
	if prev == nil {
		prev = &billingAccount{AccountID: 7, Customer: "cus_1", PaidPacks: map[string]int{}}
	}
	if packs == nil {
		packs = map[string]int{}
	}
	return billingInput{
		Prev: prev, Sub: sub, AccountSqid: "bab", LiveMode: false, DefaultPlan: "free",
		Purchase: billing.Purchase{Book: "example-v1", Currency: "usd", Plan: "personal", Packs: packs},
	}
}

func TestDecidePaidRecognised(t *testing.T) {
	d := decideBilling(decideIn(nil, paidSub("sub_1", "active", nil), map[string]int{"apps": 2}))
	if !d.Save || d.Problem != nil || d.Plan == nil {
		t.Fatalf("decision = %+v", d)
	}
	if d.Plan.Plan != "personal" || !reflect.DeepEqual(d.Plan.Packs, map[string]int{"apps": 2}) || d.Plan.Reason != "subscription sub_1 active" {
		t.Errorf("plan = %+v", d.Plan)
	}
	n := d.Next
	if n.Subscription != "sub_1" || n.State != billing.StatePaid || n.ProviderStatus != "active" || !n.PaidPeriodEnd.Equal(periodEnd) ||
		!n.PeriodEnd.Equal(periodEnd) || n.Book != "example-v1" || n.Currency != "usd" || n.Customer != "cus_1" || n.AccountID != 7 {
		t.Errorf("next = %+v", n)
	}
}

func TestDecidePastDueKeepsPaid(t *testing.T) {
	a := decideBilling(decideIn(nil, paidSub("sub_1", "active", nil), map[string]int{"apps": 1}))
	b := decideBilling(decideIn(nil, paidSub("sub_1", "past_due", nil), map[string]int{"apps": 1}))
	if b.Plan == nil || a.Plan.Plan != b.Plan.Plan || !reflect.DeepEqual(a.Plan.Packs, b.Plan.Packs) || b.Next.State != billing.StatePaid {
		t.Fatalf("past_due = %+v, active = %+v", b, a)
	}
}

func TestDecidePendingChangesNothing(t *testing.T) {
	d := decideBilling(decideIn(nil, paidSub("sub_1", "incomplete", nil), nil))
	if !d.Save || d.Plan != nil || d.Problem != nil || d.Next.Subscription != "sub_1" || d.Next.State != billing.StatePending {
		t.Fatalf("decision = %+v", d)
	}
}

func TestDecideEndedDropsToDefault(t *testing.T) {
	prev := &billingAccount{AccountID: 7, Customer: "cus_1", Subscription: "sub_1", State: billing.StatePaid,
		PaidPacks: map[string]int{"apps": 3}, PaidPeriodEnd: periodEnd}
	for _, status := range []string{"canceled", "unpaid"} {
		d := decideBilling(decideIn(prev, paidSub("sub_1", status, nil), nil))
		if !d.Save || d.Plan == nil || d.Plan.Plan != "free" || d.Plan.Packs != nil || d.Problem != nil {
			t.Fatalf("%s: decision = %+v", status, d)
		}
		if d.Plan.Reason != "subscription sub_1 ended ("+status+")" || len(d.Next.PaidPacks) != 0 || d.Next.State != billing.StateEnded {
			t.Errorf("%s: plan %+v next %+v", status, d.Plan, d.Next)
		}
	}
	pending := &billingAccount{AccountID: 7, Customer: "cus_1", Subscription: "sub_1", State: billing.StatePending, PaidPacks: map[string]int{}}
	d := decideBilling(decideIn(pending, paidSub("sub_1", "incomplete_expired", nil), nil))
	if d.Plan == nil || d.Plan.Plan != "free" {
		t.Fatalf("incomplete_expired after pending: %+v", d)
	}
	// No subscription recorded yet: an ended one is still the account's.
	d = decideBilling(decideIn(nil, paidSub("sub_9", "canceled", nil), nil))
	if d.Plan == nil || d.Plan.Plan != "free" || d.Next.Subscription != "sub_9" {
		t.Fatalf("ended with none recorded: %+v", d)
	}
}

func TestDecideOldSubscriptionEndedIsIgnored(t *testing.T) {
	prev := &billingAccount{AccountID: 7, Customer: "cus_1", Subscription: "sub_new", State: billing.StatePaid, PaidPacks: map[string]int{}}
	d := decideBilling(decideIn(prev, paidSub("sub_old", "canceled", nil), nil))
	if d.Save || d.Plan != nil || d.Problem != nil {
		t.Fatalf("decision = %+v", d)
	}
}

func TestDecideSecondSubscription(t *testing.T) {
	prev := &billingAccount{AccountID: 7, Customer: "cus_1", Subscription: "sub_a", State: billing.StatePaid, PaidPacks: map[string]int{}}
	for _, status := range []string{"active", "incomplete"} {
		d := decideBilling(decideIn(prev, paidSub("sub_b", status, nil), nil))
		if d.Save || d.Plan != nil || d.Problem == nil || d.Problem.Reason != problemSecondSubscription {
			t.Fatalf("%s: decision = %+v", status, d)
		}
	}
}

func TestDecideAdoptsAfterEnded(t *testing.T) {
	prev := &billingAccount{AccountID: 7, Customer: "cus_1", Subscription: "sub_a", State: billing.StateEnded, PaidPacks: map[string]int{}}
	d := decideBilling(decideIn(prev, paidSub("sub_b", "active", nil), nil))
	if !d.Save || d.Next.Subscription != "sub_b" || d.Plan == nil || d.Plan.Plan != "personal" || d.Problem != nil {
		t.Fatalf("decision = %+v", d)
	}
}

func TestDecideIdentityProblems(t *testing.T) {
	sub := paidSub("sub_1", "active", nil)
	sub.Account = "zzz"
	d := decideBilling(decideIn(nil, sub, nil))
	if d.Save || d.Plan != nil || d.Problem == nil || d.Problem.Reason != problemAccountMismatch {
		t.Fatalf("account mismatch: %+v", d)
	}
	sub = paidSub("sub_1", "active", nil)
	sub.LiveMode = true
	d = decideBilling(decideIn(nil, sub, nil))
	if d.Save || d.Plan != nil || d.Problem == nil || d.Problem.Reason != problemModeMismatch {
		t.Fatalf("mode mismatch: %+v", d)
	}
}

func TestDecideUnrecognisedOpensAProblem(t *testing.T) {
	in := decideIn(nil, paidSub("sub_1", "active", nil), nil)
	in.Unrecognised = errors.Join(billing.ErrUnrecognised, errors.New("price price_x is not in the price map"))
	d := decideBilling(in)
	if !d.Save || d.Plan != nil || d.Problem == nil || d.Problem.Reason != problemUnrecognised || d.Problem.Detail == "" {
		t.Fatalf("decision = %+v", d)
	}
	if d.Next.Subscription != "sub_1" || d.Next.State != billing.StatePaid {
		t.Errorf("next = %+v", d.Next)
	}
}

// A subscription with a role is not a plan: it is never adopted, whatever
// became of the recorded one, and it opens the same problem whichever of
// the two is read first.
func TestDecideNeverAdoptsARole(t *testing.T) {
	recorded := map[string]*billingAccount{
		"none":  nil,
		"ended": {AccountID: 7, Customer: "cus_1", Subscription: "sub_a", State: billing.StateEnded, PaidPacks: map[string]int{}},
		"live":  {AccountID: 7, Customer: "cus_1", Subscription: "sub_a", State: billing.StatePaid, PaidPacks: map[string]int{}},
	}
	for name, prev := range recorded {
		for _, status := range []string{"active", "past_due", "incomplete", "unpaid", "canceled"} {
			for _, unrecognised := range []error{nil, billing.ErrUnrecognised} {
				sub := paidSub("sub_b", status, nil)
				sub.Live, sub.Role = billingLiveFor(status), "boxes"
				in := decideIn(prev, sub, nil)
				in.Unrecognised = unrecognised
				d := decideBilling(in)
				if d.Save || d.Plan != nil {
					t.Errorf("recorded %s, %s: adopted: %+v", name, status, d)
				}
				if sub.Live != (d.Problem != nil) || (d.Problem != nil && d.Problem.Reason != problemUnrecognised) {
					t.Errorf("recorded %s, %s: problem = %+v, want one %v", name, status, d.Problem, sub.Live)
				}
			}
		}
	}
	// The recorded one is known by its ID: a role added to it by hand
	// doesn't keep its limits alive after it ends.
	prev := &billingAccount{AccountID: 7, Customer: "cus_1", Subscription: "sub_1", State: billing.StatePaid, PaidPacks: map[string]int{}}
	sub := paidSub("sub_1", "canceled", nil)
	sub.Role = "boxes"
	if d := decideBilling(decideIn(prev, sub, nil)); !d.Save || d.Plan == nil || d.Plan.Plan != "free" {
		t.Errorf("the recorded subscription's end = %+v", d)
	}
}

// Every order of the plan's and another subscription's events leaves the
// plan as the plan's own events alone would.
func TestAnotherSubscriptionNeverMovesThePlan(t *testing.T) {
	ctx := context.Background()
	steps := map[string]func(*billingFixture){
		"plan bought": func(bf *billingFixture) { bf.put(bf.personalSub("sub_plan", "active", nil)) },
		"plan ended":  func(bf *billingFixture) { bf.put(bf.personalSub("sub_plan", "canceled", nil)) },
		"boxes bought": func(bf *billingFixture) {
			b := bf.personalSub("sub_boxes", "active", nil)
			b.Role = "boxes"
			bf.put(b)
		},
		"boxes ended": func(bf *billingFixture) {
			b := bf.personalSub("sub_boxes", "canceled", nil)
			b.Role = "boxes"
			bf.put(b)
		},
	}
	for _, order := range [][]string{
		{"boxes bought", "plan bought", "boxes ended", "plan ended"},
		{"boxes bought", "plan bought", "plan ended", "boxes ended"},
		{"boxes bought", "boxes ended", "plan bought", "plan ended"},
		{"plan bought", "boxes bought", "plan ended", "boxes ended"},
		{"plan bought", "boxes bought", "boxes ended", "plan ended"},
		{"plan bought", "plan ended", "boxes bought", "boxes ended"},
	} {
		bf := newBillingFixture(t)
		want, now := "", billingNow
		for _, step := range order {
			steps[step](bf)
			switch step {
			case "plan bought":
				want = "personal"
			case "plan ended":
				want = "free"
			}
			// Both subscriptions' events are delivered, the boxes' twice.
			for _, id := range []string{"sub_boxes", "sub_plan", "sub_boxes"} {
				now = now.Add(time.Minute)
				if err := bf.srv.syncSubscription(ctx, id, now); err != nil {
					t.Fatalf("%v, %s, %s: %v", order, step, id, err)
				}
			}
			if got := bf.plan(t); got != want {
				t.Errorf("%v: after %q the plan is %q, want %q", order, step, got, want)
			}
			if b, _ := bf.st.BillingAccount(bf.acct.ID); b == nil || b.Subscription == "sub_boxes" {
				t.Errorf("%v: after %q the boxes subscription was recorded as the plan: %+v", order, step, b)
			}
		}
	}
}

func TestPackReductionHoldsUntilRenewal(t *testing.T) {
	sub := paidSub("sub_1", "active", nil)
	d := decideBilling(decideIn(nil, sub, map[string]int{"apps": 3}))
	prev := d.Next
	d = decideBilling(decideIn(&prev, sub, map[string]int{"apps": 1}))
	if !reflect.DeepEqual(d.Plan.Packs, map[string]int{"apps": 3}) {
		t.Fatalf("reduced in period: %+v", d.Plan.Packs)
	}
	prev = d.Next
	d = decideBilling(decideIn(&prev, sub, map[string]int{"apps": 2}))
	if !reflect.DeepEqual(d.Plan.Packs, map[string]int{"apps": 3}) {
		t.Fatalf("raised back within: %+v", d.Plan.Packs)
	}
	// A pack item removed in the period keeps its quantity too.
	prev = d.Next
	prev.PaidPacks = map[string]int{"apps": 3, "email": 1}
	d = decideBilling(decideIn(&prev, sub, map[string]int{"apps": 2}))
	if !reflect.DeepEqual(d.Plan.Packs, map[string]int{"apps": 3, "email": 1}) {
		t.Fatalf("removed item: %+v", d.Plan.Packs)
	}
	prev = d.Next
	renewed := paidSub("sub_1", "active", nil)
	renewed.PeriodEnd = periodEnd.AddDate(1, 0, 0)
	d = decideBilling(decideIn(&prev, renewed, map[string]int{"apps": 1}))
	if !reflect.DeepEqual(d.Plan.Packs, map[string]int{"apps": 1}) || !d.Next.PaidPeriodEnd.Equal(renewed.PeriodEnd) {
		t.Fatalf("renewal: %+v next %+v", d.Plan.Packs, d.Next)
	}
}

// ---- store-backed sync ----

var billingKeyChars = regexp.MustCompile(`[^A-Za-z0-9]`)

func testPriceID(key string) string { return "price_" + billingKeyChars.ReplaceAllString(key, "") }

type billingFixture struct {
	*consoleFixture
	fake *billingtest.Fake
	acct *Account
}

// testBillingConfig is the example book over the example catalog, a full
// price map and a Fake provider.
func testBillingConfig(t *testing.T, cat *plans.Catalog) (*BillingConfig, *billingtest.Fake) {
	t.Helper()
	return testBillingConfigFrom(t, cat, "../plans/testdata/example-pricebook.json")
}

// testBillingConfigFrom is testBillingConfig with the price book at path.
func testBillingConfigFrom(t *testing.T, cat *plans.Catalog, path string) (*BillingConfig, *billingtest.Fake) {
	t.Helper()
	book, err := plans.LoadPriceBook(path, cat)
	if err != nil {
		t.Fatal(err)
	}
	raw := map[string]string{}
	for name := range book.Plans {
		for _, c := range book.Currencies {
			k := billing.PriceRef{Book: book.Version, Kind: billing.KindPlan, Name: name, Currency: c}.Key()
			raw[k] = testPriceID(k)
		}
	}
	for name := range book.Packs {
		for _, c := range book.Currencies {
			k := billing.PriceRef{Book: book.Version, Kind: billing.KindPack, Name: name, Currency: c}.Key()
			raw[k] = testPriceID(k)
		}
	}
	b, _ := json.Marshal(raw)
	prices, err := billing.ParsePriceMap(string(b), book)
	if err != nil {
		t.Fatal(err)
	}
	fake := billingtest.New()
	return &BillingConfig{Book: book, Prices: prices, Provider: fake}, fake
}

// enableBilling switches billing on for srv over the example catalog.
func enableBilling(t *testing.T, srv *Server) *billingtest.Fake {
	t.Helper()
	cat := examplePlanCatalog(t)
	cfg, fake := testBillingConfig(t, cat)
	srv.cfg.PlanCatalog = cat
	srv.cfg.Billing = cfg
	srv.billing = newBillingRuntime(cfg)
	return fake
}

// testPersonalSub is a Personal subscription on customer for account
// sqid, in usd, with the given packs.
func testPersonalSub(id, customer, sqid, status string, packs map[string]int64) *billing.Subscription {
	items := []billing.Item{{PriceID: testPriceID("example-v1/personal/usd"), Quantity: 1, Currency: "usd"}}
	for name, q := range packs {
		items = append(items, billing.Item{PriceID: testPriceID("example-v1/pack/" + name + "/usd"), Quantity: q, Currency: "usd"})
	}
	return &billing.Subscription{ID: id, Customer: customer, Account: sqid, ProviderStatus: status, State: billingStateFor(status),
		Live: billingLiveFor(status), Billable: billingBillableFor(status), RenewalFailing: status == "past_due", Currency: "usd", PeriodEnd: periodEnd, ItemsComplete: true, Items: items}
}

// newBillingFixture is a console with billing on (enableBilling) and one
// account bound to customer cus_1.
func newBillingFixture(t *testing.T) *billingFixture {
	t.Helper()
	return newBillingFixtureWith(t, consoleFixtureOptions{WithKey: true})
}

// newBillingFixtureWith is newBillingFixture over the console fixture o
// describes.
func newBillingFixtureWith(t *testing.T, o consoleFixtureOptions) *billingFixture {
	t.Helper()
	fx := newConsoleFixtureWith(t, o)
	fake := enableBilling(t, fx.srv)
	acct := planAccount(t, fx, 501)
	if err := fx.st.SetBillingCustomer(acct.ID, "cus_1", billingNow); err != nil {
		t.Fatal(err)
	}
	return &billingFixture{consoleFixture: fx, fake: fake, acct: acct}
}

// personalSub is testPersonalSub on cus_1 for the fixture's account.
func (bf *billingFixture) personalSub(id, status string, packs map[string]int64) *billing.Subscription {
	return testPersonalSub(id, "cus_1", bf.acct.Sqid, status, packs)
}

func (bf *billingFixture) put(sub *billing.Subscription) {
	bf.fake.Lock()
	bf.fake.Subs[sub.ID] = sub
	bf.fake.Unlock()
}

func TestSyncWritesThePlanRow(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_1", "active", map[string]int64{"apps": 2}))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	row, _ := bf.st.AccountPlan(bf.acct.ID)
	if row == nil || row.Plan != "personal" || row.Source != PlanSourceBilling || row.Packs["apps"] != 2 {
		t.Fatalf("plan row = %+v", row)
	}
	r, _ := readLimits(t, bf.consoleFixture, bf.acct.Sqid)
	if r == nil || r.Plan != "personal" || r.Limits.RunningThings != 35 {
		t.Fatalf("limits record = %+v", r)
	}
	b, _ := bf.st.BillingAccount(bf.acct.ID)
	if b.Subscription != "sub_1" || b.State != billing.StatePaid || !b.SyncedAt.Equal(billingNow) {
		t.Errorf("billing row = %+v", b)
	}
}

func TestSyncUnchangedKeepsThrottle(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	if _, err := bf.st.SetAccountThrottle(bf.acct.ID, &plans.Throttle{Awake: true, Until: billingNow.Add(48 * time.Hour)}, billingNow); err != nil {
		t.Fatal(err)
	}
	before, _ := bf.st.AccountPlan(bf.acct.ID)
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	after, _ := bf.st.AccountPlan(bf.acct.ID)
	if after.Revision != before.Revision || after.Throttle == nil || !after.Throttle.Awake {
		t.Fatalf("unchanged sync wrote: before %+v after %+v", before, after)
	}
}

func TestPaidSubscriptionOnSponsoredAccountOpensProblem(t *testing.T) {
	bf := newBillingFixture(t)
	if _, err := bf.st.SetAccountPlan(bf.acct.ID, "free", nil, PlanSourceSponsored, &plans.Limits{RunningThings: 40}, "friend", "op@example.com", billingNow); err != nil {
		t.Fatal(err)
	}
	before, _ := bf.st.AccountPlan(bf.acct.ID)
	bf.put(bf.personalSub("sub_1", "active", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	after, _ := bf.st.AccountPlan(bf.acct.ID)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("sponsored row changed:\n%+v\n%+v", before, after)
	}
	open, _ := bf.st.BillingProblems(false)
	if len(open) != 1 || open[0].Reason != problemNotBillingOwned || open[0].AccountID != bf.acct.ID || open[0].Subscription != "sub_1" {
		t.Fatalf("problems = %+v", open)
	}
}

func TestSyncUnknownCustomerOpensProblem(t *testing.T) {
	bf := newBillingFixture(t)
	sub := bf.personalSub("sub_1", "active", nil)
	sub.Customer = "cus_stranger"
	bf.put(sub)
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if row, _ := bf.st.AccountPlan(bf.acct.ID); row != nil {
		t.Fatalf("plan row written: %+v", row)
	}
	open, _ := bf.st.BillingProblems(false)
	// The metadata names the fixture's account, which exists: the problem is filed under it.
	if len(open) != 1 || open[0].Reason != problemUnknownCustomer || open[0].AccountID != bf.acct.ID {
		t.Fatalf("problems = %+v", open)
	}
	sub.Account = "zzzzzz"
	sub.ID = "sub_2"
	bf.put(sub)
	if err := bf.srv.syncSubscription(context.Background(), "sub_2", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ = bf.st.BillingProblems(false)
	if len(open) != 2 || open[0].AccountID != 0 {
		t.Fatalf("unknown account: problems = %+v", open)
	}
}

func TestSyncTransientErrorIsReturned(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	bf.fake.Err = errors.New("network down")
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err == nil {
		t.Fatal("transient error swallowed")
	}
	if row, _ := bf.st.AccountPlan(bf.acct.ID); row != nil {
		t.Fatalf("plan row written: %+v", row)
	}
	if b, _ := bf.st.BillingAccount(bf.acct.ID); b.Subscription != "" {
		t.Fatalf("billing row written: %+v", b)
	}
}

func TestSyncEndedDropsToDefault(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_1", "active", map[string]int64{"apps": 1}))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	bf.put(bf.personalSub("sub_1", "canceled", map[string]int64{"apps": 1}))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	row, _ := bf.st.AccountPlan(bf.acct.ID)
	if row.Plan != "free" || len(row.Packs) != 0 || row.Source != PlanSourceBilling {
		t.Fatalf("row = %+v", row)
	}
}

// ---- plans 6b: flat plans and provider facts ----

// planIn is decideIn for plan.
func planIn(prev *billingAccount, sub *billing.Subscription, plan string) billingInput {
	in := decideIn(prev, sub, nil)
	in.Purchase.Plan = plan
	return in
}

func TestDecideNewSubscriptionClearsThePlan(t *testing.T) {
	// The ended subscription is still the account's: its end clears the plan.
	prev := &billingAccount{AccountID: 7, Customer: "cus_1", Subscription: "sub_a", State: billing.StatePaid, Plan: "community",
		PaidPacks: map[string]int{}, PaidPeriodEnd: periodEnd}
	d := decideBilling(planIn(prev, paidSub("sub_a", "canceled", nil), "community"))
	if d.Plan == nil || d.Plan.Plan != "free" || d.Next.Plan != "" {
		t.Fatalf("ended: plan %+v next %+v", d.Plan, d.Next)
	}
	// A row that still carries the old subscription's plan (recorded
	// ended), and a new one in the same period: the new one's plan.
	prev = &billingAccount{AccountID: 7, Customer: "cus_1", Subscription: "sub_a", State: billing.StateEnded, Plan: "community",
		PaidPacks: map[string]int{}, PaidPeriodEnd: periodEnd}
	d = decideBilling(planIn(prev, paidSub("sub_b", "active", nil), "business"))
	if d.Plan == nil || d.Plan.Plan != "business" || d.Next.Plan != "business" || d.Next.Subscription != "sub_b" {
		t.Fatalf("new subscription: plan %+v next %+v", d.Plan, d.Next)
	}
}

func TestDecideSavesFacts(t *testing.T) {
	expires := periodEnd.Add(-48 * time.Hour)
	prev := &billingAccount{AccountID: 7, Customer: "cus_1", Subscription: "sub_1", State: billing.StatePaid, PaidPacks: map[string]int{},
		Live: true, Collecting: true, PendingUpdate: true, PendingExpires: expires}
	prev.Billable, prev.RenewalFailing = true, true
	sub := paidSub("sub_1", "active", nil)
	sub.Live, sub.Billable = true, true
	d := decideBilling(decideIn(prev, sub, nil))
	if !d.Next.Billable || d.Next.RenewalFailing {
		t.Fatalf("running facts not saved: %+v", d.Next)
	}
	if !d.Save || !d.Next.Live || d.Next.Collecting || d.Next.PendingUpdate || !d.Next.PendingExpires.IsZero() {
		t.Fatalf("cleared facts not saved: %+v", d.Next)
	}
	sub.Collecting, sub.PendingUpdate, sub.PendingExpires = true, true, expires
	sub.ProviderStatus, sub.State = "past_due", billing.StatePaid
	sub.RenewalFailing = true
	d = decideBilling(decideIn(prev, sub, nil))
	if !d.Next.Live || !d.Next.Collecting || !d.Next.PendingUpdate || !d.Next.PendingExpires.Equal(expires) ||
		!d.Next.Billable || !d.Next.RenewalFailing {
		t.Fatalf("paid facts: %+v", d.Next)
	}
	// Pending and ended reads save their facts too.
	pending := paidSub("sub_1", "incomplete", nil)
	pending.Live, pending.Collecting = true, true
	d = decideBilling(decideIn(prev, pending, nil))
	if !d.Save || !d.Next.Live || !d.Next.Collecting {
		t.Fatalf("pending facts: %+v", d.Next)
	}
	unpaid := paidSub("sub_1", "unpaid", nil)
	unpaid.Live, unpaid.Collecting = true, true
	d = decideBilling(decideIn(prev, unpaid, nil))
	if !d.Save || !d.Next.Live || !d.Next.Collecting || d.Next.State != billing.StateEnded {
		t.Fatalf("unpaid facts: %+v", d.Next)
	}
	ended := paidSub("sub_1", "canceled", nil)
	d = decideBilling(decideIn(prev, ended, nil))
	if d.Next.Live || d.Next.Collecting || d.Next.PendingUpdate || d.Next.Billable || d.Next.RenewalFailing {
		t.Fatalf("canceled facts: %+v", d.Next)
	}
}

func TestDecideBillingStoresAnnual(t *testing.T) {
	prev := &billingAccount{AccountID: 7, Customer: "cus_1", Subscription: "sub_1", State: billing.StatePaid, PaidPacks: map[string]int{},
		Annual: 5200}
	read := paidSub("sub_1", "active", nil)
	read.FreshRead, read.Annual, read.AnnualKnown = true, 2400, true
	if d := decideBilling(decideIn(prev, read, nil)); !d.Save || d.Next.Annual != 2400 {
		t.Errorf("known read: Annual = %d, want 2400", d.Next.Annual)
	}
	unknown := paidSub("sub_1", "active", nil)
	unknown.FreshRead = true
	if d := decideBilling(decideIn(prev, unknown, nil)); !d.Save || d.Next.Annual != -1 {
		t.Errorf("unknown read: Annual = %d, want -1", d.Next.Annual)
	}
	answer := paidSub("sub_1", "active", nil)
	answer.Annual, answer.AnnualKnown = 2400, true // a write's answer: FreshRead false
	if d := decideBilling(decideIn(prev, answer, nil)); !d.Save || d.Next.Annual != 5200 {
		t.Errorf("write answer: Annual = %d, want the stored 5200", d.Next.Annual)
	}
}

func TestFactsReadAt(t *testing.T) {
	bf := newBillingFixture(t)
	ctx := context.Background()
	bf.put(bf.personalSub("sub_1", "active", nil))
	if err := bf.srv.syncSubscription(ctx, "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	factsReadAt := func() time.Time {
		t.Helper()
		b, err := bf.st.BillingAccount(bf.acct.ID)
		if err != nil || b == nil {
			t.Fatalf("billing row = %+v, %v", b, err)
		}
		return b.FactsReadAt
	}
	if got := factsReadAt(); !got.Equal(billingNow) {
		t.Fatalf("after a sync: FactsReadAt = %v, want %v", got, billingNow)
	}

	// A failed read leaves it.
	bf.fake.Lock()
	bf.fake.SubErr = map[string]error{"sub_1": errors.New("network down")}
	bf.fake.Unlock()
	if err := bf.srv.syncSubscription(ctx, "sub_1", billingNow.Add(time.Hour)); err == nil {
		t.Fatal("failed read: no error")
	}
	if got := factsReadAt(); !got.Equal(billingNow) {
		t.Errorf("after a failed read: FactsReadAt = %v, want %v", got, billingNow)
	}
	bf.fake.Lock()
	bf.fake.SubErr = nil
	bf.fake.Unlock()

	// A read whose decision opens a problem instead of saving leaves it.
	other := bf.personalSub("sub_1", "active", nil)
	other.Account = "zzzzzz"
	bf.put(other)
	if err := bf.srv.syncSubscription(ctx, "sub_1", billingNow.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if open, _ := bf.st.BillingProblems(false); len(open) != 1 || open[0].Reason != problemAccountMismatch {
		t.Fatalf("problems = %+v", open)
	}
	if got := factsReadAt(); !got.Equal(billingNow) {
		t.Errorf("after an account mismatch: FactsReadAt = %v, want %v", got, billingNow)
	}

	// A write's answer applied through applyBillingRead leaves it.
	prev, err := bf.st.BillingAccount(bf.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	answer := bf.personalSub("sub_1", "active", nil) // FreshRead false
	if err := bf.srv.applyBillingRead(ctx, bf.acct, prev, answer, billingNow.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	b, _ := bf.st.BillingAccount(bf.acct.ID)
	if !b.SyncedAt.Equal(billingNow.Add(3*time.Hour)) || !b.FactsReadAt.Equal(billingNow) {
		t.Errorf("after a write answer: SyncedAt %v FactsReadAt %v; want the answer saved and FactsReadAt %v", b.SyncedAt, b.FactsReadAt, billingNow)
	}
}

func TestBillingRenewingUsesFacts(t *testing.T) {
	cases := []struct {
		b    billingAccount
		want bool
	}{
		{billingAccount{State: billing.StatePaid, Live: true}, true},
		{billingAccount{State: billing.StatePaid, Live: true, CancelAtPeriodEnd: true}, false},
		{billingAccount{State: billing.StatePaid, Live: false}, false},  // the state alone is not settlement
		{billingAccount{State: billing.StateEnded, Live: true}, true},   // unpaid: still charged at the provider
		{billingAccount{State: billing.StatePending, Live: true}, true}, // incomplete
		{billingAccount{State: billing.StateEnded, Live: false}, false},
	}
	for i, c := range cases {
		if got := billingRenewing(&c.b); got != c.want {
			t.Errorf("case %d %+v: billingRenewing = %v, want %v", i, c.b, got, c.want)
		}
	}
	// Through a sync's decision: the read's facts decide.
	unpaid := paidSub("sub_1", "unpaid", nil)
	unpaid.Live = true
	d := decideBilling(decideIn(nil, unpaid, nil))
	if !billingRenewing(&d.Next) {
		t.Fatalf("unpaid read: not renewing: %+v", d.Next)
	}
	stopped := paidSub("sub_1", "active", nil)
	stopped.Live, stopped.CancelAtPeriodEnd = true, true
	d = decideBilling(decideIn(nil, stopped, nil))
	if billingRenewing(&d.Next) {
		t.Fatalf("renewal stopped: still renewing: %+v", d.Next)
	}
}

// testFlatSub is a subscription to plan at quantity 1 on customer for
// account sqid, in usd.
func testFlatSub(id, customer, sqid, plan, status string) *billing.Subscription {
	items := []billing.Item{{ItemID: "si_" + id, PriceID: testPriceID("example-v1/" + plan + "/usd"), Quantity: 1, Currency: "usd"}}
	return &billing.Subscription{ID: id, Customer: customer, Account: sqid, ProviderStatus: status, State: billingStateFor(status),
		Live: billingLiveFor(status), Currency: "usd", PeriodEnd: periodEnd, ItemsComplete: true, Items: items}
}

func (bf *billingFixture) flatSub(id, plan, status string) *billing.Subscription {
	return testFlatSub(id, "cus_1", bf.acct.Sqid, plan, status)
}

// plans is the account's plan row's plan and its billing row's plan.
func (bf *billingFixture) plans(t *testing.T) (string, string) {
	t.Helper()
	row, err := bf.st.AccountPlan(bf.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := bf.st.BillingAccount(bf.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || b == nil {
		t.Fatalf("plan row %+v billing row %+v", row, b)
	}
	return row.Plan, b.Plan
}

func TestSyncPlanGoesThroughOneTransaction(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.flatSub("sub_1", "community", "active"))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	if row, b := bf.plans(t); row != "community" || b != "community" {
		t.Fatalf("first sync: plan row %q billing %q", row, b)
	}
	if _, err := bf.st.db.Exec(`CREATE TRIGGER fail_plan BEFORE UPDATE ON account_plans BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	bf.put(bf.flatSub("sub_1", "business", "active"))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow.Add(time.Hour)); err == nil {
		t.Fatal("a failed plan write was reported as success")
	}
	if row, b := bf.plans(t); row != "community" || b != "community" {
		t.Fatalf("billing plan committed without the plan write: plan row %q billing %q", row, b)
	}
	if b, _ := bf.st.BillingAccount(bf.acct.ID); !b.SyncedAt.Equal(billingNow) {
		t.Fatalf("billing row committed without the plan write: %+v", b)
	}
	if _, err := bf.st.db.Exec(`DROP TRIGGER fail_plan`); err != nil {
		t.Fatal(err)
	}
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(2*time.Hour))
	if row, b := bf.plans(t); row != "business" || b != "business" {
		t.Fatalf("the next pass did not finish the change: plan row %q billing %q", row, b)
	}
}

func TestDiscoveryAdoptsAFlatPlan(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.flatSub("sub_1", "community", "active"))
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(time.Hour))
	if row, b := bf.plans(t); row != "community" || b != "community" {
		t.Fatalf("discovered: plan row %q billing %q", row, b)
	}
	if b, _ := bf.st.BillingAccount(bf.acct.ID); !b.Live {
		t.Fatalf("billing row = %+v", b)
	}
}

func TestPendingReplacementThenPayment(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.flatSub("sub_1", "community", "active"))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	bf.put(bf.flatSub("sub_1", "community", "canceled"))
	bf.put(bf.flatSub("sub_2", "business", "incomplete"))
	if err := bf.srv.syncSubscription(context.Background(), "sub_2", billingNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	b, _ := bf.st.BillingAccount(bf.acct.ID)
	if b.Subscription != "sub_2" || b.State != billing.StatePending || b.Plan != "" {
		t.Fatalf("pending replacement kept the old plan: %+v", b)
	}
	if row, _ := bf.plans(t); row != "free" {
		t.Fatalf("pending replacement: plan %q", row)
	}
	bf.put(bf.flatSub("sub_2", "business", "active"))
	if err := bf.srv.syncSubscription(context.Background(), "sub_2", billingNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if row, b := bf.plans(t); row != "business" || b != "business" {
		t.Fatalf("paid replacement: plan row %q billing %q", row, b)
	}
}

// A missing-subscription close and a sync that writes a plan, in both
// orders: the billing row's plan always agrees with the plan row, and a
// close never ends a subscription a newer read found.
func TestMissingClosureRacesPlanWrite(t *testing.T) {
	setup := func(t *testing.T) (*billingFixture, int64) {
		bf := newBillingFixture(t)
		bf.ready(t)
		bf.put(bf.flatSub("sub_1", "community", "active"))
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
		return bf, open[0].ID
	}
	consistent := func(t *testing.T, bf *billingFixture, wantPlan string) {
		t.Helper()
		row, _ := bf.st.AccountPlan(bf.acct.ID)
		b, _ := bf.st.BillingAccount(bf.acct.ID)
		billingPlan := b.Plan
		if billingPlan == "" {
			billingPlan = "free"
		}
		if row.Plan != wantPlan || billingPlan != row.Plan {
			t.Fatalf("inconsistent: plan row %q; billing plan %q state %s; want %q", row.Plan, b.Plan, b.State, wantPlan)
		}
	}

	t.Run("sync between the close's steps", func(t *testing.T) {
		bf, id := setup(t)
		bf.put(bf.flatSub("sub_1", "business", "active"))
		var once sync.Once
		bf.fake.Lock()
		bf.fake.BeforeSubscription = func(string) error {
			var fire bool
			once.Do(func() { fire = true })
			if !fire {
				return nil
			}
			// The close's first read answers not found; meanwhile a sync
			// reads the subscription, now on Business, and commits.
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = bf.srv.syncSubscription(context.Background(), "sub_1", billingNow.Add(time.Minute))
			}()
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				t.Error("the racing sync did not finish")
			}
			return billing.ErrNotFound
		}
		bf.fake.Unlock()
		op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-seat-race")
		if status, out := postJSON(t, billingCloseURL(bf.consoleFixture, id), map[string]any{"note": "gone"}, op); status == http.StatusOK {
			t.Fatalf("close succeeded over a newer sync: %v", out)
		}
		consistent(t, bf, "business")
		if b, _ := bf.st.BillingAccount(bf.acct.ID); b.State != billing.StatePaid {
			t.Fatalf("billing row = %+v", b)
		}
	})

	t.Run("close then sync", func(t *testing.T) {
		bf, id := setup(t)
		op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-seat-close")
		if status, out := postJSON(t, billingCloseURL(bf.consoleFixture, id), map[string]any{"note": "gone"}, op); status != http.StatusOK {
			t.Fatalf("close: %d %v", status, out)
		}
		consistent(t, bf, "free")
		// The provider has it again, now on Business: the sync adopts it afresh.
		bf.put(bf.flatSub("sub_1", "business", "active"))
		if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		consistent(t, bf, "business")
	})
}
