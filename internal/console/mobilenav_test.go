package console

import (
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	indexLinkRE  = regexp.MustCompile(`(?s)<a id="nav-([^"]+)" href="([^"]+)"[^>]*>(.*?)</a>`)
	indexLabelRE = regexp.MustCompile(`<span class="index-label">([^<]+)</span>`)
	mobileBackRE = regexp.MustCompile(`<div class="mobile-back"><a href="([^"]+)" rel="up">([^<]+)</a></div>`)
	mobileHeadRE = regexp.MustCompile(`<span class="mobile-title">([^<]+)</span></h1>`)
)

type indexRow struct{ key, href, label string }

// indexRows is the index page's list, in order. It fails the test unless
// the page has exactly one index list and nothing in it is current.
func indexRows(t *testing.T, body string) []indexRow {
	t.Helper()
	if n := strings.Count(body, `<nav class="index-nav"`); n != 1 {
		t.Fatalf("%d index lists, want 1", n)
	}
	_, rest, _ := strings.Cut(body, `<nav class="index-nav"`)
	list, _, ok := strings.Cut(rest, "</nav>")
	if !ok {
		t.Fatal("the index list is never closed")
	}
	if strings.Contains(list, "aria-current") {
		t.Errorf("an index row is marked current:\n%s", list)
	}
	var rows []indexRow
	for _, m := range indexLinkRE.FindAllStringSubmatch(list, -1) {
		label := indexLabelRE.FindStringSubmatch(m[3])
		if len(label) != 2 {
			t.Fatalf("index row %q has no label: %s", m[1], m[3])
		}
		rows = append(rows, indexRow{m[1], html.UnescapeString(m[2]), html.UnescapeString(label[1])})
	}
	return rows
}

// mobileBack is the page's back link, "" and "" when it has none.
func mobileBack(t *testing.T, body string) (href, label string) {
	t.Helper()
	all := mobileBackRE.FindAllStringSubmatch(body, -1)
	switch len(all) {
	case 0:
		if strings.Contains(body, `class="mobile-back"`) {
			t.Fatal("a back strip the pattern does not match")
		}
		return "", ""
	case 1:
		return html.UnescapeString(all[0][1]), html.UnescapeString(all[0][2])
	}
	t.Fatalf("%d back links, want at most 1", len(all))
	return "", ""
}

func fixtureAccountName(t *testing.T, fx *consoleFixture) string {
	t.Helper()
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("AccountBySqid = %v %v", acct, err)
	}
	return acct.Name
}

func TestMobileIndexRoutesGate(t *testing.T) {
	fx := newConsoleFixture(t)
	paths := []string{"/index", "/apps/kass/index", "/apps/kass/settings/index"}

	anon := newBrowser(t)
	for _, p := range paths {
		if status, loc, _ := get(t, anon, fx.u(p)); status != http.StatusFound || loc != "/" {
			t.Errorf("signed out GET %s = %d -> %q, want 302 to /", p, status, loc)
		}
	}

	c := signInPaul(t, fx)
	for _, p := range paths {
		if status, _, body := get(t, c, fx.u(p)); status != http.StatusOK {
			t.Errorf("member GET %s = %d, want 200: %s", p, status, body)
		}
	}
	for _, p := range []string{"/apps/nosuch/index", "/apps/nosuch/settings/index"} {
		status, _, body := get(t, c, fx.u(p))
		if status != http.StatusNotFound || !strings.Contains(body, "No such app here.") {
			t.Errorf("member GET %s = %d, want the no-such-app 404: %s", p, status, body)
		}
	}
	for _, p := range paths {
		assertNonMember404(t, fx, p)
	}
}

func TestAccountIndex(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	name := fixtureAccountName(t, fx)

	status, _, body := get(t, c, fx.u("/index"))
	if status != http.StatusOK {
		t.Fatalf("GET /index = %d", status)
	}
	want := []indexRow{
		{"apps", navPath("/"), "Apps"},
		{"domains", navPath("/domains"), "Domains"},
		{"fleet", navPath("/fleet"), "Fleet"},
		{"team", navPath("/team"), "Team"},
		{"settings", navPath("/settings"), "Settings"},
	}
	if got := indexRows(t, body); !equalRows(got, want) {
		t.Errorf("account index = %v, want %v", got, want)
	}
	if !strings.Contains(body, `<body data-view="index">`) {
		t.Error("the account index is not marked as an index view")
	}
	if href, label := mobileBack(t, body); href != "/accounts#nav-"+fx.sqid || label != "Accounts" {
		t.Errorf("account menu back = %q -> %q", label, href)
	}
	_, main, _ := strings.Cut(body, "<main>")
	for _, need := range []string{
		`<h1 id="index-title">` + html.EscapeString(name) + `</h1>`,
		`<nav class="index-nav" aria-labelledby="index-title">`,
	} {
		if !strings.Contains(main, need) {
			t.Errorf("the account index lacks %q", need)
		}
	}
	// The compact switcher stays in the header.
	if !strings.Contains(body, `<details class="switcher" id="switcher">`) {
		t.Error("the account index lost the account switcher")
	}

	enableBilling(t, fx.srv)
	_, _, body = get(t, c, fx.u("/index"))
	want = append(want[:4:4], indexRow{"billing", navPath("/billing"), billingCopy["page.title"]}, want[4])
	if got := indexRows(t, body); !equalRows(got, want) {
		t.Errorf("account index with billing on = %v, want %v", got, want)
	}
}

func TestAppIndex(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.u("/apps/kass/index"))
	if status != http.StatusOK {
		t.Fatalf("GET /apps/kass/index = %d", status)
	}
	base := navPath("/apps/kass")
	want := []indexRow{
		{"overview", base, "Overview"}, {"analytics", base + "/analytics", "Analytics"},
		{"instances", base + "/instances", "Running"},
		{"releases", base + "/releases", deploymentsCopy.Title}, {"logs", base + "/logs", "Logs"},
		{"errors", base + "/errors", "Errors"}, {"availability", base + "/availability", "Availability"},
		{"protection", base + "/protection", "Protection"},
		{"activity", base + "/activity", "Activity"}, {"settings", base + "/settings/index", "Settings"},
	}
	if got := indexRows(t, body); !equalRows(got, want) {
		t.Errorf("app index = %v, want %v", got, want)
	}
	if !strings.Contains(body, `<nav class="index-nav" aria-label="App sections">`) {
		t.Error("the app index list is not labelled App sections")
	}
	if strings.Contains(body, `class="tabs"`) {
		t.Error("the app index also renders the tab bar")
	}
	if href, label := mobileBack(t, body); href != navPath("/") || label != "Apps" {
		t.Errorf("app index back = %q -> %q, want Apps -> %q", label, href, navPath("/"))
	}
	// The tabs and the index are one list: every tab but Settings links
	// where its index row does.
	_, _, overview := get(t, c, fx.u("/apps/kass"))
	labels, _ := appTabLabels(t, overview)
	for i, row := range want {
		if labels[i] != row.label {
			t.Errorf("tab %d = %q, index row = %q", i, labels[i], row.label)
		}
	}
}

func TestAppSettingsIndex(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.u("/apps/kass/settings/index"))
	if status != http.StatusOK {
		t.Fatalf("GET /apps/kass/settings/index = %d", status)
	}
	rows := indexRows(t, body)
	var labels []string
	for _, r := range rows {
		labels = append(labels, r.label)
		wantHref := navPath("/apps/kass/settings/" + r.key)
		if r.key == "general" {
			wantHref = navPath("/apps/kass/settings")
		}
		if r.href != wantHref {
			t.Errorf("settings index row %s -> %q, want %q", r.key, r.href, wantHref)
		}
	}
	_, _, general := get(t, c, fx.u("/apps/kass/settings"))
	if want := settingsNavLabels(t, general); strings.Join(labels, "|") != strings.Join(want, "|") {
		t.Errorf("settings index = %q, the settings nav = %q", labels, want)
	}
	if !strings.Contains(body, `<nav class="index-nav" aria-label="Settings sections">`) {
		t.Error("the settings index list is not labelled Settings sections")
	}
	if strings.Contains(body, `class="settings-nav"`) {
		t.Error("the settings index also renders the settings nav")
	}
	if href, label := mobileBack(t, body); href != navPath("/apps/kass/index#nav-settings") || label != "kass" {
		t.Errorf("settings index back = %q -> %q, want kass -> the app index's Settings row", label, href)
	}
}

func TestMobileBackTargets(t *testing.T) {
	fx := newConsoleFixture(t)
	addKassWebRoutes(t, fx)
	c := signInPaul(t, fx)
	name := fixtureAccountName(t, fx)

	for _, tc := range []struct {
		path, back, label, title string
	}{
		{"/", "/index#nav-apps", name, ""},
		{"/team", "/index#nav-team", name, ""},
		{"/apps/new", "/", "Apps", ""},
		{"/trash", "/", "Apps", ""},
		{"/fleet/byo", "/fleet", "Fleet", ""},
		{"/settings", "/index#nav-settings", name, ""},
		{"/apps/kass", "/apps/kass/index#nav-overview", "kass", ""},
		{"/apps/kass/logs", "/apps/kass/index#nav-logs", "kass", "Logs"},
		{"/apps/kass/settings", "/apps/kass/settings/index#nav-general", "Settings", "General"},
		{"/apps/kass/settings/domains", "/apps/kass/settings/index#nav-domains", "Settings", "Domains"},
		{"/apps/kass/settings/pipeline", "/apps/kass/settings/index#nav-pipeline", "Settings", "Release pipeline"},
		{"/apps/kass/instances/web-1.example.com", "/apps/kass/instances", "Running", "Running"},
	} {
		status, _, body := get(t, c, fx.u(tc.path))
		if status != http.StatusOK {
			t.Errorf("GET %s = %d", tc.path, status)
			continue
		}
		if !strings.Contains(body, `<body data-view="page">`) {
			t.Errorf("%s is not marked as a page view", tc.path)
		}
		if href, label := mobileBack(t, body); href != navPath(tc.back) || label != tc.label {
			t.Errorf("%s back = %q -> %q, want %q -> %q", tc.path, label, href, tc.label, navPath(tc.back))
		}
		heads := mobileHeadRE.FindAllStringSubmatch(body, -1)
		switch {
		case tc.title == "" && len(heads) != 0:
			t.Errorf("%s has a phone heading %v, want none", tc.path, heads)
		case tc.title != "" && (len(heads) != 1 || heads[0][1] != tc.title):
			t.Errorf("%s phone heading = %v, want %q", tc.path, heads, tc.title)
		}
		if n := strings.Count(body, "<h1"); n != 1 {
			t.Errorf("%s has %d h1 headings, want one", tc.path, n)
		}
		// The desktop heading names the app.
		if tc.title != "" && !strings.Contains(body, `<h1><span class="wide-title">kass</span>`) && !strings.Contains(body, `<h1><span class="wide-title">kass settings</span>`) {
			t.Errorf("%s lost its desktop heading", tc.path)
		}
	}

	// Personal settings return to the account list.
	_, _, personal := get(t, c, fx.ts.URL+"/settings")
	if href, label := mobileBack(t, personal); href != "/accounts" || label != "Accounts" {
		t.Errorf("personal settings back = %q -> %q", label, href)
	}
	_, _, creation := get(t, c, fx.ts.URL+"/accounts/new")
	if href, label := mobileBack(t, creation); href != "/accounts#nav-new" || label != "Accounts" {
		t.Errorf("new account back = %q -> %q", label, href)
	}

	if !strings.Contains(personal, `action="/auth/signout"`) {
		t.Error("your settings page lost Sign out")
	}
}

// TestAppHeadKeepsExpiryOnPhones: an app page's phone heading replaces
// only the app's name; a temporary app's Keep form is still in the head.
func TestAppHeadKeepsExpiryOnPhones(t *testing.T) {
	p := page{
		Account: &Account{Name: "shop", Sqid: "bab"}, Nav: "/a/shop", Base: "/a/bab",
		AppName: "web", ActiveTab: "logs", ExpiresAt: time.Now().Add(time.Hour), CSRF: "tok",
	}
	var out strings.Builder
	if err := templates.ExecuteTemplate(&out, "appnav", p); err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(out.String(), "<nav")
	for _, need := range []string{`<h1><span class="wide-title">web</span><span class="mobile-title">Logs</span></h1>`,
		`action="/a/bab/apps/web/keep"`, `>Keep this app</button>`} {
		if !strings.Contains(head, need) {
			t.Errorf("the app head lacks %q:\n%s", need, head)
		}
	}
}

func TestPhoneViewStyle(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/apps/kass"))
	if blk := cssBlock(t, body, `body[data-view="page"] .tabs, body[data-view="page"] .settings-nav`); !strings.Contains(blk, "display: none") {
		t.Errorf("a phone page still shows the tabs and settings nav: %s", blk)
	}
	if blk := cssBlock(t, body, "body[data-view] header :is(.switcher, .brand, .account-links)"); !strings.Contains(blk, "display: none") {
		t.Errorf("a phone account page still shows the header nav: %s", blk)
	}
	for sel, height := range map[string]string{".index-nav a": "3.75rem", ".mobile-back a": "2.75rem"} {
		if blk := cssBlock(t, body, sel); !strings.Contains(blk, "min-height: "+height) {
			t.Errorf("%s is missing its %s minimum touch target: %s", sel, height, blk)
		}
	}
}

// One header carries the way back on the left and the profile menu on the
// right: the back link is inside it, not a strip after it, and the one
// Sign out form lives in the menu behind the signed-in address.
func TestHeaderHoldsBackAndProfile(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	_, _, body := get(t, c, fx.u("/apps/kass"))
	head, rest, ok := strings.Cut(body, "</header>")
	if !ok {
		t.Fatal("no <header>")
	}
	if !mobileBackRE.MatchString(head) || mobileBackRE.MatchString(rest) {
		t.Errorf("the back link is not inside the header only:\n%s", head)
	}
	if n := strings.Count(body, `action="/auth/signout"`); n != 1 {
		t.Errorf("%d sign out forms, want 1", n)
	}
	for _, need := range []string{
		`<details class="profile" id="profile">`,
		`<summary aria-label="`,
		`<a class="addr" href="/settings">`,
		`name="csrf" value="` + csrfToken(csrf) + `"`,
		`<script data-profile-menu>`,
	} {
		if !strings.Contains(head+rest, need) {
			t.Errorf("the page lacks %q", need)
		}
	}
	if !strings.Contains(head, `class="profile"`) || !strings.Contains(head, "Sign out") {
		t.Errorf("the profile menu is outside the header:\n%s", head)
	}

	status, _, out := get(t, newBrowser(t), fx.ts.URL+"/")
	if status != http.StatusOK {
		t.Fatalf("signed-out home = %d", status)
	}
	if strings.Contains(out, `class="profile"`) || strings.Contains(out, "/auth/signout") {
		t.Error("a signed-out page shows the profile menu")
	}
}

func equalRows(a, b []indexRow) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
