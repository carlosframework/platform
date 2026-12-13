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
	"unicode/utf8"
)

// Apps (/fleet/apps, O1.7): every live app on every live account on one
// searchable, paged list, so an operator can see what people have shipped:
// its account, its public address, its state and its last release and
// deploy. SQLite and config only (the directory read, opdirectory.go, and
// the apps domain): no bucket read, no registry, no remote call, and
// nothing written. Whether an app is serving or asleep is left out, since
// that is a registry and bucket read. Links go to operator pages or to the
// app's public address, never into /a/.

// The page's words (copy deck 2026-12-12-operator-dashboard-r1, approved);
// each constant's deck id is in its comment. Account, Sort by and Newest
// reuse Billing's words; Last deploy, never and none reuse Accounts'.
const (
	// apps.sub
	appsSub = "Every app on every account, with its address and last deploy."
	// apps.col.app
	appsColApp = "App"
	// apps.col.address
	appsColAddress = "Address"
	// apps.col.state
	appsColState = "State"
	// apps.col.release
	appsColRelease = "Last release"
	// apps.state.deployed: a promote or rollback is recorded (not a claim
	// that it is serving).
	appsStateDeployed = "Deployed"
	// apps.state.notdeployed
	appsStateNotDeployed = "Not deployed yet"
	// apps.state.temporary: the app has an expiry.
	appsStateTemporary = "Temporary"
	// apps.state.demo
	appsStateDemo = "Demo"
	// apps.state.linked: served from its home deployment.
	appsStateLinked = "Linked"
	// apps.state.restoring
	appsStateRestoring = "Restoring"
	// apps.release: build, then channel.
	appsRelease = "%s to %s"
	// apps.deploy.by: under the Last deploy age; %s is who.
	appsDeployBy = "by %s"
	// apps.search
	appsSearch = "Search by app or account"
	// apps.filter: one account's apps; %s is the account name.
	appsFilter = "Showing only %s."
	// apps.filter.clear
	appsFilterClear = "Show all apps"
	// apps.empty
	appsEmpty = "No apps yet."
	// apps.nomatch
	appsNoMatch = "No apps match."
)

// appsPageSize is the rows on one page.
const appsPageSize = 50

// opAppsPath is the page.
const opAppsPath = "/fleet/apps"

// appsSort is one Sort by tab.
type appsSort struct{ Key, Label string }

// appsSorts is the Sort by tabs, in order; the first is the default.
var appsSorts = []appsSort{
	{Key: "newest", Label: billCopySortNewest},
	{Key: "deploy", Label: acctColDeploy},
}

// opAppHref is the app's row on /fleet/apps: its account's apps searched
// for its name, which puts it first on the first page (opExactFirst), and
// named by its anchor.
func opAppHref(sqid, app string) string {
	return opAppsPath + "?account=" + url.QueryEscape(sqid) + "&q=" + url.QueryEscape(app) + "#app-" + sqid + "-" + app
}

// opAppState is the app's state word: the first of Restoring, Demo,
// Linked, Temporary (it has an expiry), Deployed (a deploy is on record)
// and Not deployed yet.
func opAppState(r OperatorAppRow) string {
	switch {
	case r.Restoring:
		return appsStateRestoring
	case r.Demo:
		return appsStateDemo
	case r.Linked:
		return appsStateLinked
	case !r.ExpiresAt.IsZero():
		return appsStateTemporary
	case !r.LastDeploy.IsZero():
		return appsStateDeployed
	}
	return appsStateNotDeployed
}

// appsStateTone is the pill tone of a state word: Deployed positive,
// Temporary and Restoring warning (each ends or is part way), the rest
// neutral.
func appsStateTone(state string) string {
	switch state {
	case appsStateDeployed:
		return "positive"
	case appsStateTemporary, appsStateRestoring:
		return "warning"
	}
	return "neutral"
}

// opAppAddress is the app's public address, "https://" and its apex host,
// when it has a deploy on record and is neither a demo nor a linked
// deployment (whose addresses are not their own); "" otherwise, and on a
// console with no apps domain.
func (s *Server) opAppAddress(r OperatorAppRow) string {
	if r.LastDeploy.IsZero() || r.Demo || r.Linked {
		return ""
	}
	host := s.apexHost(r.Sqid, r.App)
	if host == "" {
		return ""
	}
	return "https://" + host
}

// opReleaseText is a deploy's stored detail as the Last release cell
// writes it: a promote's "promoted v7 to stable", with or without its
// note, is appsRelease of build and channel; any other detail is itself.
func opReleaseText(detail string) string {
	if build, channel, ok := parsePromoteDetail(detail); ok {
		return fmt.Sprintf(appsRelease, build, channel)
	}
	return detail
}

// appsQuery is the page's parameters, parsed and clamped.
type appsQuery struct {
	Account, Q, Sort string
	Page             int
}

// parseAppsQuery reads account, q, sort and page. Account and Q are
// trimmed and cut at searchMax characters (as People); an unknown sort is
// the default; Page is a positive integer, else 1.
func parseAppsQuery(v url.Values) appsQuery {
	cut := func(s string) string {
		s = strings.TrimSpace(s)
		if utf8.RuneCountInString(s) > searchMax {
			s = string([]rune(s)[:searchMax])
		}
		return s
	}
	q := appsQuery{Account: cut(v.Get("account")), Q: cut(v.Get("q")), Sort: appsSorts[0].Key, Page: 1}
	for _, s := range appsSorts {
		if s.Key == v.Get("sort") {
			q.Sort = s.Key
		}
	}
	if n, err := strconv.Atoi(v.Get("page")); err == nil && n > 0 {
		q.Page = n
	}
	return q
}

// values is q's account, q and sort as a query, each left out when empty
// or the default, with the sort replaced by sort.
func (q appsQuery) values(sort string) url.Values {
	v := url.Values{}
	if q.Account != "" {
		v.Set("account", q.Account)
	}
	if q.Q != "" {
		v.Set("q", q.Q)
	}
	if sort != appsSorts[0].Key {
		v.Set("sort", sort)
	}
	return v
}

// opAppsView is the page's data (page.OpApps).
type opAppsView struct {
	Header opHeader
	W      appsWords
	Query  appsQuery
	Bar    opListBar
	Sort   opTabs
	Pager  opPager
	Rows   []opAppsRow
	// Filter is appsFilter with the account's name when ?account narrows
	// the list; FilterClear is the page without it (or the search).
	Filter, FilterClear string
	// Empty stands in for no rows: appsEmpty with no apps at all and
	// nothing narrowing the list, appsNoMatch otherwise.
	Empty string
}

// appsWords are the page's fixed words, read by the template as .W.
type appsWords struct {
	SortBy, ColApp, ColAccount, ColAddress, ColState, ColRelease, ColDeploy string
	Never, None, FilterClear                                                string
}

var appsW = appsWords{
	SortBy: billCopySortBy, ColApp: appsColApp, ColAccount: billCopyColAccount, ColAddress: appsColAddress,
	ColState: appsColState, ColRelease: appsColRelease, ColDeploy: acctColDeploy,
	Never: acctNever, None: opPlanNone, FilterClear: appsFilterClear,
}

// opAppsRow is one row as the template writes it. Address is the public
// address (opAppAddress), AddressText the same without its scheme; both
// "" when it has none. Release and By are "" with no deploy on record.
type opAppsRow struct {
	OperatorAppRow
	Href, AccountHref    string
	Address, AddressText string
	State                opPill
	Release, By          string
}

// opAppsRowOf is r as the template writes it.
func (s *Server) opAppsRowOf(r OperatorAppRow) opAppsRow {
	state := opAppState(r)
	row := opAppsRow{
		OperatorAppRow: r,
		Href:           opAppHref(r.Sqid, r.App),
		AccountHref:    opAccountHref(r.Sqid),
		Address:        s.opAppAddress(r),
		State:          opPill{Label: state, Tone: appsStateTone(state)},
	}
	row.AddressText = strings.TrimPrefix(row.Address, "https://")
	if !r.LastDeploy.IsZero() {
		row.Release = opReleaseText(r.LastDetail)
		if r.LastDeployBy != "" {
			row.By = fmt.Sprintf(appsDeployBy, r.LastDeployBy)
		}
	}
	return row
}

// appsFilterRows is the rows q's account and search keep, in the order
// given: the account by its exact sqid, the search in the app's name or
// its account's name or sqid, ignoring case.
func appsFilterRows(rows []OperatorAppRow, q appsQuery) []OperatorAppRow {
	var out []OperatorAppRow
	for _, r := range rows {
		if q.Account != "" && r.Sqid != q.Account {
			continue
		}
		// Within one account, q is for its apps: the account's own name
		// and sqid would match every app of it.
		if q.Q != "" && q.Account != "" && !opSearchMatches(q.Q, r.App) {
			continue
		}
		if q.Q != "" && q.Account == "" && !opSearchMatches(q.Q, r.App, r.AccountName, r.Sqid) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// appsSortRows sorts rows in place by sort: newest created first, or
// newest deploy first with apps that never deployed last. Ties go newest
// created first, then by account id, highest first, then by name.
func appsSortRows(rows []OperatorAppRow, sort string) {
	slices.SortStableFunc(rows, func(a, b OperatorAppRow) int {
		if sort == "deploy" {
			if az, bz := a.LastDeploy.IsZero(), b.LastDeploy.IsZero(); az != bz {
				return acctLast(az)
			}
			if c := b.LastDeploy.Compare(a.LastDeploy); c != 0 {
				return c
			}
		}
		if c := b.Created.Compare(a.Created); c != 0 {
			return c
		}
		if c := cmp.Compare(b.AccountID, a.AccountID); c != 0 {
			return c
		}
		return cmp.Compare(a.App, b.App)
	})
}

// opAppsBar is the search; it carries account and sort across.
func opAppsBar(q appsQuery) opListBar {
	b := opListBar{Action: opAppsPath, Query: q.Q, Placeholder: appsSearch}
	if q.Account != "" {
		b.Hidden = append(b.Hidden, [2]string{"account", q.Account})
	}
	if q.Sort != appsSorts[0].Key {
		b.Hidden = append(b.Hidden, [2]string{"sort", q.Sort})
	}
	return b
}

// opAppsSort is the Sort by tabs; each keeps account and q.
func opAppsSort(q appsQuery) opTabs {
	t := opTabs{Label: billCopySortBy}
	for _, s := range appsSorts {
		t.Items = append(t.Items, opTab{Label: s.Label, Href: opPageHref(opAppsPath, q.values(s.Key), 1), Current: s.Key == q.Sort})
	}
	return t
}

// opAppsAccountName is the name the filter line gives the account ?account
// names: from its apps on the list, else its account row (live or
// deleted), else the sqid as given. A failed lookup only loses the name.
func (s *Server) opAppsAccountName(all []OperatorAppRow, sqid string) string {
	for _, r := range all {
		if r.Sqid == sqid {
			return r.AccountName
		}
	}
	a, err := s.store.OperatorAccountBySqid(sqid)
	if err != nil {
		log.Printf("console: apps list, account lookup: %v", err)
	}
	if a != nil {
		return a.Name
	}
	return sqid
}

// handleOpApps serves Apps to signed-in operators, behind operatorOnly's
// 404-to-everyone gate, as Accounts does. A page past the last shows the
// last. A failed read is a 500: an empty list would say there are no apps.
func (s *Server) handleOpApps(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	q := parseAppsQuery(r.URL.Query())
	all, err := s.store.OperatorAppDirectory(r.Context())
	if err != nil {
		log.Printf("console: apps list: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	v := &opAppsView{
		Header: opHeader{Title: opRailLabel("apps"), Sub: appsSub}, W: appsW, Query: q,
		Bar: opAppsBar(q), Sort: opAppsSort(q),
	}
	if q.Account != "" {
		v.Filter = fmt.Sprintf(appsFilter, s.opAppsAccountName(all, q.Account))
		v.FilterClear = opPageHref(opAppsPath, appsQuery{Sort: q.Sort}.values(q.Sort), 1)
	}
	rows := appsFilterRows(all, q)
	appsSortRows(rows, q.Sort)
	opExactFirst(rows, func(r OperatorAppRow) bool { return r.App == q.Q })
	pages := max((len(rows)+appsPageSize-1)/appsPageSize, 1)
	page := min(q.Page, pages)
	v.Query.Page = page
	if pages > 1 {
		v.Pager = opPager{Items: opPages(opAppsPath, q.values(q.Sort), page, pages)}
	}
	for _, row := range rows[(page-1)*appsPageSize : min(page*appsPageSize, len(rows))] {
		v.Rows = append(v.Rows, s.opAppsRowOf(row))
	}
	if len(v.Rows) == 0 {
		v.Empty = appsNoMatch
		if len(all) == 0 && q.Q == "" && q.Account == "" {
			v.Empty = appsEmpty
		}
	}
	p := s.opPage(addr, raw, "apps")
	p.OpApps = v
	s.render(w, http.StatusOK, "ops_apps", p)
}
