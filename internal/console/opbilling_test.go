package console

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/fxrate"
)

// opBillingRoutes is the three billing pages and the <h1> each carries.
var opBillingRoutes = []struct{ Path, H1 string }{
	{"/fleet/billing", billCopyRail},
	{"/fleet/billing/accounts", billCopyAccounts},
	{"/fleet/billing/payments", billCopyPaymentsTitle},
}

// missingRoute is what the console answers for a route it does not have.
func missingRoute(t *testing.T, fx *consoleFixture, c *http.Client) (int, string) {
	t.Helper()
	status, _, body := get(t, c, fx.ts.URL+"/fleet/no-such")
	if status != http.StatusNotFound {
		t.Fatalf("sanity: /fleet/no-such = %d", status)
	}
	return status, body
}

// assertBillingRoutesMissing holds when every billing route, GET and POST,
// answers exactly what a missing route answers.
func assertBillingRoutesMissing(t *testing.T, fx *consoleFixture, c *http.Client, who string) {
	t.Helper()
	ghostStatus, ghost := missingRoute(t, fx, c)
	for _, r := range opBillingRoutes {
		if st, _, body := get(t, c, fx.ts.URL+r.Path); st != ghostStatus || body != ghost {
			t.Errorf("GET %s %s = %d %q, want the missing-route 404", r.Path, who, st, body)
		}
		if st, _, body := postForm(t, c, fx.ts.URL+r.Path, url.Values{}); st != ghostStatus || body != ghost {
			t.Errorf("POST %s %s = %d %q, want the missing-route 404", r.Path, who, st, body)
		}
	}
}

func TestBillingRoutesHiddenWhenOff(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	if fx.srv.billing != nil {
		t.Fatal("sanity: the fixture has billing on")
	}
	assertBillingRoutesMissing(t, fx, c, "operator, billing off")
}

func TestBillingRoutesOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)
	enableBilling(t, fx.srv)
	assertBillingRoutesMissing(t, fx, signInPaul(t, fx), "member, billing on")
	assertBillingRoutesMissing(t, fx, newBrowser(t), "signed out, billing on")
}

// TestBillingRoutesPostHiddenForOperator: an operator's POST on a billing
// console draws exactly the missing-route 404, never a 405 that would show
// the route exists.
func TestBillingRoutesPostHiddenForOperator(t *testing.T) {
	fx := newConsoleFixture(t)
	enableBilling(t, fx.srv)
	c := signInOperator(t, fx)
	ghostStatus, ghost := missingRoute(t, fx, c)
	for _, r := range opBillingRoutes {
		if st, _, _ := get(t, c, fx.ts.URL+r.Path); st != http.StatusOK {
			t.Fatalf("sanity: GET %s = %d, want 200", r.Path, st)
		}
		if st, _, body := postForm(t, c, fx.ts.URL+r.Path, url.Values{}); st != ghostStatus || body != ghost {
			t.Errorf("POST %s operator, billing on = %d %q, want the missing-route 404", r.Path, st, body)
		}
	}
}

func TestBillingRoutesRender(t *testing.T) {
	fx := newConsoleFixture(t)
	enableBilling(t, fx.srv)
	c := signInOperator(t, fx)
	testLine := html.EscapeString(billCopyTestMode)
	subs := map[string]string{
		"/fleet/billing":          fmt.Sprintf(billCopyOverviewSub, fx.srv.brandName()),
		"/fleet/billing/accounts": billCopyAccountsSub,
		"/fleet/billing/payments": billCopyPaymentsSub,
	}
	for _, live := range []bool{false, true} {
		fx.srv.billing.cfg.LiveMode = live
		for _, r := range opBillingRoutes {
			status, _, body := get(t, c, fx.ts.URL+r.Path)
			if status != http.StatusOK {
				t.Errorf("%s (live %v) = %d, want 200", r.Path, live, status)
				continue
			}
			if !strings.Contains(body, "<h1>"+html.EscapeString(r.H1)+"</h1>") {
				t.Errorf("%s: no <h1>%s</h1>", r.Path, r.H1)
			}
			if want := "<p rst-page-header-sub>" + html.EscapeString(subs[r.Path]) + "</p>"; !strings.Contains(body, want) {
				t.Errorf("%s: lacks the subhead %s", r.Path, want)
			}
			if got := strings.Contains(body, testLine); got == live {
				t.Errorf("%s (live %v): shows the test-mode line = %v", r.Path, live, got)
			}
		}
	}
}

// overviewNow is the overview tests' clock: Monday 9 November 2026, noon.
var overviewNow = time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)

// overviewMonths is the six months the overview's money table shows on
// overviewNow, newest first.
var overviewMonths = []string{"2026-11", "2026-10", "2026-09", "2026-08", "2026-07", "2026-06"}

// overviewWorld is an overview input with every gate input complete: the
// facts, the payments of the last six months (Kind "all"), the stored
// snapshots and account rows, Economics' costs and the funnel. The rest is
// derived as handleOpBilling derives it.
type overviewWorld struct {
	facts    []billingFact
	exempt   int64
	payments []paymentRow
	snaps    []arrSnapshot
	days     []accountDay
	costUSD  map[string]float64
	near     map[int64]capState
	funnel   [3]int
	platform int64 // each month's platform cost, euro cents
}

// input builds the overview's input from w with the gate in.
func (w overviewWorld) input(in moneyInputs) opBillingInput {
	r := in.Rates
	exempt := w.exempt
	platform := map[string]platformCost{}
	gate := in
	gate.PlatformOK = map[string]bool{}
	for _, m := range overviewMonths {
		// The bill is in dollars: w.platform euro cents at 1.12.
		pc := platformCost{Basis: "account", Label: costLabelAccount, OK: true, USD: w.platform * 112 / 100}
		if cents, ok := r.eurCents(w.platform, "eur"); ok {
			pc.Cents = cents
		}
		if _, ok := r.eurCents(0, "usd"); !ok {
			pc.Cents, pc.Hint = 0, billCopyWhyRates
		}
		platform[m] = pc
		gate.PlatformOK[m] = in.PlatformOK[m]
	}
	rev := billingRevenue{arrTotals: arrOf(w.facts, exempt, r), Groups: map[billingGroup]int{}, Accounts: len(w.facts), Inputs: gate}
	for _, f := range w.facts {
		rev.Groups[billingGroupOf(f, exempt)]++
	}
	for i := range w.snaps {
		if strings.HasPrefix(w.snaps[i].Day, "2026-11-") {
			rev.MonthStart = &w.snaps[i]
			break
		}
	}
	var last, recent []paymentRow
	for _, p := range w.payments {
		if p.Kind == billing.PaymentFee {
			continue
		}
		if len(recent) < opBillingListMax {
			recent = append(recent, p)
		}
		if p.At.Format("2006-01") == "2026-10" {
			last = append(last, p)
		}
	}
	earned, covered := accountEarnings("2026-10", w.days, w.snaps)
	var first string
	if len(w.snaps) > 0 {
		first = w.snaps[0].Day
	}
	return opBillingInput{
		Now: in.Now, Rev: rev, Gate: gate, Facts: w.facts, ExemptID: exempt, Rates: r,
		Months: moneyByMonth(w.payments, overviewMonths, r, platform), Payments: w.payments, LastMonth: "2026-10", LastRows: last,
		Snaps: w.snaps, FirstDay: first, Earned: earned, Covered: covered, Recent: recent, CostUSD: w.costUSD,
		Platform: platform, Funnel: w.funnel, Near: w.near,
	}
}

// overviewGood is every gate input complete on overviewNow, with each of
// the six months' platform cost.
func overviewGood() moneyInputs {
	in := goodMoneyInputs(overviewNow)
	in.PlatformOK = map[string]bool{}
	for _, m := range overviewMonths {
		in.PlatformOK[m] = true
	}
	return in
}

// overviewSnaps is a complete snapshot for every day from 1 October to
// overviewNow's day, ARR eur from (a day) on.
func overviewSnaps(eur func(day string) int64) []arrSnapshot {
	var out []arrSnapshot
	for d := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC); !d.After(overviewNow); d = d.AddDate(0, 0, 1) {
		day := d.Format(snapshotDayFormat)
		out = append(out, arrSnapshot{Day: day, EUR: eur(day), Complete: true})
	}
	return out
}

// payingFactAt is a paying account first paid at paid.
func payingFactAt(id int64, sqid, currency string, annual int64, paid time.Time) billingFact {
	f := payingFact(id, currency, annual)
	f.Sqid, f.Name, f.Plan, f.PlanName, f.Subscribed, f.FactsReadAt = sqid, sqid+"-shop", "personal", "Personal", true, overviewNow.Add(-time.Hour)
	f.FirstPaid, f.PeriodEnd = paid, paid.AddDate(1, 0, 0)
	f.Created = paid.AddDate(0, -1, 0)
	return f
}

// overviewOneEUR is the approved example: one eur account paying 2400 a
// year since 7 November, the ops account and 37 others not paying.
func overviewOneEUR() overviewWorld {
	w := overviewWorld{exempt: 1, costUSD: map[string]float64{}, platform: 19000, funnel: [3]int{39, 30, 25}}
	w.facts = append(w.facts, billingFact{AccountID: 1, Sqid: "ops", Name: "ops"})
	paid := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	w.facts = append(w.facts, payingFactAt(2, "acca", "eur", 2400, paid))
	for i := int64(3); i < 40; i++ {
		f := billingFact{AccountID: i, Sqid: fmt.Sprintf("acc%d", i), Name: fmt.Sprintf("free%d", i), Plan: "free", PlanName: "Free"}
		switch {
		case i < 13:
			f.Sponsored = true
		case i < 15:
			f.House = true
		}
		w.facts = append(w.facts, f)
		w.costUSD[f.Sqid] = 1.12
	}
	w.costUSD["acca"], w.costUSD["ops"] = 2.24, 11.2
	first := pay(billing.PaymentSubscription, billing.ReasonFirst, paid, 2400, 0, 100, "eur")
	first.AccountID, first.Subscription = 2, "sub_2"
	w.payments = []paymentRow{first}
	w.snaps = overviewSnaps(func(day string) int64 {
		if day >= "2026-11-07" {
			return 2400
		}
		return 0
	})
	w.near = map[int64]capState{20: {AccountID: 20, Cap: capRunningThings, Used: 3, Limit: 3}}
	return w
}

func TestBuildOpBillingView(t *testing.T) {
	v := buildOpBillingView(overviewOneEUR().input(overviewGood()))
	type tile struct{ Label, Value, Delta, Note string }
	var tiles []tile
	for _, s := range v.Tiles {
		tiles = append(tiles, tile{s.Label, s.Value, s.Delta, s.Note})
	}
	want := []tile{
		{billCopyTileARR, "€24.00", "+€24.00 this month", "€24.00 before tax"},
		{billCopyTileMRR, "€2.00", "", billCopyMRRNote},
		{billCopyTileReceived, "€23.00", "", billCopyReceivedNote},
		{billCopyTilePaying, "1", "+1 this month", "1 of 39 (2.6%)"},
		{billCopyTileAttention, "0", "", billCopyAttentionNote},
	}
	if !reflect.DeepEqual(tiles, want) {
		t.Errorf("tiles:\n got %+v\nwant %+v", tiles, want)
	}
	if v.RateLine != fmt.Sprintf(billCopyRateNoteLine, "6 Nov 2026") {
		t.Errorf("rate line = %q", v.RateLine)
	}
	if !v.PayingList.Shown || len(v.Paying) != 1 {
		t.Fatalf("paying list: %+v, %d rows", v.PayingList, len(v.Paying))
	}
	p := v.Paying[0]
	if p.Status.Label != billCopyStatusPaid || p.Href != opAccountHref("acca") || p.Plan != "Personal" ||
		p.Since != "paying since 7 Nov 2026" || p.Renews != "7 Nov 2027" {
		t.Errorf("paying row = %+v", p)
	}
	// 2.24 usd at 1.12 is €2.00; nothing earned in October.
	if p.Earns.Text != "€0.00" || p.Costs.Text != "€2.00" || p.Margin.Text != "−€2.00" {
		t.Errorf("paying figures: %q %q %q", p.Earns.Text, p.Costs.Text, p.Margin.Text)
	}
	if n := len(v.Weeks); n != opBillingWeeks || v.Weeks[n-1].N != 1 {
		t.Errorf("weeks = %+v; want 12, 1 in the last", v.Weeks)
	}
	for _, w := range v.Weeks[:len(v.Weeks)-1] {
		if w.N != 0 {
			t.Errorf("week %s = %d, want 0", w.Day.Format("2 Jan"), w.N)
		}
	}
	type reason struct {
		Label               string
		Count, Cost, Bigger string
	}
	var reasons []reason
	for _, r := range v.Reasons {
		reasons = append(reasons, reason{r.Label, r.Count.Text, r.Cost.Text, r.Biggest})
	}
	// 37 others at €1.00 each: 10 sponsored, 2 house, 25 free; ours €10.00.
	// Shared and idle: €190.00 less €49.00.
	wantReasons := []reason{
		{billCopyReasonFree, "25", "€25.00", "free15"},
		{billCopyReasonSponsored, "10", "€10.00", "free3"},
		{billCopyReasonHouse, "2", "€2.00", "free13"},
		{billCopyReasonOurs, "1", "€10.00", "ops"},
		{billCopyReasonShared, "", "€141.00", ""},
	}
	if !reflect.DeepEqual(reasons, wantReasons) {
		t.Errorf("reasons:\n got %+v\nwant %+v", reasons, wantReasons)
	}
	if v.Reasons[0].Href != "/fleet/billing/accounts?tab=free" || v.Reasons[4].Href != "" {
		t.Errorf("reason links: %q, %q", v.Reasons[0].Href, v.Reasons[4].Href)
	}
	if len(v.NearLimits) != 1 || v.NearLimits[0].Name != "free20" || v.NearLimits[0].Used != "3 of 3" ||
		v.NearLimits[0].Limit != billingCopy["usage.label.running"] || v.NearLimits[0].Cost.Text != "€1.00" {
		t.Errorf("near limits = %+v", v.NearLimits)
	}
	if len(v.Months) != 6 || v.Months[0].Label != "November so far" || v.Months[0].Subscriptions.Text != "€24.00" ||
		v.Months[0].Fees.Text != "€1.00" || v.Months[0].Net.Text != "€23.00" || v.Months[0].AWS.Text != "€190.00" ||
		v.Months[0].Cash.Text != "−€167.00" || v.Months[1].Label != "October" ||
		v.Months[0].Href != "/fleet/billing/payments?month=2026-11" {
		t.Errorf("months[0] = %+v", v.Months[0])
	}
	var earned []string
	for _, l := range v.Earned {
		earned = append(earned, l.Label+" "+l.Value.Text)
	}
	// MRR so far: 2400 × 9 / (12 × 30) = 60 cents.
	wantEarned := []string{billCopyEarnedRecurring + " €0.60", billCopyOnceOff + " €0.00", billCopyRefunds + " €0.00",
		billCopyEarnedAWS + " €190.00", billCopyEarnedProfit + " −€189.40"}
	if !reflect.DeepEqual(earned, wantEarned) || v.Earned[3].Note != costLabelAccount {
		t.Errorf("earned = %q (aws note %q)", earned, v.Earned[3].Note)
	}
	if v.EarnedHeading != "November so far, earned" {
		t.Errorf("earned heading = %q", v.EarnedHeading)
	}
	var funnel []string
	for _, f := range v.Funnel {
		funnel = append(funnel, fmt.Sprintf("%s %s %d", f.Label, f.Meter.Text, f.Meter.Percent))
	}
	if want := []string{"Signed up 39 100", "Made an app 30 76", "Active, last 30 days 25 64", "Paying 1 2"}; !reflect.DeepEqual(funnel, want) {
		t.Errorf("funnel = %q", funnel)
	}
	if len(v.Recent) != 1 || v.Recent[0].What != "Personal, first year" || v.Recent[0].Charged.Text != "€24.00" ||
		v.Recent[0].Account != "acca-shop" || v.Recent[0].Status.Label != billCopyStatusPaid {
		t.Errorf("recent = %+v", v.Recent)
	}
	if v.ARRGaps != "" || len(v.ARR) != 40 || v.ARR[len(v.ARR)-1].H != 20 || v.ARR[0].H != 0 {
		t.Errorf("ARR chart: %d days, gaps %q", len(v.ARR), v.ARRGaps)
	}
	for _, f := range v.Figures {
		if !f.Shown {
			t.Errorf("every input good: %s refused (%s)", f.Name, f.Why)
		}
	}
}

// overviewMixed is the invariant's world: an eur and a usd paying
// account, a gbp once-off last month, an eur subscription in September, a
// cost for every account, a free account near a limit, and complete
// snapshots from 1 October.
func overviewMixed() overviewWorld {
	w := overviewWorld{exempt: 1, platform: 50000, funnel: [3]int{6, 4, 3}}
	sepPaid := time.Date(2026, 9, 15, 0, 0, 0, 0, time.UTC)
	novPaid := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	w.facts = []billingFact{
		{AccountID: 1, Sqid: "ops", Name: "ops"},
		payingFactAt(2, "acca", "eur", 2400, sepPaid),
		payingFactAt(3, "accb", "usd", 2800, novPaid),
		{AccountID: 4, Sqid: "accf", Name: "free", Plan: "free", PlanName: "Free"},
		{AccountID: 5, Sqid: "accs", Name: "sponsored", Sponsored: true},
		{AccountID: 6, Sqid: "acch", Name: "house", House: true},
	}
	w.costUSD = map[string]float64{"ops": 5.6, "acca": 2.24, "accb": 3.36, "accf": 1.12, "accs": 4.48, "acch": 0.56}
	first := pay(billing.PaymentSubscription, billing.ReasonFirst, sepPaid, 2400, 0, 100, "eur")
	first.AccountID = 2
	once := pay(billing.PaymentOnceOff, billing.ReasonDomain, time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC), 1200, 200, 50, "gbp")
	once.AccountID, once.Detail = 2, "shop.example.com"
	usd := pay(billing.PaymentSubscription, billing.ReasonFirst, novPaid, 2800, 0, 110, "usd")
	usd.AccountID = 3
	fee := pay(billing.PaymentFee, billing.ReasonOther, time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC), -45, 0, 0, "eur")
	w.payments = []paymentRow{fee, usd, once, first} // newest first, as Payments lists them
	slices.SortStableFunc(w.payments, func(a, b paymentRow) int { return b.At.Compare(a.At) })
	w.snaps = overviewSnaps(func(day string) int64 {
		if day >= "2026-11-03" {
			return 2400 + 2500
		}
		return 2400
	})
	// Each day's ARR in its own currencies, converted at that day's rates:
	// 3 November's at 2 November's.
	for i := range w.snaps {
		s := &w.snaps[i]
		s.ARR, s.RateDay = map[string]int64{"eur": 2400}, "2026-11-02"
		if s.Day >= "2026-11-03" {
			s.ARR["usd"] = 2800
		}
		if s.Day >= "2026-11-06" {
			s.RateDay = "2026-11-06"
		}
	}
	for d := 1; d <= 31; d++ {
		w.days = append(w.days, accountDay{Day: fmt.Sprintf("2026-10-%02d", d), AccountID: 2, Annual: 2400, Currency: "eur",
			AnnualEUR: 2400, Paying: true, InARR: true})
	}
	w.near = map[int64]capState{4: {AccountID: 4, Cap: capBandwidth, Used: 8_000_000_000, Limit: 10_000_000_000}}
	return w
}

// overviewFigureNames is the pinned inventory of what the mixed world's
// overview shows: every money figure (and gated count) the page has.
func overviewFigureNames() []string {
	names := []string{"tile.arr", "tile.arr.delta", "tile.mrr", "tile.received", "tile.paying", "tile.paying.delta", "tile.attention"}
	for d := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC); !d.After(overviewNow); d = d.AddDate(0, 0, 1) {
		names = append(names, "arr."+d.Format(snapshotDayFormat))
	}
	names = append(names, "paying.list")
	for _, sqid := range []string{"accb", "acca"} {
		names = append(names, "paying."+sqid+".earns", "paying."+sqid+".costs", "paying."+sqid+".margin")
	}
	names = append(names, "earned.recurring", "earned.onceoff", "earned.refunds", "earned.aws", "earned.profit", "funnel.paying")
	for _, m := range overviewMonths {
		for _, col := range []string{"subscriptions", "onceoff", "refunds", "tax", "fees", "net", "aws", "cash"} {
			names = append(names, "month."+m+"."+col)
		}
	}
	names = append(names, "recent.1.charged", "recent.2.charged", "recent.3.charged", "weeks",
		"reason.free.count", "reason.free.cost", "reason.sponsored.count", "reason.sponsored.cost",
		"reason.house.count", "reason.house.cost", "reason.ours.count", "reason.ours.cost", "reason.shared.cost",
		"limits.accf.cost")
	return names
}

func TestOverviewGateInvariant(t *testing.T) {
	w := overviewMixed()
	v := buildOpBillingView(w.input(overviewGood()))
	var got []string
	for _, f := range v.Figures {
		got = append(got, f.Name)
	}
	if want := overviewFigureNames(); !reflect.DeepEqual(got, want) {
		t.Errorf("figures:\n got %q\nwant %q", got, want)
	}
	checkGateInvariant(t, overviewGood(), func(in moneyInputs) []moneyFigure {
		var out []moneyFigure
		for _, f := range buildOpBillingView(w.input(in)).Figures {
			out = append(out, f.moneyFigure)
		}
		return out
	})
}

// TestOverviewReasonCountsGated: the reasons table's counts come from the
// facts and the payments, as the paying tile's do, so a stale facts read
// refuses them with the same reason instead of printing counts beside a
// tile that says not available yet.
func TestOverviewReasonCountsGated(t *testing.T) {
	w := overviewMixed()
	stale := overviewGood()
	stale.StaleFacts = 1
	v := buildOpBillingView(w.input(stale))
	for _, r := range v.Reasons[:4] {
		if want := (moneyUse{Inputs: inFacts | inPayments}); !reflect.DeepEqual(r.Count.Use, want) {
			t.Errorf("%s count declares %+v, want %+v", r.Label, r.Count.Use, want)
		}
		if r.Count.Shown || r.Count.Text != billCopyNotAvailable || r.Count.Reason != billCopyWhyFacts {
			t.Errorf("%s count with stale facts = %+v; want refused", r.Label, r.Count)
		}
	}
	if !slices.Contains(v.ReasonWhys, billCopyWhyFacts) {
		t.Errorf("reason whys %q lack the facts reason", v.ReasonWhys)
	}
	body := renderOverview(t, newConsoleFixture(t), v)
	want := `<a class="rst-nm" href="/fleet/billing/accounts?tab=free">` + html.EscapeString(billCopyReasonFree) +
		`</a><span co-num co-na title="` + html.EscapeString(billCopyWhyFacts) + `">` + html.EscapeString(billCopyNotAvailable) + `</span>`
	if !strings.Contains(body, want) {
		t.Errorf("free reason row does not read not available; want %q", want)
	}
}

// overviewCostFigure is whether name is a figure built from a usd cost:
// Economics' estimates, the platform cost, or anything summing either.
func overviewCostFigure(name string) bool {
	for _, s := range []string{".costs", ".margin", ".aws", ".cash", "earned.profit", ".cost"} {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

func TestOverviewCostsNeedUSD(t *testing.T) {
	w := overviewMixed()
	noUSD := overviewGood()
	noUSD.Rates.PerEUR = map[string]float64{"gbp": 0.87}
	stale := overviewGood()
	stale.Rates.FetchedAt = overviewNow.Add(-27 * time.Hour)
	for name, in := range map[string]moneyInputs{"no usd rate": noUSD, "rates 27 h old": stale} {
		v := buildOpBillingView(w.input(in))
		costs := 0
		for _, f := range v.Figures {
			if !overviewCostFigure(f.Name) {
				continue
			}
			costs++
			if f.Shown || f.Why != moneyWhyRates || f.Reason != billCopyWhyRates {
				t.Errorf("%s: %s = %+v; want refused for the rates", name, f.Name, f)
			}
		}
		if costs != 4+6*2+2+5+1 { // paying costs and margins, months' aws and cash, earned aws and profit, reasons, limits
			t.Errorf("%s: %d cost figures", name, costs)
		}
		// September's eur subscription and the recorded charges still show.
		for _, f := range []opMoneyFigure{v.Months[2].Subscriptions, v.Months[2].Net, v.Recent[0].Charged, v.Recent[1].Charged} {
			if !f.Shown {
				t.Errorf("%s: %s refused (%s)", name, f.Name, f.Why)
			}
		}
		if v.Months[2].Subscriptions.Text != "€24.00" {
			t.Errorf("%s: September subscriptions = %q", name, v.Months[2].Subscriptions.Text)
		}
	}
}

func TestOverviewARRChart(t *testing.T) {
	now := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	in := opBillingInput{Now: now, Gate: goodMoneyInputs(now), Snaps: []arrSnapshot{
		{Day: "2026-11-01", EUR: 2400, Complete: true},
		{Day: "2026-11-02", EUR: 2400, Complete: false, Why: moneyWhyPayments},
		{Day: "2026-11-04", EUR: 1200, Complete: true},
	}}
	v := buildOpBillingView(in)
	var shape []string
	for _, d := range v.ARR {
		shape = append(shape, fmt.Sprintf("%s %v %d %s", d.Day.Format("2 Jan"), d.Known, d.H, d.Value.Text))
	}
	want := []string{"1 Nov true 20 €24.00", "2 Nov false 0 " + billCopyNotAvailable, "3 Nov false 0 " + billCopyNotAvailable, "4 Nov true 10 €12.00"}
	if !reflect.DeepEqual(shape, want) {
		t.Errorf("chart = %q, want %q", shape, want)
	}
	if v.ARRGaps != fmt.Sprintf(billCopyARRGapMany, "2") || v.ARRFrom != "1 Nov" {
		t.Errorf("gaps %q, from %q", v.ARRGaps, v.ARRFrom)
	}
	in.Snaps = in.Snaps[:1]
	in.Now = time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	if v := buildOpBillingView(in); v.ARRGaps != billCopyARRGapOne {
		t.Errorf("one gap: %q", v.ARRGaps)
	}
	in.Snaps = nil
	if v := buildOpBillingView(in); v.ARR != nil || v.ARRGaps != "" {
		t.Errorf("no snapshots: %+v, %q", v.ARR, v.ARRGaps)
	}
	// A snapshot older than 90 days starts the chart 90 days back.
	in.Snaps = []arrSnapshot{{Day: "2026-01-01", EUR: 100, Complete: true}}
	if v := buildOpBillingView(in); len(v.ARR) != opBillingChartDays {
		t.Errorf("old first snapshot: %d days", len(v.ARR))
	}
}

// renderOverview is v rendered as the overview page.
func renderOverview(t *testing.T, fx *consoleFixture, v *opBillingView) string {
	t.Helper()
	rec := httptest.NewRecorder()
	p := fx.srv.billingPage("paul@keymail.dev", "", billCopyRail, billingSyncNow{})
	p.OpBilling = v
	fx.srv.render(rec, http.StatusOK, "ops_billing", p)
	if rec.Code != http.StatusOK {
		t.Fatalf("render = %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestOverviewEmpty(t *testing.T) {
	w := overviewWorld{exempt: 1, funnel: [3]int{3, 0, 0}}
	w.facts = []billingFact{{AccountID: 1, Sqid: "ops", Name: "ops"}, {AccountID: 2, Sqid: "a2", Name: "a2"}, {AccountID: 3, Sqid: "a3", Name: "a3"}}
	v := buildOpBillingView(w.input(overviewGood()))
	if v.Tiles[0].Value != "€0.00" || v.Tiles[0].Note != "€0.00 before tax" || v.Tiles[3].Value != "0" || v.Tiles[3].Note != "0 of 3 (0%)" {
		t.Errorf("tiles = %+v", v.Tiles)
	}
	if len(v.Paying) != 0 || len(v.Recent) != 0 || len(v.NearLimits) != 0 || v.ARR != nil {
		t.Errorf("lists not empty: %d paying, %d recent, %d near, %d ARR days", len(v.Paying), len(v.Recent), len(v.NearLimits), len(v.ARR))
	}
	if len(v.Months) != 6 {
		t.Fatalf("%d months", len(v.Months))
	}
	for _, m := range v.Months {
		for _, f := range []opMoneyFigure{m.Subscriptions, m.OnceOff, m.Refunds, m.Tax, m.Fees, m.Net} {
			if f.Text != "€0.00" {
				t.Errorf("%s = %q, want €0.00", f.Name, f.Text)
			}
		}
	}
	for _, wk := range v.Weeks {
		if wk.N != 0 || wk.H != 0 {
			t.Errorf("week %+v", wk)
		}
	}
	for _, f := range v.Funnel {
		if f.Meter.Percent < 0 || f.Meter.Percent > 100 {
			t.Errorf("funnel %+v", f)
		}
	}
	fx := newConsoleFixture(t)
	enableBilling(t, fx.srv)
	body := renderOverview(t, fx, v)
	for _, s := range []string{billCopyPayingEmpty, billCopyPaymentsEmpty, billCopyARRChartEmpty, billCopyLimitsEmpty} {
		if !strings.Contains(body, html.EscapeString(s)) {
			t.Errorf("empty page lacks %q", s)
		}
	}
}

func TestOverviewCapsAtFive(t *testing.T) {
	w := overviewWorld{exempt: 1}
	w.facts = []billingFact{{AccountID: 1, Sqid: "ops", Name: "ops"}}
	for i := int64(2); i <= 8; i++ {
		w.facts = append(w.facts, payingFactAt(i, fmt.Sprintf("acc%d", i), "eur", 2400, time.Date(2026, 10, int(i), 0, 0, 0, 0, time.UTC)))
	}
	v := buildOpBillingView(w.input(overviewGood()))
	var got []string
	for _, r := range v.Paying {
		got = append(got, r.Href)
	}
	want := []string{opAccountHref("acc8"), opAccountHref("acc7"), opAccountHref("acc6"),
		opAccountHref("acc5"), opAccountHref("acc4")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("paying rows = %q, want %q", got, want)
	}
	fx := newConsoleFixture(t)
	enableBilling(t, fx.srv)
	body := renderOverview(t, fx, v)
	if !strings.Contains(body, `href="/fleet/billing/accounts?tab=paying">`+billCopyAllPaying+`</a>`) {
		t.Error("no link to all paying accounts")
	}
}

// overviewRowLinks is each co-rowlink row's first rst-nm link, in order.
func overviewRowLinks(body string) []string {
	var out []string
	chunks := strings.Split(body, "<div rst-lrow co-rowlink>")
	for _, c := range chunks[1:] {
		row, _, _ := strings.Cut(c, "</div>")
		_, after, ok := strings.Cut(row, `<a class="rst-nm" href="`)
		if !ok {
			out = append(out, "")
			continue
		}
		href, _, _ := strings.Cut(after, `"`)
		out = append(out, html.UnescapeString(href))
	}
	return out
}

func TestOverviewRowsAreLinks(t *testing.T) {
	w := overviewMixed()
	// An unmatched and a deleted account's payment: listed, not links.
	unmatched := pay(billing.PaymentOnceOff, billing.ReasonOther, time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC), 500, 0, 0, "eur")
	deleted := pay(billing.PaymentRefund, billing.ReasonOther, time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC), -500, 0, 0, "eur")
	deleted.AccountID = 99
	w.payments = append([]paymentRow{unmatched, deleted}, w.payments...)
	v := buildOpBillingView(w.input(overviewGood()))
	var want []string
	for _, r := range v.Paying {
		want = append(want, r.Href)
	}
	for _, m := range overviewMonths {
		want = append(want, "/fleet/billing/payments?month="+m)
	}
	for _, r := range v.Recent {
		if r.Href != "" {
			want = append(want, r.Href)
		}
	}
	for _, g := range []string{"free", "sponsored", "house", "ours"} {
		want = append(want, "/fleet/billing/accounts?tab="+g)
	}
	want = append(want, opAccountHref("accf"))
	if v.Recent[0].Href != "" || v.Recent[0].Account != billCopyStatusUnmatched ||
		v.Recent[1].Href != "" || v.Recent[1].Account != billCopyDeletedAccount || v.Recent[1].Status.Label != billCopyStatusRefunded {
		t.Errorf("unmatched and deleted rows: %+v, %+v", v.Recent[0], v.Recent[1])
	}
	fx := newConsoleFixture(t)
	enableBilling(t, fx.srv)
	body := renderOverview(t, fx, v)
	if got := overviewRowLinks(body); !reflect.DeepEqual(got, want) {
		t.Errorf("row links:\n got %q\nwant %q", got, want)
	}
	if strings.Count(body, "<div rst-lrow>") < 3 {
		t.Error("the unmatched, deleted and shared rows are not plain rows")
	}
}

// overviewFixture is a billing console on overviewNow with current rates,
// a fresh reconcile and one eur account paying 2400 a year since 20
// September, its facts read ten minutes ago.
func overviewFixture(t *testing.T) (*consoleFixture, *Account) {
	t.Helper()
	fx := newConsoleFixture(t)
	return fx, seedOverview(t, fx)
}

// seedOverview makes fx overviewFixture's world and returns its paying
// account.
func seedOverview(t *testing.T, fx *consoleFixture) *Account {
	t.Helper()
	enableBilling(t, fx.srv)
	fx.srv.opNow = func() time.Time { return overviewNow }
	if err := fx.st.PutEURRates(fxrate.Rates{Day: "2026-11-06", PerEUR: map[string]float64{"usd": 1.12}}, overviewNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetPaymentsReconciled(overviewNow.Add(-30 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	acct := planAccount(t, fx, 601)
	if err := fx.st.SetBillingCustomer(acct.ID, "cus_9", overviewNow); err != nil {
		t.Fatal(err)
	}
	b, err := fx.st.BillingAccount(acct.ID)
	if err != nil || b == nil {
		t.Fatalf("billing row: %+v, %v", b, err)
	}
	b.Subscription, b.ProviderStatus, b.State, b.Currency, b.Billable, b.Live = "sub_9", "active", billing.StatePaid, "eur", true, true
	b.Annual, b.FactsReadAt, b.PeriodEnd = 2400, overviewNow.Add(-10*time.Minute), time.Date(2027, 9, 20, 0, 0, 0, 0, time.UTC)
	if err := fx.st.PutBillingState(*b); err != nil {
		t.Fatal(err)
	}
	charge := testCharge("mv_9", "ch_9")
	charge.Customer, charge.Subscription, charge.Reason = "cus_9", "sub_9", billing.ReasonFirst
	charge.Amount, charge.Tax, charge.Settled, charge.SettledTax, charge.Fee = 2400, 0, 2400, 0, 100
	charge.At = time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC)
	recordPayment(t, fx.st, charge)
	return acct
}

func TestOverviewAfterMidnightFailure(t *testing.T) {
	fx, acct := overviewFixture(t)
	// D (31 October) was stored incomplete, D+1 and every other day
	// complete; the reconcile is fresh now.
	for d := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC); !d.After(overviewNow); d = d.AddDate(0, 0, 1) {
		day := d.Format(snapshotDayFormat)
		snap := arrSnapshot{Day: day, ARR: map[string]int64{"eur": 2400}, EUR: 2400, RateDay: "2026-11-06", Paying: 1, Complete: true}
		if day == "2026-10-31" {
			snap.Complete, snap.Why = false, moneyWhyPayments
		}
		rows := []accountDay{{Day: day, AccountID: acct.ID, Annual: 2400, Currency: "eur", AnnualEUR: 2400, Paying: true, InARR: true}}
		if err := fx.st.PutDailySnapshot(snap, rows, day, d); err != nil {
			t.Fatal(err)
		}
	}
	in, err := fx.srv.opBillingInputs(context.Background(), overviewNow)
	if err != nil {
		t.Fatal(err)
	}
	if in.Covered {
		t.Error("October covered with 31 October incomplete")
	}
	v := buildOpBillingView(in)
	for _, s := range v.Tiles[:2] {
		if s.Value == billCopyNotAvailable {
			t.Errorf("tile %s refused: %s", s.Label, s.Note)
		}
	}
	if v.Tiles[0].Value != "€24.00" {
		t.Errorf("ARR = %q", v.Tiles[0].Value)
	}
	for _, d := range v.ARR {
		if d.Day.Format(snapshotDayFormat) == "2026-10-31" && (d.Known || d.H != 0) {
			t.Errorf("31 October: %+v", d)
		}
	}
	if v.ARRGaps != billCopyARRGapOne {
		t.Errorf("gaps = %q", v.ARRGaps)
	}
	if len(v.Paying) != 1 {
		t.Fatalf("paying = %+v", v.Paying)
	}
	history := fmt.Sprintf(billCopyWhyHistory, "October 2026")
	for _, f := range []opMoneyFigure{v.Paying[0].Earns, v.Paying[0].Margin} {
		if f.Shown || f.Why != moneyWhyHistory || f.Reason != history {
			t.Errorf("%s = %+v; want the history reason", f.Name, f)
		}
	}
	c := signInOperator(t, fx)
	status, _, body := get(t, c, fx.ts.URL+"/fleet/billing")
	if status != http.StatusOK || !strings.Contains(body, html.EscapeString(billCopyARRGapOne)) ||
		!strings.Contains(body, html.EscapeString(history)) {
		t.Errorf("page = %d; gap note or history reason missing", status)
	}
}

func TestOverviewMoneyIncludesFeeRows(t *testing.T) {
	fx, _ := overviewFixture(t)
	recordPayment(t, fx.st, billing.Payment{Movement: "mv_fee", Kind: billing.PaymentFee, Reason: billing.ReasonOther,
		Amount: -45, Currency: "eur", Settled: -45, SettledCurrency: "eur", At: time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)})
	in, err := fx.srv.opBillingInputs(context.Background(), overviewNow)
	if err != nil {
		t.Fatal(err)
	}
	v := buildOpBillingView(in)
	if m := v.Months[0]; m.Fees.Text != "€0.45" || m.Net.Text != "−€0.45" {
		t.Errorf("November: fees %q, net %q", m.Fees.Text, m.Net.Text)
	}
	for _, r := range v.Recent {
		if r.Charged.Text == "−€0.45" {
			t.Error("the fee row is listed in recent payments")
		}
	}
}

// TestOverviewNativeAmounts: every converted total shows its amounts in
// their own currencies beside it, built in the same format function; a
// total that converted nothing shows none; per-account cells show none;
// ARR points carry their own day's rates.
func TestOverviewNativeAmounts(t *testing.T) {
	v := buildOpBillingView(overviewMixed().input(overviewGood()))
	rate := fmt.Sprintf(billCopyRateNote, "6 Nov 2026")
	for _, tc := range []struct {
		name, got, want string
	}{
		{"ARR note", v.Tiles[0].Note, fmt.Sprintf(billCopyARRNote, "€24.00, $28.00") + ", " + rate},
		{"MRR note", v.Tiles[1].Note, billCopyMRRNote + " (€2.00, $2.33), " + rate},
		{"received note", v.Tiles[2].Note, billCopyReceivedNote + " (−€0.45, $26.90), " + rate},
		{"earned recurring", v.Earned[0].Value.Native, "€0.60, $0.70"},
		{"earned aws", v.Earned[3].Value.Native, "$560.00"},
		{"earned profit", v.Earned[4].Value.Native, "€0.60, −$559.30"},
		{"November subscriptions", v.Months[0].Subscriptions.Native, "$28.00"},
		{"November net", v.Months[0].Net.Native, "−€0.45, $26.90"},
		{"November cash", v.Months[0].Cash.Native, "−€0.45, −$533.10"},
		{"October once-off", v.Months[1].OnceOff.Native, "£10.00"},
		{"October tax", v.Months[1].Tax.Native, "£2.00"},
		{"September subscriptions (eur only)", v.Months[2].Subscriptions.Native, ""},
		{"September net (eur only)", v.Months[2].Net.Native, ""},
		{"free cost", v.Reasons[0].Cost.Native, "$1.12"},
		{"shared and idle", v.Reasons[4].Cost.Native, "$542.64"},
		{"paying costs (per account)", v.Paying[0].Costs.Native, ""},
		{"limits cost (per account)", v.NearLimits[0].Cost.Native, ""},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
	points := map[string]opBillingARRDay{}
	for _, d := range v.ARR {
		points[d.Day.Format(snapshotDayFormat)] = d
	}
	if p := points["2026-11-03"]; p.Value.Native != "€24.00, $28.00" || p.RateNote != fmt.Sprintf(billCopyRateNote, "2 Nov 2026") {
		t.Errorf("3 November: %q, %q", p.Value.Native, p.RateNote)
	}
	if p := points["2026-10-15"]; p.Value.Native != "" || p.RateNote != "" {
		t.Errorf("15 October (eur only): %q, %q", p.Value.Native, p.RateNote)
	}

	fx := newConsoleFixture(t)
	enableBilling(t, fx.srv)
	body := html.UnescapeString(renderOverview(t, fx, v))
	for _, want := range []string{
		"<td>3 Nov</td><td>€49.00 (€24.00, $28.00), estimated at ECB rates of 2 Nov 2026</td>",
		"<td>15 Oct</td><td>€24.00</td>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, f := range []opMoneyFigure{v.Months[1].OnceOff, v.Months[0].Net, v.Reasons[4].Cost, v.Earned[3].Value} {
		if want := f.Text + "<small co-sub>" + f.Native + "</small>"; !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if want := v.Months[2].Subscriptions.Text + "</span>"; !strings.Contains(body, "<span co-num>"+want) {
		t.Errorf("September's eur subscriptions carry a breakdown")
	}
	if !strings.Contains(body, v.Tiles[1].Note) || !strings.Contains(body, v.Tiles[2].Note) {
		t.Error("tile notes missing from the page")
	}
}

// accountsRow is one account's money parts for the accounts list tests:
// group g, joined on created, earning onceOff (euro cents, in currency)
// and costing usd dollars (none when usd < 0).
func accountsRow(id int64, g billingGroup, created time.Time, onceOff int64, currency string, usd float64) accountMoney {
	sqid := fmt.Sprintf("acc%d", id)
	a := accountMoney{
		Fact:  billingFact{AccountID: id, Sqid: sqid, Name: sqid + "-shop", Plan: "free", PlanName: "Free", Created: created, Apps: int(id % 4)},
		Group: g, OnceOff: onceOff,
	}
	if currency != "" {
		a.OnceOffCurrencies = []string{currency}
	}
	if usd >= 0 {
		a.CostUSD, a.HasCost = usd, true
	}
	return a
}

// accountsDay is a day in October 2026.
func accountsDay(d int) time.Time { return time.Date(2026, 10, d, 9, 0, 0, 0, time.UTC) }

// accountsWorld is four free accounts with ties in every column, two
// paying, one sponsored and the ops account; no house account.
//
//	id  earns  costs  margin  joined   nearest limit
//	10   500    100    400    1 Oct    1 of 3
//	11     0    200   -200    5 Oct    3 of 3
//	12   500    100    400    5 Oct    none
//	13  1000      0   1000    1 Sep    2 of 3 (once-off in gbp, no cost row)
func accountsWorld() []accountMoney {
	near := func(a accountMoney, used int64) accountMoney {
		a.NearUsed, a.NearLimit, a.NearCap = used, 3, capRunningThings
		return a
	}
	return []accountMoney{
		accountsRow(1, groupOurs, accountsDay(1), 0, "", 11.2),
		accountsRow(2, groupPaying, accountsDay(2), 0, "", 2.24),
		accountsRow(3, groupPaying, accountsDay(3), 0, "", 1.12),
		near(accountsRow(10, groupFree, accountsDay(1), 500, "eur", 1.12), 1),
		near(accountsRow(11, groupFree, accountsDay(5), 0, "", 2.24), 3),
		accountsRow(12, groupFree, accountsDay(5), 500, "eur", 1.12),
		near(accountsRow(13, groupFree, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), 1000, "gbp", -1), 2),
		accountsRow(20, groupSponsored, accountsDay(7), 0, "", 1.12),
	}
}

// accountsIDs is the rows' account names, in order.
func accountsIDs(v opBillingAccountsView) []string {
	var out []string
	for _, r := range v.Rows {
		out = append(out, r.Name)
	}
	return out
}

func accountsBuild(rows []accountMoney, covered bool, in moneyInputs, g billingGroup, sort string, page int) opBillingAccountsView {
	q := url.Values{"tab": {string(g)}, "sort": {sort}}
	return buildOpBillingAccounts(rows, covered, in, in.Rates, g, sort, page, q)
}

func TestBillingAccountsTabsAndCounts(t *testing.T) {
	v := accountsBuild(accountsWorld(), true, overviewGood(), groupFree, "margin", 1)
	type tab struct {
		Label, Href string
		Current     bool
	}
	var got []tab
	for _, it := range v.Tabs.Items {
		got = append(got, tab{it.Label, it.Href, it.Current})
	}
	want := []tab{
		{billCopyFunnelPaying + " 2", "/fleet/billing/accounts?sort=margin&tab=paying", false},
		{billCopyTabFree + " 4", "/fleet/billing/accounts?sort=margin&tab=free", true},
		{billCopyTabSponsored + " 1", "/fleet/billing/accounts?sort=margin&tab=sponsored", false},
		{billCopyTabHouse + " 0", "/fleet/billing/accounts?sort=margin&tab=house", false},
		{billCopyTabOurs + " 1", "/fleet/billing/accounts?sort=margin&tab=ours", false},
	}
	if v.Tabs.Label != billCopyTabsLabel || !reflect.DeepEqual(got, want) {
		t.Errorf("tabs %q:\n got %+v\nwant %+v", v.Tabs.Label, got, want)
	}
	if ids := accountsIDs(v); len(ids) != 4 {
		t.Errorf("free tab rows = %q, want the four free accounts", ids)
	}
	var sorts []tab
	for _, it := range v.Sort.Items {
		sorts = append(sorts, tab{it.Label, it.Href, it.Current})
	}
	wantSorts := []tab{
		{billCopySortEarnings, "/fleet/billing/accounts?sort=earns&tab=free", false},
		{billCopySortCosts, "/fleet/billing/accounts?sort=costs&tab=free", false},
		{billCopySortMargin, "/fleet/billing/accounts?sort=margin&tab=free", true},
		{billCopySortNewest, "/fleet/billing/accounts?sort=joined&tab=free", false},
		{billCopySortLimit, "/fleet/billing/accounts?sort=limit&tab=free", false},
	}
	if v.Sort.Label != billCopySortBy || !reflect.DeepEqual(sorts, wantSorts) {
		t.Errorf("sorts %q:\n got %+v\nwant %+v", v.Sort.Label, sorts, wantSorts)
	}
	if v.MonthName != "October" || v.MonthNote != fmt.Sprintf(billCopyAccountsMonthNote, "October") {
		t.Errorf("month %q, note %q", v.MonthName, v.MonthNote)
	}
	if v.RateNote != fmt.Sprintf(billCopyRateNoteLine, "6 Nov 2026") {
		t.Errorf("rate note %q", v.RateNote)
	}
	r := v.Rows[0]
	if r.Href != opAccountHref("acc13") || r.Joined != "1 Sep 2026" || r.Plan != "Free" ||
		r.Earns.Text != "€10.00" || r.Costs.Text != "€0.00" || r.Margin.Text != "€10.00" || r.Costs.Native != "" {
		t.Errorf("first row = %+v", r)
	}

	// The counts declare the facts and the payments: without either, the
	// tabs carry their labels alone and the reason is listed.
	stale := overviewGood()
	stale.StaleFacts = 1
	v = accountsBuild(accountsWorld(), true, stale, groupFree, "margin", 1)
	if l := v.Tabs.Items[0].Label; l != billCopyFunnelPaying {
		t.Errorf("stale facts: paying tab = %q, want the label alone", l)
	}
	if !slices.Contains(v.Whys, billCopyWhyFacts) {
		t.Errorf("stale facts: whys %q lack the facts reason", v.Whys)
	}

	// Each tab's empty line.
	for g, want := range map[billingGroup]string{groupPaying: billCopyPayingEmpty, groupFree: billCopyFreeEmpty,
		groupSponsored: billCopySponsoredEmpty, groupHouse: billCopyHouseEmpty, groupOurs: billCopyOursEmpty} {
		if v := accountsBuild(nil, true, overviewGood(), g, "costs", 1); v.Empty != want || len(v.Rows) != 0 {
			t.Errorf("%s with no rows: empty %q, want %q", g, v.Empty, want)
		}
	}
	if v := accountsBuild(accountsWorld(), true, overviewGood(), groupHouse, "costs", 1); v.Empty != billCopyHouseEmpty {
		t.Errorf("house tab: empty %q", v.Empty)
	}
}

func TestBillingAccountsSorts(t *testing.T) {
	for _, tc := range []struct {
		sort string
		want []int64
	}{
		{"earns", []int64{13, 10, 12, 11}},
		{"costs", []int64{11, 10, 12, 13}},
		{"margin", []int64{13, 10, 12, 11}},
		{"joined", []int64{11, 12, 10, 13}},
		{"limit", []int64{11, 13, 10, 12}},
	} {
		// The same order whatever order the rows come in.
		for _, rev := range []bool{false, true} {
			rows := accountsWorld()
			if rev {
				slices.Reverse(rows)
			}
			v := accountsBuild(rows, true, overviewGood(), groupFree, tc.sort, 1)
			var want []string
			for _, id := range tc.want {
				want = append(want, fmt.Sprintf("acc%d-shop", id))
			}
			if got := accountsIDs(v); !reflect.DeepEqual(got, want) {
				t.Errorf("sort %s (reversed %v) = %q, want %q", tc.sort, rev, got, want)
			}
			if v.Fallback != "" {
				t.Errorf("sort %s: fallback %q with every input complete", tc.sort, v.Fallback)
			}
		}
	}
}

func TestBillingAccountsGateInvariant(t *testing.T) {
	rows := accountsWorld()
	for _, sort := range []string{"earns", "costs", "margin", "joined", "limit"} {
		checkGateInvariant(t, overviewGood(), func(in moneyInputs) []moneyFigure {
			var out []moneyFigure
			for _, f := range accountsBuild(rows, true, in, groupFree, sort, 1).Figures {
				out = append(out, f.moneyFigure)
			}
			return out
		})
	}
	v := accountsBuild(rows, true, overviewGood(), groupFree, "costs", 1)
	var names []string
	for _, f := range v.Figures {
		names = append(names, f.Name)
	}
	want := []string{"tab.paying.count", "tab.free.count", "tab.sponsored.count", "tab.house.count", "tab.ours.count"}
	for _, id := range []int{11, 10, 12, 13} {
		p := fmt.Sprintf("accounts.acc%d", id)
		want = append(want, p+".earns", p+".costs", p+".margin")
	}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("figures:\n got %q\nwant %q", names, want)
	}

	// A sort whose column is refused for any row sorts by joined and
	// says why.
	joined := []string{"acc11-shop", "acc12-shop", "acc10-shop", "acc13-shop"}
	late := overviewGood()
	late.Reconciled = late.Now.Add(-3 * time.Hour)
	noEcon := overviewGood()
	noEcon.EconomicsComplete = false
	noGBP := overviewGood()
	noGBP.Rates.PerEUR = map[string]float64{"usd": 1.12}
	for _, tc := range []struct {
		name    string
		in      moneyInputs
		covered bool
		sort    string
		why     string
	}{
		{"earns, reconcile late", late, true, "earns", billCopyWhyPayments},
		{"margin, reconcile late", late, true, "margin", billCopyWhyPayments},
		{"costs, economics incomplete", noEcon, true, "costs", billCopyWhyEconomics},
		{"earns, one row's gbp rate missing", noGBP, true, "earns", billCopyWhyRates},
		{"earns, month not covered", overviewGood(), false, "earns", fmt.Sprintf(billCopyWhyHistory, "October 2026")},
		{"margin, month not covered", overviewGood(), false, "margin", fmt.Sprintf(billCopyWhyHistory, "October 2026")},
	} {
		v := accountsBuild(rows, tc.covered, tc.in, groupFree, tc.sort, 1)
		if want := fmt.Sprintf(billCopySortFallback, tc.why); v.Fallback != want {
			t.Errorf("%s: fallback %q, want %q", tc.name, v.Fallback, want)
		}
		if got := accountsIDs(v); !reflect.DeepEqual(got, joined) {
			t.Errorf("%s: rows %q, want by joined %q", tc.name, got, joined)
		}
	}
	// A column still shown keeps its sort.
	if v := accountsBuild(rows, false, overviewGood(), groupFree, "costs", 1); v.Fallback != "" {
		t.Errorf("costs with the month not covered: fallback %q", v.Fallback)
	}
	if v := accountsBuild(rows, true, late, groupFree, "limit", 1); v.Fallback != "" {
		t.Errorf("limit with the reconcile late: fallback %q", v.Fallback)
	}
}

func TestBillingAccountsPages(t *testing.T) {
	var rows []accountMoney
	for i := int64(1); i <= 120; i++ {
		rows = append(rows, accountsRow(100+i, groupFree, accountsDay(1), 0, "", float64(i)))
	}
	rows = append(rows, accountsRow(1, groupOurs, accountsDay(1), 0, "", 1))
	base := "/fleet/billing/accounts?"
	for _, tc := range []struct {
		page, n     int
		first, line string
		prev, next  string
	}{
		{1, 50, "acc220-shop", "Page 1 of 3", "", base + "page=2&sort=costs&tab=free"},
		{2, 50, "acc170-shop", "Page 2 of 3", base + "sort=costs&tab=free", base + "page=3&sort=costs&tab=free"},
		{3, 20, "acc120-shop", "Page 3 of 3", base + "page=2&sort=costs&tab=free", ""},
		{9, 20, "acc120-shop", "Page 3 of 3", base + "page=2&sort=costs&tab=free", ""},
	} {
		v := accountsBuild(rows, true, overviewGood(), groupFree, "costs", tc.page)
		if len(v.Rows) != tc.n || v.Rows[0].Name != tc.first || v.PageLine != tc.line || v.Prev != tc.prev || v.Next != tc.next {
			t.Errorf("page %d: %d rows from %s, %q, prev %q, next %q", tc.page, len(v.Rows), v.Rows[0].Name, v.PageLine, v.Prev, v.Next)
		}
		if got := len(v.Figures); got != 5+3*tc.n {
			t.Errorf("page %d: %d figures, want the counts and the page's rows'", tc.page, got)
		}
	}
	if v := accountsBuild(accountsWorld(), true, overviewGood(), groupFree, "costs", 1); v.PageLine != "" || v.Prev != "" || v.Next != "" {
		t.Errorf("one page: pager %q %q %q", v.PageLine, v.Prev, v.Next)
	}
}

func TestBillingAccountsBadQuery(t *testing.T) {
	q := url.Values{"tab": {"bogus"}, "sort": {"price"}, "page": {"-3"}}
	v := buildOpBillingAccounts(accountsWorld(), true, overviewGood(), overviewGood().Rates, "bogus", "price", -3, q)
	if !v.Tabs.Items[0].Current || !v.Sort.Items[1].Current {
		t.Errorf("bad query: tabs %+v, sorts %+v; want Paying and Costs", v.Tabs.Items, v.Sort.Items)
	}
	if got := accountsIDs(v); !reflect.DeepEqual(got, []string{"acc2-shop", "acc3-shop"}) {
		t.Errorf("bad query rows = %q", got)
	}
	if v.Tabs.Items[1].Href != "/fleet/billing/accounts?sort=costs&tab=free" {
		t.Errorf("free tab href %q", v.Tabs.Items[1].Href)
	}
}

func TestBillingAccountsRender(t *testing.T) {
	fx := newConsoleFixture(t)
	enableBilling(t, fx.srv)
	render := func(v opBillingAccountsView) string {
		t.Helper()
		v.Header = opHeader{Title: billCopyAccounts, Sub: billCopyAccountsSub}
		rec := httptest.NewRecorder()
		p := fx.srv.billingPage("paul@keymail.dev", "", billCopyAccounts, billingSyncNow{})
		p.OpBillingAccounts = &v
		fx.srv.render(rec, http.StatusOK, "ops_billing_accounts", p)
		if rec.Code != http.StatusOK {
			t.Fatalf("render = %d: %s", rec.Code, rec.Body.String())
		}
		return html.UnescapeString(rec.Body.String())
	}
	late := overviewGood()
	late.Reconciled = late.Now.Add(-3 * time.Hour)
	v := accountsBuild(accountsWorld(), true, late, groupFree, "earns", 1)
	body := render(v)
	var want []string
	for _, r := range v.Rows {
		want = append(want, r.Href)
	}
	if got := overviewRowLinks(body); !reflect.DeepEqual(got, want) || len(got) != 4 {
		t.Errorf("row links:\n got %q\nwant %q", got, want)
	}
	for _, s := range []string{
		v.Fallback, v.MonthNote, v.RateNote, billCopySortBy, billCopyColApps, billCopyColJoined, billCopyEstimate,
		`aria-label="` + billCopyTabsLabel + `"`, ">" + billCopyTabFree + "</a>", "acc13-shop", "1 Sep 2026",
	} {
		if !strings.Contains(body, s) {
			t.Errorf("page lacks %q", s)
		}
	}
	if body := render(accountsBuild(nil, true, overviewGood(), groupSponsored, "costs", 1)); !strings.Contains(body, billCopySponsoredEmpty) {
		t.Error("the empty sponsored tab lacks its line")
	}
	var rows []accountMoney
	for i := int64(1); i <= 60; i++ {
		rows = append(rows, accountsRow(100+i, groupFree, accountsDay(1), 0, "", float64(i)))
	}
	body = render(accountsBuild(rows, true, overviewGood(), groupFree, "costs", 1))
	for _, s := range []string{"Page 1 of 2", billCopyPagerNext, `href="/fleet/billing/accounts?page=2&sort=costs&tab=free"`} {
		if !strings.Contains(body, s) {
			t.Errorf("paged list lacks %q", s)
		}
	}
}

// The page reads the store as the overview does: every day of October
// complete, the one paying account earned 2400 / 12 = €2.00 there.
func TestBillingAccountsServed(t *testing.T) {
	fx, acct := overviewFixture(t)
	for d := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC); !d.After(overviewNow); d = d.AddDate(0, 0, 1) {
		day := d.Format(snapshotDayFormat)
		snap := arrSnapshot{Day: day, ARR: map[string]int64{"eur": 2400}, EUR: 2400, RateDay: "2026-11-06", Paying: 1, Complete: true}
		rows := []accountDay{{Day: day, AccountID: acct.ID, Annual: 2400, Currency: "eur", AnnualEUR: 2400, Paying: true, InARR: true}}
		if err := fx.st.PutDailySnapshot(snap, rows, day, d); err != nil {
			t.Fatal(err)
		}
	}
	c := signInOperator(t, fx)
	status, _, body := get(t, c, fx.ts.URL+"/fleet/billing/accounts?sort=earns")
	body = html.UnescapeString(body)
	if status != http.StatusOK {
		t.Fatalf("page = %d", status)
	}
	for _, s := range []string{
		`<a class="rst-nm" href="` + opAccountHref(acct.Sqid) + `">`, "<span co-num>€2.00</span>",
		billCopyFunnelPaying + " 1", fmt.Sprintf(billCopyAccountsMonthNote, "October"),
	} {
		if !strings.Contains(body, s) {
			t.Errorf("page lacks %q", s)
		}
	}
	if strings.Contains(body, fmt.Sprintf(billCopySortFallback, "")) {
		t.Error("page falls back from earns with October covered")
	}
	if strings.Contains(body, billCopyHistoryShort) {
		t.Error("October covered, yet the page says the history is short")
	}
}

// With the stored history starting on 15 October, October is not covered:
// earns fall back with the history reason and the page says when past
// months show (BDP-14), as the overview does.
func TestBillingAccountsHistoryShort(t *testing.T) {
	fx, acct := overviewFixture(t)
	for d := time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC); !d.After(overviewNow); d = d.AddDate(0, 0, 1) {
		day := d.Format(snapshotDayFormat)
		snap := arrSnapshot{Day: day, ARR: map[string]int64{"eur": 2400}, EUR: 2400, RateDay: "2026-11-06", Paying: 1, Complete: true}
		rows := []accountDay{{Day: day, AccountID: acct.ID, Annual: 2400, Currency: "eur", AnnualEUR: 2400, Paying: true, InARR: true}}
		if err := fx.st.PutDailySnapshot(snap, rows, day, d); err != nil {
			t.Fatal(err)
		}
	}
	c := signInOperator(t, fx)
	status, _, body := get(t, c, fx.ts.URL+"/fleet/billing/accounts?sort=earns")
	body = html.UnescapeString(body)
	if status != http.StatusOK {
		t.Fatalf("page = %d", status)
	}
	history := fmt.Sprintf(billCopyWhyHistory, "October 2026")
	for _, s := range []string{billCopyHistoryShort, fmt.Sprintf(billCopySortFallback, history)} {
		if !strings.Contains(body, s) {
			t.Errorf("page lacks %q", s)
		}
	}
	if got := opBillingHistoryNote("", "2026-10"); got != billCopyHistoryShort {
		t.Errorf("no snapshots: %q", got)
	}
	if got := opBillingHistoryNote("2026-10-01", "2026-10"); got != "" {
		t.Errorf("history from 1 October: %q", got)
	}
}

// History from 1 September, 1 October missing, every other day stored:
// October is not covered (earns and margin say BDP-13 on both pages), but
// the history is not short, so neither page shows BDP-14, whatever window
// each page reads.
func TestBillingAccountsHistoryGapNotShort(t *testing.T) {
	fx, acct := overviewFixture(t)
	for d := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC); !d.After(overviewNow); d = d.AddDate(0, 0, 1) {
		day := d.Format(snapshotDayFormat)
		if day == "2026-10-01" {
			continue
		}
		snap := arrSnapshot{Day: day, ARR: map[string]int64{"eur": 2400}, EUR: 2400, RateDay: "2026-11-06", Paying: 1, Complete: true}
		rows := []accountDay{{Day: day, AccountID: acct.ID, Annual: 2400, Currency: "eur", AnnualEUR: 2400, Paying: true, InARR: true}}
		if err := fx.st.PutDailySnapshot(snap, rows, day, d); err != nil {
			t.Fatal(err)
		}
	}
	history := html.EscapeString(fmt.Sprintf(billCopyWhyHistory, "October 2026"))
	short := html.EscapeString(billCopyHistoryShort)
	c := signInOperator(t, fx)
	for _, path := range []string{"/fleet/billing", "/fleet/billing/accounts"} {
		status, _, body := get(t, c, fx.ts.URL+path)
		if status != http.StatusOK {
			t.Fatalf("%s = %d", path, status)
		}
		if strings.Contains(body, short) {
			t.Errorf("%s says the history is short with history from 1 September", path)
		}
		if !strings.Contains(body, history) {
			t.Errorf("%s lacks the BDP-13 reason for uncovered October", path)
		}
	}
}

// paymentsFacts is the payments tests' accounts: acca (id 2) is live; any
// other id is a deleted account.
func paymentsFacts() []billingFact {
	return []billingFact{payingFactAt(2, "acca", "eur", 2400, time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC))}
}

// paymentsBuild is the payments list over rows (one page of them, total
// matching), with no query beyond month and kind.
func paymentsBuild(rows []paymentRow, total int, in moneyInputs, month, kind string, page int) opBillingPaymentsView {
	q := url.Values{}
	if month != "" {
		q.Set("month", month)
	}
	if kind != "" {
		q.Set("kind", kind)
	}
	return buildOpBillingPayments(rows, paymentsFacts(), total, in, in.Rates, month, kind, page, q)
}

// paymentsTwo is an eur-settled subscription of acca's and a usd-settled
// once-off of acca's: $11.20 with $1.12 of fees, €9.00 net at 1.12.
func paymentsTwo() []paymentRow {
	eur := pay(billing.PaymentSubscription, billing.ReasonFirst, time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC), 2904, 504, 100, "eur")
	eur.AccountID = 2
	usd := pay(billing.PaymentOnceOff, billing.ReasonOther, time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC), 1120, 0, 112, "usd")
	usd.AccountID = 2
	return []paymentRow{eur, usd}
}

func TestBillingPaymentsGateInvariant(t *testing.T) {
	rows := paymentsTwo()
	build := func(in moneyInputs) opBillingPaymentsView { return paymentsBuild(rows, len(rows), in, "", "", 1) }
	checkGateInvariant(t, overviewGood(), func(in moneyInputs) []moneyFigure {
		var out []moneyFigure
		for _, f := range build(in).Figures {
			out = append(out, f.moneyFigure)
		}
		return out
	})
	v := build(overviewGood())
	if len(v.Figures) != 6 {
		t.Fatalf("%d figures, want charged, net and fee for each row", len(v.Figures))
	}
	// Charged declares the payments only; an eur-settled row's net and fee
	// need no rate, a usd-settled row's need the usd rate.
	for _, tc := range []struct {
		i   int
		use moneyUse
	}{
		{0, moneyUse{Inputs: inPayments}},
		{1, moneyUse{Inputs: inPayments, Currencies: []string{"eur"}}},
		{2, moneyUse{Inputs: inPayments, Currencies: []string{"eur"}}},
		{3, moneyUse{Inputs: inPayments}},
		{4, moneyUse{Inputs: inPayments | inRates, Currencies: []string{"usd"}}},
		{5, moneyUse{Inputs: inPayments | inRates, Currencies: []string{"usd"}}},
	} {
		if got := v.Figures[tc.i].Use; !reflect.DeepEqual(got, tc.use) {
			t.Errorf("%s declares %+v, want %+v", v.Figures[tc.i].Name, got, tc.use)
		}
	}
	got := [][3]string{}
	for _, r := range v.Rows {
		got = append(got, [3]string{r.Charged.Text, r.Net.Text, r.Fee.Text})
	}
	// eur: 29.04 − 5.04 tax − 1.00 fee; usd: (11.20 − 1.12) / 1.12.
	if want := [][3]string{{"€29.04", "€23.00", "€1.00"}, {"$11.20", "€9.00", "€1.00"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("cells = %q, want %q", got, want)
	}
	// The usd row's euro cells carry what settled, in dollars; the eur
	// row's converted nothing. The inventory copies agree.
	gotNative := [][2]string{}
	for _, r := range v.Rows {
		gotNative = append(gotNative, [2]string{r.Net.Native, r.Fee.Native})
	}
	if want := [][2]string{{"", ""}, {"$10.08", "$1.12"}}; !reflect.DeepEqual(gotNative, want) {
		t.Errorf("natives = %q, want %q", gotNative, want)
	}
	for i, want := range []string{"", "", "", "", "$10.08", "$1.12"} {
		if v.Figures[i].Native != want {
			t.Errorf("%s inventory native %q, want %q", v.Figures[i].Name, v.Figures[i].Native, want)
		}
	}
	body := renderPayments(t, v)
	for _, s := range []string{"<span co-num>€9.00<small co-sub>$10.08</small></span>", "<span co-num>€1.00<small co-sub>$1.12</small></span>",
		"<span co-num>€23.00</span>", "<span co-num>$11.20</span>"} {
		if !strings.Contains(body, s) {
			t.Errorf("page lacks %q", s)
		}
	}
	if strings.Count(body, "<small co-sub>") != 2 {
		t.Errorf("%d native lines, want the usd row's two", strings.Count(body, "<small co-sub>"))
	}
	// A taxed refund and its reversal: net and fee signed as they settled.
	refund := pay(billing.PaymentRefund, billing.ReasonOther, time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC), -2904, -504, 0, "eur")
	reversal := pay(billing.PaymentRefund, billing.ReasonReversed, time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC), 2904, 504, 15, "eur")
	rv := paymentsBuild([]paymentRow{reversal, refund}, 2, overviewGood(), "", "", 1)
	gotRF := [][4]string{}
	for _, r := range rv.Rows {
		gotRF = append(gotRF, [4]string{r.What, r.Charged.Text, r.Net.Text, r.Fee.Text})
	}
	if want := [][4]string{{billCopyWhatReversed, "€29.04", "€23.85", "€0.15"}, {billCopyWhatRefund, "−€29.04", "−€24.00", "€0.00"}}; !reflect.DeepEqual(gotRF, want) {
		t.Errorf("refund and reversal = %q, want %q", gotRF, want)
	}
	if rv.Rows[0].Status.Label != billCopyStatusPaid || rv.Rows[1].Status.Label != billCopyStatusRefunded {
		t.Errorf("statuses %q, %q", rv.Rows[0].Status.Label, rv.Rows[1].Status.Label)
	}
	if want := fmt.Sprintf(billCopyRateNoteLine, "6 Nov 2026"); v.RateNote != want {
		t.Errorf("rate note %q, want %q", v.RateNote, want)
	}
	if v := paymentsBuild(rows[:1], 1, overviewGood(), "", "", 1); v.RateNote != "" {
		t.Errorf("eur rows only: rate note %q", v.RateNote)
	}
	// Refused cells leave their rows listed.
	noUSD := overviewGood()
	noUSD.Rates.PerEUR = map[string]float64{"gbp": 0.87}
	v = build(noUSD)
	if len(v.Rows) != 2 || v.Rows[1].When != "5 Nov 2026" || v.Rows[1].Account != "acca-shop" ||
		v.Rows[1].Net.Shown || v.Rows[1].Fee.Shown || !v.Rows[1].Charged.Shown || !v.Rows[0].Net.Shown {
		t.Errorf("usd rate missing: rows %+v", v.Rows)
	}
	if !reflect.DeepEqual(v.Whys, []string{billCopyWhyRates}) {
		t.Errorf("whys %q", v.Whys)
	}
	late := overviewGood()
	late.Reconciled = late.Now.Add(-3 * time.Hour)
	if v := build(late); len(v.Rows) != 2 || v.Rows[0].Charged.Shown || v.Rows[0].What == "" {
		t.Errorf("reconcile late: rows %+v", v.Rows)
	}
}

func TestPaymentsUnmatchedAndDeleted(t *testing.T) {
	at := func(d int) time.Time { return time.Date(2026, 11, d, 10, 0, 0, 0, time.UTC) }
	live := pay(billing.PaymentSubscription, billing.ReasonRenewal, at(8), 2400, 0, 100, "eur")
	live.AccountID = 2
	unmatched := pay(billing.PaymentOnceOff, billing.ReasonOther, at(7), 500, 0, 30, "eur")
	deleted := pay(billing.PaymentRefund, billing.ReasonOther, at(6), -500, 0, 0, "eur")
	deleted.AccountID = 99
	rows := []paymentRow{live, unmatched, deleted}
	v := paymentsBuild(rows, len(rows), overviewGood(), "", "", 1)
	if r := v.Rows[0]; r.Href != opAccountHref("acca") || r.Account != "acca-shop" || r.Status.Label != billCopyStatusPaid {
		t.Errorf("live row %+v", r)
	}
	if r := v.Rows[1]; r.Href != "" || r.Account != billCopyStatusUnmatched || r.What != billCopyWhatOnceOff {
		t.Errorf("unmatched row %+v", r)
	}
	if r := v.Rows[2]; r.Href != "" || r.Account != billCopyDeletedAccount || r.Status.Label != billCopyStatusRefunded || r.What != billCopyWhatRefund {
		t.Errorf("deleted row %+v", r)
	}
	body := renderPayments(t, v)
	if got := overviewRowLinks(body); !reflect.DeepEqual(got, []string{opAccountHref("acca")}) {
		t.Errorf("row links %q, want only the live account's", got)
	}
	if n := strings.Count(body, "<div rst-lrow>"); n != 2 {
		t.Errorf("%d plain rows, want the unmatched and the deleted", n)
	}
	for _, s := range []string{
		`<span class="rst-cell-mut">` + billCopyStatusUnmatched + `</span>`,
		`<span class="rst-cell-mut">` + billCopyDeletedAccount + `</span>`,
	} {
		if !strings.Contains(body, s) {
			t.Errorf("page lacks %q", s)
		}
	}
}

// renderPayments is v rendered as the payments page.
func renderPayments(t *testing.T, v opBillingPaymentsView) string {
	t.Helper()
	fx := newConsoleFixture(t)
	enableBilling(t, fx.srv)
	v.Header = opHeader{Title: billCopyPaymentsTitle, Sub: billCopyPaymentsSub}
	rec := httptest.NewRecorder()
	p := fx.srv.billingPage("paul@keymail.dev", "", billCopyPaymentsTitle, billingSyncNow{})
	p.OpBillingPayments = &v
	fx.srv.render(rec, http.StatusOK, "ops_billing_payments", p)
	if rec.Code != http.StatusOK {
		t.Fatalf("render = %d: %s", rec.Code, rec.Body.String())
	}
	return html.UnescapeString(rec.Body.String())
}

func TestBillingPaymentsPages(t *testing.T) {
	var all []paymentRow
	for i := 0; i < 120; i++ {
		p := pay(billing.PaymentSubscription, billing.ReasonRenewal, overviewNow.Add(-time.Duration(i)*time.Hour), 100, 0, 0, "eur")
		p.AccountID = 2
		all = append(all, p)
	}
	base := "/fleet/billing/payments?"
	for _, tc := range []struct {
		page, n    int
		line       string
		prev, next string
	}{
		{1, 50, "Page 1 of 3", "", base + "kind=subscription&month=2026-11&page=2"},
		{2, 50, "Page 2 of 3", base + "kind=subscription&month=2026-11", base + "kind=subscription&month=2026-11&page=3"},
		{3, 20, "Page 3 of 3", base + "kind=subscription&month=2026-11&page=2", ""},
		{9, 20, "Page 3 of 3", base + "kind=subscription&month=2026-11&page=2", ""},
	} {
		lo := (min(tc.page, 3) - 1) * 50
		rows := all[lo:min(lo+50, len(all))]
		v := paymentsBuild(rows, len(all), overviewGood(), "2026-11", "subscription", tc.page)
		if len(v.Rows) != tc.n || v.PageLine != tc.line || v.Prev != tc.prev || v.Next != tc.next || v.Total != 120 {
			t.Errorf("page %d: %d rows, %q, prev %q, next %q, total %d", tc.page, len(v.Rows), v.PageLine, v.Prev, v.Next, v.Total)
		}
	}
	if v := paymentsBuild(all[:3], 3, overviewGood(), "", "", 1); v.PageLine != "" || v.Prev != "" || v.Next != "" {
		t.Errorf("one page: pager %q %q %q", v.PageLine, v.Prev, v.Next)
	}
	if got := opBillingPaymentsPage(9, 120); got != 3 {
		t.Errorf("page 9 of 120 rows clamps to %d, want 3", got)
	}
	if got := opBillingPaymentsPage(-1, 0); got != 1 {
		t.Errorf("page -1 of none clamps to %d, want 1", got)
	}
	body := renderPayments(t, paymentsBuild(all[:50], len(all), overviewGood(), "", "", 1))
	for _, s := range []string{"Page 1 of 3", billCopyPagerNext, `href="/fleet/billing/payments?page=2"`} {
		if !strings.Contains(body, s) {
			t.Errorf("paged list lacks %q", s)
		}
	}
}

func TestBillingPaymentsBadQuery(t *testing.T) {
	rows := paymentsTwo()
	for _, tc := range []struct{ month, kind string }{
		{"2026-13", "fee"}, {"nope", "bogus"}, {"2026-1", "all"}, {"2026-11-01", ""},
	} {
		q := url.Values{"month": {tc.month}, "kind": {tc.kind}, "page": {"x"}}
		v := buildOpBillingPayments(rows, paymentsFacts(), len(rows), overviewGood(), overviewGood().Rates, tc.month, tc.kind, -3, q)
		if v.Month != "" || v.Kind != "" || !v.Kinds.Items[0].Current || !v.Months.Items[0].Current || v.Months.Label != billCopyAllMonths {
			t.Errorf("%q %q: month %q kind %q, kinds %+v, months %+v", tc.month, tc.kind, v.Month, v.Kind, v.Kinds.Items, v.Months)
		}
		if v.Kinds.Items[1].Href != "/fleet/billing/payments?kind=subscription" {
			t.Errorf("%q %q: subscriptions href %q", tc.month, tc.kind, v.Kinds.Items[1].Href)
		}
		if len(v.Rows) != 2 {
			t.Errorf("%q %q: %d rows", tc.month, tc.kind, len(v.Rows))
		}
		if v := buildOpBillingPayments(nil, paymentsFacts(), 0, overviewGood(), overviewGood().Rates, tc.month, tc.kind, 1, q); v.Empty != billCopyPaymentsEmpty {
			t.Errorf("%q %q, no rows: empty %q, want no payments yet", tc.month, tc.kind, v.Empty)
		}
	}
	if m, k := opBillingPaymentsFilter("2026-10", "once_off"); m != "2026-10" || k != "once_off" {
		t.Errorf("good filter read as %q %q", m, k)
	}
}

func TestBillingPaymentsFilters(t *testing.T) {
	// The words of the filters: the kinds in order, each keeping the
	// month; the months from this one back a year, each keeping the kind.
	v := paymentsBuild(nil, 0, overviewGood(), "2026-10", "refund", 1)
	var kinds []string
	for _, it := range v.Kinds.Items {
		kinds = append(kinds, it.Label+" "+it.Href)
	}
	base := "/fleet/billing/payments"
	if want := []string{
		billCopyAllKinds + " " + base + "?month=2026-10",
		billCopyColSubscriptions + " " + base + "?kind=subscription&month=2026-10",
		billCopyOnceOff + " " + base + "?kind=once_off&month=2026-10",
		billCopyRefunds + " " + base + "?kind=refund&month=2026-10",
		billCopyStatusUnmatched + " " + base + "?kind=unmatched&month=2026-10",
	}; !reflect.DeepEqual(kinds, want) || !v.Kinds.Items[3].Current || v.Kinds.Label != billCopyKindLabel {
		t.Errorf("kinds:\n got %q\nwant %q", kinds, want)
	}
	if v.Months.Label != "October 2026" || len(v.Months.Items) != 13 ||
		v.Months.Items[0].Label != billCopyAllMonths || v.Months.Items[0].Href != base+"?kind=refund" ||
		v.Months.Items[1].Label != "November 2026" || v.Months.Items[12].Label != "December 2025" ||
		!v.Months.Items[2].Current || v.Months.Items[2].Href != base+"?kind=refund&month=2026-10" {
		t.Errorf("months %+v", v.Months)
	}
	if v.Empty != billCopyPaymentsNoMatch {
		t.Errorf("filtered, no rows: empty %q", v.Empty)
	}
	// A month older than the year offered is still a choice, and current.
	if v := paymentsBuild(nil, 0, overviewGood(), "2024-03", "", 1); v.Months.Label != "March 2024" || !v.Months.Items[13].Current {
		t.Errorf("old month: %+v", v.Months)
	}

	// Served: the store's rows, filtered by month, kind and both.
	fx, acct := overviewFixture(t) // a subscription of acct's on 20 Sep
	rec := func(movement string, kind billing.PaymentKind, customer string, settled int64, at time.Time) {
		p := testCharge(movement, "ch_"+movement)
		p.Kind, p.Customer, p.Subscription, p.Reason = kind, customer, "", billing.ReasonOther
		p.Amount, p.Tax, p.Settled, p.SettledTax, p.Fee, p.At = settled, 0, settled, 0, 10, at
		recordPayment(t, fx.st, p)
	}
	rec("oo", billing.PaymentOnceOff, "cus_9", 900, time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC))
	rec("rf", billing.PaymentRefund, "cus_9", -900, time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC))
	rec("un", billing.PaymentOnceOff, "cus_nobody", 700, time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC))
	rec("fe", billing.PaymentFee, "", -45, time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC))
	rec("no", billing.PaymentOnceOff, "cus_9", 300, time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
	c := signInOperator(t, fx)
	days := []string{"2 Nov 2026", "5 Oct 2026", "4 Oct 2026", "3 Oct 2026", "20 Sep 2026", "6 Oct 2026"}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", days[:5]},
		{"?month=2026-10", days[1:4]},
		{"?kind=subscription", days[4:5]},
		{"?kind=once_off", []string{days[0], days[1], days[3]}},
		{"?kind=refund", days[2:3]},
		{"?kind=unmatched", days[1:2]},
		{"?month=2026-10&kind=once_off", []string{days[1], days[3]}},
		{"?month=2026-11&kind=refund", nil},
		{"?month=2026-1x&kind=fee&page=zz", days[:5]},
	} {
		status, _, body := get(t, c, fx.ts.URL+"/fleet/billing/payments"+tc.query)
		if status != http.StatusOK {
			t.Errorf("%s = %d", tc.query, status)
			continue
		}
		var got []string
		for _, d := range days {
			if strings.Contains(body, `<span class="rst-cell-mut">`+d+`</span>`) {
				got = append(got, d)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: rows on %q, want %q", tc.query, got, tc.want)
		}
		if tc.want == nil && !strings.Contains(body, html.EscapeString(billCopyPaymentsNoMatch)) {
			t.Errorf("%s: no rows and no line saying so", tc.query)
		}
	}
	// The overview's month rows land on that month.
	_, _, body := get(t, c, fx.ts.URL+"/fleet/billing/payments?month=2026-09")
	if !strings.Contains(body, `href="`+opAccountHref(acct.Sqid)+`"`) || !strings.Contains(body, "September 2026") ||
		!strings.Contains(body, "<span co-num>€24.00</span>") || !strings.Contains(body, "<span co-num>€23.00</span>") {
		t.Errorf("September: no row of the account's, or no €24.00 charged and €23.00 net")
	}
}

func TestBillingPaymentsServedPages(t *testing.T) {
	fx, _ := overviewFixture(t)
	for i := 0; i < 52; i++ {
		p := testCharge(fmt.Sprintf("mv_p%d", i), fmt.Sprintf("ch_p%d", i))
		p.Customer, p.At = "cus_9", time.Date(2026, 10, 1, 0, i, 0, 0, time.UTC)
		recordPayment(t, fx.st, p)
	}
	c := signInOperator(t, fx)
	for _, page := range []string{"2", "9"} {
		_, _, body := get(t, c, fx.ts.URL+"/fleet/billing/payments?page="+page)
		if n := strings.Count(body, "<div rst-lrow co-rowlink>"); n != 3 || !strings.Contains(body, "Page 2 of 2") {
			t.Errorf("page %s: %d rows, want the last 3 of 53 on page 2 of 2", page, n)
		}
	}
}

// TestBillingAccountsSayStorageRequestsUnmeasured: the costs on the Accounts
// page leave out storage requests, and the page says so (costs.note.s3).
func TestBillingAccountsSayStorageRequestsUnmeasured(t *testing.T) {
	fx, _ := overviewFixture(t)
	c := signInOperator(t, fx)
	status, _, body := get(t, c, fx.ts.URL+"/fleet/billing/accounts")
	if status != 200 {
		t.Fatalf("/fleet/billing/accounts = %d", status)
	}
	if !strings.Contains(body, html.EscapeString(costsNoteS3)) {
		t.Errorf("the page does not carry %q:\n%s", costsNoteS3, body)
	}
}

// TestOpBillingTilesMRRUnchanged: the Billing overview's MRR tile, built
// by opBillingMRR since the Dashboard shares it, reads as it always did
// for overviewFixture (a twelfth of €24.00 a year), on the page and in the
// view, with its note.
func TestOpBillingTilesMRRUnchanged(t *testing.T) {
	fx, _ := overviewFixture(t)
	const mrr = "€2.00"
	in, err := fx.srv.opBillingInputs(context.Background(), overviewNow)
	if err != nil {
		t.Fatal(err)
	}
	tile := buildOpBillingView(in).Tiles[1]
	if tile.Label != billCopyTileMRR || tile.Value != mrr || tile.Note != billCopyMRRNote {
		t.Errorf("MRR tile = %+v, want %s with the note %q", tile, mrr, billCopyMRRNote)
	}
	status, _, body := get(t, signInOperator(t, fx), fx.ts.URL+"/fleet/billing")
	want := "<span rst-stat-label>" + billCopyTileMRR + "</span><span rst-stat-num>" + mrr + "</span>"
	if status != http.StatusOK || !strings.Contains(body, want) {
		t.Errorf("/fleet/billing = %d, lacks %s", status, want)
	}
}
