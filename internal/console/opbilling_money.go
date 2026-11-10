package console

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/minorunits"
)

// The money behind the Billing pages (billing dashboard plan 2, Task 3):
// the one way a page shows a money figure (opMoney, through Plan 1's gate),
// the formatters it alone calls, the platform cost as the pages may show
// it, and the sums the pages are built from. The sums here never decide
// whether they may be shown; the gate does.

// econComplete is whether an Economics read can stand behind a cost for
// month ("2006-01"): it read without error, is a "last" view of that month
// (built in the month after it: a cached view from before the month turned
// is the month before, so incomplete rather than wrong), with no degraded
// sweep, no fallback scenario, no usage day it failed to read, and every
// day of its period covered. It is moneyInputs.EconomicsComplete.
func econComplete(v *EconomicsView, err error, month string) bool {
	return err == nil && v != nil && v.Period == "last" && lastCompleteMonth(v.GeneratedAt) == month &&
		v.Warning == "" && v.ScenarioWarning == "" && v.ReadFailures == 0 && v.CoveredDays == v.PeriodDays
}

// platformCost is one month's platform cost as the Billing pages may show it.
type platformCost struct {
	Cents int64  // euro cents; meaningful only when OK and the usd rate converted it
	USD   int64  // the dollars it converts, in cents; meaningful only when OK
	Basis string // as carlosPlatformCostUSD returns it
	Label string // costBasisLabel(Basis, ""): shown beside a figure
	Hint  string // costBasisHint(s.cfg.CostScope, Basis, month), or the
	//              approved rates reason when the dollars would not convert
	// OK: a CARLOS-only figure exists (carlosPlatformCostUSD's ok). Its
	// dollars may still lack a rate: Cents is then 0, and every figure
	// using it declares inRates for usd, so the gate refuses it.
	OK bool
}

// platformCostEUR is the month's ("2006-01") platform cost: Plan 3's
// carlosPlatformCostUSD as the billing sync that gathered c read it,
// converted with r (eurCents of round(usd × 100), "usd"). A month c does
// not hold (or no sync yet, c nil) is costBasisPending, not shown. Every
// page reads platform cost through this function only.
func (s *Server) platformCostEUR(c *billingCosts, month string, r eurRates) platformCost {
	p, read := platformUSD{}, false
	if c != nil {
		p, read = c.Platform[month]
	}
	usd, basis, ok := p.USD, p.Basis, p.OK
	if !read {
		basis = costBasisPending
	}
	pc := platformCost{Basis: basis, Label: costBasisLabel(basis, "")}
	if !ok {
		pc.Hint = costBasisHint(s.cfg.CostScope, basis, month)
		return pc
	}
	pc.OK, pc.USD = true, int64(math.Round(usd*100))
	if cents, converted := r.eurCents(int64(math.Round(usd*100)), "usd"); converted {
		pc.Cents = cents
	} else {
		pc.Hint = billCopyWhyRates
	}
	return pc
}

// moneyWhyHistory is the reason a past month's per-account figure is
// refused when its stored days do not cover the month (accountEarnings).
// It is decided by the history, not by moneyReady.
const moneyWhyHistory = "history"

// opMoneyFigure is one money figure as a page shows it.
type opMoneyFigure struct {
	moneyFigure        // Name, Use, Shown, Why (the code)
	Text        string // the formatted figure, or the not-available text
	// Native is a converted total's amounts in their own currencies
	// ("$28.00, €24.00"), set by opBillingMoney inside its format
	// function; "" when the figure converted nothing or is refused.
	Native string
	Reason string // the reason's text when !Shown
}

// opMoney asks moneyReady(in, u) and calls format only when ready.
// A refused figure's Reason is the approved text for its Why, or
// platform[u.Month].Hint for moneyWhyPlatform. Every call is appended
// to *figs.
func opMoney(figs *[]opMoneyFigure, name string, in moneyInputs, u moneyUse, platform map[string]platformCost, format func() string) opMoneyFigure {
	ok, why := moneyReady(in, u)
	f := opMoneyFigure{moneyFigure: moneyFigure{Name: name, Use: u, Shown: ok, Why: why}}
	if ok {
		f.Text = format()
	} else {
		f.Text = billCopyNotAvailable
		f.Reason = moneyReasonText(why, u.Month, platform)
	}
	*figs = append(*figs, f)
	return f
}

// opMoneyHistoryRefused records a figure refused because month is not
// covered by complete stored days, whatever the gate says. No formatter
// runs.
func opMoneyHistoryRefused(figs *[]opMoneyFigure, name string, u moneyUse, month string) opMoneyFigure {
	f := opMoneyFigure{
		moneyFigure: moneyFigure{Name: name, Use: u, Why: moneyWhyHistory},
		Text:        billCopyNotAvailable,
		Reason:      moneyReasonText(moneyWhyHistory, month, nil),
	}
	*figs = append(*figs, f)
	return f
}

// moneyReasonText is the approved text for a refusal code: BDP-8 to BDP-12
// for the gate's inputs (in moneyWhy* order), Plan 3's hint for the
// month's platform cost, BDP-13 for a month the history does not cover.
func moneyReasonText(why, month string, platform map[string]platformCost) string {
	switch why {
	case moneyWhyFacts:
		return billCopyWhyFacts
	case moneyWhyPayments:
		return billCopyWhyPayments
	case moneyWhyRates:
		return billCopyWhyRates
	case moneyWhyAmounts:
		return billCopyWhyAmounts
	case moneyWhyEconomics:
		return billCopyWhyEconomics
	case moneyWhyPlatform:
		return platform[month].Hint
	case moneyWhyHistory:
		return fmt.Sprintf(billCopyWhyHistory, billingMonthName(month))
	}
	return ""
}

// billingMonthName is a "2006-01" month as the pages name it: "October
// 2026". Anything else is returned as it is.
func billingMonthName(month string) string {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return month
	}
	return t.Format("January 2006")
}

// lastCompleteMonth is the calendar month (UTC) before now's, "2006-01".
func lastCompleteMonth(now time.Time) string {
	utc := now.UTC()
	return time.Date(utc.Year(), utc.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0).Format("2006-01")
}

// eurText is euro cents as the pages show them: €24.00, €1,200.00,
// −€188.00 (U+2212, as dashDelta). Called only inside opMoney's format
// functions; never a template func.
func eurText(cents int64) string { return moneyText(cents, "€", "", false) }

// minorText is an amount in a currency's minor units: $28.00, £22.00,
// €24.00, any other currency as 28.00 XYZ, and a zero-decimal currency
// (minorunits.ZeroDecimal) in whole units, 1,200 JPY. Called only inside
// opMoney's format functions; never a template func.
func minorText(minor int64, currency string) string {
	switch c := strings.ToLower(currency); c {
	case "usd":
		return moneyText(minor, "$", "", false)
	case "gbp":
		return moneyText(minor, "£", "", false)
	case "eur":
		return moneyText(minor, "€", "", false)
	default:
		return moneyText(minor, "", " "+strings.ToUpper(c), minorunits.ZeroDecimal(c))
	}
}

// moneyText is minor units with two decimals (whole units, none, when
// zeroDecimal), thousands with commas, a U+2212 minus before the symbol.
func moneyText(minor int64, symbol, suffix string, zeroDecimal bool) string {
	sign, u := "", uint64(minor)
	if minor < 0 {
		sign, u = "−", -uint64(minor)
	}
	units, cents := u/100, u%100
	if zeroDecimal {
		units = u
	}
	whole := strconv.FormatUint(units, 10)
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if zeroDecimal {
		return sign + symbol + whole + suffix
	}
	return fmt.Sprintf("%s%s%s.%02d%s", sign, symbol, whole, cents, suffix)
}

// divRound is n / d rounded half away from zero; d > 0.
func divRound(n, d int64) int64 {
	q, r := n/d, n%d
	if r < 0 {
		r = -r
	}
	if 2*r >= d {
		if n < 0 {
			q--
		} else {
			q++
		}
	}
	return q
}

// daysInMonthOf is the length of t's calendar month (UTC).
func daysInMonthOf(t time.Time) int {
	t = t.UTC()
	return time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// settledEUR is a settled amount in euro cents; 0 when its currency has no
// rate (a figure using it declares the currency, and the gate refuses it).
func settledEUR(r eurRates, minor int64, currency string) int64 {
	cents, _ := r.eurCents(minor, strings.ToLower(currency))
	return cents
}

// rowEUR is one payment row in euro cents, each part converted once at r
// from what settled: Revenue is Settled − SettledTax (a fee row has none),
// Tax is SettledTax, Fee is Fee (and a fee row's −Settled). Net is
// Revenue − Fee, in euros. The overview's money table and the payments
// list both convert through paymentRowEUR, so the same payment nets the
// same euros on both pages.
type rowEUR struct{ Revenue, Tax, Fee int64 }

// Net is the row's revenue after fees, before tax, in euro cents.
func (e rowEUR) Net() int64 { return e.Revenue - e.Fee }

// paymentRowEUR is p's rowEUR at r; a part whose currency has no rate is 0
// (a figure using it declares the currency, and the gate refuses it).
func paymentRowEUR(r eurRates, p paymentRow) rowEUR {
	cur := strings.ToLower(p.SettledCurrency)
	e := rowEUR{Tax: settledEUR(r, p.SettledTax, cur)}
	if p.Kind == billing.PaymentFee {
		e.Fee = settledEUR(r, p.Fee-p.Settled, cur)
		return e
	}
	e.Revenue = settledEUR(r, p.Settled-p.SettledTax, cur)
	e.Fee = settledEUR(r, p.Fee, cur)
	return e
}

// moneyMonth is one month of the money record, in euro cents.
type moneyMonth struct {
	Month                                           string // "2006-01"
	Subscriptions, OnceOff, Refunds, Tax, Fees, Net int64  // euro cents
	Currencies                                      []string
	Platform                                        platformCost
}

// moneyByMonth sums rows (Kind "all": fee rows included) into each of
// months, in months' order; a row in no listed month is left out. Sums
// only; whether a sum may be shown is the gate's. Each row counts in euros
// as paymentRowEUR converts it: subscriptions and once-offs add Revenue
// (Settled − SettledTax) to their column, refunds and reversals theirs to
// Refunds (signed, so tax never counts as revenue); every row's Tax goes
// to Tax and its Fee (a fee row's −Settled included) to Fees. Net is
// revenue after refunds and fees, before tax: the sum of the rows' Net.
// Currencies are the settled currencies seen.
func moneyByMonth(rows []paymentRow, months []string, r eurRates, platform map[string]platformCost) []moneyMonth {
	out := make([]moneyMonth, len(months))
	at := map[string]int{}
	seen := make([]map[string]bool, len(months))
	for i, m := range months {
		out[i] = moneyMonth{Month: m, Platform: platform[m]}
		at[m] = i
		seen[i] = map[string]bool{}
	}
	for _, p := range rows {
		i, ok := at[p.At.UTC().Format("2006-01")]
		if !ok {
			continue
		}
		m := &out[i]
		seen[i][strings.ToLower(p.SettledCurrency)] = true
		e := paymentRowEUR(r, p)
		switch p.Kind {
		case billing.PaymentSubscription:
			m.Subscriptions += e.Revenue
		case billing.PaymentOnceOff:
			m.OnceOff += e.Revenue
		case billing.PaymentRefund:
			m.Refunds += e.Revenue
		}
		m.Tax += e.Tax
		m.Fees += e.Fee
	}
	for i := range out {
		m := &out[i]
		m.Net = m.Subscriptions + m.OnceOff + m.Refunds - m.Fees
		if len(seen[i]) > 0 {
			m.Currencies = slices.Sorted(maps.Keys(seen[i]))
		}
	}
	return out
}

// earnedView is the steady view of a month so far: ARR spread over the
// year and counted to today, that month's once-offs and refunds, and the
// platform cost.
type earnedView struct {
	Month                 string
	MRR, OnceOff, Refunds int64
	Platform              platformCost
}

// Profit is MRR + OnceOff + Refunds − the platform cost. Refunds are
// negative, so they come off (spec §4.6 per-account: "less refunds").
func (e earnedView) Profit() int64 { return e.MRR + e.OnceOff + e.Refunds - e.Platform.Cents }

// earnedSoFar is m's earned view on now: MRR = round(ARR ÷ 12 ×
// day-of-month ÷ days-in-month), rounded once.
func earnedSoFar(arr arrTotals, m moneyMonth, now time.Time) earnedView {
	dim := int64(daysInMonthOf(now))
	return earnedView{
		Month:    m.Month,
		MRR:      divRound(arr.EUR*int64(now.UTC().Day()), 12*dim),
		OnceOff:  m.OnceOff,
		Refunds:  m.Refunds,
		Platform: m.Platform,
	}
}

// accountEarnings is what each account earned in month ("2006-01") from
// the stored days: ARR ÷ 12, prorated by calendar day. covered is true only
// when every day of the month has a stored snapshot that is Complete; with
// no carry-forward, one missing or incomplete day leaves the month not
// covered and by nil. When covered, each day an account's row is InARR
// adds AnnualEUR / 12 / days-in-month, summed exactly and rounded once; a
// cancelling account (not InARR) adds nothing. Pure.
func accountEarnings(month string, days []accountDay, snaps []arrSnapshot) (by map[int64]int64, covered bool) {
	start, err := time.Parse("2006-01", month)
	if err != nil {
		return nil, false
	}
	dim := daysInMonthOf(start)
	complete := map[string]bool{}
	for _, s := range snaps {
		if s.Complete {
			complete[s.Day] = true
		}
	}
	for d := 0; d < dim; d++ {
		if !complete[start.AddDate(0, 0, d).Format(snapshotDayFormat)] {
			return nil, false
		}
	}
	sums := map[int64]int64{}
	for _, r := range days {
		if r.InARR && strings.HasPrefix(r.Day, month+"-") {
			sums[r.AccountID] += r.AnnualEUR
		}
	}
	by = map[int64]int64{}
	for id, sum := range sums {
		by[id] = divRound(sum, 12*int64(dim))
	}
	return by, true
}

// accountMoney is one account's raw money parts for a month: the page
// builds the figures from it (accountFigures).
type accountMoney struct {
	Fact      billingFact
	Group     billingGroup
	Recurring int64 // euro cents, accountEarnings
	// OnceOff is that month's once-off less refunds, Settled − SettledTax,
	// in euro cents.
	OnceOff           int64
	OnceOffCurrencies []string // the settled currencies OnceOff converts
	CostUSD           float64  // Economics' estimate
	HasCost           bool     // Economics has a row for the account
	NearUsed          int64
	NearLimit         int64
	NearCap           capID
}

// accountMoneyRows is every fact's money parts, in facts' order: its group,
// what it earned (earned, by account id), its once-off less refunds from
// monthRows (the month's payments, Kind "": no fee rows; unmatched rows
// left out), its Economics cost (costUSD, by sqid) and its nearest cap.
func accountMoneyRows(facts []billingFact, exemptID int64, earned map[int64]int64, monthRows []paymentRow, costUSD map[string]float64, near map[int64]capState, r eurRates) []accountMoney {
	onceOff := map[int64]int64{}
	currencies := map[int64]map[string]bool{}
	for _, p := range monthRows {
		if p.AccountID == 0 || (p.Kind != billing.PaymentOnceOff && p.Kind != billing.PaymentRefund) {
			continue
		}
		cur := strings.ToLower(p.SettledCurrency)
		onceOff[p.AccountID] += paymentRowEUR(r, p).Revenue
		if currencies[p.AccountID] == nil {
			currencies[p.AccountID] = map[string]bool{}
		}
		currencies[p.AccountID][cur] = true
	}
	out := make([]accountMoney, 0, len(facts))
	for _, f := range facts {
		a := accountMoney{
			Fact:      f,
			Group:     billingGroupOf(f, exemptID),
			Recurring: earned[f.AccountID],
			OnceOff:   onceOff[f.AccountID],
		}
		if cs := currencies[f.AccountID]; len(cs) > 0 {
			a.OnceOffCurrencies = slices.Sorted(maps.Keys(cs))
		}
		a.CostUSD, a.HasCost = costUSD[f.Sqid]
		if st, ok := near[f.AccountID]; ok {
			a.NearUsed, a.NearLimit, a.NearCap = st.Used, st.Limit, st.Cap
		}
		out = append(out, a)
	}
	return out
}

// amounts are what a earned (recurring plus once-off) and what it cost
// (Economics' estimate, 0 with no row), in euro cents at r: the sums behind
// accountFigures, and what the accounts list sorts by.
func (a accountMoney) amounts(r eurRates) (earned, cost int64) {
	if a.HasCost {
		cost = settledEUR(r, int64(math.Round(a.CostUSD*100)), "usd")
	}
	return a.Recurring + a.OnceOff, cost
}

// accountFigures are an account's earns, costs and margin for the last
// complete month before in.Now, the figures the overview and the accounts
// page both show. Earns (recurring plus once-off) declares inPayments and
// the once-off currencies' rates; costs (Economics' estimate, in usd)
// declare inEconomics and the usd rate; margin declares both. When the
// stored days do not cover the month (covered false), earns and margin are
// refused with the history reason whatever the gate. r is in.Rates. Names
// are prefix + ".earns", ".costs", ".margin".
func accountFigures(figs *[]opMoneyFigure, a accountMoney, covered bool, in moneyInputs, r eurRates, prefix string) (earns, costs, margin opMoneyFigure) {
	month := lastCompleteMonth(in.Now)
	earnsUse := moneyUse{Inputs: inPayments | ratesUse(a.OnceOffCurrencies...), Currencies: a.OnceOffCurrencies}
	costsUse := moneyUse{Inputs: inEconomics | inRates, Currencies: []string{"usd"}}
	union := slices.Clone(a.OnceOffCurrencies)
	if !slices.Contains(union, "usd") {
		union = append(union, "usd")
	}
	slices.Sort(union)
	marginUse := moneyUse{Inputs: earnsUse.Inputs | costsUse.Inputs, Currencies: union}

	earned, cost := a.amounts(r)
	if covered {
		earns = opMoney(figs, prefix+".earns", in, earnsUse, nil, func() string { return eurText(earned) })
	} else {
		earns = opMoneyHistoryRefused(figs, prefix+".earns", earnsUse, month)
	}
	costs = opMoney(figs, prefix+".costs", in, costsUse, nil, func() string { return eurText(cost) })
	if covered {
		margin = opMoney(figs, prefix+".margin", in, marginUse, nil, func() string { return eurText(earned - cost) })
	} else {
		margin = opMoneyHistoryRefused(figs, prefix+".margin", marginUse, month)
	}
	return earns, costs, margin
}
