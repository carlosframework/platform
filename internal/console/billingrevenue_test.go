package console

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/fxrate"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/usage"
)

func TestPayingNow(t *testing.T) {
	for _, c := range []struct {
		name           string
		billable, paid bool
		failing        bool
		want           bool
	}{
		{"running, paid", true, true, false, true},
		{"renewal failing, paid", true, true, true, true},
		{"not billable (a trial), paid", false, true, false, false},
		{"running, no payment", true, false, false, false},
		{"not billable, never paid", false, false, false, false},
	} {
		f := billingFact{Subscription: "sub_1", Billable: c.billable, RenewalFailing: c.failing, Paid: c.paid}
		if got := payingNow(f); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// The display status is never read.
	if payingNow(billingFact{Subscription: "sub_1", ProviderStatus: "running", Paid: true}) {
		t.Error("a provider status alone made the account paying")
	}
}

func TestBillingGroupOf(t *testing.T) {
	const exempt = OpsAccountID
	paying := func(annual int64) billingFact {
		return billingFact{AccountID: 7, Subscription: "sub_1", Billable: true, Paid: true, Annual: annual, Currency: "eur"}
	}
	withHouse := paying(0)
	withHouse.House = true
	exemptPaying := paying(2400)
	exemptPaying.AccountID = exempt
	cases := []struct {
		name string
		f    billingFact
		want billingGroup
	}{
		{"exempt, even when paying", exemptPaying, groupOurs},
		{"exempt, nothing else", billingFact{AccountID: exempt}, groupOurs},
		{"paying 2400", paying(2400), groupPaying},
		{"paying, amount unknown", paying(-1), groupPaying},
		{"paying 0 with a house row", withHouse, groupHouse},
		{"house row, never paid", billingFact{AccountID: 7, House: true}, groupHouse},
		{"sponsored source", billingFact{AccountID: 7, PlanSource: PlanSourceSponsored, Sponsored: true}, groupSponsored},
		{"operator source, sponsored limits", billingFact{AccountID: 7, PlanSource: PlanSourceOperator, Sponsored: true}, groupSponsored},
		{"not billable (a trial)", billingFact{AccountID: 7, Subscription: "sub_1", Paid: true, Annual: 2400}, groupFree},
		{"paying 0, no house row", paying(0), groupFree},
		{"default plan", billingFact{AccountID: 7, PlanSource: PlanSourceDefault}, groupFree},
	}
	for _, c := range cases {
		if got := billingGroupOf(c.f, exempt); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	if len(billingGroupOrder) != 5 || billingGroupOrder[0] != groupPaying || billingGroupOrder[4] != groupOurs {
		t.Errorf("billingGroupOrder = %v", billingGroupOrder)
	}
}

// payingFact is an active, paid subscription on account id.
func payingFact(id int64, currency string, annual int64) billingFact {
	return billingFact{AccountID: id, Subscription: "sub_" + currency, Subscribed: true, Billable: true, Paid: true,
		Currency: currency, Annual: annual}
}

func TestARROf(t *testing.T) {
	rates := eurRates{Day: "2026-11-06", FetchedAt: billingNow, PerEUR: map[string]float64{"usd": 1.12}}
	facts := []billingFact{payingFact(2, "eur", 2400), payingFact(3, "usd", 2800)}
	got := arrOf(facts, OpsAccountID, rates)
	want := arrTotals{ByCurrency: map[string]int64{"eur": 2400, "usd": 2800}, EUR: 4900, RateDay: "2026-11-06", Paying: 2}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("arrOf = %+v, want %+v", got, want)
	}

	cancelling := payingFact(4, "eur", 1200)
	cancelling.CancelAtPeriodEnd = true
	pastDue := payingFact(5, "eur", 600)
	pastDue.RenewalFailing = true
	exempt := payingFact(OpsAccountID, "eur", 9900)
	trialing := payingFact(6, "eur", 300)
	trialing.Billable = false
	unpaid := payingFact(7, "eur", 300)
	unpaid.Paid = false
	got = arrOf(append(facts, cancelling, pastDue, exempt, trialing, unpaid), OpsAccountID, rates)
	want = arrTotals{ByCurrency: map[string]int64{"eur": 3000, "usd": 2800}, EUR: 5500, RateDay: "2026-11-06", Paying: 4, Attention: 2}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("with cancelling, past_due, exempt, trialing, unpaid: %+v, want %+v", got, want)
	}

	// A currency with no rate: the euro total is 0 (the gate refuses it).
	got = arrOf([]billingFact{payingFact(2, "eur", 2400), payingFact(3, "gbp", 1000)}, OpsAccountID, rates)
	if got.EUR != 0 || got.ByCurrency["gbp"] != 1000 {
		t.Fatalf("no gbp rate: %+v", got)
	}
	if got := arrOf(nil, OpsAccountID, rates); got.EUR != 0 || len(got.ByCurrency) != 0 || got.Paying != 0 {
		t.Fatalf("no facts: %+v", got)
	}
}

func TestARROfUnknownAmount(t *testing.T) {
	rates := eurRates{Day: "2026-11-06", FetchedAt: billingNow, PerEUR: map[string]float64{"usd": 1.12}}
	cancellingUnknown := payingFact(4, "eur", -1)
	cancellingUnknown.CancelAtPeriodEnd = true
	got := arrOf([]billingFact{payingFact(2, "eur", -1), payingFact(3, "eur", 2400), cancellingUnknown, payingFact(OpsAccountID, "eur", -1)},
		OpsAccountID, rates)
	if got.Paying != 3 || got.Unknown != 2 || got.ByCurrency["eur"] != 2400 || got.EUR != 2400 || got.Attention != 1 {
		t.Fatalf("arrOf = %+v; want Paying 3, Unknown 2 (the cancelling one too), eur 2400", got)
	}
	// Unknown counts every factsRequired account, paying or not: a live
	// trial's unknown amount would be stored in its daily row. Not an
	// ended subscription's.
	trial := payingFact(5, "eur", -1)
	trial.Billable = false
	ended := payingFact(6, "eur", -1)
	ended.Subscribed, ended.Billable = false, false
	got = arrOf([]billingFact{payingFact(3, "eur", 2400), trial, ended}, OpsAccountID, rates)
	if got.Paying != 1 || got.Unknown != 1 {
		t.Fatalf("arrOf = %+v; want Paying 1, Unknown 1 (the trial)", got)
	}
	// The brief's case: one unknown beside a known eur 2400.
	got = arrOf([]billingFact{payingFact(2, "eur", -1), payingFact(3, "eur", 2400)}, OpsAccountID, rates)
	if got.Paying != 2 || got.Unknown != 1 {
		t.Fatalf("arrOf = %+v; want Paying 2, Unknown 1", got)
	}
}

func TestMoneyInputsFor(t *testing.T) {
	fx := newConsoleFixture(t)
	now := billingNow
	if err := fx.st.PutEURRates(fxrate.Rates{Day: "2026-10-24", PerEUR: map[string]float64{"usd": 1.12}}, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetPaymentsReconciled(now.Add(-10 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	fresh := payingFact(2, "eur", 2400)
	fresh.FactsReadAt = now.Add(-30 * time.Minute)
	stale := payingFact(3, "usd", 2800)
	stale.FactsReadAt = now.Add(-3 * time.Hour)
	trialing := payingFact(4, "eur", 300)
	trialing.Billable = false
	trialing.FactsReadAt = now.Add(-30 * 24 * time.Hour)
	exempt := payingFact(OpsAccountID, "eur", 900)
	ended := payingFact(5, "eur", 300)
	ended.Subscribed, ended.Billable = false, false
	neverRead := billingFact{AccountID: 6, Subscription: "sub_6", Subscribed: true, Annual: -1}
	facts := []billingFact{fresh, stale, trialing, exempt, ended, neverRead}
	in, err := fx.srv.moneyInputsFor(now, facts, arrTotals{Unknown: 4})
	if err != nil {
		t.Fatal(err)
	}
	// Stale: the paying usd account, the live trial (a live subscription
	// needs current facts, paying or not) and the never-read one; not the
	// exempt account or the ended subscription.
	if in.StaleFacts != 3 || in.Unknown != 4 || !in.Now.Equal(now) {
		t.Fatalf("inputs = %+v; want StaleFacts 3, Unknown 4", in)
	}
	if !in.Reconciled.Equal(now.Add(-10*time.Minute)) || in.Rates.Day != "2026-10-24" || !in.Rates.FetchedAt.Equal(now.Add(-time.Hour)) {
		t.Fatalf("inputs = %+v; want the stored reconcile and rates", in)
	}
	if in.EconomicsComplete || in.PlatformOK != nil {
		t.Fatalf("cost inputs set: %+v", in)
	}
}

func TestBillingFactsQuery(t *testing.T) {
	st, ids := planStore(t, "bab", "bac", "bad", "bae", "baf")
	created := time.Unix(1_700_000_000, 0).UTC()
	if err := st.CreateAccount(OpsAccountID, "shop", "ops", "ops@example.com", created); err != nil {
		t.Fatal(err)
	}
	// bab pays: two subscription payments and a once-off before them.
	if _, err := st.SetAccountPlan(ids["bab"], "personal", map[string]int{"apps": 2}, 0, PlanSourceBilling, nil, "", "billing", billingNow); err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"shop", "blog"} {
		if _, err := st.CreateAppIn(ids["bab"], app, "bab@example.com", billingNow); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetBillingCustomer(ids["bab"], "cus_1", billingNow); err != nil {
		t.Fatal(err)
	}
	b, _ := st.BillingAccount(ids["bab"])
	b.Subscription, b.ProviderStatus, b.State, b.Currency, b.Billable, b.Live = "sub_1", "active", billing.StatePaid, "eur", true, true
	b.Annual, b.FactsReadAt, b.PeriodEnd, b.CancelAtPeriodEnd = 2400, billingNow, billingNow.Add(300*24*time.Hour), true
	if err := st.PutBillingState(*b); err != nil {
		t.Fatal(err)
	}
	first := testCharge("mv_first", "ch_first")
	first.At = billingNow.Add(-60 * 24 * time.Hour)
	second := testCharge("mv_second", "ch_second")
	second.At = billingNow.Add(-24 * time.Hour)
	onceOff := testCharge("mv_once", "ch_once")
	onceOff.Kind, onceOff.Subscription, onceOff.At = billing.PaymentOnceOff, "", billingNow.Add(-90*24*time.Hour)
	for _, p := range []billing.Payment{second, first, onceOff} {
		recordPayment(t, st, p)
	}
	// bac is a house account; bad sponsored (launch); bae on its default
	// plan with an operator's sponsored limits; baf deleted.
	if err := st.SetBillingHouse(ids["bac"], true, "ops@example.com", "", billingNow); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAccountPlan(ids["bad"], "personal", nil, 0, PlanSourceSponsored, &plans.Limits{RunningThings: 12}, "", "ops", billingNow); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAccountPlan(ids["bae"], "free", nil, 0, PlanSourceOperator, &plans.Limits{RunningThings: 3}, "", "ops", billingNow); err != nil {
		t.Fatal(err)
	}
	if err := st.ReapAccount(ids["baf"], billingNow); err != nil {
		t.Fatal(err)
	}

	facts, err := st.BillingFacts()
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	byID := map[int64]billingFact{}
	for _, f := range facts {
		got = append(got, f.AccountID)
		byID[f.AccountID] = f
	}
	if want := []int64{OpsAccountID, ids["bab"], ids["bac"], ids["bad"], ids["bae"]}; !reflect.DeepEqual(got, want) {
		t.Fatalf("accounts = %v, want %v (id order, deleted absent)", got, want)
	}
	bab := byID[ids["bab"]]
	want := billingFact{
		AccountID: ids["bab"], Sqid: "bab", Name: "bab", Created: created, Apps: 2,
		Plan: "personal", Packs: map[string]int{"apps": 2}, PlanSource: PlanSourceBilling,
		Subscription: "sub_1", ProviderStatus: "active", Billable: true, Currency: "eur", CancelAtPeriodEnd: true,
		PeriodEnd: billingNow.Add(300 * 24 * time.Hour), Annual: 2400, FactsReadAt: billingNow,
		Subscribed: true, Paid: true, FirstPaid: first.At,
	}
	if !reflect.DeepEqual(bab, want) {
		t.Fatalf("bab = %+v\nwant %+v", bab, want)
	}
	if f := byID[ids["bac"]]; !f.House || f.Paid || f.Annual != -1 || f.Subscription != "" || f.Apps != 0 {
		t.Errorf("bac = %+v; want a house account, no subscription, amount unknown", f)
	}
	if f := byID[ids["bad"]]; !f.Sponsored || f.PlanSource != PlanSourceSponsored {
		t.Errorf("bad = %+v; want sponsored", f)
	}
	if f := byID[ids["bae"]]; !f.Sponsored || f.PlanSource != PlanSourceOperator {
		t.Errorf("bae = %+v; want sponsored limits", f)
	}
	groups := map[int64]billingGroup{}
	for _, f := range facts {
		groups[f.AccountID] = billingGroupOf(f, OpsAccountID)
	}
	wantGroups := map[int64]billingGroup{OpsAccountID: groupOurs, ids["bab"]: groupPaying, ids["bac"]: groupHouse,
		ids["bad"]: groupSponsored, ids["bae"]: groupSponsored}
	if !maps.Equal(groups, wantGroups) {
		t.Errorf("groups = %v, want %v", groups, wantGroups)
	}
}

// snapFixture is a billing console with one paying usd subscription,
// sub_1 on the fixture's account at 2400 a year, its first charge waiting
// on the provider, and usd rates fetched at start.
type snapFixture struct {
	*billingFixture
	swept map[string]bool // days with a storage sweep in place
}

func newSnapFixture(t *testing.T, start time.Time) *snapFixture {
	t.Helper()
	bf := newBillingFixture(t)
	bf.ready(t)
	if err := bf.st.PutEURRates(fxrate.Rates{Day: "2026-10-24", PerEUR: map[string]float64{"usd": 1.12}}, start); err != nil {
		t.Fatal(err)
	}
	sf := &snapFixture{billingFixture: bf, swept: map[string]bool{}}
	sf.subscribe(t, bf.acct, "cus_1", "sub_1", 2400, start.Add(-time.Hour))
	return sf
}

// subscribe binds acct's billing row to sub (pending until the sync reads
// it), puts an active usd subscription at annual on the provider, and its
// first charge at paidAt.
func (sf *snapFixture) subscribe(t *testing.T, acct *Account, customer, sub string, annual int64, paidAt time.Time) {
	t.Helper()
	s := testPersonalSub(sub, customer, acct.Sqid, "active", nil)
	s.Annual, s.AnnualKnown = annual, true
	sf.put(s)
	b, err := sf.st.BillingAccount(acct.ID)
	if err != nil || b == nil {
		t.Fatalf("billing row %d: %+v, %v", acct.ID, b, err)
	}
	b.Subscription, b.State = sub, billing.StatePending
	if err := sf.st.PutBillingState(*b); err != nil {
		t.Fatal(err)
	}
	m, rec := testChargeRecord("ch_"+sub, paidAt, annual)
	rec.Charge.Customer, rec.Charge.Subscription = customer, sub
	sf.seedMovement(m)
	sf.setCharge(m.Charge, rec)
}

// setStatus moves sub on the provider to status.
func (sf *snapFixture) setStatus(sub, status string) {
	sf.fake.Lock()
	defer sf.fake.Unlock()
	s := sf.fake.Subs[sub]
	s.ProviderStatus, s.State, s.Live = status, billingStateFor(status), billingLiveFor(status)
	s.Billable, s.RenewalFailing = billingBillableFor(status), status == "past_due"
}

func (sf *snapFixture) failMoney(err error) {
	sf.fake.Lock()
	sf.fake.MoneyErr = err
	sf.fake.Unlock()
}

func (sf *snapFixture) failSub(sub string, err error) {
	sf.fake.Lock()
	defer sf.fake.Unlock()
	if err == nil {
		sf.fake.SubErr = nil
		return
	}
	sf.fake.SubErr = map[string]error{sub: err}
}

// pass runs the billing worker's round at at, with that day's storage
// sweep in place so the subscription sync fails nothing of its own.
func (sf *snapFixture) pass(t *testing.T, at time.Time) {
	t.Helper()
	if day := usage.DayOf(at); !sf.swept[day] {
		sf.swept[day] = true
		putStoreJSON(t, sf.rel, usage.StorageDayKey(day), usage.StorageDay{V: 1, Date: day, Apps: map[string]usage.AppStorage{}})
	}
	if err := sf.srv.billingRound(context.Background(), at); err != nil {
		t.Fatal(err)
	}
}

func arrDay(t *testing.T, s *Store, day string) arrSnapshot {
	t.Helper()
	snaps, err := s.ARRSnapshots(day, day)
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 1 {
		t.Fatalf("snapshots for %s = %+v; want one", day, snaps)
	}
	return snaps[0]
}

func accountDays(t *testing.T, s *Store, from, to string) []accountDay {
	t.Helper()
	rows, err := s.AccountDays(from, to)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestSnapshotTodayReplaceable(t *testing.T) {
	day := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	sf := newSnapFixture(t, day.Add(8*time.Hour))
	second := planAccount(t, sf.consoleFixture, 502)
	if err := sf.st.SetBillingCustomer(second.ID, "cus_2", day); err != nil {
		t.Fatal(err)
	}
	sf.subscribe(t, second, "cus_2", "sub_2", 1200, day.Add(7*time.Hour))

	sf.pass(t, day.Add(8*time.Hour))
	if a := arrDay(t, sf.st, "2026-10-25"); !a.Complete || a.Paying != 2 {
		t.Fatalf("first pass: %+v; want complete, two paying", a)
	}
	// The reconcile fails for three hours: today is rewritten incomplete.
	sf.failMoney(errors.New("permission denied"))
	sf.pass(t, day.Add(11*time.Hour))
	a := arrDay(t, sf.st, "2026-10-25")
	if a.Complete || a.Why != moneyWhyPayments || a.Paying != 2 || a.ARR["usd"] != 3600 {
		t.Fatalf("stale reconcile: %+v; want incomplete for payments, both paying", a)
	}
	if rows := accountDays(t, sf.st, "2026-10-25", "2026-10-25"); len(rows) != 2 {
		t.Fatalf("account rows = %+v; want two", rows)
	}
	// sub_2 ends; the reconcile works again.
	sf.setStatus("sub_2", "canceled")
	sf.failMoney(nil)
	sf.pass(t, day.Add(12*time.Hour))
	a = arrDay(t, sf.st, "2026-10-25")
	want := arrSnapshot{Day: "2026-10-25", ARR: map[string]int64{"usd": 2400}, EUR: 2143, RateDay: "2026-10-24", Paying: 1, Complete: true}
	if !reflect.DeepEqual(a, want) {
		t.Fatalf("after recovery: %+v, want %+v", a, want)
	}
	rows := accountDays(t, sf.st, "2026-10-25", "2026-10-25")
	wantRows := []accountDay{{Day: "2026-10-25", AccountID: sf.acct.ID, Annual: 2400, Currency: "usd", AnnualEUR: 2143, Paying: true, InARR: true}}
	if !reflect.DeepEqual(rows, wantRows) {
		t.Fatalf("account rows = %+v, want %+v", rows, wantRows)
	}
}

func TestSnapshotEarlierDaysFrozen(t *testing.T) {
	day := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	sf := newSnapFixture(t, day.Add(9*time.Hour))
	sf.pass(t, day.Add(10*time.Hour))
	before := arrDay(t, sf.st, "2026-10-25")
	beforeRows := accountDays(t, sf.st, "2026-10-25", "2026-10-25")
	if !before.Complete || len(beforeRows) != 1 {
		t.Fatalf("first day: %+v, %+v", before, beforeRows)
	}

	next := day.Add(24 * time.Hour)
	err := sf.st.PutDailySnapshot(arrSnapshot{Day: "2026-10-25", ARR: map[string]int64{"usd": 1}, Complete: true},
		[]accountDay{{Day: "2026-10-25", AccountID: sf.acct.ID, Annual: 1, Currency: "usd"}}, "2026-10-26", next)
	if err == nil {
		t.Fatal("writing yesterday: nil error, want refused")
	}
	if err := sf.st.PutDailySnapshot(arrSnapshot{Day: "2026-10-27", Complete: true}, nil, "2026-10-26", next); err == nil {
		t.Fatal("writing tomorrow: nil error, want refused")
	}
	if a := arrDay(t, sf.st, "2026-10-25"); !reflect.DeepEqual(a, before) {
		t.Fatalf("yesterday changed: %+v, was %+v", a, before)
	}

	sf.pass(t, next.Add(10*time.Hour))
	snaps, err := sf.st.ARRSnapshots("2026-10-01", "2026-10-31")
	if err != nil || len(snaps) != 2 || snaps[0].Day != "2026-10-25" || snaps[1].Day != "2026-10-26" {
		t.Fatalf("snapshots = %+v, %v; want two days, oldest first", snaps, err)
	}
	if !reflect.DeepEqual(snaps[0], before) {
		t.Fatalf("first day changed by the next day's pass: %+v, was %+v", snaps[0], before)
	}
	if rows := accountDays(t, sf.st, "2026-10-25", "2026-10-25"); !reflect.DeepEqual(rows, beforeRows) {
		t.Fatalf("first day's rows changed: %+v, were %+v", rows, beforeRows)
	}
	if rows := accountDays(t, sf.st, "2026-10-25", "2026-10-26"); len(rows) != 2 || rows[1].Day != "2026-10-26" {
		t.Fatalf("both days' rows = %+v", rows)
	}
}

func TestSnapshotStartsAtFirstPass(t *testing.T) {
	day := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	sf := newSnapFixture(t, day.Add(9*time.Hour))
	// Older payments, months before the first pass.
	m, rec := testChargeRecord("ch_old", day.Add(-90*24*time.Hour), 2400)
	sf.seedMovement(m)
	sf.setCharge(m.Charge, rec)
	if d, err := sf.st.FirstSnapshotDay(); err != nil || d != "" {
		t.Fatalf("before any pass: %q, %v", d, err)
	}
	sf.pass(t, day.Add(10*time.Hour))
	snaps, err := sf.st.ARRSnapshots("2000-01-01", "2100-01-01")
	if err != nil || len(snaps) != 1 || snaps[0].Day != "2026-10-25" {
		t.Fatalf("snapshots = %+v, %v; want today only", snaps, err)
	}
	if d, err := sf.st.FirstSnapshotDay(); err != nil || d != "2026-10-25" {
		t.Fatalf("FirstSnapshotDay = %q, %v", d, err)
	}
}

func TestSnapshotFailureAcrossMidnight(t *testing.T) {
	d := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	sf := newSnapFixture(t, d.Add(20*time.Hour))
	sf.pass(t, d.Add(21*time.Hour))
	if a := arrDay(t, sf.st, "2026-10-25"); !a.Complete {
		t.Fatalf("21:00: %+v; want complete", a)
	}
	sf.failMoney(errors.New("permission denied"))
	sf.pass(t, d.Add(22*time.Hour))
	if a := arrDay(t, sf.st, "2026-10-25"); !a.Complete {
		t.Fatalf("22:00, reconciled an hour ago: %+v; want complete", a)
	}
	sf.pass(t, d.Add(23*time.Hour))
	if a := arrDay(t, sf.st, "2026-10-25"); a.Complete || a.Why != moneyWhyPayments {
		t.Fatalf("23:00: %+v; want incomplete for payments", a)
	}
	sf.pass(t, d.Add(24*time.Hour+30*time.Minute))
	if a := arrDay(t, sf.st, "2026-10-26"); a.Complete || a.Why != moneyWhyPayments {
		t.Fatalf("00:30: %+v; want incomplete for payments", a)
	}
	sf.failMoney(nil)
	sf.pass(t, d.Add(26*time.Hour))
	if a := arrDay(t, sf.st, "2026-10-26"); !a.Complete || a.Why != "" {
		t.Fatalf("02:00: %+v; want complete", a)
	}
	if a := arrDay(t, sf.st, "2026-10-25"); a.Complete || a.Why != moneyWhyPayments {
		t.Fatalf("day D after recovery: %+v; want its 23:00 write, incomplete for payments", a)
	}
}

func TestSnapshotStaleFacts(t *testing.T) {
	t0 := time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)
	sf := newSnapFixture(t, t0)
	today := "2026-10-25"
	sf.pass(t, t0)
	if a := arrDay(t, sf.st, today); !a.Complete {
		t.Fatalf("t0: %+v; want complete", a)
	}
	// The subscription reads fail; the payment reconcile works.
	sf.failSub("sub_1", errors.New("network down"))
	sf.pass(t, t0.Add(time.Hour))
	if a := arrDay(t, sf.st, today); !a.Complete {
		t.Fatalf("t0+1h: %+v; want complete", a)
	}
	for _, h := range []time.Duration{2, 3} {
		sf.pass(t, t0.Add(h*time.Hour))
		if a := arrDay(t, sf.st, today); a.Complete || a.Why != moneyWhyFacts {
			t.Fatalf("t0+%dh: %+v; want incomplete for facts", h, a)
		}
	}
	// The reads work again and the reconcile fails instead.
	sf.failSub("sub_1", nil)
	sf.failMoney(errors.New("permission denied"))
	sf.pass(t, t0.Add(4*time.Hour))
	if a := arrDay(t, sf.st, today); !a.Complete {
		t.Fatalf("t0+4h: %+v; want complete (reconciled an hour ago)", a)
	}
	sf.pass(t, t0.Add(5*time.Hour))
	if a := arrDay(t, sf.st, today); a.Complete || a.Why != moneyWhyPayments {
		t.Fatalf("t0+5h: %+v; want incomplete for payments", a)
	}
}

func TestBillingRevenueNow(t *testing.T) {
	d := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	sf := newSnapFixture(t, d.Add(8*time.Hour))
	if err := sf.st.SetBillingHouse(planAccount(t, sf.consoleFixture, 503).ID, true, "ops@example.com", "", d); err != nil {
		t.Fatal(err)
	}
	sf.pass(t, d.Add(9*time.Hour))
	rev, facts, err := sf.srv.billingRevenueNow(d.Add(9*time.Hour + 30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != rev.Accounts || rev.Paying != 1 || rev.ByCurrency["usd"] != 2400 || rev.EUR != 2143 || !rev.TestMode {
		t.Fatalf("revenue = %+v", rev)
	}
	if rev.Groups[groupPaying] != 1 || rev.Groups[groupHouse] != 1 {
		t.Fatalf("groups = %v", rev.Groups)
	}
	total := 0
	for _, n := range rev.Groups {
		total += n
	}
	if total != rev.Accounts {
		t.Fatalf("groups %v do not cover the %d accounts", rev.Groups, rev.Accounts)
	}
	if rev.MonthStart == nil || rev.MonthStart.Day != "2026-10-25" {
		t.Fatalf("MonthStart = %+v; want the first snapshot this month", rev.MonthStart)
	}
	if ok, why := moneyReady(rev.Inputs, moneyUse{Inputs: inFacts | inPayments | inAmounts | inRates, Currencies: []string{"usd"}}); !ok {
		t.Fatalf("inputs %+v refuse ARR: %s", rev.Inputs, why)
	}
	// Next month, October's snapshot is not this month's start.
	rev, _, err = sf.srv.billingRevenueNow(time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
	if err != nil || rev.MonthStart != nil {
		t.Fatalf("November: MonthStart = %+v, %v; want none", rev.MonthStart, err)
	}
}

// An account whose subscription has lost its paid limits but may still be
// charged (unpaid, live) keeps its daily row; a cancelled one (not live)
// has none.
func TestSnapshotRowsFollowLive(t *testing.T) {
	day := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	sf := newSnapFixture(t, day.Add(8*time.Hour))
	second := planAccount(t, sf.consoleFixture, 502)
	if err := sf.st.SetBillingCustomer(second.ID, "cus_2", day); err != nil {
		t.Fatal(err)
	}
	sf.subscribe(t, second, "cus_2", "sub_2", 1200, day.Add(7*time.Hour))
	sf.pass(t, day.Add(8*time.Hour))

	sf.setStatus("sub_2", "unpaid")
	sf.pass(t, day.Add(9*time.Hour))
	b, err := sf.st.BillingAccount(second.ID)
	if err != nil || b.State != billing.StateEnded || !b.Live {
		t.Fatalf("sub_2 billing row = %+v, %v; want ended and live", b, err)
	}
	rows := accountDays(t, sf.st, "2026-10-25", "2026-10-25")
	if len(rows) != 2 || rows[1].AccountID != second.ID || rows[1].Paying || rows[1].InARR || rows[1].Annual != 1200 {
		t.Fatalf("unpaid but live: rows = %+v; want sub_2's row, not paying", rows)
	}
	if a := arrDay(t, sf.st, "2026-10-25"); !a.Complete || a.Paying != 1 || a.ARR["usd"] != 2400 {
		t.Fatalf("unpaid but live: %+v", a)
	}

	// The provider cancels it; the sync no longer reads an ended
	// subscription, so the webhook's read brings the cancel in.
	sf.setStatus("sub_2", "canceled")
	if err := sf.srv.syncSubscription(context.Background(), "sub_2", day.Add(10*time.Hour)); err != nil {
		t.Fatal(err)
	}
	sf.pass(t, day.Add(10*time.Hour))
	rows = accountDays(t, sf.st, "2026-10-25", "2026-10-25")
	if len(rows) != 1 || rows[0].AccountID != sf.acct.ID {
		t.Fatalf("cancelled: rows = %+v; want sub_1's only", rows)
	}
}

// A cancelling account whose yearly amount is unknown would store -1 in
// its daily row, so the snapshot is not complete.
func TestSnapshotCancellingUnknownAmount(t *testing.T) {
	day := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	sf := newSnapFixture(t, day.Add(8*time.Hour))
	sf.fake.Lock()
	s := sf.fake.Subs["sub_1"]
	s.CancelAtPeriodEnd, s.Annual, s.AnnualKnown = true, 0, false
	sf.fake.Unlock()
	sf.pass(t, day.Add(9*time.Hour))
	a := arrDay(t, sf.st, "2026-10-25")
	if a.Complete || a.Why != moneyWhyAmounts || a.Paying != 1 || len(a.ARR) != 0 {
		t.Fatalf("snapshot = %+v; want incomplete for amounts, one paying, no ARR", a)
	}
	rows := accountDays(t, sf.st, "2026-10-25", "2026-10-25")
	if len(rows) != 1 || rows[0].Annual != -1 || rows[0].InARR || !rows[0].Paying {
		t.Fatalf("rows = %+v; want the cancelling account at -1", rows)
	}
}

// TestFactsRequiredInvariant guards Ruling 23 over stored states, through
// the real store, the snapshot pass and billingRevenueNow: for every
// combination of billable, live, yearly amount, facts age, cancel and
// exempt on one account that has paid, the day's snapshot is complete iff
// every non-exempt live account has fresh facts and a known amount; the
// revenue door's ARR agrees with it, and so does its facts input alone.
// The migration's defaults on a live subscription (not billable, amount
// -1, never read) are refused for facts.
func TestFactsRequiredInvariant(t *testing.T) {
	bf := newBillingFixture(t)
	now := billingNow
	today := now.UTC().Format(snapshotDayFormat)
	if err := bf.st.PutEURRates(fxrate.Rates{Day: "2026-10-24", PerEUR: map[string]float64{"usd": 1.12}}, now); err != nil {
		t.Fatal(err)
	}
	if err := bf.st.SetPaymentsReconciled(now); err != nil {
		t.Fatal(err)
	}
	paid := testCharge("mv_paid", "ch_paid")
	paid.At = now.Add(-30 * 24 * time.Hour)
	recordPayment(t, bf.st, paid) // sub_1 on cus_1: the account has paid
	base, err := bf.st.BillingAccount(bf.acct.ID)
	if err != nil || base == nil {
		t.Fatalf("billing row: %+v, %v", base, err)
	}
	defaultExempt := bf.st.planExemptID
	t.Cleanup(func() { bf.st.planExemptID = defaultExempt })

	factsAges := map[string]time.Time{"never": {}, "3h old": now.Add(-3 * time.Hour), "fresh": now.Add(-10 * time.Minute)}
	cases := 0
	for _, billable := range []bool{false, true} {
		for _, live := range []bool{false, true} {
			for _, annual := range []int64{-1, 0, 2400} {
				for _, age := range []string{"never", "3h old", "fresh"} {
					for _, cancel := range []bool{false, true} {
						for _, exempt := range []bool{false, true} {
							cases++
							name := fmt.Sprintf("billable=%v live=%v annual=%d facts=%s cancel=%v exempt=%v",
								billable, live, annual, age, cancel, exempt)
							b := *base
							b.Subscription, b.Currency, b.State = "sub_1", "eur", billing.StatePaid
							b.Billable, b.Live, b.Annual, b.FactsReadAt, b.CancelAtPeriodEnd = billable, live, annual, factsAges[age], cancel
							if err := bf.st.PutBillingState(b); err != nil {
								t.Fatalf("%s: %v", name, err)
							}
							bf.st.planExemptID = defaultExempt
							if exempt {
								bf.st.planExemptID = bf.acct.ID
							}
							if err := bf.srv.billingSnapshotPass(context.Background(), now); err != nil {
								t.Fatalf("%s: snapshot: %v", name, err)
							}
							required := !exempt && live
							fresh := age == "fresh"
							wantComplete := !required || (fresh && annual != -1)
							a := arrDay(t, bf.st, today)
							if a.Complete != wantComplete {
								t.Errorf("%s: snapshot complete=%v (why %q), want %v", name, a.Complete, a.Why, wantComplete)
							}
							rev, _, err := bf.srv.billingRevenueNow(now)
							if err != nil {
								t.Fatalf("%s: revenue: %v", name, err)
							}
							figs, reply := revenueFigures(rev, rev.Inputs)
							if figs[0].Name != "arr" || figs[0].Shown != a.Complete || reply.ARR.Available != a.Complete {
								t.Errorf("%s: door ARR shown=%v, snapshot complete=%v", name, figs[0].Shown, a.Complete)
							}
							if ok, _ := moneyReady(rev.Inputs, moneyUse{Inputs: inFacts}); ok != (!required || fresh) {
								t.Errorf("%s: inFacts ready=%v, want %v", name, ok, !required || fresh)
							}
							wantARR := int64(0)
							if !exempt && billable && !cancel && annual > 0 {
								wantARR = annual
							}
							if rev.ByCurrency["eur"] != wantARR || a.ARR["eur"] != wantARR {
								t.Errorf("%s: ARR door %d snapshot %d, want %d", name, rev.ByCurrency["eur"], a.ARR["eur"], wantARR)
							}
							if !billable && live && annual == -1 && age == "never" && !exempt && (a.Complete || a.Why != moneyWhyFacts) {
								t.Errorf("%s: migration defaults: %+v, want refused for facts", name, a)
							}
						}
					}
				}
			}
		}
	}
	if cases != 144 {
		t.Fatalf("%d cases, want 144", cases)
	}
}
