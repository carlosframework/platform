package console

import (
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
)

// signInOperator signs Paul in and makes him a deployment operator and a
// store operator, as storepage_test.go does.
func signInOperator(t *testing.T, fx *consoleFixture) *http.Client {
	t.Helper()
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.StoreOperators = []string{"paul@keymail.dev"}
	return c
}

// operatorScreens is every operator screen the walk can request: each
// registered GET under /fleet with no path parameter, minus the screens
// perf-budgets.txt records as skip (the POST-only doors).
func operatorScreens(fx *consoleFixture) []string {
	recs := perfReadBudgets()
	var out []string
	for _, screen := range perfInventory(fx.srv.claimEntries.snapshot()) {
		path, params := perfScreenPath(screen)
		if params || !(path == "/fleet" || strings.HasPrefix(path, "/fleet/")) {
			continue
		}
		if rec, ok := recs[screen]; ok && rec.Kind == "skip" {
			continue
		}
		out = append(out, path)
	}
	return out
}

// opShellPending is the operator screens not yet moved into the shell.
// Task 12 moved the last of them; it stays empty.
var opShellPending = map[string]bool{}

// opRailKeyFor is the rail item a page sits under: the longest rail href
// that prefixes path. The index sits under none.
func opRailKeyFor(path string) string {
	if path == "/fleet/index" {
		return ""
	}
	key, best := "", -1
	for _, it := range opRail {
		if (path == it.Href || strings.HasPrefix(path, it.Href+"/")) && len(it.Href) > best {
			key, best = it.Key, len(it.Href)
		}
	}
	return key
}

var (
	opInlineStyle = regexp.MustCompile(`(?i)\sstyle\s*=`)
	opNavBlock    = regexp.MustCompile(`(?s)<nav rst-shell-nav[^>]*>(.*?)</nav>`)
	opNavLink     = regexp.MustCompile(`<a id="nav-([a-z]+)" href="([^"]+)"( aria-current="page")?>`)
	opLinkTag     = regexp.MustCompile(`<link[^>]*>`)
	opScriptTag   = regexp.MustCompile(`<script[^>]*>`)
	opURLAttr     = regexp.MustCompile(`(?:href|src)="([^"]*)"`)
)

// opNavLinks is the rail's links on a page: key, href and whether the link
// is the current one.
type opNavLinkSeen struct {
	Key, Href string
	Current   bool
}

func opNavLinks(t *testing.T, body string) []opNavLinkSeen {
	t.Helper()
	m := opNavBlock.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no <nav rst-shell-nav> in:\n%s", body)
	}
	var out []opNavLinkSeen
	for _, l := range opNavLink.FindAllStringSubmatch(m[1], -1) {
		out = append(out, opNavLinkSeen{Key: l[1], Href: l[2], Current: l[3] != ""})
	}
	if n := strings.Count(m[1], "<a "); n != len(out) {
		t.Fatalf("the rail has %d links, %d of the expected shape:\n%s", n, len(out), m[1])
	}
	return out
}

// assertOpShell holds for every operator page in the shell, seen by a store
// operator on a console with billing on or off: the rail is opRailFor with
// those flags.
func assertOpShell(t *testing.T, path, body string, billing bool) {
	t.Helper()
	view := "page"
	if path == "/fleet/index" {
		view = "index"
	}
	if !strings.Contains(body, `<div rst-shell-console="`+view+`">`) {
		t.Errorf("%s: no <div rst-shell-console=%q>", path, view)
	}
	if n := strings.Count(body, "rst-shell-console"); n != 1 {
		t.Errorf("%s: rst-shell-console appears %d times, want 1", path, n)
	}
	if n := strings.Count(body, "<h1"); n != 1 {
		t.Errorf("%s: %d <h1 elements, want 1", path, n)
	}
	links := opNavLinks(t, body)
	var hrefs, want []string
	current := 0
	for _, l := range links {
		hrefs = append(hrefs, l.Href)
		if l.Current {
			current++
			if l.Key != opRailKeyFor(path) {
				t.Errorf("%s: the current rail link is %q, want %q", path, l.Key, opRailKeyFor(path))
			}
		}
	}
	for _, it := range opRailFor(&opShell{StoreOperator: true, Billing: billing}) {
		want = append(want, it.Href)
	}
	if !slices.Equal(hrefs, want) {
		t.Errorf("%s: rail hrefs %q, want %q", path, hrefs, want)
	}
	if wantCurrent := map[bool]int{true: 0, false: 1}[path == "/fleet/index"]; current != wantCurrent {
		t.Errorf("%s: %d rail links are current, want %d", path, current, wantCurrent)
	}
	if opInlineStyle.MatchString(body) || strings.Contains(body, "<style") {
		t.Errorf("%s: carries an inline style", path)
	}
	if strings.Contains(body, "data-poll") {
		t.Errorf("%s: carries data-poll", path)
	}
	// A stylesheet or script loads from /static/. An inline <script> (the
	// economics pages' payload and recompute script) loads nothing, so it
	// is held only to having no src.
	for _, tag := range append(opLinkTag.FindAllString(body, -1), opScriptTag.FindAllString(body, -1)...) {
		u := opURLAttr.FindStringSubmatch(tag)
		if u == nil && strings.HasPrefix(tag, "<script") && !strings.Contains(tag, "src=") {
			continue
		}
		if u == nil || !strings.HasPrefix(u[1], "/static/") {
			t.Errorf("%s: %s does not load from /static/", path, tag)
		}
	}
	for _, sheet := range []string{"fiesta/2.1.0/core.css", "fiesta/2.1.0/extras.css", "fiesta/2.1.0/day.css", "fiesta/2.1.0/shell-console.css", "ops.css"} {
		if !strings.Contains(body, `<link rel="stylesheet" href="`+assetURL(sheet)+`">`) {
			t.Errorf("%s: does not link %s", path, sheet)
		}
	}
	if strings.Contains(body, "/rastrillo/") {
		t.Errorf("%s: still links a Rastrillo file", path)
	}
}

func TestEveryOperatorPageRendersInTheShell(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	putEntitlement(t, fx, fx.sqid, &objstore.Entitlement{Applied: &objstore.Applied{By: "paul@keymail.dev", At: time.Now(), Note: "a note"}})
	seen := 0
	for _, path := range operatorScreens(fx) {
		if opShellPending[path] {
			continue
		}
		seen++
		status, _, body := get(t, c, fx.ts.URL+path)
		// The fixture has billing off, so the billing pages answer the
		// missing-route 404 (TestBillingRoutesHiddenWhenOff holds the body).
		if opBillingPath(path) {
			if status != http.StatusNotFound {
				t.Errorf("%s = %d with billing off, want 404", path, status)
			}
			continue
		}
		if status != http.StatusOK {
			t.Errorf("%s = %d, want 200", path, status)
			continue
		}
		assertOpShell(t, path, body, false)
	}
	if seen < 2 {
		t.Fatalf("checked %d operator pages; /fleet/index and /fleet/store at least", seen)
	}
}

// opBillingPath reports whether path is one of the billing pages, which a
// console has only with billing on.
func opBillingPath(path string) bool {
	return path == "/fleet/billing" || strings.HasPrefix(path, "/fleet/billing/")
}

// With billing on, every billing page renders in the shell, its rail
// carrying the Billing item, current.
func TestEveryBillingPageRendersInTheShell(t *testing.T) {
	fx := newConsoleFixture(t)
	enableBilling(t, fx.srv)
	c := signInOperator(t, fx)
	seen := 0
	for _, path := range operatorScreens(fx) {
		if !opBillingPath(path) {
			continue
		}
		seen++
		status, _, body := get(t, c, fx.ts.URL+path)
		if status != http.StatusOK {
			t.Errorf("%s = %d, want 200", path, status)
			continue
		}
		assertOpShell(t, path, body, true)
		if want := `<a id="nav-billing" href="/fleet/billing" aria-current="page">` + billCopyRail + `</a>`; !strings.Contains(body, want) {
			t.Errorf("%s: the rail lacks %s", path, want)
		}
	}
	if seen != 3 {
		t.Fatalf("checked %d billing pages, want 3", seen)
	}
}

// The rail's Billing item: second, directly under Dashboard, when the page's
// shell says billing is on; absent otherwise. /fleet/index's rail likewise.
func TestOpRailBillingGate(t *testing.T) {
	keys := func(items []opRailItem) []string {
		var out []string
		for _, it := range items {
			out = append(out, it.Key)
		}
		return out
	}
	on := keys(opRailFor(&opShell{Billing: true}))
	if len(on) < 2 || on[0] != "dashboard" || on[1] != "billing" {
		t.Errorf("billing on: rail %q, want billing second", on)
	}
	for _, op := range []*opShell{nil, {}, {StoreOperator: true}} {
		if got := keys(opRailFor(op)); slices.Contains(got, "billing") {
			t.Errorf("billing off (%+v): rail %q holds billing", op, got)
		}
	}
	if got := opRailLabel("billing"); got != billCopyRail {
		t.Errorf("opRailLabel(billing) = %q, want %q", got, billCopyRail)
	}

	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	_, _, body := get(t, c, fx.ts.URL+"/fleet/index")
	if links := opNavKeys(opNavLinks(t, body)); slices.Contains(links, "billing") {
		t.Errorf("/fleet/index with billing off: rail %q holds billing", links)
	}
	enableBilling(t, fx.srv)
	_, _, body = get(t, c, fx.ts.URL+"/fleet/index")
	if links := opNavKeys(opNavLinks(t, body)); len(links) < 2 || links[1] != "billing" {
		t.Errorf("/fleet/index with billing on: rail %q, want billing second", links)
	}
}

// opNavKeys is the keys of the rail links seen on a page.
func opNavKeys(links []opNavLinkSeen) []string {
	var out []string
	for _, l := range links {
		out = append(out, l.Key)
	}
	return out
}

func TestOperatorShellPendingShrinks(t *testing.T) {
	if len(opShellPending) != 0 {
		t.Errorf("opShellPending holds %d screens; every operator page is in the shell", len(opShellPending))
	}
	fx := newConsoleFixture(t)
	screens := operatorScreens(fx)
	for path := range opShellPending {
		if !slices.Contains(screens, path) {
			t.Errorf("opShellPending names %s, which is not an operator screen: delete it", path)
		}
	}
}

func TestRailHidesStorageFromOtherOperators(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	fx.srv.cfg.StoreOperators = nil
	status, _, body := get(t, c, fx.ts.URL+"/fleet/index")
	if status != http.StatusOK {
		t.Fatalf("/fleet/index = %d", status)
	}
	links := opNavLinks(t, body)
	if len(links) != 13 {
		t.Fatalf("the rail has %d links, want 13: %+v", len(links), links)
	}
	if strings.Contains(body, `href="/fleet/store"`) {
		t.Fatal("an operator not on StoreOperators is shown /fleet/store")
	}
}

func TestOperatorGateUnchangedOnEveryOperatorPage(t *testing.T) {
	fx := newConsoleFixture(t)
	out := newBrowser(t)
	ghostStatus, _, ghost := get(t, out, fx.ts.URL+"/this-route-does-not-exist")
	if ghostStatus != http.StatusNotFound {
		t.Fatalf("sanity: missing route = %d", ghostStatus)
	}
	notOperator := signInPaul(t, fx)
	for _, path := range operatorScreens(fx) {
		for _, q := range []string{"", "?q=x&page=2"} {
			for who, c := range map[string]*http.Client{"signed out": out, "not an operator": notOperator} {
				if st, _, body := get(t, c, fx.ts.URL+path+q); st != ghostStatus || body != ghost {
					t.Errorf("%s%s %s = %d %q, want the missing-route 404", path, q, who, st, body)
				}
			}
		}
	}
}

func TestOperatorShellAccountMenu(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	_, _, body := get(t, c, fx.ts.URL+"/fleet/index")
	csrf := csrfToken(sessionToken(t, fx, c))
	for _, want := range []string{
		`<a href="/">Customer console</a>`,
		`<form method="post" action="/auth/signout">`,
		`<input type="hidden" name="csrf" value="` + csrf + `">`,
		`<button type="submit">Sign out</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/fleet/index lacks %s", want)
		}
	}
	form := body[strings.Index(body, `action="/auth/signout"`):]
	form = form[:strings.Index(form, "</form>")]
	if !strings.Contains(form, csrf) || !strings.Contains(form, "Sign out") {
		t.Errorf("the sign-out form does not carry the session's CSRF and its button:\n%s", form)
	}
	_, _, body = get(t, c, fx.ts.URL+"/fleet/store")
	if m := opShellUp.FindStringSubmatch(body); m == nil || m[1] != "/fleet/index#nav-store" {
		t.Errorf("/fleet/store's up link is %q, want /fleet/index#nav-store", m)
	}
	if !strings.Contains(body, `<a id="nav-store" href="/fleet/store" aria-current="page">Storage requests</a>`) {
		t.Error("/fleet/store's rail link is not nav-store, current")
	}
}

var (
	// opShellUp is the one-row bar's way back: an icon link named "Back".
	opShellUp = regexp.MustCompile(`<a rst-shell-up href="([^"]*)" rel="up" aria-label="Back">`)
	// opShellAccount is the bar's account dropdown, opened by its summary.
	opShellAccount = regexp.MustCompile(`<details rst-dropdown rst-shell-account name="rst-shell-menu">\s*<summary>`)
	// opOldShell is the Rastrillo console's two-row chrome: the Menu
	// disclosure, its label and tail, and the back strip. name="rst-shell-
	// menu" on the account dropdown is a value, not the attribute.
	opOldShell = regexp.MustCompile(`\srst-shell-(?:menu|menu-label|tail|back)[\s>=]`)
)

// On a phone the operator shell is Fiesta's one header row: the bar holds
// the up link (an icon named "Back", to the page's row on the index), the
// brand and the account dropdown. No Menu button, no back strip.
func TestOpShellOneHeaderRow(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	for path, up := range map[string]string{
		"/fleet":       "/fleet/index#nav-dashboard",
		"/fleet/boxes": "/fleet/index#nav-boxes",
	} {
		status, _, body := get(t, c, fx.ts.URL+path)
		if status != http.StatusOK {
			t.Fatalf("%s = %d", path, status)
		}
		if n := strings.Count(body, "<header rst-shell-bar>"); n != 1 || strings.Count(body, "rst-shell-bar") != 1 {
			t.Errorf("%s: %d <header rst-shell-bar>, want exactly one bar", path, n)
		}
		if ups := opShellUp.FindAllStringSubmatch(body, -1); len(ups) != 1 || ups[0][1] != up {
			t.Errorf("%s: up links %q, want one to %s", path, ups, up)
		}
		if !opShellAccount.MatchString(body) {
			t.Errorf("%s: no <details rst-shell-account> in the bar", path)
		}
		if m := opOldShell.FindString(body); m != "" {
			t.Errorf("%s: carries the two-row shell's %q", path, m)
		}
		if strings.Contains(body, "Menu") {
			t.Errorf("%s: carries the word Menu", path)
		}
	}
}

func TestCustomerPagesKeepTheirLayout(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	for _, p := range []string{fx.path("/"), fx.path("/apps/kass")} {
		status, _, body := get(t, c, fx.ts.URL+p)
		if status != http.StatusOK {
			t.Fatalf("%s = %d", p, status)
		}
		for _, want := range []string{"<header>", ":root {"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q", p, want)
			}
		}
		for _, not := range []string{"rst-shell-console", "/static/"} {
			if strings.Contains(body, not) {
				t.Errorf("%s carries %q", p, not)
			}
		}
	}
}

// Storage requests in the shell: the approved heading and subhead, the
// queue's own sentences, Rastrillo's buttons and input, and no "Fleet
// status" link (the rail replaces it).
func TestStoreRequestsPageInTheShell(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	_, _, body := get(t, c, fx.ts.URL+"/fleet/store")
	for _, want := range []string{
		"<title>Storage requests · CARLOS operator</title>",
		"<h1>Storage requests</h1>",
		"<p rst-page-header-sub>Object storage requests waiting for a decision.</p>",
		"<div rst-empty>",
		"No pending storage applications.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("empty queue lacks %q", want)
		}
	}
	if strings.Contains(body, "Fleet status") {
		t.Error("the page still links Fleet status")
	}
	putEntitlement(t, fx, fx.sqid, &objstore.Entitlement{Applied: &objstore.Applied{By: "paul@keymail.dev", At: time.Now(), Note: "a note"}})
	_, _, body = get(t, c, fx.ts.URL+"/fleet/store")
	for _, want := range []string{
		"1 pending applications. Oldest first.",
		"<h2>Account " + fx.sqid + "</h2>",
		`<button rst-btn="primary" type="submit">Approve</button>`,
		`<button rst-btn="danger" type="submit">Decline</button>`,
		`<input rst-input type="text" name="reason" required>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("queue lacks %q", want)
		}
	}
	if strings.Contains(body, "rst-empty") {
		t.Error("a queue with an application shows the empty state")
	}
}

// opPages's window and opNumber's commas (not acceptance: pure functions).
func TestOpPagesWindow(t *testing.T) {
	items := opPages("/fleet/people", url.Values{"q": {"a"}}, 6, 12)
	var labels []string
	for _, it := range items {
		switch {
		case it.Gap:
			labels = append(labels, "gap")
		default:
			labels = append(labels, it.Label)
		}
		if it.Current != (it.Label == "6") {
			t.Errorf("item %q current=%v", it.Label, it.Current)
		}
	}
	if want := []string{"1", "gap", "4", "5", "6", "7", "8", "gap", "12"}; !slices.Equal(labels, want) {
		t.Fatalf("labels %q, want %q", labels, want)
	}
	if items[2].Href != "/fleet/people?page=4&q=a" {
		t.Errorf("page 4 href %q", items[2].Href)
	}
	if items[0].Href != "/fleet/people?q=a" {
		t.Errorf("page 1 href %q, want no page", items[0].Href)
	}
	if got := opPages("/fleet/people", nil, 1, 3); len(got) != 3 || got[0].Href != "/fleet/people" || !got[0].Current {
		t.Errorf("three pages from the first: %+v", got)
	}
	if got := opNumber(1214); got != "1,214" {
		t.Errorf("opNumber(1214) = %q", got)
	}
	if got := opNumber(7); got != "7" {
		t.Errorf("opNumber(7) = %q", got)
	}
	if got := opNumber(1234567); got != "1,234,567" {
		t.Errorf("opNumber(1234567) = %q", got)
	}
	if got := opNumber(-1214); got != "-1,214" {
		t.Errorf("opNumber(-1214) = %q", got)
	}
}

// The partials no page uses yet render their Rastrillo markup from their
// data (not acceptance: each partial executed alone).
func TestOpPartialsRender(t *testing.T) {
	render := func(name string, data any) string {
		t.Helper()
		var b strings.Builder
		if err := templates.ExecuteTemplate(&b, name, data); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return b.String()
	}
	cases := []struct {
		name string
		data any
		want []string
	}{
		{"op_page_header", opHeader{Title: "T", Sub: "S"}, []string{"<header rst-page-header>", "<h1>T</h1>", "<p rst-page-header-sub>S</p>"}},
		{"op_status", opPill{Label: "up"}, []string{`<span rst-status rst-tone="neutral">up</span>`}},
		{"op_status", opPill{Label: "down", Tone: "negative"}, []string{`rst-tone="negative">down<`}},
		{"op_stat", opStat{Label: "L", Value: "1,214", Delta: "+5", Tone: "positive", Note: "n", Lead: true},
			[]string{`<div rst-stat="lead">`, "<span rst-stat-num>1,214</span>", `<span rst-stat-delta rst-tone="positive">&#43;5</span>`, "<span rst-stat-note>n</span>"}},
		{"op_empty", opEmpty{Title: "H", Body: "B"}, []string{"<h2 rst-empty-title>H</h2>", "<p rst-empty-body>B</p>"}},
		{"op_meter", opMeter{Percent: 140, Text: "7 / 5"}, []string{`value="100"`, "<span rst-meter-num>7 / 5</span>"}},
		{"op_meter", opMeter{Percent: -3, Text: "x"}, []string{`value="0"`}},
		{"op_seg_tabs", opTabs{Label: "Views", Items: []opTab{{Label: "A", Href: "/a", Current: true}, {Label: "B", Href: "/b"}}},
			[]string{`<nav rst-seg-tabs aria-label="Views">`, `<a href="/a" aria-current="page">A</a>`, `<a href="/b">B</a>`}},
		{"op_dropdown", opDropdown{Label: "All", Aria: "Filter: All", Items: []opTab{{Label: "All", Href: "/x", Current: true}}},
			[]string{`<details rst-dropdown name="rst-menus">`, `aria-label="Filter: All"`, `<a href="/x" aria-current="true">All`}},
		{"op_list_bar", opListBar{Action: "/fleet/people", Query: "a&b", Placeholder: "Find", Hidden: [][2]string{{"view", "accounts"}, {"q", "old"}},
			Filter: &opDropdown{Label: "All", Items: []opTab{{Label: "All", Href: "/fleet/people"}}}},
			[]string{"<div rst-lbar>", `<search><form rst-search method="get" action="/fleet/people">`, `value="a&amp;b"`, `aria-label="Find"`,
				`<a rst-search-clear href="/fleet/people?view=accounts" aria-label="Clear the search">`,
				`<input type="hidden" name="view" value="accounts">`, `<button class="rst-sr-only" type="submit">Search</button>`, "<details rst-dropdown"}},
		{"op_pagination", opPager{Items: opPages("/fleet/people", nil, 6, 12)},
			[]string{`<nav rst-pagination aria-label="Pages">`, `<a href="/fleet/people">1</a>`, `<span rst-pagination-gap aria-hidden="true">…</span>`,
				`<span aria-current="page">6</span>`, `<a href="/fleet/people?page=12">12</a>`}},
	}
	for _, c := range cases {
		got := render(c.name, c.data)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s lacks %s in:\n%s", c.name, w, got)
			}
		}
		if opInlineStyle.MatchString(got) {
			t.Errorf("%s carries an inline style", c.name)
		}
	}
	if got := render("op_list_bar", opListBar{Action: "/p"}); strings.Contains(got, "rst-search-clear") || !strings.Contains(got, `aria-label="Search"`) {
		t.Errorf("a list bar with no query: %s", got)
	}
}
