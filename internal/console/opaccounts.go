package console

import (
	"cmp"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Accounts (/fleet/accounts, O1.7): every live account on one searchable,
// paged list, so an operator can scan them on a phone: who owns each, its
// apps and how many are deployed, when it last deployed, and, with billing
// on, its margin for the last complete month as Billing shows it. SQLite
// and the billing sync's memory only: no bucket read, no registry, no
// remote call, and nothing written. Links go to operator pages only.

// The page's words (copy deck 2026-12-12-operator-dashboard-r1, approved);
// each constant's deck id is in its comment. Account, Plan, Apps, Joined,
// Margin, Sort by, Newest and the billing groups reuse Billing's words.
const (
	// accounts.sub
	acctSub = "Every account: who owns it, its apps and when it last deployed."
	// accounts.col.owner
	acctColOwner = "Owner"
	// accounts.col.deploy
	acctColDeploy = "Last deploy"
	// accounts.apps.value: deployed, then all live apps.
	acctAppsValue = "%d of %d deployed"
	// accounts.owner.more: after the first owner, the others' count.
	acctOwnerMore = "+%d"
	// accounts.never
	acctNever = "never"
	// accounts.activity
	acctActivity = "Activity"
	// accounts.search
	acctSearch = "Search by name, ID or owner"
	// accounts.show.label
	acctShowLabel = "Show"
	// accounts.show.all
	acctShowAll = "All accounts"
	// accounts.show.undeployed
	acctShowUndeployed = "No deploys yet"
	// accounts.sort.margin
	acctSortMargin = "Lowest margin"
	// accounts.margin.note: %s is the last complete month.
	acctMarginNote = "Margin is for %s, as on Billing."
	// accounts.empty
	acctEmpty = "No accounts yet."
	// accounts.nomatch
	acctNoMatch = "No accounts match."
	// accounts.deleted: %s is the deleted account's name.
	acctDeleted = "%s was deleted."
	// accounts.deleted.link
	acctDeletedLink = "See its activity"
)

// acctPageSize is the rows on one page.
const acctPageSize = 50

// opAccountsPath is the page.
const opAccountsPath = "/fleet/accounts"

// acctShow is one Show choice: its query value, its label and, for the
// billing ones, whether an account's money row passes it.
type acctShow struct {
	Key, Label string
	Billing    bool
	keep       func(a accountMoney) bool
}

// acctShows is the Show menu, in order; the first is the default. The
// billing choices (Billing true) exist only with billing on.
var acctShows = []acctShow{
	{Key: "all", Label: acctShowAll},
	{Key: "undeployed", Label: acctShowUndeployed},
	{Key: "paying", Label: billCopyFunnelPaying, Billing: true, keep: func(a accountMoney) bool { return a.Group == groupPaying }},
	{Key: "free", Label: billCopyTabFree, Billing: true, keep: func(a accountMoney) bool { return a.Group == groupFree }},
	{Key: "sponsored", Label: billCopyTabSponsored, Billing: true, keep: func(a accountMoney) bool { return a.Group == groupSponsored }},
	{Key: "house", Label: billCopyTabHouse, Billing: true, keep: func(a accountMoney) bool { return a.Group == groupHouse }},
	{Key: "ours", Label: billCopyTabOurs, Billing: true, keep: func(a accountMoney) bool { return a.Group == groupOurs }},
	{Key: "failing", Label: billCopyStatusFailing, Billing: true, keep: func(a accountMoney) bool { return a.Fact.RenewalFailing }},
	{Key: "cancelling", Label: billCopyStatusCancels, Billing: true, keep: func(a accountMoney) bool { return a.Fact.CancelAtPeriodEnd }},
}

// acctSort is one Sort by tab.
type acctSort struct {
	Key, Label string
	Billing    bool
}

// acctSorts is the Sort by tabs, in order; the first is the default.
var acctSorts = []acctSort{
	{Key: "newest", Label: billCopySortNewest},
	{Key: "deploy", Label: acctColDeploy},
	{Key: "margin", Label: acctSortMargin, Billing: true},
}

// acctQuery is the page's parameters, parsed and clamped.
type acctQuery struct {
	Q, Show, Sort string
	Page          int
}

// parseAcctQuery reads q, show, sort and page. Q is trimmed and cut at
// searchMax characters (as People); an unknown show or sort, or a billing
// one with billing off, is the default; Page is a positive integer, else 1.
func parseAcctQuery(v url.Values, billing bool) acctQuery {
	q := acctQuery{Show: acctShows[0].Key, Sort: acctSorts[0].Key, Page: 1}
	q.Q = strings.TrimSpace(v.Get("q"))
	if utf8.RuneCountInString(q.Q) > searchMax {
		q.Q = string([]rune(q.Q)[:searchMax])
	}
	for _, s := range acctShows {
		if s.Key == v.Get("show") && (billing || !s.Billing) {
			q.Show = s.Key
		}
	}
	for _, s := range acctSorts {
		if s.Key == v.Get("sort") && (billing || !s.Billing) {
			q.Sort = s.Key
		}
	}
	if n, err := strconv.Atoi(v.Get("page")); err == nil && n > 0 {
		q.Page = n
	}
	return q
}

// href is the page at q with show and sort replaced (each left out when
// the default) and no page.
func (q acctQuery) href(show, sort string) string {
	v := url.Values{}
	if q.Q != "" {
		v.Set("q", q.Q)
	}
	if show != acctShows[0].Key {
		v.Set("show", show)
	}
	if sort != acctSorts[0].Key {
		v.Set("sort", sort)
	}
	return opPageHref(opAccountsPath, v, 1)
}

// opAccountsView is the page's data (page.OpAccounts). Margin is whether
// the list has its Margin column (billing on).
type opAccountsView struct {
	Header opHeader
	W      acctWords
	Query  acctQuery
	Bar    opListBar
	Sort   opTabs
	Pager  opPager
	Rows   []opAccountsRow
	Margin bool
	// MarginNote and CostsNote sit under a list with margins; Fallback says
	// the margin sort could not run and why; Whys are the refused margins'
	// reasons, once each.
	MarginNote, CostsNote, Fallback string
	Whys                            []string
	// TestMode is Stripe's test mode, with billing on.
	TestMode bool
	// Refused stands in for the rows of a billing Show choice while who is
	// paying is not known: the gate's reason. Empty stands in for no rows
	// otherwise: acctEmpty with no accounts at all, acctNoMatch with some.
	// Deleted, when q is exactly the sqid of a deleted account, is acctDeleted
	// with its name, and DeletedHref its activity: in place of Empty with no
	// rows, above the list otherwise.
	Refused, Empty, Deleted, DeletedHref string
}

// acctWords are the page's fixed words, read by the template as .W.
type acctWords struct {
	SortBy, ColAccount, ColOwner, ColPlan, ColApps, ColJoined, ColDeploy, ColMargin string
	Activity, Never, None, DeletedLink                                              string
}

var acctW = acctWords{
	SortBy: billCopySortBy, ColAccount: billCopyColAccount, ColOwner: acctColOwner, ColPlan: billCopyColPlan,
	ColApps: billCopyColApps, ColJoined: billCopyColJoined, ColDeploy: acctColDeploy, ColMargin: billCopyColMargin,
	Activity: acctActivity, Never: acctNever, None: opPlanNone, DeletedLink: acctDeletedLink,
}

// opPlanNone is OPS-56, the plan cell of an account with no plan row (as
// People and accounts writes it).
const opPlanNone = "none"

// opAccountsRow is one row as the template writes it.
type opAccountsRow struct {
	OperatorAccountRow
	PlanName     string // the plan's display name, "" with no plan row
	Owner        string // the first owner, "" with none
	More         string // acctOwnerMore, "" with one owner or none
	AppsText     string // acctAppsValue
	AppsHref     string // the account's apps on /fleet/apps
	ActivityHref string
	// MarginText is the margin figure, or billCopyNotAvailable with its
	// reason in MarginWhy.
	MarginText, MarginWhy string
}

// acctMoney is the billing side of the page: each account's money row by
// id, its margin figure, and the gate's figures in order. groups declares
// the facts and the payments, which every group depends on (Billing's
// accounts page gates its tabs the same way): refused, no billing Show
// choice can say who is in it.
type acctMoney struct {
	groups  opMoneyFigure
	rows    map[int64]accountMoney
	margins map[int64]opMoneyFigure
	figs    []opMoneyFigure
	month   string
	rates   eurRates
}

// opAccountsMoney reads, with billing on, what Billing's accounts list
// reads (opBillingAccountInputs, the last complete month's snapshots on),
// and builds each account's margin through accountFigures. Nil with
// billing off.
func (s *Server) opAccountsMoney(r *http.Request, now time.Time) (*acctMoney, error) {
	if s.billing == nil {
		return nil, nil
	}
	today := opMidnight(now)
	in, err := s.opBillingAccountInputs(r.Context(), now, today.AddDate(0, -1, 1-today.Day()))
	if err != nil {
		return nil, err
	}
	m := &acctMoney{rows: map[int64]accountMoney{}, margins: map[int64]opMoneyFigure{},
		month: opBillingMonthLabel(lastCompleteMonth(now), now), rates: in.Rates}
	m.groups = opMoney(&m.figs, "accounts.groups", in.Gate, moneyUse{Inputs: inFacts | inPayments}, nil, func() string { return "" })
	for _, a := range accountMoneyRows(in.Facts, in.ExemptID, in.Earned, in.LastRows, in.CostUSD, in.Near, in.Rates) {
		_, _, margin := accountFigures(&m.figs, a, in.Covered, in.Gate, in.Rates, "accounts."+a.Fact.Sqid)
		m.rows[a.Fact.AccountID], m.margins[a.Fact.AccountID] = a, margin
	}
	return m, nil
}

// opAccountMatches is whether q (non-empty) is in the account's name, sqid
// or any owner's address, ignoring case.
func opAccountMatches(r OperatorAccountRow, q string) bool {
	return opSearchMatches(q, append([]string{r.Name, r.Sqid}, r.Owners...)...)
}

// show is q's Show choice.
func (q acctQuery) show() acctShow {
	i := slices.IndexFunc(acctShows, func(s acctShow) bool { return s.Key == q.Show })
	return acctShows[max(i, 0)]
}

// acctFilter is the rows q's search and Show keep, in the order given.
func acctFilter(rows []OperatorAccountRow, q acctQuery, m *acctMoney) []OperatorAccountRow {
	show := q.show()
	var out []OperatorAccountRow
	for _, r := range rows {
		if q.Q != "" && !opAccountMatches(r, q.Q) {
			continue
		}
		if show.Key == "undeployed" && r.Deployed > 0 {
			continue
		}
		if show.keep != nil {
			a, ok := m.rows[r.ID]
			if !ok || !show.keep(a) {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

// acctSortRows sorts rows in place by sort: newest joined first; newest
// deploy first, accounts that never deployed last; or lowest margin first
// (euro cents at m's rates), accounts with no shown margin last. Ties go
// newest joined first, then by id, highest first.
func acctSortRows(rows []OperatorAccountRow, sort string, m *acctMoney) {
	newest := func(a, b OperatorAccountRow) int {
		if c := b.Created.Compare(a.Created); c != 0 {
			return c
		}
		return cmp.Compare(b.ID, a.ID)
	}
	slices.SortStableFunc(rows, func(a, b OperatorAccountRow) int {
		switch sort {
		case "deploy":
			if az, bz := a.LastDeploy.IsZero(), b.LastDeploy.IsZero(); az != bz {
				return acctLast(az)
			}
			if c := b.LastDeploy.Compare(a.LastDeploy); c != 0 {
				return c
			}
		case "margin":
			ka, oka := m.marginKey(a.ID)
			kb, okb := m.marginKey(b.ID)
			if oka != okb {
				return acctLast(!oka)
			}
			if c := cmp.Compare(ka, kb); oka && c != 0 {
				return c
			}
		}
		return newest(a, b)
	})
}

// acctLast is a comparison putting a after b when last, else before.
func acctLast(last bool) int {
	if last {
		return 1
	}
	return -1
}

// marginKey is the account's margin in euro cents and whether it is shown.
func (m *acctMoney) marginKey(id int64) (int64, bool) {
	if m == nil || !m.margins[id].Shown {
		return 0, false
	}
	earned, cost := m.rows[id].amounts(m.rates)
	return earned - cost, true
}

// acctMarginSort is the sort the list runs: q.Sort, unless it is the
// margin and some kept row's margin is refused, when it is newest with
// the fallback line giving the first such row's reason (as Billing's
// accounts list does).
func acctMarginSort(rows []OperatorAccountRow, sort string, m *acctMoney) (by, fallback string) {
	if sort != "margin" {
		return sort, ""
	}
	for _, r := range rows {
		if f, ok := m.margins[r.ID]; ok && !f.Shown {
			return "newest", fmt.Sprintf(billCopySortFallback, f.Reason)
		}
	}
	return sort, ""
}

// opAccountsBar is the search and the Show menu. The search carries show
// and sort across; each Show link keeps q and sort.
func opAccountsBar(q acctQuery, billing bool) opListBar {
	b := opListBar{Action: opAccountsPath, Query: q.Q, Placeholder: acctSearch}
	if q.Show != acctShows[0].Key {
		b.Hidden = append(b.Hidden, [2]string{"show", q.Show})
	}
	if q.Sort != acctSorts[0].Key {
		b.Hidden = append(b.Hidden, [2]string{"sort", q.Sort})
	}
	menu := &opDropdown{}
	for _, s := range acctShows {
		if s.Billing && !billing {
			continue
		}
		if s.Key == q.Show {
			menu.Label = acctShowLabel + ": " + s.Label
		}
		menu.Items = append(menu.Items, opTab{Label: s.Label, Href: q.href(s.Key, q.Sort), Current: s.Key == q.Show})
	}
	b.Filter = menu
	return b
}

// opAccountsSort is the Sort by tabs; each keeps q and show.
func opAccountsSort(q acctQuery, billing bool) opTabs {
	t := opTabs{Label: billCopySortBy}
	for _, s := range acctSorts {
		if s.Billing && !billing {
			continue
		}
		t.Items = append(t.Items, opTab{Label: s.Label, Href: q.href(q.Show, s.Key), Current: s.Key == q.Sort})
	}
	return t
}

// opAccountsRowOf is r as the template writes it.
func (s *Server) opAccountsRowOf(r OperatorAccountRow, m *acctMoney) opAccountsRow {
	row := opAccountsRow{
		OperatorAccountRow: r,
		AppsText:           fmt.Sprintf(acctAppsValue, r.Deployed, r.Apps),
		AppsHref:           opAppsPath + "?account=" + url.QueryEscape(r.Sqid),
		ActivityHref:       "/fleet/activity?account=" + url.QueryEscape(r.Sqid),
	}
	if r.Plan != "" {
		row.PlanName = s.cfg.PlanCatalog.DisplayName(r.Plan)
	}
	if len(r.Owners) > 0 {
		row.Owner = r.Owners[0]
	}
	if len(r.Owners) > 1 {
		row.More = fmt.Sprintf(acctOwnerMore, len(r.Owners)-1)
	}
	if m != nil {
		f, ok := m.margins[r.ID]
		switch {
		case !ok:
			row.MarginText = billCopyNotAvailable
		case f.Shown:
			row.MarginText = f.Text
		default:
			row.MarginText, row.MarginWhy = billCopyNotAvailable, f.Reason
		}
	}
	return row
}

// handleOpAccounts serves Accounts to signed-in operators, behind
// operatorOnly's 404-to-everyone gate, as People does. A page past the last
// shows the last. A failed read is a 500: an empty list would say there
// are no accounts.
func (s *Server) handleOpAccounts(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	now := s.now()
	q := parseAcctQuery(r.URL.Query(), s.billing != nil)
	all, err := s.store.OperatorAccountDirectory(r.Context())
	var money *acctMoney
	if err == nil {
		money, err = s.opAccountsMoney(r, now)
	}
	if err != nil {
		log.Printf("console: accounts list: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	v := &opAccountsView{
		Header: opHeader{Title: opRailLabel("accounts"), Sub: acctSub}, W: acctW, Query: q,
		Bar: opAccountsBar(q, money != nil), Sort: opAccountsSort(q, money != nil), Margin: money != nil,
	}
	rows := acctFilter(all, q, money)
	by := q.Sort
	if money != nil {
		v.TestMode = s.billingTestMode()
		if q.show().Billing && !money.groups.Shown {
			rows, v.Refused = nil, money.groups.Reason
		}
		by, v.Fallback = acctMarginSort(rows, q.Sort, money)
		v.MarginNote, v.CostsNote = fmt.Sprintf(acctMarginNote, money.month), costsNoteS3
	}
	acctSortRows(rows, by, money)
	opExactFirst(rows, func(r OperatorAccountRow) bool { return r.Sqid == q.Q })
	pages := max((len(rows)+acctPageSize-1)/acctPageSize, 1)
	page := min(q.Page, pages)
	v.Query.Page = page
	if pages > 1 {
		pv := url.Values{}
		for _, h := range v.Bar.Hidden {
			pv.Set(h[0], h[1])
		}
		if q.Q != "" {
			pv.Set("q", q.Q)
		}
		v.Pager = opPager{Items: opPages(opAccountsPath, pv, page, pages)}
	}
	var shown []opMoneyFigure
	for _, row := range rows[(page-1)*acctPageSize : min(page*acctPageSize, len(rows))] {
		v.Rows = append(v.Rows, s.opAccountsRowOf(row, money))
		if money != nil {
			shown = append(shown, money.margins[row.ID])
		}
	}
	v.Whys = opBillingWhys(shown)
	s.opAccountsDeleted(v)
	if len(v.Rows) == 0 && v.Refused == "" && v.Deleted == "" {
		v.Empty = acctNoMatch
		if len(all) == 0 && q.Q == "" && q.Show == acctShows[0].Key {
			v.Empty = acctEmpty
		}
	}
	p := s.opPage(addr, raw, "accounts")
	p.OpAccounts = v
	s.render(w, http.StatusOK, "ops_accounts", p)
}

// opAccountsDeleted fills the deleted note when q names a deleted account
// by its whole sqid, whatever else q matches. A failed lookup only loses
// the note.
func (s *Server) opAccountsDeleted(v *opAccountsView) {
	if v.Query.Q == "" {
		return
	}
	a, err := s.store.OperatorAccountBySqid(v.Query.Q)
	if err != nil {
		log.Printf("console: accounts list, deleted lookup: %v", err)
	}
	if a != nil && a.Deleted {
		v.Deleted = fmt.Sprintf(acctDeleted, a.Name)
		v.DeletedHref = "/fleet/activity?account=" + url.QueryEscape(a.Sqid)
	}
}
