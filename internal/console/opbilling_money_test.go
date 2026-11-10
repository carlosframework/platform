package console

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/economics"
)

func TestEconComplete(t *testing.T) {
	// A "last" view built on 3 November covers October.
	built := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	good := func() *EconomicsView {
		return &EconomicsView{Period: "last", GeneratedAt: built, CoveredDays: 31, PeriodDays: 31}
	}
	if !econComplete(good(), nil, "2026-10") {
		t.Fatal("a complete view is not complete")
	}
	for name, v := range map[string]func(v *EconomicsView){
		"warning":          func(v *EconomicsView) { v.Warning = "no registry" },
		"scenario warning": func(v *EconomicsView) { v.ScenarioWarning = "bad scenario" },
		"read failure":     func(v *EconomicsView) { v.ReadFailures = 1 },
		"uncovered day":    func(v *EconomicsView) { v.CoveredDays = 30 },
		// A cached "last" view from before the month turned is the month
		// before: not the month asked for, so not complete.
		"previous month": func(v *EconomicsView) { v.GeneratedAt = time.Date(2026, 10, 31, 23, 59, 0, 0, time.UTC) },
		"not last":       func(v *EconomicsView) { v.Period = "mtd" },
	} {
		g := good()
		v(g)
		if econComplete(g, nil, "2026-10") {
			t.Errorf("%s: complete", name)
		}
	}
	if econComplete(good(), nil, "2026-11") {
		t.Error("October's view for November: complete")
	}
	if econComplete(good(), errors.New("sweep failed"), "2026-10") {
		t.Error("an error: complete")
	}
	if econComplete(nil, nil, "2026-10") {
		t.Error("no view: complete")
	}
}

func TestEURText(t *testing.T) {
	for _, tc := range []struct {
		cents int64
		want  string
	}{
		{0, "€0.00"},
		{2400, "€24.00"},
		{120000, "€1,200.00"},
		{-18800, "−€188.00"},
		{5, "€0.05"},
		{-45, "−€0.45"},
		{123456789, "€1,234,567.89"},
	} {
		if got := eurText(tc.cents); got != tc.want {
			t.Errorf("eurText(%d) = %q, want %q", tc.cents, got, tc.want)
		}
	}
}

func TestMinorText(t *testing.T) {
	for _, tc := range []struct {
		minor    int64
		currency string
		want     string
	}{
		{2800, "usd", "$28.00"},
		{2200, "gbp", "£22.00"},
		{2400, "eur", "€24.00"},
		{2800, "chf", "28.00 CHF"},
		{-2800, "usd", "−$28.00"},
		{-2800, "chf", "−28.00 CHF"},
		{123456, "usd", "$1,234.56"},
		{2800, "USD", "$28.00"},
		// Zero-decimal currencies: the minor unit is the whole unit.
		{1200, "jpy", "1,200 JPY"},
		{-1200, "JPY", "−1,200 JPY"},
		{5, "krw", "5 KRW"},
	} {
		if got := minorText(tc.minor, tc.currency); got != tc.want {
			t.Errorf("minorText(%d, %q) = %q, want %q", tc.minor, tc.currency, got, tc.want)
		}
	}
}

func TestOpMoneyRefusesAndRecords(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	platform := map[string]platformCost{"2026-10": {Hint: "the October hint"}}
	var figs []opMoneyFigure
	calls := 0
	format := func() string { calls++; return "€1.00" }

	f := opMoney(&figs, "ready", goodMoneyInputs(now), moneyUse{Inputs: inPayments}, platform, format)
	if !f.Shown || f.Text != "€1.00" || f.Reason != "" || f.Why != "" || calls != 1 {
		t.Errorf("ready: %+v, %d calls", f, calls)
	}

	broken := goodMoneyInputs(now)
	broken.Reconciled = now.Add(-3 * time.Hour)
	f = opMoney(&figs, "declared", broken, moneyUse{Inputs: inPayments}, platform, format)
	if f.Shown || calls != 1 || f.Text != billCopyNotAvailable || f.Why != moneyWhyPayments || f.Reason != billCopyWhyPayments {
		t.Errorf("declared input broken: %+v, %d calls", f, calls)
	}

	f = opMoney(&figs, "undeclared", broken, moneyUse{Inputs: inFacts}, platform, format)
	if !f.Shown || f.Text != "€1.00" || calls != 2 {
		t.Errorf("undeclared input broken: %+v", f)
	}

	noPlatform := goodMoneyInputs(now)
	noPlatform.PlatformOK = map[string]bool{"2026-10": false}
	f = opMoney(&figs, "platform", noPlatform, moneyUse{Inputs: inPlatform, Month: "2026-10"}, platform, format)
	if f.Shown || f.Why != moneyWhyPlatform || f.Reason != "the October hint" || calls != 2 {
		t.Errorf("platform: %+v", f)
	}

	// Every reason code has its approved text.
	for why, want := range map[string]string{
		moneyWhyFacts: billCopyWhyFacts, moneyWhyPayments: billCopyWhyPayments, moneyWhyRates: billCopyWhyRates,
		moneyWhyAmounts: billCopyWhyAmounts, moneyWhyEconomics: billCopyWhyEconomics,
	} {
		if got := moneyReasonText(why, "", platform); got != want {
			t.Errorf("reason %s = %q, want %q", why, got, want)
		}
	}

	var names []string
	for _, f := range figs {
		names = append(names, f.Name)
	}
	if want := []string{"ready", "declared", "undeclared", "platform"}; !reflect.DeepEqual(names, want) {
		t.Errorf("recorded %v, want %v", names, want)
	}
}

// TestMoneyFormattersOnlyInsideOpMoney: eurText and minorText are used
// only inside a function literal passed as opMoney's last argument,
// anywhere in the package's non-test code, so no money is formatted
// outside the gate, and no template func map can name them.
func TestMoneyFormattersOnlyInsideOpMoney(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	inside := 0
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		var stack []ast.Node
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			defer func() { stack = append(stack, n) }()
			id, ok := n.(*ast.Ident)
			if !ok || (id.Name != "eurText" && id.Name != "minorText") {
				return true
			}
			if fd, ok := stack[len(stack)-1].(*ast.FuncDecl); ok && fd.Name == id {
				return true // the declaration
			}
			if formatArgOfOpMoney(stack) {
				inside++
				return true
			}
			t.Errorf("%s: %s used outside an opMoney format function", fset.Position(id.Pos()), id.Name)
			return true
		})
	}
	if inside == 0 {
		t.Error("found no formatter inside opMoney: the check sees nothing")
	}
}

// formatArgOfOpMoney reports whether some function literal on stack is the
// last argument of a call to opMoney.
func formatArgOfOpMoney(stack []ast.Node) bool {
	for i := len(stack) - 1; i > 0; i-- {
		lit, ok := stack[i].(*ast.FuncLit)
		if !ok {
			continue
		}
		call, ok := stack[i-1].(*ast.CallExpr)
		if !ok || len(call.Args) == 0 || call.Args[len(call.Args)-1] != ast.Expr(lit) {
			continue
		}
		if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "opMoney" {
			return true
		}
	}
	return false
}

// pay is a payment row for the money tests.
func pay(kind billing.PaymentKind, reason string, at time.Time, settled, settledTax, fee int64, currency string) paymentRow {
	return paymentRow{Payment: billing.Payment{
		Movement: fmt.Sprintf("mv_%s_%d_%d", kind, at.Unix(), settled), Kind: kind, Reason: reason,
		Amount: settled, Tax: settledTax, Currency: currency,
		Settled: settled, SettledTax: settledTax, Fee: fee, SettledCurrency: currency, At: at,
	}}
}

func TestMoneyByMonth(t *testing.T) {
	oct := func(d int) time.Time { return time.Date(2026, 10, d, 12, 0, 0, 0, time.UTC) }
	first := pay(billing.PaymentSubscription, billing.ReasonFirst, oct(3), 2610, 0, 106, "eur")
	first.Amount, first.Currency = 2800, "usd"
	rows := []paymentRow{
		first,
		pay(billing.PaymentOnceOff, billing.ReasonOther, oct(10), 2904, 504, 72, "eur"),
		pay(billing.PaymentRefund, billing.ReasonOther, oct(12), -1452, -252, 0, "eur"),
		pay(billing.PaymentFee, billing.ReasonOther, oct(20), -45, 0, 0, "eur"),
		// September: a usd-settled once-off at usd 1.12.
		pay(billing.PaymentOnceOff, billing.ReasonOther, time.Date(2026, 9, 5, 0, 0, 0, 0, time.UTC), 1120, 0, 0, "usd"),
		// Outside the months asked for.
		pay(billing.PaymentOnceOff, billing.ReasonOther, time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC), 999, 0, 0, "eur"),
	}
	r := eurRates{Day: "2026-11-06", PerEUR: map[string]float64{"usd": 1.12}}
	platform := map[string]platformCost{"2026-10": {Cents: 5000, OK: true, Label: "x"}}
	got := moneyByMonth(rows, []string{"2026-11", "2026-10", "2026-09"}, r, platform)
	want := []moneyMonth{
		{Month: "2026-11"},
		{Month: "2026-10", Subscriptions: 2610, OnceOff: 2400, Refunds: -1200, Tax: 252, Fees: 223,
			Net: 2610 + 2400 - 1200 - 223, Currencies: []string{"eur"}, Platform: platform["2026-10"]},
		{Month: "2026-09", OnceOff: 1000, Net: 1000, Currencies: []string{"usd"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("moneyByMonth:\n got %+v\nwant %+v", got, want)
	}
}

func TestMoneyByMonthRefundTaxExclusive(t *testing.T) {
	at := time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC)
	rows := []paymentRow{
		pay(billing.PaymentOnceOff, billing.ReasonOther, at, 12000, 2000, 380, "eur"),
		pay(billing.PaymentRefund, billing.ReasonOther, at.Add(time.Hour), -12000, -2000, 0, "eur"),
	}
	got := moneyByMonth(rows, []string{"2026-10"}, eurRates{}, nil)[0]
	if got.OnceOff != 10000 || got.Refunds != -10000 || got.Tax != 0 || got.Fees != 380 || got.Net != -380 {
		t.Errorf("fully refunded charge: %+v", got)
	}
}

// TestMoneyByMonthZeroDecimal: a yen-settled charge and its refund
// convert at the yen's scale: ¥1,200 at 160 per euro is €7.50, not €0.08.
func TestMoneyByMonthZeroDecimal(t *testing.T) {
	at := time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC)
	rows := []paymentRow{
		pay(billing.PaymentOnceOff, billing.ReasonOther, at, 1200, 0, 48, "jpy"),
		pay(billing.PaymentRefund, billing.ReasonOther, at.Add(time.Hour), -400, 0, 0, "jpy"),
	}
	r := eurRates{Day: "2026-11-06", PerEUR: map[string]float64{"jpy": 160}}
	got := moneyByMonth(rows, []string{"2026-10"}, r, nil)[0]
	if got.OnceOff != 750 || got.Refunds != -250 || got.Fees != 30 || got.Net != 750-250-30 {
		t.Errorf("yen month: %+v", got)
	}
}

// TestPaymentRowEURAgreesAcrossPages: the overview's money table and the
// payments list convert a row the same way, so the same payment nets the
// same euros on both. $1.00 settled with $0.03 of fees at 1.12: revenue
// €0.89, fee €0.03, net €0.86 on both pages (converting the $0.97 net
// once would give €0.87).
func TestPaymentRowEURAgreesAcrossPages(t *testing.T) {
	p := pay(billing.PaymentOnceOff, billing.ReasonOther, time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC), 100, 0, 3, "usd")
	p.AccountID = 2
	in := goodMoneyInputs(time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC))
	in.Rates = eurRates{Day: "2026-11-06", FetchedAt: in.Rates.FetchedAt, PerEUR: map[string]float64{"usd": 1.12}}
	m := moneyByMonth([]paymentRow{p}, []string{"2026-11"}, in.Rates, nil)[0]
	if m.OnceOff != 89 || m.Fees != 3 || m.Net != 86 {
		t.Fatalf("overview month: %+v", m)
	}
	v := buildOpBillingPayments([]paymentRow{p}, nil, 1, in, in.Rates, "", "", 1, url.Values{})
	if len(v.Rows) != 1 {
		t.Fatalf("%d payment rows", len(v.Rows))
	}
	if got := v.Rows[0]; got.Net.Text != eurText(m.Net) || got.Fee.Text != eurText(m.Fees) {
		t.Errorf("payments row net %q fee %q; overview net %s fee %s", got.Net.Text, got.Fee.Text, eurText(m.Net), eurText(m.Fees))
	}
	// A yen row agrees too, and shows its native amounts at the yen's scale.
	y := pay(billing.PaymentOnceOff, billing.ReasonOther, time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC), 1200, 0, 48, "jpy")
	y.Amount = 1200
	in.Rates.PerEUR["jpy"] = 160
	ym := moneyByMonth([]paymentRow{y}, []string{"2026-11"}, in.Rates, nil)[0]
	yv := buildOpBillingPayments([]paymentRow{y}, nil, 1, in, in.Rates, "", "", 1, url.Values{})
	row := yv.Rows[0]
	if row.Charged.Text != "1,200 JPY" || row.Net.Text != eurText(ym.Net) || row.Net.Text != "€7.20" ||
		row.Fee.Text != "€0.30" || row.Net.Native != "1,152 JPY" || row.Fee.Native != "48 JPY" {
		t.Errorf("yen row: charged %q net %q (%q) fee %q (%q); overview net %s",
			row.Charged.Text, row.Net.Text, row.Net.Native, row.Fee.Text, row.Fee.Native, eurText(ym.Net))
	}
}

// TestOpBillingMoneyInventoryNative: the inventory copy of a converted
// total carries its native breakdown, as the returned figure does.
func TestOpBillingMoneyInventoryNative(t *testing.T) {
	in := goodMoneyInputs(time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC))
	var figs []opMoneyFigure
	f := opBillingMoney(&figs, "x", in, moneyUse{Inputs: inPayments}, nil, 2500, nativeAmounts{"usd": 2800})
	if f.Native != "$28.00" || len(figs) != 1 || figs[0].Native != f.Native {
		t.Errorf("returned native %q, inventory %+v", f.Native, figs)
	}
}

func TestEarnedSoFar(t *testing.T) {
	now := time.Date(2026, 11, 9, 15, 0, 0, 0, time.UTC)
	m := moneyMonth{Month: "2026-11", OnceOff: 500, Refunds: -100, Platform: platformCost{Cents: 300, OK: true}}
	e := earnedSoFar(arrTotals{EUR: 2400}, m, now)
	if e.Month != "2026-11" || e.MRR != 60 || e.OnceOff != 500 || e.Refunds != -100 || e.Platform.Cents != 300 {
		t.Errorf("earnedSoFar = %+v", e)
	}
	if p := e.Profit(); p != 60+500-100-300 {
		t.Errorf("profit = %d", p)
	}
}

// octoberSnaps is a complete snapshot for every day of October 2026.
func octoberSnaps() []arrSnapshot {
	var out []arrSnapshot
	for d := 1; d <= 31; d++ {
		out = append(out, arrSnapshot{Day: fmt.Sprintf("2026-10-%02d", d), Complete: true})
	}
	return out
}

// octoberRows is one account's row for every day of October.
func octoberRows(account, annualEUR int64, paying, in bool) []accountDay {
	var out []accountDay
	for d := 1; d <= 31; d++ {
		out = append(out, accountDay{Day: fmt.Sprintf("2026-10-%02d", d), AccountID: account,
			Annual: annualEUR, Currency: "eur", AnnualEUR: annualEUR, Paying: paying, InARR: in})
	}
	return out
}

func TestAccountEarningsOctober(t *testing.T) {
	by, covered := accountEarnings("2026-10", octoberRows(1, 120000, true, true), octoberSnaps())
	if !covered || by[1] != 10000 {
		t.Errorf("by = %v, covered %v; want account 1 at 10000", by, covered)
	}
}

func TestAccountEarningsNovemberSignup(t *testing.T) {
	// B (2) first paid on 7 Nov: October's rows do not hold it.
	days := octoberRows(1, 120000, true, true)
	days = append(days, accountDay{Day: "2026-11-07", AccountID: 2, AnnualEUR: 120000, Paying: true, InARR: true})
	snaps := append(octoberSnaps(), arrSnapshot{Day: "2026-11-07", Complete: true})
	by, covered := accountEarnings("2026-10", days, snaps)
	if !covered || by[2] != 0 || by[1] != 10000 {
		t.Errorf("by = %v, covered %v", by, covered)
	}
}

func TestAccountEarningsNovemberTermination(t *testing.T) {
	// C (3) ended on 3 Nov: October still earned in full.
	by, covered := accountEarnings("2026-10", octoberRows(3, 120000, true, true), octoberSnaps())
	if !covered || by[3] != 10000 {
		t.Errorf("by = %v, covered %v", by, covered)
	}
}

func TestAccountEarningsCancelling(t *testing.T) {
	by, covered := accountEarnings("2026-10", octoberRows(4, 120000, true, false), octoberSnaps())
	if !covered || by[4] != 0 {
		t.Errorf("by = %v, covered %v", by, covered)
	}
}

func TestAccountEarningsPartialMonthRoundsOnce(t *testing.T) {
	// 10 days at €1,000 a year: 100000 × 10 / (12 × 31) = 2688.17 → 2688,
	// where rounding each day (268.8 → 269) would give 2690.
	var days []accountDay
	for d := 1; d <= 10; d++ {
		days = append(days, accountDay{Day: fmt.Sprintf("2026-10-%02d", d), AccountID: 5, AnnualEUR: 100000, Paying: true, InARR: true})
	}
	by, covered := accountEarnings("2026-10", days, octoberSnaps())
	if !covered || by[5] != 2688 {
		t.Errorf("by = %v, covered %v", by, covered)
	}
}

func TestAccountEarningsNotCovered(t *testing.T) {
	first := []arrSnapshot{{Day: "2026-11-09", Complete: true}}
	days := []accountDay{{Day: "2026-11-09", AccountID: 1, AnnualEUR: 120000, Paying: true, InARR: true}}
	for _, month := range []string{"2026-10", "2026-11"} {
		if by, covered := accountEarnings(month, days, first); covered || by != nil {
			t.Errorf("%s with the first snapshot on 9 Nov: by %v, covered %v", month, by, covered)
		}
	}
	incomplete := octoberSnaps()
	incomplete[14].Complete = false
	if by, covered := accountEarnings("2026-10", octoberRows(1, 120000, true, true), incomplete); covered || by != nil {
		t.Errorf("one incomplete day: by %v, covered %v", by, covered)
	}
	missing := octoberSnaps()
	missing = append(missing[:14], missing[15:]...)
	if by, covered := accountEarnings("2026-10", octoberRows(1, 120000, true, true), missing); covered || by != nil {
		t.Errorf("one missing day: by %v, covered %v", by, covered)
	}
}

// accountFiguresWorld is a paying usd account with an October once-off in
// gbp and an Economics cost.
func accountFiguresWorld(t *testing.T) accountMoney {
	t.Helper()
	facts := []billingFact{{AccountID: 7, Sqid: "acc7", Name: "shop", Subscription: "sub_1", Billable: true,
		Paid: true, Currency: "usd", Annual: 24000}}
	gbp := pay(billing.PaymentOnceOff, billing.ReasonDomain, time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC), 1200, 200, 50, "gbp")
	gbp.AccountID = 7
	r := goodMoneyInputs(time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)).Rates
	rows := accountMoneyRows(facts, 1, map[int64]int64{7: 1786}, []paymentRow{gbp},
		map[string]float64{"acc7": 3.36}, nil, r)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	a := rows[0]
	// 1000 gbp pence at 0.87 per euro is 1149 cents.
	if a.Group != groupPaying || a.Recurring != 1786 || a.OnceOff != 1149 ||
		!reflect.DeepEqual(a.OnceOffCurrencies, []string{"gbp"}) || !a.HasCost || a.CostUSD != 3.36 {
		t.Fatalf("account money = %+v", a)
	}
	return a
}

func TestAccountFiguresGateInvariant(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	a := accountFiguresWorld(t)
	checkGateInvariant(t, goodMoneyInputs(now), func(in moneyInputs) []moneyFigure {
		var figs []opMoneyFigure
		accountFigures(&figs, a, true, in, in.Rates, "acc7")
		var out []moneyFigure
		for _, f := range figs {
			out = append(out, f.moneyFigure)
		}
		return out
	})

	var figs []opMoneyFigure
	earns, costs, margin := accountFigures(&figs, a, true, goodMoneyInputs(now), goodMoneyInputs(now).Rates, "acc7")
	// 3.36 usd at 1.12 is 300 cents.
	if earns.Text != "€29.35" || costs.Text != "€3.00" || margin.Text != "€26.35" {
		t.Errorf("figures: %q %q %q", earns.Text, costs.Text, margin.Text)
	}
	if len(figs) != 3 {
		t.Errorf("recorded %d figures, want 3", len(figs))
	}

	// Not covered: earns and margin carry the history reason whatever the
	// gate; costs do not depend on the history.
	history := fmt.Sprintf(billCopyWhyHistory, "October 2026")
	for _, in := range []moneyInputs{goodMoneyInputs(now), func() moneyInputs {
		in := goodMoneyInputs(now)
		in.Reconciled = time.Time{}
		return in
	}()} {
		figs = nil
		earns, costs, margin = accountFigures(&figs, a, false, in, in.Rates, "acc7")
		for _, f := range []opMoneyFigure{earns, margin} {
			if f.Shown || f.Why != moneyWhyHistory || f.Reason != history || f.Text != billCopyNotAvailable {
				t.Errorf("not covered: %+v", f)
			}
		}
		if !costs.Shown {
			t.Errorf("not covered: costs refused: %+v", costs)
		}
		if len(figs) != 3 {
			t.Errorf("not covered: recorded %d figures, want 3", len(figs))
		}
	}
}

func TestPlatformCostEUR(t *testing.T) {
	const month = "2026-10"
	r := eurRates{Day: "2026-11-06", PerEUR: map[string]float64{"usd": 1.10}}
	bill := func(basis, source string, usd float64) economics.Bill {
		return economics.Bill{Schema: 1, Month: month, TotalUSD: usd,
			Services: map[string]float64{"AmazonEC2": usd}, Source: source, Basis: basis}
	}
	const (
		c1 = "AWS, whole account: CARLOS only"
		c3 = "This bill covers the whole AWS account, which may hold more than CARLOS. If the account runs only CARLOS, set CONSOLE_COST_ACCOUNT_CARLOS_ONLY=true on the console."
		c4 = "No AWS bill on file for 2026-10 yet."
		c7 = "This bill was entered as covering the whole AWS account, CARLOS and other things, so it does not count as CARLOS cost."
	)
	for _, tc := range []struct {
		name  string
		bill  *economics.Bill
		scope CostScope
		rates eurRates
		want  platformCost
	}{
		{name: "account bill", bill: ptrBill(bill("account", economics.SourceCostExplorer, 110)), rates: r,
			want: platformCost{Cents: 10000, USD: 11000, Basis: economics.BasisAccount, Label: c1, OK: true}},
		{name: "account bill, no usd rate", bill: ptrBill(bill("account", economics.SourceCostExplorer, 110)),
			rates: eurRates{Day: "2026-11-06", PerEUR: map[string]float64{"gbp": 0.87}},
			want:  platformCost{USD: 11000, Basis: economics.BasisAccount, Label: c1, Hint: billCopyWhyRates, OK: true}},
		{name: "unstated bill zero scope", bill: ptrBill(bill("", economics.SourceCostExplorer, 110)), rates: r,
			want: platformCost{Basis: economics.BasisUnstated, Label: costLabelOther, Hint: c3}},
		{name: "manual whole bill account scope", bill: ptrBill(bill("whole", economics.SourceManual, 110)),
			scope: CostScope{AccountCarlosOnly: true}, rates: r,
			want: platformCost{Basis: economics.BasisWhole, Label: costLabelOther, Hint: c7}},
		{name: "no bill", rates: r, want: platformCost{Basis: costBasisMissing, Label: costLabelOther, Hint: c4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			fx.srv.cfg.CostScope = tc.scope
			if tc.bill != nil {
				putStoreJSON(t, fx.rel, economics.BillKey(month), *tc.bill)
			}
			fx.srv.gatherBillingCosts(context.Background(), time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC))
			if got := fx.srv.platformCostEUR(fx.srv.billingSync.storedCosts(), month, tc.rates); got != tc.want {
				t.Errorf("platformCostEUR = %+v, want %+v", got, tc.want)
			}
		})
	}
	// Before any sync gathered the cost inputs: pending, never shown,
	// whatever the bucket holds.
	fx := newConsoleFixture(t)
	putStoreJSON(t, fx.rel, economics.BillKey(month), bill("account", economics.SourceCostExplorer, 110))
	want := platformCost{Basis: costBasisPending, Label: costLabelOther, Hint: billCopyWhyNotSynced}
	if got := fx.srv.platformCostEUR(nil, month, r); got != want {
		t.Errorf("before a sync: platformCostEUR = %+v, want %+v", got, want)
	}
}
