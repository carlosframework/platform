package console

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// The operator Billing pages (billing dashboard plan 2, spec 2026-11-09
// §4.1): the overview at /fleet/billing, the accounts list at
// /fleet/billing/accounts and the payments list at /fleet/billing/payments.
// They exist only on a console with billing on. The routes are registered
// on every console, without a method prefix, so the claim census sees them
// and a POST cannot draw a 405; billingPageGate answers everything else
// exactly as a missing route does, operators included. Every word comes
// from opbilling_copy.go.

// opBillingAccountsView is the accounts list's data: one group's accounts
// (Tabs, each group with its count), sorted (Sort), 50 to a page, with the
// last complete month's earns, costs and margin. Fallback says the list
// sorts by joined because the chosen sort's column is not available; Empty
// stands in for a group with no accounts; Whys are the reasons the page's
// refused figures give, once each. PageLine, Prev and Next are the pager,
// "" on a single page; Prev and Next are "" at either end.
type opBillingAccountsView struct {
	Header    opHeader
	TestMode  bool
	RateNote  string // BDP-5, when there are rates
	MonthName string // the last complete month, as the overview names it
	MonthNote string // BDP-117
	CostsNote string // costs.note.s3: costs leave out storage requests
	// HistoryNote is BDP-14 while the stored history is shorter than the
	// month (opBillingHistoryNote); the handler sets it from the first
	// stored snapshot day.
	HistoryNote string
	Tabs        opTabs
	Sort        opTabs
	Fallback    string
	Rows        []opBillingAccountRow
	Empty       string
	Whys        []string
	PageLine    string
	Prev        string
	Next        string
	// Figures is every figure the builder made, in order: the five
	// counts, then the page's rows'.
	Figures []opMoneyFigure
}

// opBillingAccountsWords are the accounts list's fixed words, every one an
// approved row of opbilling_copy.go; the template reads them as .W.
type opBillingAccountsWords struct {
	ColAccount, ColPlan, ColApps, ColEarns, ColCosts, Estimate, ColMargin, ColJoined string
	SortBy, Prev, Next                                                               string
}

var opBillingAccountsFixed = opBillingAccountsWords{
	ColAccount: billCopyColAccount, ColPlan: billCopyColPlan, ColApps: billCopyColApps, ColEarns: billCopyColEarns,
	ColCosts: billCopyColCosts, Estimate: billCopyEstimate, ColMargin: billCopyColMargin, ColJoined: billCopyColJoined,
	SortBy: billCopySortBy, Prev: billCopyPagerPrev, Next: billCopyPagerNext,
}

// W is the accounts list's fixed words.
func (*opBillingAccountsView) W() opBillingAccountsWords { return opBillingAccountsFixed }

// opBillingAccountsPath is the accounts list's route.
const opBillingAccountsPath = "/fleet/billing/accounts"

// opBillingAccountsPerPage is how many accounts a page of the list shows.
const opBillingAccountsPerPage = 50

// opBillingSortDefault is the accounts list's sort without a known one.
const opBillingSortDefault = "costs"

// opBillingAccountSorts are the accounts list's sorts: the query value,
// its label, and the money column it sorts by ("" for one that is never
// refused).
var opBillingAccountSorts = []struct{ Key, Label, Column string }{
	{"earns", billCopySortEarnings, "earns"},
	{"costs", billCopySortCosts, "costs"},
	{"margin", billCopySortMargin, "margin"},
	{"joined", billCopySortNewest, ""},
	{"limit", billCopySortLimit, ""},
}

// opBillingTabLabels is each group's tab label and its empty line.
var opBillingTabLabels = map[billingGroup][2]string{
	groupPaying:    {billCopyFunnelPaying, billCopyPayingEmpty},
	groupFree:      {billCopyTabFree, billCopyFreeEmpty},
	groupSponsored: {billCopyTabSponsored, billCopySponsoredEmpty},
	groupHouse:     {billCopyTabHouse, billCopyHouseEmpty},
	groupOurs:      {billCopyTabOurs, billCopyOursEmpty},
}

// opBillingAccountsHref is the list at tab and sort, on page n (page 1
// carries no page parameter), with q's other parameters kept.
func opBillingAccountsHref(q url.Values, tab billingGroup, sort string, n int) string {
	v := url.Values{}
	for k, vs := range q {
		v[k] = slices.Clone(vs)
	}
	v.Set("tab", string(tab))
	v.Set("sort", sort)
	return opPageHref(opBillingAccountsPath, v, n)
}

// buildOpBillingAccounts is the accounts list: group's rows sorted by sort,
// page page (1-based, clamped), through the gate in, with r the rates
// (in.Rates). An unknown group or sort falls back to paying and costs.
// Each tab's count declares the facts and the payments (the paying group
// depends on both). Earns, costs and margin are accountFigures for the
// last complete month; when the chosen sort's column is refused for any
// row of the group (the gate, or the month not covered), the list sorts by
// joined and Fallback says so with the first such row's reason. Sorts are
// descending, joined newest first, limit highest used / limit first with
// accounts that have no cap row last; ties by account id. Pure.
func buildOpBillingAccounts(rows []accountMoney, covered bool, in moneyInputs, r eurRates, group billingGroup, sort string, page int, q url.Values) opBillingAccountsView {
	if _, ok := opBillingTabLabels[group]; !ok {
		group = groupPaying
	}
	column, known := "", false
	for _, s := range opBillingAccountSorts {
		if s.Key == sort {
			column, known = s.Column, true
		}
	}
	if !known {
		return buildOpBillingAccounts(rows, covered, in, r, group, opBillingSortDefault, page, q)
	}
	month := lastCompleteMonth(in.Now)
	v := opBillingAccountsView{
		MonthName: opBillingMonthLabel(month, in.Now),
		Empty:     opBillingTabLabels[group][1],
	}
	v.MonthNote = fmt.Sprintf(billCopyAccountsMonthNote, v.MonthName)
	v.CostsNote = costsNoteS3
	if r.Day != "" {
		v.RateNote = fmt.Sprintf(billCopyRateNoteLine, opBillingRateDay(r.Day))
	}

	counts := map[billingGroup]int{}
	var list []accountMoney
	for _, a := range rows {
		counts[a.Group]++
		if a.Group == group {
			list = append(list, a)
		}
	}
	v.Tabs.Label = billCopyTabsLabel
	for _, g := range billingGroupOrder {
		n := counts[g]
		count := opMoney(&v.Figures, "tab."+string(g)+".count", in, moneyUse{Inputs: inFacts | inPayments}, nil,
			func() string { return opNumber(n) })
		label := opBillingTabLabels[g][0]
		if count.Shown {
			label += " " + count.Text
		}
		v.Tabs.Items = append(v.Tabs.Items, opTab{Label: label, Href: opBillingAccountsHref(q, g, sort, 1), Current: g == group})
	}
	v.Sort.Label = billCopySortBy
	for _, s := range opBillingAccountSorts {
		v.Sort.Items = append(v.Sort.Items, opTab{Label: s.Label, Href: opBillingAccountsHref(q, group, s.Key, 1), Current: s.Key == sort})
	}

	// The chosen column refused for any row: sort by joined, saying why.
	// The links keep the chosen sort.
	by := sort
	if column != "" {
		for _, a := range list {
			var scratch []opMoneyFigure
			earns, costs, margin := accountFigures(&scratch, a, covered, in, r, "")
			f := map[string]opMoneyFigure{"earns": earns, "costs": costs, "margin": margin}[column]
			if !f.Shown {
				v.Fallback = fmt.Sprintf(billCopySortFallback, f.Reason)
				by = "joined"
				break
			}
		}
	}
	opBillingSortAccounts(list, by, r)

	pages := max((len(list)+opBillingAccountsPerPage-1)/opBillingAccountsPerPage, 1)
	page = min(max(page, 1), pages)
	if pages > 1 {
		v.PageLine = fmt.Sprintf(billCopyPagerPage, opNumber(page), opNumber(pages))
		if page > 1 {
			v.Prev = opBillingAccountsHref(q, group, sort, page-1)
		}
		if page < pages {
			v.Next = opBillingAccountsHref(q, group, sort, page+1)
		}
	}
	lo := (page - 1) * opBillingAccountsPerPage
	hi := min(lo+opBillingAccountsPerPage, len(list))
	for _, a := range list[lo:hi] {
		f := a.Fact
		earns, costs, margin := accountFigures(&v.Figures, a, covered, in, r, "accounts."+f.Sqid)
		v.Rows = append(v.Rows, opBillingAccountRow{
			Href: opBillingAccountHref(f.Sqid), Name: f.Name, Plan: f.PlanName, PlanNote: opBillingPlanNote(f),
			Apps: f.Apps, Earns: earns, Costs: costs, Margin: margin, Joined: opBillingDate(f.Created),
		})
	}
	v.Whys = opBillingWhys(v.Figures)
	return v
}

// opBillingSortAccounts sorts list in place by sort: earns, costs or
// margin highest first (euro cents at r); joined newest first; limit the
// highest used / limit first, accounts with no cap row last. Ties by
// account id.
func opBillingSortAccounts(list []accountMoney, sort string, r eurRates) {
	key := func(a accountMoney) int64 {
		earned, cost := a.amounts(r)
		switch sort {
		case "earns":
			return earned
		case "costs":
			return cost
		case "margin":
			return earned - cost
		}
		return a.Fact.Created.UnixNano()
	}
	ratio := func(a accountMoney) float64 {
		if a.NearLimit <= 0 {
			return -1
		}
		return float64(a.NearUsed) / float64(a.NearLimit)
	}
	slices.SortStableFunc(list, func(a, b accountMoney) int {
		var c int
		if sort == "limit" {
			c = cmp.Compare(ratio(b), ratio(a))
		} else {
			c = cmp.Compare(key(b), key(a))
		}
		if c != 0 {
			return c
		}
		return cmp.Compare(a.Fact.AccountID, b.Fact.AccountID)
	})
}

// opBillingPaymentsView is the payments list's data: one page of the
// payments a month and a kind select (Month and Kind, "" for all; Months
// and Kinds the filters), newest first, 50 to a page, Total in all.
// RateNote is BDP-5 when a row on the page settled in a currency other
// than euros; Empty stands in for no rows; Whys are the reasons the
// page's refused figures give, once each. PageLine, Prev and Next are the
// pager, "" on a single page; Prev and Next are "" at either end.
type opBillingPaymentsView struct {
	Header      opHeader
	TestMode    bool
	Month, Kind string
	Months      opDropdown
	Kinds       opTabs
	Rows        []opBillingPaymentRow
	Total       int
	RateNote    string
	Empty       string
	Whys        []string
	PageLine    string
	Prev, Next  string
	// Figures is every figure the builder made, in row order: each row's
	// charged, net and fee.
	Figures []opMoneyFigure
}

// opBillingPaymentsWords are the payments list's fixed words, every one an
// approved row of opbilling_copy.go; the template reads them as .W.
type opBillingPaymentsWords struct {
	ColWhen, ColAccount, ColWhat, ColCharged, ColNet, ColFee, ColStatus string
	Month, Kind, Prev, Next                                             string
}

var opBillingPaymentsFixed = opBillingPaymentsWords{
	ColWhen: billCopyColWhen, ColAccount: billCopyColAccount, ColWhat: billCopyColWhat, ColCharged: billCopyColCharged,
	ColNet: billCopyColNetEUR, ColFee: billCopyColFee, ColStatus: billCopyColStatus,
	Month: billCopyColMonth, Kind: billCopyKindLabel, Prev: billCopyPagerPrev, Next: billCopyPagerNext,
}

// W is the payments list's fixed words.
func (*opBillingPaymentsView) W() opBillingPaymentsWords { return opBillingPaymentsFixed }

// opBillingPaymentsPath is the payments list's route.
const opBillingPaymentsPath = "/fleet/billing/payments"

// opBillingPaymentsPerPage is how many payments a page of the list shows.
const opBillingPaymentsPerPage = 50

// opBillingPaymentsMonths is how many months the month filter offers, this
// one first.
const opBillingPaymentsMonths = 12

// opBillingPaymentKinds are the kind filter's choices: the query value
// (Store.Payments' kind) and its label. "" is every kind but fees.
var opBillingPaymentKinds = []struct{ Key, Label string }{
	{"", billCopyAllKinds},
	{string(billing.PaymentSubscription), billCopyColSubscriptions},
	{string(billing.PaymentOnceOff), billCopyOnceOff},
	{string(billing.PaymentRefund), billCopyRefunds},
	{"unmatched", billCopyStatusUnmatched},
}

// opBillingPaymentsFilter is the month ("2006-01") and kind the list
// shows: a malformed month or an unknown kind reads as all ("").
func opBillingPaymentsFilter(month, kind string) (string, string) {
	if t, err := time.Parse("2006-01", month); err != nil || t.Format("2006-01") != month {
		month = ""
	}
	known := false
	for _, k := range opBillingPaymentKinds {
		known = known || k.Key == kind
	}
	if !known {
		kind = ""
	}
	return month, kind
}

// opBillingPaymentsPage is page (1-based) clamped to the pages total rows
// fill, at least one.
func opBillingPaymentsPage(page, total int) int {
	pages := max((total+opBillingPaymentsPerPage-1)/opBillingPaymentsPerPage, 1)
	return min(max(page, 1), pages)
}

// opBillingPaymentsHref is the list at month and kind ("" leaves either
// out), on page n (page 1 carries no page parameter), with q's other
// parameters kept.
func opBillingPaymentsHref(q url.Values, month, kind string, n int) string {
	v := url.Values{}
	for k, vs := range q {
		v[k] = slices.Clone(vs)
	}
	for k, val := range map[string]string{"month": month, "kind": kind} {
		if val == "" {
			v.Del(k)
		} else {
			v.Set(k, val)
		}
	}
	return opPageHref(opBillingPaymentsPath, v, n)
}

// buildOpBillingPayments is the payments list: rows, page page (1-based,
// clamped) of total payments matching month and kind (read by Store.Payments
// with that kind, "" for every kind but fees), with facts naming their
// accounts, through the gate in, with r the rates (in.Rates). A malformed
// month or an unknown kind is all. Each row's words are the overview's
// (opBillingPaymentRowOf); charged is what the customer was charged, in
// its own currency, and declares the payments only; net (Settled −
// SettledTax − Fee, refunds and reversals alike) and fee are in euros as
// paymentRowEUR converts them (as the overview's money table does), and
// declare the payments and, for a currency other than euros, its rate.
// The month filter offers this month and the eleven before it, and the
// chosen month when older. Pure.
func buildOpBillingPayments(rows []paymentRow, facts []billingFact, total int, in moneyInputs, r eurRates, month, kind string, page int, q url.Values) opBillingPaymentsView {
	month, kind = opBillingPaymentsFilter(month, kind)
	v := opBillingPaymentsView{Month: month, Kind: kind, Total: total, Empty: billCopyPaymentsEmpty}
	if month != "" || kind != "" {
		v.Empty = billCopyPaymentsNoMatch
	}

	v.Kinds.Label = billCopyKindLabel
	for _, k := range opBillingPaymentKinds {
		v.Kinds.Items = append(v.Kinds.Items, opTab{Label: k.Label, Href: opBillingPaymentsHref(q, month, k.Key, 1), Current: k.Key == kind})
	}
	v.Months.Label = billCopyAllMonths
	v.Months.Items = []opTab{{Label: billCopyAllMonths, Href: opBillingPaymentsHref(q, "", kind, 1), Current: month == ""}}
	utc := in.Now.UTC()
	first := time.Date(utc.Year(), utc.Month(), 1, 0, 0, 0, 0, time.UTC)
	var months []string
	for i := range opBillingPaymentsMonths {
		months = append(months, first.AddDate(0, -i, 0).Format("2006-01"))
	}
	if month != "" && !slices.Contains(months, month) {
		months = append(months, month)
		slices.SortFunc(months, func(a, b string) int { return cmp.Compare(b, a) })
	}
	for _, m := range months {
		if m == month {
			v.Months.Label = billingMonthName(m)
		}
		v.Months.Items = append(v.Months.Items, opTab{Label: billingMonthName(m), Href: opBillingPaymentsHref(q, m, kind, 1), Current: m == month})
	}

	pages := max((total+opBillingPaymentsPerPage-1)/opBillingPaymentsPerPage, 1)
	page = opBillingPaymentsPage(page, total)
	if pages > 1 {
		v.PageLine = fmt.Sprintf(billCopyPagerPage, opNumber(page), opNumber(pages))
		if page > 1 {
			v.Prev = opBillingPaymentsHref(q, month, kind, page-1)
		}
		if page < pages {
			v.Next = opBillingPaymentsHref(q, month, kind, page+1)
		}
	}

	byID := map[int64]billingFact{}
	for _, f := range facts {
		byID[f.AccountID] = f
	}
	converted := false
	for i, p := range rows {
		cur := strings.ToLower(p.SettledCurrency)
		euros := opBillingUse(inPayments, []string{cur}, "")
		name := fmt.Sprintf("payments.%d", i+1)
		row := opBillingPaymentRowOf(p, byID)
		row.Charged = opMoney(&v.Figures, name+".charged", in, moneyUse{Inputs: inPayments}, nil,
			func() string { return minorText(p.Amount, p.Currency) })
		e := paymentRowEUR(r, p)
		row.Net = opBillingPaymentEUR(&v.Figures, name+".net", in, euros, e.Net(), p.Settled-p.SettledTax-p.Fee, cur)
		row.Fee = opBillingPaymentEUR(&v.Figures, name+".fee", in, euros, e.Fee, p.Fee, cur)
		converted = converted || cur != "eur"
		v.Rows = append(v.Rows, row)
	}
	if converted && r.Day != "" {
		v.RateNote = fmt.Sprintf(billCopyRateNoteLine, opBillingRateDay(r.Day))
	}
	v.Whys = opBillingWhys(v.Figures)
	return v
}

// opBillingPaymentEUR is one payment's settled amount through opMoney:
// cents as paymentRowEUR converted it, minor the same amount as it settled
// (minor units of currency, lower case). A currency other than eur carries
// minor in Native, built in the same format function and set on both the
// returned figure and its copy in *figs; an eur amount converted nothing
// and has none.
func opBillingPaymentEUR(figs *[]opMoneyFigure, name string, in moneyInputs, u moneyUse, cents, minor int64, currency string) opMoneyFigure {
	var nat string
	f := opMoney(figs, name, in, u, nil, func() string {
		if currency != "eur" {
			nat = minorText(minor, currency)
		}
		return eurText(cents)
	})
	f.Native = nat
	(*figs)[len(*figs)-1].Native = nat
	return f
}

// billingPageGate admits an operator's GET on a console with billing on.
// The order is operatorOnly first, then the method and the billing switch,
// each a plain http.NotFound, so nobody can tell a billing page from a
// missing route without being an operator on a billing console. ok=false
// means the response is written.
func (s *Server) billingPageGate(w http.ResponseWriter, r *http.Request) (addr, raw string, ok bool) {
	addr, raw, ok = s.operatorOnly(w, r)
	if !ok {
		return "", "", false
	}
	if r.Method != http.MethodGet || s.billing == nil {
		http.NotFound(w, r)
		return "", "", false
	}
	return addr, raw, true
}

// billingTestMode reports whether the console runs on Stripe's test mode.
// Only called past billingPageGate, so billing is on.
func (s *Server) billingTestMode() bool { return !s.billing.cfg.LiveMode }

// billingPage is the page a billing page renders with: under the Billing
// rail item, titled title.
//
// sync is the billing sync as the handler saw it BEFORE reading any of the
// page's inputs, so the sync line (and its generation, which the page's
// script compares) never claims a sync whose results the page missed.
func (s *Server) billingPage(addr, raw, title string, sync billingSyncNow) page {
	p := s.opPage(addr, raw, "billing")
	p.Title = title
	view := billingSyncViewOf(sync, time.Now())
	p.BillingSync = &view
	return p
}

// handleOpBilling is the overview.
func (s *Server) handleOpBilling(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.billingPageGate(w, r)
	if !ok {
		return
	}
	sync := s.billingSync.now() // before any input: see billingPage
	in, err := s.opBillingInputs(r.Context(), s.now())
	if err != nil {
		log.Printf("console: billing overview: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	p := s.billingPage(addr, raw, billCopyRail, sync)
	v := buildOpBillingView(in)
	v.Header = opHeader{Title: billCopyRail, Sub: fmt.Sprintf(billCopyOverviewSub, s.brandName())}
	v.TestMode = s.billingTestMode()
	p.OpBilling = v
	s.render(w, http.StatusOK, "ops_billing", p)
}

// opBillingInputs gathers the overview's inputs at now: what every
// per-account figure needs (opBillingAccountInputs, with 90 days of
// snapshots for the ARR chart), each month's platform cost, six months of
// payments with fee rows (the money table and this month), the newest
// payments and the funnel. The gate is Rev.Inputs with the cost inputs
// filled in. The cost inputs are the last billing sync's; nothing here
// reads the bucket.
func (s *Server) opBillingInputs(ctx context.Context, now time.Time) (opBillingInput, error) {
	today := opMidnight(now)
	in, err := s.opBillingAccountInputs(ctx, now, today.AddDate(0, 0, -(opBillingChartDays-1)))
	if err != nil {
		return opBillingInput{}, err
	}
	monthStart := today.AddDate(0, 0, 1-today.Day())
	months := billingCostMonthsAt(now)
	costs := s.billingSync.storedCosts()
	in.Gate.PlatformOK = map[string]bool{}
	in.Platform = map[string]platformCost{}
	for _, m := range months {
		pc := s.platformCostEUR(costs, m, in.Rates)
		in.Platform[m], in.Gate.PlatformOK[m] = pc, pc.OK
	}
	all, _, err := s.store.Payments(paymentFilter{From: monthStart.AddDate(0, -5, 0), To: now, Kind: "all"})
	if err != nil {
		return opBillingInput{}, err
	}
	in.Payments = all
	in.Months = moneyByMonth(all, months, in.Rates, in.Platform)
	if in.Recent, _, err = s.store.Payments(paymentFilter{Limit: opBillingListMax}); err != nil {
		return opBillingInput{}, err
	}
	signed, withApp, active, err := s.store.BillingFunnel(now)
	if err != nil {
		return opBillingInput{}, err
	}
	in.Funnel = [3]int{signed, withApp, active}
	return in, nil
}

// opBillingAccountInputs gathers, at now, what every per-account figure
// for the last complete month is built from (the overview's paying, reasons
// and limits lists and the accounts page): the revenue and facts, the
// stored snapshots from snapsFrom to today, that month's payments (Kind
// "": no fee rows, for once-offs) and account rows (Earned and Covered
// through accountEarnings, which needs the month's snapshots: snapsFrom is
// at or before its first day), its Economics view as the last billing sync
// gathered it (econComplete decides whether costs show, and only a view of
// in.LastMonth can; before the first sync it refuses) and the nearest caps. The gate is Rev.Inputs with
// EconomicsComplete.
func (s *Server) opBillingAccountInputs(ctx context.Context, now, snapsFrom time.Time) (opBillingInput, error) {
	rev, facts, err := s.billingRevenueNow(now)
	if err != nil {
		return opBillingInput{}, err
	}
	in := opBillingInput{Now: now, Rev: rev, Facts: facts, ExemptID: s.store.planExemptID, Rates: rev.Inputs.Rates, Gate: rev.Inputs}
	today := opMidnight(now)
	monthStart := today.AddDate(0, 0, 1-today.Day())
	lastStart := monthStart.AddDate(0, -1, 0)
	in.LastMonth = lastStart.Format("2006-01")
	if in.LastRows, _, err = s.store.Payments(paymentFilter{From: lastStart, To: monthStart}); err != nil {
		return opBillingInput{}, err
	}
	if in.Snaps, err = s.store.ARRSnapshots(snapsFrom.Format(snapshotDayFormat), today.Format(snapshotDayFormat)); err != nil {
		return opBillingInput{}, err
	}
	if in.FirstDay, err = s.store.FirstSnapshotDay(); err != nil {
		return opBillingInput{}, err
	}
	days, err := s.store.AccountDays(lastStart.Format(snapshotDayFormat), monthStart.AddDate(0, 0, -1).Format(snapshotDayFormat))
	if err != nil {
		return opBillingInput{}, err
	}
	in.Earned, in.Covered = accountEarnings(in.LastMonth, days, in.Snaps)
	// Last month's Economics view as the last billing sync gathered it
	// (opbilling_sync.go): a page view never reads the bucket.
	econ, econErr := (*EconomicsView)(nil), errBillingNotSynced
	if c := s.billingSync.storedCosts(); c != nil {
		econ, econErr = c.Econ, c.EconErr
	}
	in.Gate.EconomicsComplete = econComplete(econ, econErr, in.LastMonth)
	in.CostUSD = map[string]float64{}
	if econ != nil {
		for _, a := range econ.Accounts {
			in.CostUSD[a.Account] = a.CostUSD
		}
	}
	if in.Near, err = s.store.NearestCaps(now); err != nil {
		return opBillingInput{}, err
	}
	return in, nil
}

// handleOpBillingAccounts is the accounts list.
func (s *Server) handleOpBillingAccounts(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.billingPageGate(w, r)
	if !ok {
		return
	}
	sync := s.billingSync.now() // before any input: see billingPage
	now := s.now()
	today := opMidnight(now)
	in, err := s.opBillingAccountInputs(r.Context(), now, today.AddDate(0, -1, 1-today.Day()))
	if err != nil {
		log.Printf("console: billing accounts: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	rows := accountMoneyRows(in.Facts, in.ExemptID, in.Earned, in.LastRows, in.CostUSD, in.Near, in.Rates)
	v := buildOpBillingAccounts(rows, in.Covered, in.Gate, in.Rates, billingGroup(q.Get("tab")), q.Get("sort"), page, q)
	v.Header = opHeader{Title: billCopyAccounts, Sub: billCopyAccountsSub}
	v.TestMode = s.billingTestMode()
	v.HistoryNote = opBillingHistoryNote(in.FirstDay, in.LastMonth)
	p := s.billingPage(addr, raw, billCopyAccounts, sync)
	p.BillingSync.Back = opBillingAccountsPath
	p.OpBillingAccounts = &v
	s.render(w, http.StatusOK, "ops_billing_accounts", p)
}

// handleOpBillingPayments is the payments list.
func (s *Server) handleOpBillingPayments(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.billingPageGate(w, r)
	if !ok {
		return
	}
	sync := s.billingSync.now() // before any input: see billingPage
	rev, facts, err := s.billingRevenueNow(s.now())
	if err != nil {
		log.Printf("console: billing payments: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	q := r.URL.Query()
	month, kind := opBillingPaymentsFilter(q.Get("month"), q.Get("kind"))
	page, _ := strconv.Atoi(q.Get("page"))
	f := paymentFilter{Kind: kind, Limit: opBillingPaymentsPerPage}
	if month != "" {
		from, _ := time.Parse("2006-01", month)
		f.From, f.To = from, from.AddDate(0, 1, 0)
	}
	// A page past the last shows the last: read it again there.
	page = max(page, 1)
	f.Offset = (page - 1) * opBillingPaymentsPerPage
	rows, total, err := s.store.Payments(f)
	if last := opBillingPaymentsPage(page, total); err == nil && last != page {
		page, f.Offset = last, (last-1)*opBillingPaymentsPerPage
		rows, total, err = s.store.Payments(f)
	}
	if err != nil {
		log.Printf("console: billing payments: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	v := buildOpBillingPayments(rows, facts, total, rev.Inputs, rev.Inputs.Rates, month, kind, page, q)
	v.Header = opHeader{Title: billCopyPaymentsTitle, Sub: billCopyPaymentsSub}
	v.TestMode = s.billingTestMode()
	p := s.billingPage(addr, raw, billCopyPaymentsTitle, sync)
	p.BillingSync.Back = opBillingPaymentsPath
	p.OpBillingPayments = &v
	s.render(w, http.StatusOK, "ops_billing_payments", p)
}

// opBillingTestModeText is the test-mode line, the template func
// opBillingTestMode (op_billing_head in templates/ops_billing.html).
func opBillingTestModeText() string { return billCopyTestMode }
