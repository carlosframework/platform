package console

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/economics"
)

// Accounts (/fleet/accounts, opaccounts.go, templates/ops_accounts.html).

// acctGet is GET path as c, which must answer 200; the body unescaped.
func acctGet(t *testing.T, fx *consoleFixture, c *http.Client, path string) string {
	t.Helper()
	status, _, body := get(t, c, fx.ts.URL+path)
	if status != http.StatusOK {
		t.Fatalf("%s = %d:\n%s", path, status, body)
	}
	return html.UnescapeString(body)
}

var acctRowRE = regexp.MustCompile(`(?s)<div rst-lrow role="row" id="account-([^"]+)">(.*?)</div>`)

// acctRows is the list's rows: their sqids in page order and each row's
// markup by sqid.
func acctRows(body string) ([]string, map[string]string) {
	var order []string
	rows := map[string]string{}
	for _, m := range acctRowRE.FindAllStringSubmatch(body, -1) {
		order = append(order, m[1])
		rows[m[1]] = m[2]
	}
	return order, rows
}

// acctBefore fails the test unless a's row comes before b's.
func acctBefore(t *testing.T, path string, order []string, a, b string) {
	t.Helper()
	i, j := slices.Index(order, a), slices.Index(order, b)
	if i < 0 || j < 0 || i > j {
		t.Errorf("%s: rows %q, want %s before %s", path, order, a, b)
	}
}

func TestOpAccountsLists(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	// shop and notes were created on the same second; notes an hour
	// earlier makes the newest order theirs to name.
	if _, err := fx.st.db.Exec(`UPDATE accounts SET created_at = ? WHERE id = ?`, w.now.Add(-time.Hour).Unix(), w.notes.ID); err != nil {
		t.Fatal(err)
	}
	body := acctGet(t, fx, w.c, "/fleet/accounts")
	assertOpShell(t, "/fleet/accounts", body, false)
	for _, want := range []string{
		"<h1>" + opRailLabel("accounts") + "</h1>",
		"<p rst-page-header-sub>" + acctSub + "</p>",
		`placeholder="` + acctSearch + `"`,
		acctShowLabel + ": " + acctShowAll,
		`<a id="nav-accounts" href="/fleet/accounts" aria-current="page">` + opRailLabel("accounts") + `</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/fleet/accounts has no %s", want)
		}
	}
	if opRailLabel("accounts") != "Accounts" {
		t.Errorf("rail label %q", opRailLabel("accounts"))
	}
	order, rows := acctRows(body)
	acctBefore(t, "/fleet/accounts", order, w.shop.Sqid, w.notes.Sqid)
	shop := rows[w.shop.Sqid]
	for _, want := range []string{
		`<a class="rst-nm" href="` + opAccountHref(w.shop.Sqid) + `">shop</a>`,
		"ann@example.com",
		fmt.Sprintf(acctAppsValue, 1, 1),
		" ago<small co-sub>shop</small>",
		`<a href="/fleet/activity?account=` + w.shop.Sqid + `">` + acctActivity + `</a>`,
	} {
		if !strings.Contains(shop, want) {
			t.Errorf("shop's row has no %s:\n%s", want, shop)
		}
	}
	if strings.Contains(body, `href="/a/`) {
		t.Error("the page links into /a/")
	}
	// Billing off: no Margin column, no margin sort.
	if strings.Contains(body, ">"+billCopyColMargin+"</span>") || strings.Contains(body, acctSortMargin) {
		t.Error("billing off, yet the page has margins")
	}
}

func TestOpAccountsSearchAndFilter(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/fleet/accounts?q=ann", []string{w.shop.Sqid}},
		{"/fleet/accounts?q=ANN%40Example", []string{w.shop.Sqid}},
		{"/fleet/accounts?q=" + w.notes.Sqid, []string{w.notes.Sqid}},
		{"/fleet/accounts?q=NOTES", []string{w.notes.Sqid}},
	} {
		body := acctGet(t, fx, w.c, tc.path)
		if order, _ := acctRows(body); !slices.Equal(order, tc.want) {
			t.Errorf("%s: rows %q, want %q", tc.path, order, tc.want)
		}
	}
	body := acctGet(t, fx, w.c, "/fleet/accounts?q=zzz")
	if order, _ := acctRows(body); len(order) != 0 || !strings.Contains(body, acctNoMatch) {
		t.Errorf("?q=zzz: rows %q, or no %q", order, acctNoMatch)
	}

	// An account with no deploy is the only one No deploys yet keeps: the
	// fixture's own accounts get a deploy each first.
	all, err := fx.st.OperatorAccountDirectory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range all {
		if a.Deployed > 0 {
			continue
		}
		if a.Apps == 0 {
			if _, err := fx.st.CreateAppIn(a.ID, "web"+a.Sqid, "ann@example.com", w.now); err != nil {
				t.Fatal(err)
			}
		}
		_, apps, err := fx.st.operatorDirectory(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, app := range apps {
			if app.AccountID == a.ID {
				// On the app's own second: a deploy older than its app is
				// an earlier app's of the same name, and counts for nothing.
				if err := fx.st.RecordActivity(a.ID, app.App, "ann@example.com", Activity{Action: "rollback", Detail: "Rolled back"}, app.Created); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	drafts, err := fx.srv.mintAccount(context.Background(), "drafts", "cat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(drafts.ID, "drafts", "cat@example.com", w.now); err != nil {
		t.Fatal(err)
	}
	body = acctGet(t, fx, w.c, "/fleet/accounts?show=undeployed")
	if order, rows := acctRows(body); !slices.Equal(order, []string{drafts.Sqid}) {
		t.Errorf("?show=undeployed: rows %q, want only drafts", order)
	} else if r := rows[drafts.Sqid]; !strings.Contains(r, fmt.Sprintf(acctAppsValue, 0, 1)) || !strings.Contains(r, acctNever) {
		t.Errorf("drafts' row: %s", r)
	}
	if !strings.Contains(body, acctShowLabel+": "+acctShowUndeployed) {
		t.Error("the Show menu does not name No deploys yet")
	}
	// The search keeps show; the Sort by tabs keep both.
	body = acctGet(t, fx, w.c, "/fleet/accounts?show=undeployed&q=dra")
	for _, want := range []string{`<input type="hidden" name="show" value="undeployed">`, `href="/fleet/accounts?q=dra&show=undeployed&sort=deploy"`} {
		if !strings.Contains(body, want) {
			t.Errorf("?show=undeployed&q=dra has no %s", want)
		}
	}
}

func TestOpAccountsSortsByLastDeploy(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	// notes deploys after shop's; drafts never.
	if err := fx.st.RecordActivity(w.notes.ID, "notes", "ben@example.com", Activity{Action: "promote", Detail: "Made v2 live"}, w.now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	drafts, err := fx.srv.mintAccount(context.Background(), "drafts", "cat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.db.Exec(`UPDATE accounts SET created_at = ? WHERE id = ?`, w.now.Add(time.Hour).Unix(), drafts.ID); err != nil {
		t.Fatal(err)
	}
	order, _ := acctRows(acctGet(t, fx, w.c, "/fleet/accounts?sort=deploy"))
	acctBefore(t, "?sort=deploy", order, w.notes.Sqid, w.shop.Sqid)
	acctBefore(t, "?sort=deploy", order, w.shop.Sqid, drafts.Sqid)
	order, _ = acctRows(acctGet(t, fx, w.c, "/fleet/accounts"))
	acctBefore(t, "newest", order, drafts.Sqid, w.shop.Sqid)
}

// acctPaying makes the account at id pay annual euros a year since 20
// September, as overviewFixture's account does, and returns it.
func acctPaying(t *testing.T, fx *consoleFixture, id, annual int64) *Account {
	t.Helper()
	acct := planAccount(t, fx, id)
	cus, sub := fmt.Sprintf("cus_%d", id), fmt.Sprintf("sub_%d", id)
	if err := fx.st.SetBillingCustomer(acct.ID, cus, overviewNow); err != nil {
		t.Fatal(err)
	}
	b, err := fx.st.BillingAccount(acct.ID)
	if err != nil || b == nil {
		t.Fatalf("billing row: %+v, %v", b, err)
	}
	b.Subscription, b.ProviderStatus, b.State, b.Currency, b.Billable, b.Live = sub, "active", billing.StatePaid, "eur", true, true
	b.Annual, b.FactsReadAt, b.PeriodEnd = annual, overviewNow.Add(-10*time.Minute), time.Date(2027, 9, 20, 0, 0, 0, 0, time.UTC)
	if err := fx.st.PutBillingState(*b); err != nil {
		t.Fatal(err)
	}
	charge := testCharge(fmt.Sprintf("mv_%d", id), fmt.Sprintf("ch_%d", id))
	charge.Customer, charge.Subscription, charge.Reason = cus, sub, billing.ReasonFirst
	charge.Amount, charge.Settled = annual, annual
	charge.At = time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC)
	recordPayment(t, fx.st, charge)
	return acct
}

// acctMarginWorld is overviewFixture with a second paying account (1200 a
// year, against the first's 2400), every day of October stored complete,
// and the billing sync's costs gathered at costsAt with $5.00 of cost on
// the second account: its October margin, €1.00 less about €4.46, is the
// lowest.
func acctMarginWorld(t *testing.T, costsAt time.Time) (fx *consoleFixture, first, second *Account) {
	t.Helper()
	fx, first = overviewFixture(t)
	second = acctPaying(t, fx, 602, 1200)
	for d := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC); !d.After(overviewNow); d = d.AddDate(0, 0, 1) {
		day := d.Format(snapshotDayFormat)
		snap := arrSnapshot{Day: day, ARR: map[string]int64{"eur": 3600}, EUR: 3600, RateDay: "2026-11-06", Paying: 2, Complete: true}
		rows := []accountDay{
			{Day: day, AccountID: first.ID, Annual: 2400, Currency: "eur", AnnualEUR: 2400, Paying: true, InARR: true},
			{Day: day, AccountID: second.ID, Annual: 1200, Currency: "eur", AnnualEUR: 1200, Paying: true, InARR: true},
		}
		if err := fx.st.PutDailySnapshot(snap, rows, day, d); err != nil {
			t.Fatal(err)
		}
	}
	costs := completeCosts(costsAt)
	costs.Econ.Accounts = []economics.AccountEconomics{{Account: second.Sqid, CostUSD: 5}}
	fx.srv.billingSync.mu.Lock()
	fx.srv.billingSync.costs = costs
	fx.srv.billingSync.mu.Unlock()
	return fx, first, second
}

func TestOpAccountsLowestMarginFirst(t *testing.T) {
	fx, first, second := acctMarginWorld(t, overviewNow.Add(-time.Hour))
	c := signInOperator(t, fx)
	body := acctGet(t, fx, c, "/fleet/accounts?sort=margin")
	assertOpShell(t, "/fleet/accounts", body, true)
	order, rows := acctRows(body)
	if len(order) == 0 || order[0] != second.Sqid {
		t.Fatalf("?sort=margin: rows %q, want %s first", order, second.Sqid)
	}
	acctBefore(t, "?sort=margin", order, second.Sqid, first.Sqid)
	if r := rows[first.Sqid]; !strings.Contains(r, "€2.00") {
		t.Errorf("the first account's margin is not €2.00: %s", r)
	}
	if r := rows[second.Sqid]; !strings.Contains(r, "−€3.46") {
		t.Errorf("the second account's margin is not −€3.46: %s", r)
	}
	for _, want := range []string{
		fmt.Sprintf(acctMarginNote, "October"), costsNoteS3, ">" + billCopyColMargin + "</span>",
		`<a href="/fleet/accounts?sort=margin" aria-current="page">` + acctSortMargin + `</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("?sort=margin has no %s", want)
		}
	}
	if strings.Contains(body, fmt.Sprintf(billCopySortFallback, "")) {
		t.Error("the margin sort fell back with every margin shown")
	}
	// The billing groups are Show choices, and filter.
	body = acctGet(t, fx, c, "/fleet/accounts?show=paying")
	if order, _ := acctRows(body); len(order) != 2 || !slices.Contains(order, first.Sqid) || !slices.Contains(order, second.Sqid) {
		t.Errorf("?show=paying: rows %q, want the two paying accounts", order)
	}
	for _, label := range []string{billCopyFunnelPaying, billCopyTabFree, billCopyTabSponsored, billCopyTabHouse, billCopyTabOurs, billCopyStatusFailing, billCopyStatusCancels} {
		if !strings.Contains(body, ">"+label) {
			t.Errorf("the Show menu has no %s", label)
		}
	}
	if order, _ := acctRows(acctGet(t, fx, c, "/fleet/accounts?show=failing")); len(order) != 0 {
		t.Errorf("?show=failing: rows %q, want none", order)
	}
}

func TestOpAccountsMarginSortFallsBack(t *testing.T) {
	// Costs gathered in October: the view is not October's, so no margin
	// shows and the list sorts by newest, saying why.
	fx, first, second := acctMarginWorld(t, overviewNow.AddDate(0, -1, 0))
	if _, err := fx.st.db.Exec(`UPDATE accounts SET created_at = ? WHERE id = ?`, overviewNow.Add(-time.Hour).Unix(), first.ID); err != nil {
		t.Fatal(err)
	}
	c := signInOperator(t, fx)
	body := acctGet(t, fx, c, "/fleet/accounts?sort=margin")
	order, rows := acctRows(body)
	acctBefore(t, "?sort=margin fallback", order, first.Sqid, second.Sqid)
	if !strings.Contains(body, fmt.Sprintf(billCopySortFallback, billCopyWhyEconomics)) {
		t.Errorf("no fallback line with the economics reason")
	}
	if r := rows[second.Sqid]; !strings.Contains(r, billCopyNotAvailable) || !strings.Contains(r, `title="`+billCopyWhyEconomics+`"`) {
		t.Errorf("the refused margin: %s", r)
	}
}

func TestOpAccountsMarginNeedsBilling(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	if _, err := fx.st.db.Exec(`UPDATE accounts SET created_at = ? WHERE id = ?`, w.now.Add(-time.Hour).Unix(), w.notes.ID); err != nil {
		t.Fatal(err)
	}
	newest, _ := acctRows(acctGet(t, fx, w.c, "/fleet/accounts"))
	for _, path := range []string{"/fleet/accounts?sort=margin", "/fleet/accounts?show=paying"} {
		body := acctGet(t, fx, w.c, path)
		if order, _ := acctRows(body); !slices.Equal(order, newest) {
			t.Errorf("%s: rows %q, want the newest order %q", path, order, newest)
		}
		if strings.Contains(body, acctSortMargin) || strings.Contains(body, billCopyTabSponsored) {
			t.Errorf("%s: a billing choice shows with billing off", path)
		}
	}
}

func TestOpAccountsDeletedAccountSearch(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	// An account with an app cannot be deleted: notes' goes first.
	if err := fx.st.TrashAppRow(w.notes.ID, "notes", w.now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(w.notes.ID, "notes"); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.DeleteAccount(w.notes.ID, w.now); err != nil {
		t.Fatal(err)
	}
	body := acctGet(t, fx, w.c, "/fleet/accounts?q="+w.notes.Sqid)
	if order, _ := acctRows(body); len(order) != 0 {
		t.Errorf("a deleted account is listed: %q", order)
	}
	for _, want := range []string{fmt.Sprintf(acctDeleted, "notes"), `<a href="/fleet/activity?account=` + w.notes.Sqid + `">` + acctDeletedLink + `</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s in:\n%s", want, body)
		}
	}
	if strings.Contains(body, acctNoMatch) {
		t.Error("the deleted note and No accounts match both show")
	}
	if order, _ := acctRows(acctGet(t, fx, w.c, "/fleet/accounts")); slices.Contains(order, w.notes.Sqid) {
		t.Error("the deleted account is on the list")
	}
}

func TestOpAccountsMakesNoBucketRequests(t *testing.T) {
	fx, lat := newPerfFixture(t)
	w := seedOperatorWorld(t, fx)
	rec := recordS3(lat, nil)
	for _, path := range []string{"/fleet/accounts", "/fleet/accounts?sort=deploy", "/fleet/accounts?q=ann"} {
		rec.reset()
		body := acctGet(t, fx, w.c, path)
		if order, _ := acctRows(body); len(order) == 0 {
			t.Errorf("%s lists nothing", path)
		}
		if reqs := rec.all(); len(reqs) != 0 {
			t.Errorf("%s made %d bucket requests: %+v", path, len(reqs), reqs)
		}
	}
}

func TestOpAccountsOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)
	seedOperatorWorld(t, fx)
	out := newBrowser(t)
	ghostStatus, _, ghost := get(t, out, fx.ts.URL+"/this-route-does-not-exist")
	if ghostStatus != http.StatusNotFound {
		t.Fatalf("sanity: missing route = %d", ghostStatus)
	}
	notOperator := newBrowser(t)
	fx.setUser("cat@example.com")
	signUp(t, fx, notOperator, "code-"+t.Name())
	for _, path := range []string{"/fleet/people", "/fleet/accounts", "/fleet/accounts?q=ann&sort=deploy"} {
		for who, c := range map[string]*http.Client{"signed out": out, "not an operator": notOperator} {
			if st, _, body := get(t, c, fx.ts.URL+path); st != ghostStatus || body != ghost {
				t.Errorf("%s %s = %d %q, want the missing-route 404", path, who, st, body)
			}
		}
	}
}

// The directory read: owners sorted, apps counted live only, the newest
// deploy of each live app, and its app; a deleted app's deploys count for
// nothing.
func TestOperatorAccountDirectory(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	if err := fx.st.AddMember(w.shop.ID, "ben@example.com", RoleOwner, w.now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(w.shop.ID, "admin", "ann@example.com", w.now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RecordActivity(w.shop.ID, "admin", "ann@example.com", Activity{Action: "rollback", Detail: "Rolled back"}, w.now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RecordActivity(w.shop.ID, "gone", "ann@example.com", Activity{Action: "promote", Detail: "Made v9 live"}, w.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	accounts, apps, err := fx.st.operatorDirectory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var shop OperatorAccountRow
	for _, a := range accounts {
		if a.ID == w.shop.ID {
			shop = a
		}
	}
	if !slices.Equal(shop.Owners, []string{"ann@example.com", "ben@example.com"}) || shop.Apps != 2 || shop.Deployed != 2 ||
		shop.LastDeployApp != "admin" || !shop.LastDeploy.Equal(w.now.Add(time.Minute).Truncate(time.Second)) {
		t.Errorf("shop = %+v", shop)
	}
	if got := shop.Path(); got != "/fleet/accounts?q="+w.shop.Sqid+"#account-"+w.shop.Sqid {
		t.Errorf("Path = %q", got)
	}
	n := 0
	for _, a := range apps {
		if a.AccountID != w.shop.ID {
			continue
		}
		n++
		if a.Sqid != w.shop.Sqid || a.AccountName != "shop" || a.LastDeploy.IsZero() || a.LastDeployBy != "ann@example.com" {
			t.Errorf("app %+v", a)
		}
	}
	if n != 2 {
		t.Errorf("shop has %d apps in the directory, want 2", n)
	}
}

// billingUnreconciled makes the payments reconcile too old to stand behind
// who is paying, and returns the reason the pages give.
func billingUnreconciled(t *testing.T, fx *consoleFixture) string {
	t.Helper()
	if err := fx.st.SetPaymentsReconciled(overviewNow.Add(-billingReconcileMaxAge)); err != nil {
		t.Fatal(err)
	}
	return moneyReasonText(moneyWhyPayments, "", nil)
}

// TestOpAccountsBillingShowsNeedTheGate: while Billing cannot say who is
// paying, each billing Show choice gives the reason where the rows would be,
// whether any row would pass or not, and never says that no account matches.
// The other choices list as before.
func TestOpAccountsBillingShowsNeedTheGate(t *testing.T) {
	fx, _, _ := acctMarginWorld(t, overviewNow.Add(-time.Hour))
	c := signInOperator(t, fx)
	paths := map[string]string{}
	for _, s := range acctShows {
		if s.Billing {
			paths[s.Key] = "/fleet/accounts?show=" + s.Key
		}
	}
	if len(paths) != 7 {
		t.Fatalf("%d billing choices, want 7", len(paths))
	}
	why := billingUnreconciled(t, fx)
	list := regexp.MustCompile(`(?s)<div rst-card>.*?<div rst-empty>.*?</div>`)
	for key, path := range paths {
		body := acctGet(t, fx, c, path)
		if order, _ := acctRows(body); len(order) != 0 {
			t.Errorf("?show=%s lists %q behind a refused gate", key, order)
		}
		if strings.Contains(body, acctNoMatch) || strings.Contains(body, acctEmpty) {
			t.Errorf("?show=%s says there is nothing", key)
		}
		if !strings.Contains(list.FindString(body), why) {
			t.Errorf("?show=%s does not give %q in place of the rows", key, why)
		}
	}
	for _, path := range []string{"/fleet/accounts", "/fleet/accounts?show=undeployed"} {
		if order, _ := acctRows(acctGet(t, fx, c, path)); len(order) == 0 {
			t.Errorf("%s lists nothing", path)
		}
	}
	// Known again, a choice nothing passes says so.
	if err := fx.st.SetPaymentsReconciled(overviewNow.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if body := acctGet(t, fx, c, paths["failing"]); !strings.Contains(body, acctNoMatch) || strings.Contains(body, why) {
		t.Error("?show=failing with the gate open does not say that no account matches")
	}
}

// TestBusinessPagesSayTestMode: on Stripe's test mode the dashboard's
// Business section and Accounts carry Billing's own line, styled as Billing
// shows it; live, and with billing off, neither does.
func TestBusinessPagesSayTestMode(t *testing.T) {
	callout := `<div rst-callout rst-tone="info">`
	says := func(section string) bool {
		_, after, ok := strings.Cut(section, callout)
		return ok && strings.Contains(after, "<p>"+billCopyTestMode+"</p>")
	}
	fx, _, _ := acctMarginWorld(t, overviewNow.Add(-time.Hour))
	c := signInOperator(t, fx)
	for _, live := range []bool{false, true} {
		fx.srv.billing.cfg.LiveMode = live
		if got := says(acctGet(t, fx, c, "/fleet/billing")); got == live {
			t.Fatalf("live %v: Billing says test mode = %v; the test looks for the wrong markup", live, got)
		}
		if got := says(dashBusinessSection(t, acctGet(t, fx, c, "/fleet"))); got == live {
			t.Errorf("live %v: the Business section says test mode = %v", live, got)
		}
		if got := says(acctGet(t, fx, c, "/fleet/accounts")); got == live {
			t.Errorf("live %v: Accounts says test mode = %v", live, got)
		}
	}
	off := newConsoleFixture(t)
	c = signInOperator(t, off)
	for _, path := range []string{"/fleet", "/fleet/accounts"} {
		if strings.Contains(acctGet(t, off, c, path), billCopyTestMode) {
			t.Errorf("%s says test mode with billing off", path)
		}
	}
}

// TestOpAccountsDeepLinkFindsItsRow: an account's own link (opAccountHref)
// opens the page with its row on it, first, whatever the sort, however many
// newer accounts' names hold its sqid.
func TestOpAccountsDeepLinkFindsItsRow(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	if _, err := fx.st.db.Exec(`UPDATE accounts SET created_at = 1 WHERE id = ?`, w.shop.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= acctPageSize; i++ {
		id := testAccountID()
		opMust(t, fx.st.CreateAccount(id, fmt.Sprintf("other%03d", i), fmt.Sprintf("%s %d", w.shop.Sqid, i), "dan@example.com", w.now))
		if _, err := fx.st.CreateAppIn(id, "web", "dan@example.com", w.now); err != nil {
			t.Fatal(err)
		}
		opMust(t, fx.st.RecordActivity(id, "web", "dan@example.com", Activity{Action: "promote", Detail: "Made v1 live"}, w.now))
	}
	path, _, _ := strings.Cut(opAccountHref(w.shop.Sqid), "#")
	for _, sort := range []string{"", "&sort=deploy"} {
		order, _ := acctRows(acctGet(t, fx, w.c, path+sort))
		if len(order) != acctPageSize || order[0] != w.shop.Sqid {
			t.Errorf("%s%s: %d rows, want a full page starting with %s: %q", path, sort, len(order), w.shop.Sqid, order)
		}
	}
	// Only the exact sqid: part of it leaves the order alone.
	if order, _ := acctRows(acctGet(t, fx, w.c, "/fleet/accounts?q="+w.shop.Sqid[:2])); len(order) == 0 || order[0] == w.shop.Sqid {
		t.Errorf("q=%s lists %q first", w.shop.Sqid[:2], order)
	}
}

// TestOpAccountsDeletedNoticeBesideMatches: a deleted account's link says it
// was deleted even when a live account's name holds its sqid, and still
// lists that account.
func TestOpAccountsDeletedNoticeBesideMatches(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	ctx := context.Background()
	gone, err := fx.srv.mintAccount(ctx, "gone", "dan@example.com")
	if err != nil {
		t.Fatal(err)
	}
	opMust(t, fx.st.DeleteAccount(gone.ID, w.now))
	live, err := fx.srv.mintAccount(ctx, "Cafe "+gone.Sqid+" bar", "dan@example.com")
	if err != nil {
		t.Fatal(err)
	}
	path, _, _ := strings.Cut(opAccountHref(gone.Sqid), "#")
	body := acctGet(t, fx, w.c, path)
	if order, _ := acctRows(body); !slices.Equal(order, []string{live.Sqid}) {
		t.Errorf("%s: rows %q, want the live account %s", path, order, live.Sqid)
	}
	want := fmt.Sprintf(acctDeleted, "gone") + ` <a href="/fleet/activity?account=` + gone.Sqid + `">` + acctDeletedLink + `</a>`
	if strings.Count(body, want) != 1 {
		t.Errorf("%s does not say once that the account was deleted", path)
	}
	// Not for part of the sqid, nor for a live account's.
	for _, q := range []string{gone.Sqid[:2], live.Sqid} {
		if strings.Contains(acctGet(t, fx, w.c, "/fleet/accounts?q="+q), acctDeletedLink) {
			t.Errorf("q=%s says an account was deleted", q)
		}
	}
}
