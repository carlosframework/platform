package console

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// The billing overview (/fleet/billing, spec §5.2), built by one pure
// function from the inputs handleOpBilling gathers. Every money figure is
// an opMoneyFigure from opMoney, declaring the inputs it uses; the gate
// travels in opBillingInput.Gate. Sections follow the approved mockup:
// tiles, ARR by day, the newest paying accounts, earned this month beside
// the funnel, money by month, recent payments, new paying accounts by
// week, not paying by reason, and free accounts closest to their limits.

// opBillingListMax is how many rows a list on the overview shows; each
// links to its full list.
const opBillingListMax = 5

// opBillingChartDays is how many days the ARR chart reaches back.
const opBillingChartDays = 90

// opBillingWeeks is how many weeks the new paying accounts chart shows.
const opBillingWeeks = 12

// opBillingInput is everything the overview is built from.
type opBillingInput struct {
	Now  time.Time
	Rev  billingRevenue
	Gate moneyInputs // Rev.Inputs plus EconomicsComplete and PlatformOK (by month)
	// Facts and ExemptID are what Rev was totalled from.
	Facts    []billingFact
	ExemptID int64
	Rates    eurRates
	Months   []moneyMonth // 6, newest first, from the Kind "all" read
	// Payments is that read itself: the money table's amounts in their
	// own currencies come from it (opBillingNatives).
	Payments []paymentRow
	// LastMonth is the last complete month ("2006-01"); LastRows its
	// payments (Kind "": no fee rows).
	LastMonth string
	LastRows  []paymentRow
	Snaps     []arrSnapshot // the last 90 days, oldest first
	// FirstDay is the first stored snapshot's day (Store.FirstSnapshotDay),
	// "" with none: where the history starts, whatever window was read.
	FirstDay string
	// Earned and Covered are accountEarnings over LastMonth.
	Earned   map[int64]int64
	Covered  bool
	Recent   []paymentRow // the newest 5 (Kind "")
	CostUSD  map[string]float64
	Platform map[string]platformCost
	Funnel   [3]int // signed up, made an app, active in the last 30 days
	Near     map[int64]capState
}

// opBillingAccountRow is one account in a billing list. Since is the line
// under the name ("paying since" on the overview); PlanNote the seats and
// packs under the plan.
type opBillingAccountRow struct {
	Href, Name, Since, Plan, PlanNote string
	Apps                              int
	Earns, Costs, Margin              opMoneyFigure
	Renews, Joined                    string
	Status                            opPill
}

// opBillingPaymentRow is one payment in a billing list. Href is "" when
// the account cell is not a link (unmatched, or the account deleted).
type opBillingPaymentRow struct {
	Href, When, Account, What string
	Charged, Net, Fee         opMoneyFigure
	Status                    opPill
}

// opBillingReasonRow is one row of not paying, by reason. Shared and idle
// has no Href and no count. Count is gated like the paying tile: the
// groups come from the facts and the payments.
type opBillingReasonRow struct {
	Href, Label string
	Count, Cost opMoneyFigure
	Biggest     string
}

// opBillingARRDay is one day of the ARR chart. A day with no complete
// stored snapshot is not Known: no bar, and not available in the table.
type opBillingARRDay struct {
	Day   time.Time
	H     int
	Known bool
	Value opMoneyFigure
	// RateNote is BDP-4 with the day's own rates day, when its ARR
	// converted another currency.
	RateNote string
}

// opBillingLine is one line of the earned panel; Note sits beside the
// figure (the AWS bill's basis label).
type opBillingLine struct {
	Label string
	Value opMoneyFigure
	Note  string
	Total bool
}

// opBillingFunnelRow is one step of the funnel: a count and its share of
// sign-ups as a meter. Paying is a figure; the reason shows when refused.
type opBillingFunnelRow struct {
	Label  string
	Meter  opMeter
	Shown  bool
	Reason string
}

// opBillingMonthRow is one month of the money table.
type opBillingMonthRow struct {
	Href, Label                                          string
	Subscriptions, OnceOff, Refunds, Tax, Fees, Net, AWS opMoneyFigure
	Cash                                                 opMoneyFigure
}

// opBillingLimitRow is one free account close to a limit.
type opBillingLimitRow struct {
	Href, Name, Limit, Used string
	Cost                    opMoneyFigure
}

// opBillingView is the overview's data. Each list's Whys are the reasons
// its refused figures give, once each, shown under it.
type opBillingView struct {
	Header   opHeader
	TestMode bool
	RateLine string

	Tiles []opStat

	ARR     []opBillingARRDay
	ARRFrom string
	ARRGaps string

	PayingList  opMoneyFigure
	Paying      []opBillingAccountRow
	PayingNote  string
	HistoryNote string
	PayingWhys  []string

	EarnedHeading string
	Earned        []opBillingLine
	EarnedWhys    []string
	Funnel        []opBillingFunnelRow

	Months     []opBillingMonthRow
	MonthNotes []string
	MonthWhys  []string

	Recent     []opBillingPaymentRow
	RecentWhys []string

	WeeksFig opMoneyFigure
	Weeks    []dashBar

	CostHeading string
	Reasons     []opBillingReasonRow
	ReasonWhys  []string

	NearLimits []opBillingLimitRow
	LimitWhys  []string

	// Figures is every figure the builder made, in order.
	Figures []opMoneyFigure
}

// opBillingWords are the overview's fixed words, every one an approved
// row of opbilling_copy.go; the template reads them as .W.
type opBillingWords struct {
	ARRChart, Today, ARRCaption, ARRDay, ARREUR, ARREmpty                   string
	PayingHeading, AllPaying, ColAccount, ColPlan, ColEarns, ColCosts       string
	Estimate, ColMargin, ColRenews, ColStatus, PayingEmpty                  string
	FunnelHeading, EarnedNote                                               string
	MoneyHeading, ColMonth, ColSubscriptions, OnceOff, Refunds, ColTax      string
	ColFees, ColNet, ColAWS, ColCash, MoneyNote                             string
	RecentHeading, AllPayments, ColWhen, ColWhat, ColAmount, PaymentsEmpty  string
	WeeklyHeading, ThisWeek, WeeklyCaption, WeeklyWeek, WeeklyCount         string
	ReasonsHeading, AllAccounts, ColWhy, Accounts, ColCostliest, ReasonNote string
	LimitsHeading, AllFree, ColNearest, ColUsed, LimitsNote, LimitsEmpty    string
	NotAvailable                                                            string
}

var opBillingOverviewWords = opBillingWords{
	ARRChart: billCopyARRChart, Today: billCopyChartToday, ARRCaption: billCopyARRTableCaption,
	ARRDay: billCopyARRTableDay, ARREUR: billCopyARRTableEUR, ARREmpty: billCopyARRChartEmpty,
	PayingHeading: billCopyTilePaying, AllPaying: billCopyAllPaying, ColAccount: billCopyColAccount,
	ColPlan: billCopyColPlan, ColEarns: billCopyColEarns, ColCosts: billCopyColCosts,
	Estimate: billCopyEstimate, ColMargin: billCopyColMargin, ColRenews: billCopyColRenews,
	ColStatus: billCopyColStatus, PayingEmpty: billCopyPayingEmpty,
	FunnelHeading: billCopyFunnelHeading, EarnedNote: billCopyEarnedNote,
	MoneyHeading: billCopyMoneyHeading, ColMonth: billCopyColMonth, ColSubscriptions: billCopyColSubscriptions,
	OnceOff: billCopyOnceOff, Refunds: billCopyRefunds, ColTax: billCopyColTax, ColFees: billCopyColFees,
	ColNet: billCopyColNet, ColAWS: billCopyColAWS, ColCash: billCopyColCash, MoneyNote: billCopyMoneyNote,
	RecentHeading: billCopyRecentHeading, AllPayments: billCopyAllPayments, ColWhen: billCopyColWhen,
	ColWhat: billCopyColWhat, ColAmount: billCopyColAmount, PaymentsEmpty: billCopyPaymentsEmpty,
	WeeklyHeading: billCopyWeeklyHeading, ThisWeek: billCopyChartThisWeek, WeeklyCaption: billCopyWeeklyTableCaption,
	WeeklyWeek: billCopyWeeklyTableWeek, WeeklyCount: billCopyWeeklyTableCount,
	ReasonsHeading: billCopyReasonsHeading, AllAccounts: billCopyAllAccounts, ColWhy: billCopyColWhy,
	Accounts: billCopyAccounts, ColCostliest: billCopyColCostliest, ReasonNote: billCopyReasonsNote,
	LimitsHeading: billCopyLimitsHeading, AllFree: billCopyAllFree, ColNearest: billCopyColNearestLimit,
	ColUsed: billCopyColUsed, LimitsNote: billCopyLimitsNote, LimitsEmpty: billCopyLimitsEmpty,
	NotAvailable: billCopyNotAvailable,
}

// W is the overview's fixed words.
func (*opBillingView) W() opBillingWords { return opBillingOverviewWords }

// opBillingAccountHref is an account's row on the Accounts page.
func opBillingAccountHref(sqid string) string {
	return opAccountHref(sqid)
}

// opBillingDate is a day as the billing lists write it: 7 Nov 2026.
func opBillingDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2 Jan 2006")
}

// opBillingRateDay is a rates day ("2006-01-02") as the rate note writes
// it; anything else as it is.
func opBillingRateDay(day string) string {
	t, err := time.Parse(snapshotDayFormat, day)
	if err != nil {
		return day
	}
	return opBillingDate(t)
}

// opBillingMonthLabel is a month ("2006-01") as the overview names it:
// "October" in now's year, "December 2025" in another.
func opBillingMonthLabel(month string, now time.Time) string {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return month
	}
	if t.Year() == now.UTC().Year() {
		return t.Format("January")
	}
	return t.Format("January 2006")
}

// opBillingPercent is n of total as a percentage with at most one
// decimal: 2.6%, 0%, 100%. No total is 0%.
func opBillingPercent(n, total int) string {
	if total <= 0 {
		return "0%"
	}
	p := math.Round(float64(n)*1000/float64(total)) / 10
	return strconv.FormatFloat(p, 'f', -1, 64) + "%"
}

// opBillingCountDelta is a change in a count over the month, in BDP-20 to
// BDP-22, and its tone (a rise positive, anything else neutral).
func opBillingCountDelta(d int) (string, string) {
	switch {
	case d > 0:
		return fmt.Sprintf(billCopyDeltaUp, opNumber(d)), "positive"
	case d < 0:
		return fmt.Sprintf(billCopyDeltaDown, opNumber(-d)), "neutral"
	}
	return billCopyDeltaNone, "neutral"
}

// opBillingCurrencies is the union of lists, sorted, each once.
func opBillingCurrencies(lists ...[]string) []string {
	seen := map[string]bool{}
	for _, l := range lists {
		for _, c := range l {
			seen[c] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// opBillingUse is base plus the rates for currencies, when any is not eur.
func opBillingUse(base moneyInput, currencies []string, month string) moneyUse {
	return moneyUse{Inputs: base | ratesUse(currencies...), Currencies: currencies, Month: month}
}

// opBillingCostUse is a cost estimated from Economics: inEconomics and the
// usd rate.
var opBillingCostUse = moneyUse{Inputs: inEconomics | inRates, Currencies: []string{"usd"}}

// opBillingPlatformUse is month's platform cost: inPlatform and the usd
// rate.
func opBillingPlatformUse(month string) moneyUse {
	return moneyUse{Inputs: inPlatform | inRates, Currencies: []string{"usd"}, Month: month}
}

// opBillingWhys is the reasons of figs not shown, once each, in order.
func opBillingWhys(figs []opMoneyFigure) []string {
	var out []string
	for _, f := range figs {
		if !f.Shown && f.Reason != "" && !slices.Contains(out, f.Reason) {
			out = append(out, f.Reason)
		}
	}
	return out
}

// usdCents is Economics' usd estimate in euro cents at r; 0 with no usd
// rate (every figure using it declares the usd rate).
func usdCents(r eurRates, usd float64) int64 {
	return settledEUR(r, int64(math.Round(usd*100)), "usd")
}

// nativeAmounts is money in its own currencies: minor units by lower-case
// currency.
type nativeAmounts map[string]int64

// plus is a + b, currency by currency; minus is a − b.
func (a nativeAmounts) plus(b nativeAmounts) nativeAmounts {
	out := nativeAmounts{}
	for c, v := range a {
		out[c] += v
	}
	for c, v := range b {
		out[c] += v
	}
	return out
}

func (a nativeAmounts) minus(b nativeAmounts) nativeAmounts {
	neg := nativeAmounts{}
	for c, v := range b {
		neg[c] = -v
	}
	return a.plus(neg)
}

// nativeText is a converted total's breakdown: each currency with a
// non-zero amount, sorted, written by minor (minorText, passed in so it is
// only ever called from inside an opMoney format function); "" when
// nothing but euros is in it, since nothing was converted.
func nativeText(n nativeAmounts, minor func(int64, string) string) string {
	var parts []string
	converted := false
	for _, c := range slices.Sorted(maps.Keys(n)) {
		if n[c] == 0 {
			continue
		}
		converted = converted || c != "eur"
		parts = append(parts, minor(n[c], c))
	}
	if !converted {
		return ""
	}
	return strings.Join(parts, ", ")
}

// opBillingMoney is a euro total through opMoney with its breakdown in
// native currencies (Native) built in the same format function and set on
// both the returned figure and its copy in *figs.
func opBillingMoney(figs *[]opMoneyFigure, name string, in moneyInputs, u moneyUse, platform map[string]platformCost, cents int64, native nativeAmounts) opMoneyFigure {
	var nat string
	f := opMoney(figs, name, in, u, platform, func() string {
		nat = nativeText(native, minorText)
		return eurText(cents)
	})
	f.Native = nat
	(*figs)[len(*figs)-1].Native = nat
	return f
}

// monthNatives is a month of the money table in settled currencies, by
// column, summed as moneyByMonth sums the euros.
type monthNatives struct {
	Subscriptions, OnceOff, Refunds, Tax, Fees, Net nativeAmounts
}

// opBillingNatives is each of months' columns in settled currencies from
// rows (Kind "all"), by month.
func opBillingNatives(rows []paymentRow, months []string) map[string]monthNatives {
	out := map[string]monthNatives{}
	for _, m := range months {
		out[m] = monthNatives{nativeAmounts{}, nativeAmounts{}, nativeAmounts{}, nativeAmounts{}, nativeAmounts{}, nativeAmounts{}}
	}
	for _, p := range rows {
		m, ok := out[p.At.UTC().Format("2006-01")]
		if !ok {
			continue
		}
		c := strings.ToLower(p.SettledCurrency)
		revenue := p.Settled - p.SettledTax
		switch p.Kind {
		case billing.PaymentSubscription:
			m.Subscriptions[c] += revenue
		case billing.PaymentOnceOff:
			m.OnceOff[c] += revenue
		case billing.PaymentRefund:
			m.Refunds[c] += revenue
		case billing.PaymentFee:
			m.Fees[c] -= p.Settled
		}
		m.Tax[c] += p.SettledTax
		m.Fees[c] += p.Fee
	}
	for _, m := range out {
		for c, v := range m.Subscriptions.plus(m.OnceOff).plus(m.Refunds).minus(m.Fees) {
			m.Net[c] = v
		}
	}
	return out
}

// usdNative is usd cents as native amounts.
func usdNative(cents int64) nativeAmounts { return nativeAmounts{"usd": cents} }

// buildOpBillingView builds the overview from in. Pure: the same input
// gives the same view, and every figure goes through opMoney with in.Gate.
func buildOpBillingView(in opBillingInput) *opBillingView {
	v := &opBillingView{TestMode: in.Rev.TestMode}
	if in.Rates.Day != "" {
		v.RateLine = fmt.Sprintf(billCopyRateNoteLine, opBillingRateDay(in.Rates.Day))
	}
	figs := &v.Figures
	month := in.Now.UTC().Format("2006-01")
	thisMonth := moneyMonth{Month: month, Platform: in.Platform[month]}
	if len(in.Months) > 0 {
		thisMonth = in.Months[0]
	}
	arrCur := slices.Sorted(maps.Keys(in.Rev.ByCurrency))
	arrUse := opBillingUse(inFacts|inPayments|inAmounts, arrCur, "")
	var monthNames []string
	for _, m := range in.Months {
		monthNames = append(monthNames, m.Month)
	}
	natives := opBillingNatives(in.Payments, append(monthNames, month))
	thisNative := natives[thisMonth.Month]

	v.Tiles = opBillingTiles(figs, in, thisMonth, thisNative, arrCur, arrUse)
	opBillingARRChart(v, in)

	rows := accountMoneyRows(in.Facts, in.ExemptID, in.Earned, in.LastRows, in.CostUSD, in.Near, in.Rates)
	opBillingPayingList(v, in, rows)

	start := len(*figs)
	e := earnedSoFar(in.Rev.arrTotals, thisMonth, in.Now)
	mUse := opBillingUse(inPayments, thisMonth.Currencies, "")
	v.EarnedHeading = fmt.Sprintf(billCopyEarnedHeading, opBillingMonthLabel(month, in.Now))
	mrrNative := nativeAmounts{}
	dim := int64(daysInMonthOf(in.Now))
	for c, annual := range in.Rev.ByCurrency {
		mrrNative[c] = divRound(annual*int64(in.Now.UTC().Day()), 12*dim)
	}
	awsNative := usdNative(e.Platform.USD)
	recurring := opBillingMoney(figs, "earned.recurring", in.Gate, arrUse, in.Platform, e.MRR, mrrNative)
	onceOff := opBillingMoney(figs, "earned.onceoff", in.Gate, mUse, in.Platform, e.OnceOff, thisNative.OnceOff)
	refunds := opBillingMoney(figs, "earned.refunds", in.Gate, mUse, in.Platform, e.Refunds, thisNative.Refunds)
	aws := opBillingMoney(figs, "earned.aws", in.Gate, opBillingPlatformUse(month), in.Platform, e.Platform.Cents, awsNative)
	profitUse := opBillingUse(arrUse.Inputs|mUse.Inputs|inPlatform|inRates,
		opBillingCurrencies(arrCur, thisMonth.Currencies, []string{"usd"}), month)
	profit := opBillingMoney(figs, "earned.profit", in.Gate, profitUse, in.Platform, e.Profit(),
		mrrNative.plus(thisNative.OnceOff).plus(thisNative.Refunds).minus(awsNative))
	awsLine := opBillingLine{Label: billCopyEarnedAWS, Value: aws}
	if aws.Shown {
		awsLine.Note = e.Platform.Label
	}
	v.Earned = []opBillingLine{
		{Label: billCopyEarnedRecurring, Value: recurring},
		{Label: billCopyOnceOff, Value: onceOff},
		{Label: billCopyRefunds, Value: refunds},
		awsLine,
		{Label: billCopyEarnedProfit, Value: profit, Total: true},
	}
	v.EarnedWhys = opBillingWhys((*figs)[start:])

	payingFig := opMoney(figs, "funnel.paying", in.Gate, moneyUse{Inputs: inFacts | inPayments}, in.Platform,
		func() string { return opNumber(in.Rev.Paying) })
	signed := in.Funnel[0]
	step := func(label string, n int, f *opMoneyFigure) opBillingFunnelRow {
		r := opBillingFunnelRow{Label: label, Shown: true, Meter: opMeter{Text: opNumber(n)}}
		if signed > 0 {
			r.Meter.Percent = n * 100 / signed
		}
		if f != nil && !f.Shown {
			r = opBillingFunnelRow{Label: label, Meter: opMeter{Text: f.Text}, Reason: f.Reason}
		}
		return r
	}
	v.Funnel = []opBillingFunnelRow{
		step(billCopyFunnelSignedUp, in.Funnel[0], nil),
		step(billCopyFunnelMadeApp, in.Funnel[1], nil),
		step(billCopyFunnelActive, in.Funnel[2], nil),
		step(billCopyFunnelPaying, in.Rev.Paying, &payingFig),
	}

	opBillingMonths(v, in, natives)
	opBillingRecent(v, in)
	opBillingWeekly(v, in)
	opBillingReasons(v, in, rows)
	opBillingNearLimits(v, in, rows)
	return v
}

// opBillingTiles is the band: ARR (with its change this month), MRR,
// received this month, paying accounts (with theirs) and needs attention.
func opBillingTiles(figs *[]opMoneyFigure, in opBillingInput, thisMonth moneyMonth, thisNative monthNatives, arrCur []string, arrUse moneyUse) []opStat {
	rev := in.Rev
	rateNote := fmt.Sprintf(billCopyRateNote, opBillingRateDay(in.Rates.Day))
	withRate := func(note string, currencies []string) string {
		if ratesUse(currencies...) != 0 {
			return note + ", " + rateNote
		}
		return note
	}
	stat := func(label string, f opMoneyFigure, note string) opStat {
		s := opStat{Label: label, Value: f.Text, Note: note}
		if !f.Shown {
			s.Note = f.Reason
		}
		return s
	}

	monthStart := rev.MonthStart
	if monthStart != nil && !monthStart.Complete {
		monthStart = nil
	}
	payingUse := moneyUse{Inputs: inFacts | inPayments}

	var arrNote string
	arr := opMoney(figs, "tile.arr", in.Gate, arrUse, in.Platform, func() string {
		parts := []string{}
		for _, c := range arrCur {
			parts = append(parts, minorText(rev.ByCurrency[c], c))
		}
		if len(parts) == 0 {
			parts = append(parts, eurText(0))
		}
		arrNote = withRate(fmt.Sprintf(billCopyARRNote, strings.Join(parts, ", ")), arrCur)
		return eurText(rev.EUR)
	})
	arrTile := stat(billCopyTileARR, arr, arrNote)
	arrTile.Lead = true
	if monthStart != nil {
		tone := "neutral"
		d := opMoney(figs, "tile.arr.delta", in.Gate, arrUse, in.Platform, func() string {
			switch diff := rev.EUR - monthStart.EUR; {
			case diff > 0:
				tone = "positive"
				return fmt.Sprintf(billCopyDeltaUp, eurText(diff))
			case diff < 0:
				return fmt.Sprintf(billCopyDeltaDown, eurText(-diff))
			}
			return billCopyDeltaNone
		})
		if d.Shown {
			arrTile.Delta, arrTile.Tone = d.Text, tone
		}
	}

	// A converted total's note carries its own amounts and the rate day.
	withNative := func(note string, f opMoneyFigure) string { return opBillingWithNative(note, f, in) }
	mrr := opBillingMRR(figs, in, arrUse)
	received := opBillingMoney(figs, "tile.received", in.Gate, opBillingUse(inPayments, thisMonth.Currencies, ""), in.Platform,
		thisMonth.Net, thisNative.Net)

	var payingNote string
	paying := opMoney(figs, "tile.paying", in.Gate, payingUse, in.Platform, func() string {
		payingNote = fmt.Sprintf(billCopyPayingNote, opNumber(rev.Paying), opNumber(rev.Accounts), opBillingPercent(rev.Paying, rev.Accounts))
		return opNumber(rev.Paying)
	})
	payingTile := stat(billCopyTilePaying, paying, payingNote)
	if monthStart != nil {
		var tone string
		d := opMoney(figs, "tile.paying.delta", in.Gate, payingUse, in.Platform, func() string {
			var text string
			text, tone = opBillingCountDelta(rev.Paying - monthStart.Paying)
			return text
		})
		if d.Shown {
			payingTile.Delta, payingTile.Tone = d.Text, tone
		}
	}

	attention := opMoney(figs, "tile.attention", in.Gate, payingUse, in.Platform,
		func() string { return opNumber(rev.Attention) })
	return []opStat{
		arrTile,
		stat(billCopyTileMRR, mrr, withNative(billCopyMRRNote, mrr)),
		stat(billCopyTileReceived, received, withNative(billCopyReceivedNote, received)),
		payingTile,
		stat(billCopyTileAttention, attention, billCopyAttentionNote),
	}
}

// opBillingWithNative is a tile's note with f's native amounts and the
// rate day after it when f converted anything; the note alone otherwise.
func opBillingWithNative(note string, f opMoneyFigure, in opBillingInput) string {
	if f.Native == "" {
		return note
	}
	return note + " (" + f.Native + "), " + fmt.Sprintf(billCopyRateNote, opBillingRateDay(in.Rates.Day))
}

// opBillingMRR is the MRR figure: a twelfth of ARR, in euros, with its
// own amounts in Native when any converted. The Billing overview's tile
// and the Dashboard's Business row both show it.
func opBillingMRR(figs *[]opMoneyFigure, in opBillingInput, arrUse moneyUse) opMoneyFigure {
	mrrNative := nativeAmounts{}
	for c, annual := range in.Rev.ByCurrency {
		mrrNative[c] = divRound(annual, 12)
	}
	return opBillingMoney(figs, "tile.mrr", in.Gate, arrUse, in.Platform, divRound(in.Rev.EUR, 12), mrrNative)
}

// opBillingARRChart is ARR by day: one slot per day from the first stored
// snapshot (at most opBillingChartDays back) to today. A day's point shows
// only when its stored snapshot is Complete; it declares no live input,
// since the day's own completeness decided it. Any other day has no bar.
func opBillingARRChart(v *opBillingView, in opBillingInput) {
	if len(in.Snaps) == 0 {
		return
	}
	today := opMidnight(in.Now)
	byDay := map[string]arrSnapshot{}
	first := today
	for _, s := range in.Snaps {
		byDay[s.Day] = s
		if d, err := time.Parse(snapshotDayFormat, s.Day); err == nil && d.Before(first) {
			first = d
		}
	}
	if earliest := today.AddDate(0, 0, -(opBillingChartDays - 1)); first.Before(earliest) {
		first = earliest
	}
	var top int64
	gaps := 0
	for d := first; !d.After(today); d = d.AddDate(0, 0, 1) {
		day := d.Format(snapshotDayFormat)
		pt := opBillingARRDay{Day: d, Value: opMoneyFigure{Text: billCopyNotAvailable}}
		if s, ok := byDay[day]; ok && s.Complete {
			pt.Known = true
			pt.Value = opBillingMoney(&v.Figures, "arr."+day, in.Gate, moneyUse{}, in.Platform, s.EUR, nativeAmounts(s.ARR))
			if pt.Value.Native != "" {
				pt.RateNote = fmt.Sprintf(billCopyRateNote, opBillingRateDay(s.RateDay))
			}
			top = max(top, s.EUR)
		} else {
			gaps++
		}
		v.ARR = append(v.ARR, pt)
	}
	for i := range v.ARR {
		pt := &v.ARR[i]
		if !pt.Known || top <= 0 {
			continue
		}
		if eur := byDay[pt.Day.Format(snapshotDayFormat)].EUR; eur > 0 {
			pt.H = max(int(math.Round(20*float64(eur)/float64(top))), 1)
		}
	}
	v.ARRFrom = v.ARR[0].Day.Format("2 Jan")
	switch {
	case gaps == 1:
		v.ARRGaps = billCopyARRGapOne
	case gaps > 1:
		v.ARRGaps = fmt.Sprintf(billCopyARRGapMany, opNumber(gaps))
	}
}

// opBillingPayingList is the newest paying accounts, by first payment,
// with the last complete month's earns, costs and margin. The list itself
// declares the facts and the payments: refused, the reason stands in for
// the rows.
func opBillingPayingList(v *opBillingView, in opBillingInput, rows []accountMoney) {
	start := len(v.Figures)
	v.PayingList = opMoney(&v.Figures, "paying.list", in.Gate, moneyUse{Inputs: inFacts | inPayments}, in.Platform,
		func() string { return "" })
	var paying []accountMoney
	for _, a := range rows {
		if a.Group == groupPaying {
			paying = append(paying, a)
		}
	}
	slices.SortStableFunc(paying, func(a, b accountMoney) int {
		if c := b.Fact.FirstPaid.Compare(a.Fact.FirstPaid); c != 0 {
			return c
		}
		return cmp.Compare(a.Fact.AccountID, b.Fact.AccountID)
	})
	if len(paying) > opBillingListMax {
		paying = paying[:opBillingListMax]
	}
	for _, a := range paying {
		f := a.Fact
		earns, costs, margin := accountFigures(&v.Figures, a, in.Covered, in.Gate, in.Rates, "paying."+f.Sqid)
		row := opBillingAccountRow{
			Href: opBillingAccountHref(f.Sqid), Name: f.Name, Plan: f.PlanName, PlanNote: opBillingPlanNote(f),
			Apps: f.Apps, Earns: earns, Costs: costs, Margin: margin,
			Renews: opBillingDate(f.PeriodEnd), Joined: opBillingDate(f.Created), Status: opBillingAccountStatus(f),
		}
		if !f.FirstPaid.IsZero() {
			row.Since = fmt.Sprintf(billCopyPayingSince, opBillingDate(f.FirstPaid))
		}
		v.Paying = append(v.Paying, row)
	}
	v.PayingNote = fmt.Sprintf(billCopyPayingListNote, opBillingMonthLabel(in.LastMonth, in.Now))
	v.HistoryNote = opBillingHistoryNote(in.FirstDay, in.LastMonth)
	v.PayingWhys = opBillingWhys(v.Figures[start:])
}

// opBillingHistoryNote is BDP-14 while the stored history is shorter than
// month ("2006-01"): no snapshot stored (firstDay ""), or the first stored
// day after the month's first day; "" otherwise. firstDay is
// Store.FirstSnapshotDay, so the note does not depend on the window a page
// read. A day missing inside the history leaves the month uncovered (the
// cells say BDP-13) but does not make the history short. It sits under
// every per-account list.
func opBillingHistoryNote(firstDay, month string) string {
	if firstDay == "" || firstDay > month+"-01" {
		return billCopyHistoryShort
	}
	return ""
}

// opBillingPlanNote is an account's packs: "3 packs"; "" with none.
func opBillingPlanNote(f billingFact) string {
	var parts []string
	packs := 0
	for _, n := range f.Packs {
		packs += max(n, 0)
	}
	if packs > 0 {
		parts = append(parts, fmt.Sprintf(billCopyPacks, opNumber(packs)))
	}
	return strings.Join(parts, ", ")
}

// opBillingAccountStatus is a paying account's status: its renewal failing,
// cancelling at renewal, or paid.
func opBillingAccountStatus(f billingFact) opPill {
	switch {
	case f.RenewalFailing:
		return opPill{Label: billCopyStatusFailing, Tone: "negative"}
	case f.CancelAtPeriodEnd:
		return opPill{Label: billCopyStatusCancels, Tone: "warning"}
	}
	return opPill{Label: billCopyStatusPaid, Tone: "positive"}
}

// opBillingMonths is the money table: each month's revenue columns, tax,
// fees and net (the payments and that month's settled currencies), its
// AWS bill (the platform cost and the usd rate) and cash after costs (all
// of them).
func opBillingMonths(v *opBillingView, in opBillingInput, natives map[string]monthNatives) {
	start := len(v.Figures)
	for i, m := range in.Months {
		use := opBillingUse(inPayments, m.Currencies, "")
		n := natives[m.Month]
		fig := func(col string, cents int64, native nativeAmounts) opMoneyFigure {
			return opBillingMoney(&v.Figures, "month."+m.Month+"."+col, in.Gate, use, in.Platform, cents, native)
		}
		label := opBillingMonthLabel(m.Month, in.Now)
		if i == 0 {
			label = fmt.Sprintf(billCopyMonthSoFar, label)
		}
		row := opBillingMonthRow{
			Href: "/fleet/billing/payments?month=" + m.Month, Label: label,
			Subscriptions: fig("subscriptions", m.Subscriptions, n.Subscriptions),
			OnceOff:       fig("onceoff", m.OnceOff, n.OnceOff),
			Refunds:       fig("refunds", m.Refunds, n.Refunds),
			Tax:           fig("tax", m.Tax, n.Tax),
			Fees:          fig("fees", m.Fees, n.Fees),
			Net:           fig("net", m.Net, n.Net),
		}
		aws := usdNative(m.Platform.USD)
		row.AWS = opBillingMoney(&v.Figures, "month."+m.Month+".aws", in.Gate, opBillingPlatformUse(m.Month), in.Platform,
			m.Platform.Cents, aws)
		cashUse := opBillingUse(inPayments|inPlatform|inRates, opBillingCurrencies(m.Currencies, []string{"usd"}), m.Month)
		row.Cash = opBillingMoney(&v.Figures, "month."+m.Month+".cash", in.Gate, cashUse, in.Platform,
			m.Net-m.Platform.Cents, n.Net.minus(aws))
		if row.AWS.Shown && m.Platform.Label != "" && !slices.Contains(v.MonthNotes, m.Platform.Label) {
			v.MonthNotes = append(v.MonthNotes, m.Platform.Label)
		}
		v.Months = append(v.Months, row)
	}
	v.MonthWhys = opBillingWhys(v.Figures[start:])
}

// opBillingRecent is the newest payments: when, the account, what it was
// and the amount as charged (the payments only: no conversion).
func opBillingRecent(v *opBillingView, in opBillingInput) {
	start := len(v.Figures)
	facts := map[int64]billingFact{}
	for _, f := range in.Facts {
		facts[f.AccountID] = f
	}
	for i, p := range in.Recent {
		if i == opBillingListMax {
			break
		}
		row := opBillingPaymentRowOf(p, facts)
		row.Charged = opMoney(&v.Figures, fmt.Sprintf("recent.%d.charged", i+1), in.Gate, moneyUse{Inputs: inPayments}, in.Platform,
			func() string { return minorText(p.Amount, p.Currency) })
		v.Recent = append(v.Recent, row)
	}
	v.RecentWhys = opBillingWhys(v.Figures[start:])
}

// opBillingPaymentRowOf is a payment's words: when, its account (a link to
// a live account; Unmatched or Deleted account, not links, otherwise),
// what it was and its status. The money cells are the caller's.
func opBillingPaymentRowOf(p paymentRow, facts map[int64]billingFact) opBillingPaymentRow {
	row := opBillingPaymentRow{When: opBillingDate(p.At), What: opBillingPaymentWhat(p, facts[p.AccountID])}
	f, live := facts[p.AccountID]
	switch {
	case p.AccountID == 0:
		row.Account = billCopyStatusUnmatched
	case !live:
		row.Account = billCopyDeletedAccount
	default:
		row.Account, row.Href = f.Name, opBillingAccountHref(f.Sqid)
	}
	row.Status = opPill{Label: billCopyStatusPaid, Tone: "positive"}
	if p.Kind == billing.PaymentRefund && p.Settled < 0 {
		row.Status = opPill{Label: billCopyStatusRefunded, Tone: "neutral"}
	}
	return row
}

// opBillingPaymentWhat is what a payment was: a refund, a reversed refund,
// a returned payment, a domain and its name, a subscription's plan and
// reason (Personal, first year), or a once-off.
func opBillingPaymentWhat(p paymentRow, f billingFact) string {
	switch {
	case p.Reason == billing.ReasonReversed:
		return billCopyWhatReversed
	case p.Reason == billing.ReasonPaymentFailed:
		return billCopyWhatReturned
	case p.Kind == billing.PaymentRefund:
		return billCopyWhatRefund
	case p.Reason == billing.ReasonDomain:
		if p.Detail == "" {
			return billCopyWhatDomain
		}
		return billCopyWhatDomain + ", " + p.Detail
	case p.Kind == billing.PaymentSubscription:
		word := map[string]string{billing.ReasonFirst: billCopyWhatFirst, billing.ReasonRenewal: billCopyWhatRenewal,
			billing.ReasonChange: billCopyWhatChange}[p.Reason]
		plan := f.PlanName
		switch {
		case plan == "":
			return word
		case word == "":
			return plan
		}
		return plan + ", " + word
	}
	return billCopyWhatOnceOff
}

// opBillingWeekly is new paying accounts by week: twelve weeks, the last
// ending today, each counting the accounts whose first subscription
// payment fell in it. The chart declares the facts and the payments.
func opBillingWeekly(v *opBillingView, in opBillingInput) {
	v.WeeksFig = opMoney(&v.Figures, "weeks", in.Gate, moneyUse{Inputs: inFacts | inPayments}, in.Platform,
		func() string { return "" })
	tomorrow := opMidnight(in.Now).AddDate(0, 0, 1)
	first := tomorrow.AddDate(0, 0, -7*opBillingWeeks)
	days := make([]DayCount, opBillingWeeks)
	for i := range days {
		days[i].Day = first.AddDate(0, 0, 7*i)
	}
	for _, f := range in.Facts {
		if !f.Paid || f.AccountID == in.ExemptID || f.FirstPaid.Before(first) || !f.FirstPaid.Before(tomorrow) {
			continue
		}
		days[int(f.FirstPaid.Sub(first)/(7*24*time.Hour))].N++
	}
	v.Weeks = dashBars(days)
}

// opBillingReasonGroups are the not-paying groups, in the table's order,
// with their labels.
var opBillingReasonGroups = []struct {
	Group billingGroup
	Label string
}{
	{groupFree, billCopyReasonFree},
	{groupSponsored, billCopyReasonSponsored},
	{groupHouse, billCopyReasonHouse},
	{groupOurs, billCopyReasonOurs},
}

// opBillingReasons is not paying, by reason: each group's count (the facts
// and the payments, as the accounts page's tab counts), what it cost to run
// last month (Economics' estimate) and its costliest account, then Shared
// and idle, the platform cost less every account's estimate.
func opBillingReasons(v *opBillingView, in opBillingInput, rows []accountMoney) {
	start := len(v.Figures)
	v.CostHeading = fmt.Sprintf(billCopyColCostToRun, opBillingMonthLabel(in.LastMonth, in.Now))
	for _, g := range opBillingReasonGroups {
		row := opBillingReasonRow{Href: "/fleet/billing/accounts?tab=" + string(g.Group), Label: g.Label}
		var cents, usd, top int64
		var biggest string
		count := 0
		for _, a := range rows {
			if a.Group != g.Group {
				continue
			}
			count++
			if !a.HasCost {
				continue
			}
			c := usdCents(in.Rates, a.CostUSD)
			cents += c
			usd += int64(math.Round(a.CostUSD * 100))
			if c > top {
				top, biggest = c, a.Fact.Name
			}
		}
		row.Count = opMoney(&v.Figures, "reason."+string(g.Group)+".count", in.Gate, moneyUse{Inputs: inFacts | inPayments}, in.Platform,
			func() string { return opNumber(count) })
		row.Cost = opBillingMoney(&v.Figures, "reason."+string(g.Group)+".cost", in.Gate, opBillingCostUse, in.Platform,
			cents, usdNative(usd))
		if row.Cost.Shown {
			row.Biggest = biggest
		}
		v.Reasons = append(v.Reasons, row)
	}
	var all, allUSD int64
	for _, sqid := range slices.Sorted(maps.Keys(in.CostUSD)) {
		all += usdCents(in.Rates, in.CostUSD[sqid])
		allUSD += int64(math.Round(in.CostUSD[sqid] * 100))
	}
	platform := in.Platform[in.LastMonth]
	sharedUse := moneyUse{Inputs: inEconomics | inPlatform | inRates, Currencies: []string{"usd"}, Month: in.LastMonth}
	v.Reasons = append(v.Reasons, opBillingReasonRow{Label: billCopyReasonShared,
		Cost: opBillingMoney(&v.Figures, "reason.shared.cost", in.Gate, sharedUse, in.Platform,
			platform.Cents-all, usdNative(platform.USD-allUSD))})
	v.ReasonWhys = opBillingWhys(v.Figures[start:])
}

// opBillingNearLimits is the free accounts closest to a limit: highest
// used / limit first, ties by account, with the cap, its use and the
// account's cost to run last month.
func opBillingNearLimits(v *opBillingView, in opBillingInput, rows []accountMoney) {
	start := len(v.Figures)
	var near []accountMoney
	for _, a := range rows {
		if a.Group == groupFree && a.NearLimit > 0 {
			near = append(near, a)
		}
	}
	ratio := func(a accountMoney) float64 { return float64(a.NearUsed) / float64(a.NearLimit) }
	slices.SortStableFunc(near, func(a, b accountMoney) int {
		if c := cmp.Compare(ratio(b), ratio(a)); c != 0 {
			return c
		}
		return cmp.Compare(a.Fact.AccountID, b.Fact.AccountID)
	})
	if len(near) > opBillingListMax {
		near = near[:opBillingListMax]
	}
	for _, a := range near {
		cents := int64(0)
		if a.HasCost {
			cents = usdCents(in.Rates, a.CostUSD)
		}
		v.NearLimits = append(v.NearLimits, opBillingLimitRow{
			Href: opBillingAccountHref(a.Fact.Sqid), Name: a.Fact.Name,
			Limit: billingCopy[usageCapLabels[a.NearCap]],
			Used:  fmt.Sprintf(billCopyUsedOf, capAmount(a.NearCap, a.NearUsed), capAmount(a.NearCap, a.NearLimit)),
			Cost: opMoney(&v.Figures, "limits."+a.Fact.Sqid+".cost", in.Gate, opBillingCostUse, in.Platform,
				func() string { return eurText(cents) }),
		})
	}
	v.LimitWhys = opBillingWhys(v.Figures[start:])
}
