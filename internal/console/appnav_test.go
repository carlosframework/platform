package console

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

var tabLinkRE = regexp.MustCompile(`(?s)<a\b([^>]*)>(.*?)</a>`)

// appTabLabels returns the text of every link in the app tab bar, in order,
// and the one that carries aria-current="page". It fails the test unless
// exactly one link is current.
func appTabLabels(t *testing.T, body string) (labels []string, current string) {
	t.Helper()
	const open = `<nav class="tabs" aria-label="App sections">`
	_, rest, ok := strings.Cut(body, open)
	if !ok {
		t.Fatalf("no %s in the page", open)
	}
	bar, _, ok := strings.Cut(rest, "</nav>")
	if !ok {
		t.Fatal("the app tab bar is never closed")
	}
	var currents []string
	for _, m := range tabLinkRE.FindAllStringSubmatch(bar, -1) {
		text := strings.TrimSpace(m[2])
		labels = append(labels, text)
		if strings.Contains(m[1], `aria-current="page"`) {
			currents = append(currents, text)
		}
	}
	if len(currents) != 1 {
		t.Fatalf("%d tabs carry aria-current=page (%v), want exactly one", len(currents), currents)
	}
	return labels, currents[0]
}

func TestAppTabBarIsOneLevel(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	want := []string{"Overview", "Analytics", "Running", "Releases", "Logs", "Errors", "Availability", "Protection", "Activity", "Settings"}
	for path, current := range map[string]string{
		"/apps/kass": "Overview", "/apps/kass/instances": "Running", "/apps/kass/releases": "Releases",
		"/apps/kass/logs": "Logs", "/apps/kass/errors": "Errors", "/apps/kass/availability": "Availability",
		"/apps/kass/analytics": "Analytics", "/apps/kass/protection": "Protection", "/apps/kass/activity": "Activity",
		"/apps/kass/settings": "Settings", "/apps/kass/settings/domains": "Settings",
	} {
		status, _, body := get(t, c, fx.u(path))
		if status != 200 {
			t.Errorf("GET %s = %d, want 200", path, status)
			continue
		}
		labels, cur := appTabLabels(t, body)
		if !reflect.DeepEqual(labels, want) {
			t.Errorf("%s: tabs = %v, want %v", path, labels, want)
		}
		if cur != current {
			t.Errorf("%s: current tab = %q, want %q", path, cur, current)
		}
		if n := strings.Count(body, `class="tabs"`); n != 1 {
			t.Errorf("%s: %d tab bars, want 1 (no sub-tab bar)", path, n)
		}
		if strings.Contains(body, `aria-label="Logs"`) {
			t.Errorf("%s: the Logs sub-tab bar is still there", path)
		}
		if !strings.Contains(body, `/apps/kass/releases"`) {
			t.Errorf("%s: no tab links /apps/kass/releases", path)
		}
	}
}

var (
	cssCommentRE = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssRuleRE    = regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`)
	spacesRE     = regexp.MustCompile(`\s+`)
)

// cssBlock returns the declarations of the first rule in the page's <style>
// whose selector list equals selector exactly (whitespace-normalised). It
// fails the test when there is none.
func cssBlock(t *testing.T, body, selector string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, "<style>")
	if !ok {
		t.Fatal("no <style> in the page")
	}
	style, _, ok := strings.Cut(rest, "</style>")
	if !ok {
		t.Fatal("the <style> is never closed")
	}
	style = cssCommentRE.ReplaceAllString(style, "")
	for _, m := range cssRuleRE.FindAllStringSubmatch(style, -1) {
		if strings.TrimSpace(spacesRE.ReplaceAllString(m[1], " ")) == selector {
			return m[2]
		}
	}
	t.Fatalf("no CSS rule with selector %q", selector)
	return ""
}

func addKassWebRoutes(t *testing.T, fx *consoleFixture) {
	t.Helper()
	for _, h := range []string{"web-1.example.com", "web-2.example.com"} {
		fx.addRoute(t, registry.Route{Host: h, App: "kass", Account: fx.sqid, Kind: "instance", Status: "ready"})
	}
}

func TestRunningTabHeadingAndToolbar(t *testing.T) {
	fx := newConsoleFixture(t)
	addKassWebRoutes(t, fx)
	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.u("/apps/kass/instances"))
	if status != 200 {
		t.Fatalf("GET /apps/kass/instances = %d", status)
	}
	if !strings.Contains(body, "<h2>Running</h2>") || strings.Contains(body, "<h2>Instances</h2>") {
		t.Errorf("the tab's heading is not Running:\n%s", body)
	}
	head := strings.Index(body, `<div class="sectionhead">`)
	tool := strings.Index(body, `<form method="get" class="toolbar">`)
	if head < 0 || tool < head {
		t.Fatalf("heading row at %d, toolbar at %d: want the heading row first", head, tool)
	}
	row := body[head:tool]
	want := `class="btn-sm btn-secondary">` + approvedBrowserRestartCopy.AppButton + `</button>`
	if !strings.Contains(row, want) {
		t.Errorf("the heading row lacks the secondary %q button:\n%s", approvedBrowserRestartCopy.AppButton, row)
	}
	for _, need := range []string{`method="post" action="` + fx.path("/apps/kass/restart") + `"`, `name="csrf"`} {
		if !strings.Contains(row, need) {
			t.Errorf("the heading row's restart form lacks %q:\n%s", need, row)
		}
	}
	form, _, _ := strings.Cut(body[tool:], "</form>")
	for _, need := range []string{`type="search"`, `name="channel"`, `type="checkbox"`, `<button type="submit" class="btn-sm">Filter</button>`} {
		if !strings.Contains(form, need) {
			t.Errorf("the toolbar lacks %q:\n%s", need, form)
		}
	}
	// The order inside the toolbar: search, channel, checkbox, Filter.
	last := -1
	for _, need := range []string{`type="search"`, `name="channel"`, `type="checkbox"`, `>Filter</button>`} {
		i := strings.Index(form, need)
		if i < last {
			t.Errorf("toolbar order: %q comes too early", need)
		}
		last = i
	}
	total := strings.Count(body, `class="instance-address"`)
	if total < 2 {
		t.Fatalf("only %d instance rows rendered", total)
	}
	if !strings.Contains(body, fmt.Sprintf(">All %d", total)) && !strings.Contains(body, fmt.Sprintf("All %d\n", total)) {
		t.Errorf("the health line does not say All %d:\n%s", total, body)
	}
}

func TestToolbarStyle(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/apps/kass/instances"))
	for _, d := range []string{"display: flex", "align-items: center", "flex-wrap: wrap"} {
		if got := cssBlock(t, body, ".toolbar"); !strings.Contains(got, d) {
			t.Errorf(".toolbar lacks %q: %s", d, got)
		}
	}
	if got := cssBlock(t, body, ".toolbar input, .toolbar select, .toolbar button"); !strings.Contains(got, "height: 2rem") {
		t.Errorf("toolbar controls lack height: 2rem: %s", got)
	}
	if strings.Contains(body, "form.listctl") {
		t.Error("the form.listctl rule is still in the page")
	}
}

func TestRunningLeftoversNameTheTab(t *testing.T) {
	fx := newConsoleFixture(t)
	var out strings.Builder
	p := page{Nav: "/a/bab", AppName: "shop", MismatchCopy: approvedMismatchCopy, AccountReview: AccountReview{NoInstances: true}}
	if err := templates.ExecuteTemplate(&out, "accountreviewbanner", p); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `/apps/shop/instances">Running</a>`) {
		t.Errorf("the banner's link does not say Running:\n%s", out.String())
	}

	c := signInPaul(t, fx)
	_, _, byo := get(t, c, fx.u("/fleet/byo"))
	flat := strings.TrimSpace(spacesRE.ReplaceAllString(strings.ReplaceAll(strings.ReplaceAll(byo, "<code>", ""), "</code>", ""), " "))
	const c16 = "The box appears on your fleet page within minutes. It reports in on a heartbeat, so the page does not update instantly. From there, place an app on it with carlos apps place, or in the app's Settings under Placement."
	if !strings.Contains(flat, c16) || strings.Contains(flat, "Instances tab") {
		t.Errorf("fleet/byo lacks the NAV-C16 text or still names the Instances tab:\n%s", flat)
	}

	addKassWebRoutes(t, fx)
	_, _, one := get(t, c, fx.u("/apps/kass/instances/web-1.example.com"))
	if !strings.Contains(one, ">Running</a>") {
		t.Errorf("the instance page's back link does not say Running:\n%s", one)
	}
}

func TestLogsToolbar(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	// The Analytics tab's period picker is three links, not a filter form
	// (TestAnalyticsTabOffState*), so it is not one of the toolbars here.
	for _, tab := range []string{"logs", "errors", "availability"} {
		status, _, body := get(t, c, fx.u("/apps/kass/"+tab))
		if status != 200 {
			t.Fatalf("GET /apps/kass/%s = %d", tab, status)
		}
		if strings.Contains(body, `<form method="get" class="small"`) {
			t.Errorf("%s: the filter form still has class small", tab)
		}
		at := strings.Index(body, `<form method="get" class="toolbar"`)
		if at < 0 {
			t.Fatalf("%s: no toolbar form", tab)
		}
		form, _, _ := strings.Cut(body[at:], "</form>")
		buttons := 0
		for _, part := range strings.Split(form, "<button")[1:] {
			buttons++
			tag, _, _ := strings.Cut(part, ">")
			_, class, _ := strings.Cut(tag, `class="`)
			class, _, _ = strings.Cut(class, `"`)
			classes := strings.Fields(class)
			if !slices.Contains(classes, "btn-sm") {
				t.Errorf("%s: button <button%s> lacks class btn-sm", tab, tag)
			}
			// Filter is the form's one action; the rest are secondary.
			follow := strings.Contains(tag, `id="log-follow"`) || strings.Contains(tag, `id="log-pause"`)
			if follow != slices.Contains(classes, "btn-secondary") {
				t.Errorf("%s: button <button%s> secondary = %v, want %v", tab, tag, !follow, follow)
			}
		}
		if buttons == 0 {
			t.Errorf("%s: the toolbar has no buttons", tab)
		}
		if tab != "logs" {
			continue
		}
		for _, need := range []string{`id="logs-filter"`, `data-url=`, `data-cursor=`, `id="log-follow"`, `id="log-pause"`, `name="host"`, `name="stream"`, `name="since"`, `name="level"`, `name="text"`} {
			if !strings.Contains(body[at:at+len(form)], need) {
				t.Errorf("logs: the form lost %q", need)
			}
		}
		if !strings.Contains(form, `id="logs-filter"`) {
			t.Errorf("logs: the toolbar form is not the #logs-filter form")
		}
		before, _, _ := strings.Cut(form, `<select name="level">`)
		label := before[strings.LastIndex(before, "<label>")+len("<label>"):]
		if got := strings.TrimSpace(label); got != "Level" {
			t.Errorf("logs: level label = %q, want the approved NAV-C50 %q", got, "Level")
		}
		if n := strings.Count(form, "All levels"); n != 1 {
			t.Errorf("logs: %q appears %d times in the form, want once (the first option)", "All levels", n)
		}
		level, _, _ := strings.Cut(form[strings.Index(form, `<select name="level">`):], "</select>")
		if first := strings.Index(level, "<option"); !strings.Contains(level[first:], ">All levels</option>") ||
			strings.Index(level[first:], "All levels") > strings.Index(level[first:], `value="debug"`) {
			t.Errorf("logs: All levels is not the first level option:\n%s", level)
		}
	}
}

// pageHeadBefore reports whether the pagehead div opens before the first
// <h1> in body, so the heading sits inside it.
func pageHeadBefore(body, h1 string) bool {
	head := strings.Index(body, `<div class="pagehead">`)
	at := strings.Index(body, h1)
	return head >= 0 && at > head
}

func TestPageHeadsOnAccountPages(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("AccountBySqid = %v %v", acct, err)
	}
	eyebrow := `<p class="eyebrow">Account · ` + acct.Name + `</p>`

	status, _, body := get(t, c, fx.u("/"))
	if status != 200 {
		t.Fatalf("GET / = %d", status)
	}
	// The Apps page's heading is how the apps are doing (appsHead).
	if n := strings.Count(body, "<h1>"); n != 1 || !pageHeadBefore(body, "<h1>") {
		t.Errorf("Apps page has %d headings, or none in the page head:\n%s", n, body)
	}

	fx2, c2, _ := trashPageFixture(t)
	status, _, body = get(t, c2, fx2.u("/trash"))
	if status != 200 {
		t.Fatalf("GET /trash = %d", status)
	}
	if !pageHeadBefore(body, "<h1>Trash</h1>") || !strings.Contains(body, eyebrow) {
		t.Errorf("Trash page lacks the page head or the eyebrow %q:\n%s", eyebrow, body)
	}

	status, _, body = get(t, c, fx.ts.URL+"/accounts/new")
	if status != 200 {
		t.Fatalf("GET /accounts/new = %d", status)
	}
	if !pageHeadBefore(body, "<h1>New account</h1>") || !strings.Contains(body, `<p class="eyebrow">Accounts</p>`) {
		t.Errorf("New account page lacks the page head or the Accounts eyebrow:\n%s", body)
	}
	if !strings.Contains(navSpace(body), "you can invite teammates from the account's Team page.") {
		t.Errorf("the New account help text does not say Team:\n%s", body)
	}
}

func TestAccountSettingsFormsUseSettingsRow(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.CreateAccount(42, "cdef", "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.ts.URL+"/a/cdef/settings")
	if status != 200 {
		t.Fatalf("GET /a/cdef/settings = %d:\n%s", status, body)
	}
	_, main, _ := strings.Cut(body, "<main>")
	if strings.Contains(main, `class="signin"`) {
		t.Errorf("account settings still has a signin-style form:\n%s", main)
	}
	for _, want := range []string{
		`<form class="settings-row" method="post" action="/a/cdef/delete">`,
		`class="btn-sm btn-danger">Delete account</button>`,
		`<form class="settings-row" method="post" action="/a/cdef/services/new">`,
		`class="btn-sm">Mint credential</button>`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("account settings lacks %q:\n%s", want, main)
		}
	}

	// The two telemetry forms render only where the bucket can read the
	// account's settings file, and the test store's dirstore refuses that key,
	// so read them from the template source.
	raw, err := os.ReadFile("templates/account_settings.html")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if strings.Contains(src, `class="signin"`) {
		t.Error("account_settings.html still has a signin-style form")
	}
	for _, want := range []string{
		`<form class="settings-row" method="post" action="{{.Base}}/errors/level">`,
		`<form class="settings-row" method="post" action="{{.Base}}/analytics/setting">`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("account_settings.html lacks %q", want)
		}
	}
	if n := strings.Count(src, `class="btn-sm">Save</button>`); n != 2 {
		t.Errorf("%d small Save buttons, want 2", n)
	}
}

func TestHeaderWrapsOnNarrowScreens(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.u("/apps/kass"))
	if status != 200 {
		t.Fatalf("GET /apps/kass = %d", status)
	}
	for _, sel := range []string{"header", "header nav"} {
		if blk := cssBlock(t, body, sel); !strings.Contains(blk, "flex-wrap: wrap") {
			t.Errorf("%s does not wrap: %s", sel, blk)
		}
	}
}
