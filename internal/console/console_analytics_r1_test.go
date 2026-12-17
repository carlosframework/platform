package console

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

// shopFixture is the signed-in owner of account "shop" with apps web and
// preview, shared by the release 1 analytics tests.
type shopFixture struct {
	fx         *consoleFixture
	c          *http.Client
	csrf, sqid string
}

func newShopFixture(t *testing.T) *shopFixture {
	t.Helper()
	fx := newConsoleFixture(t)
	now := time.Now()
	sqid := accountSqid(4242)
	if err := fx.st.CreateAccount(4242, sqid, "shop", "you@example.com", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(4242, "web", "you@example.com", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateTemporaryAppIn(4242, "preview", "you@example.com", now, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	c, csrf := signInAs(t, fx, "you@example.com", "code-shop-r1")
	return &shopFixture{fx: fx, c: c, csrf: csrf, sqid: sqid}
}

func (s *shopFixture) u(p string) string { return s.fx.ts.URL + "/a/" + s.sqid + p }

// analyticsOn turns counting on for one app of the shop.
func (s *shopFixture) analyticsOn(t *testing.T, app string) {
	t.Helper()
	if err := telemetry.Update(context.Background(), s.fx.rel, telemetry.AppKey(s.sqid, app), func(st *telemetry.Settings) {
		st.Analytics = &telemetry.Analytics{Count: telemetry.CountEdge}
	}); err != nil {
		t.Fatal(err)
	}
}

// seedAppAnalytics is seedAnalytics for sqid/app: five HTML page views of
// /pricing from five addresses and one crawler hit, with no event.
func seedAppAnalytics(t *testing.T, fx *consoleFixture, sqid, app string, when time.Time) {
	t.Helper()
	host := app + ".example.com"
	m := analytics.NewMeter(t.TempDir(), "box1", func() time.Time { return when })
	for i := 0; i < 5; i++ {
		m.Observe(analytics.Obs{Acct: sqid, App: app, Host: host, Method: "GET", Status: 200,
			ContentType: "text/html", Path: "/pricing", RefererHost: "news.example.org", UA: "Mozilla/5.0 Safari",
			ClientIP: "203.0.113." + strconv.Itoa(i), Bytes: 1000, When: when})
	}
	m.Observe(analytics.Obs{Acct: sqid, App: app, Host: host, Method: "GET", Status: 200,
		ContentType: "text/html", Path: "/", UA: "Googlebot/2.1", ClientIP: "1.1.1.1", Bytes: 500, When: when})
	for k, ds := range m.Drain() {
		for _, d := range ds {
			if err := analytics.UpsertDay(context.Background(), fx.rel, k.Acct, k.App, d); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// analyticsFailStore refuses every read under an analytics prefix and counts
// the refusals; everything else passes through.
type analyticsFailStore struct {
	release.Store
	touched *atomic.Int32
}

var errAnalyticsRefused = errors.New("test: analytics read refused")

func (f analyticsFailStore) refuse(k string) error {
	if strings.Contains(k, "/analytics/") {
		f.touched.Add(1)
		return errAnalyticsRefused
	}
	return nil
}

func (f analyticsFailStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	if err := f.refuse(prefix); err != nil {
		return nil, err
	}
	return f.Store.ListDirs(ctx, prefix)
}

func (f analyticsFailStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := f.refuse(key); err != nil {
		return nil, "", err
	}
	return f.Store.Get(ctx, key)
}

// Open is not part of release.Store; the day reader reaches it by assertion.
func (f analyticsFailStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	if err := f.refuse(key); err != nil {
		return nil, "", err
	}
	o, ok := f.Store.(interface {
		Open(context.Context, string) (io.ReadCloser, string, error)
	})
	if !ok {
		return nil, "", errors.New("test: wrapped store cannot Open")
	}
	return o.Open(ctx, key)
}

// TestAnalyticsTabFailedReadShowsErrorAlone: the setting resolves (counting
// on), the day-file listing fails. The page shows the period links and the
// error, and nothing that reads as a count.
func TestAnalyticsTabFailedReadShowsErrorAlone(t *testing.T) {
	s := newShopFixture(t)
	s.analyticsOn(t, "web")
	seedAppAnalytics(t, s.fx, s.sqid, "web", seedTime())
	var touched atomic.Int32
	s.fx.srv.cfg.Releases = analyticsFailStore{Store: s.fx.srv.cfg.Releases, touched: &touched}
	yesterday := seedTime().AddDate(0, 0, -1).Format("2006-01-02")
	for _, q := range []string{"", "?range=7d", "?date=" + yesterday, "?range=30d&show=pages"} {
		status, _, body := get(t, s.c, s.u("/apps/web/analytics"+q))
		if status != 200 {
			t.Fatalf("%q: status %d", q, status)
		}
		for _, want := range []string{html.EscapeString(analyticsReadErr), `<nav class="an-range" aria-label="Period">`} {
			if !strings.Contains(body, want) {
				t.Errorf("%q: missing %q", q, want)
			}
		}
		// The refresh script names the attribute too, so only markup counts.
		if strings.Contains(scriptRE.ReplaceAllString(body, ""), "data-live") {
			t.Errorf("%q: the failed page has a part the script would refresh", q)
		}
		for _, bad := range []string{`class="an-figures"`, "<dt>Page views</dt>", `class="an-chart`, "No page views", strings.Split(botShareText, "{share}")[0], `class="an-chart-head"`,
			`class="an-live"`, "Top pages", "All pages", "Turn on analytics", "Analytics is off for this app."} {
			if strings.Contains(body, bad) {
				t.Errorf("%q: body has %q", q, bad)
			}
		}
	}
	if touched.Load() == 0 {
		t.Error("the store was never asked for analytics data")
	}
}

var scriptRE = regexp.MustCompile(`(?s)<script\b.*?</script>`)

// TestAnalyticsLiveFailedRead: a failed read answers the minute refresh
// with a 503 and without the header the page's script needs, so the script
// keeps the figures it already shows.
func TestAnalyticsLiveFailedRead(t *testing.T) {
	s := newShopFixture(t)
	s.analyticsOn(t, "web")
	seedAppAnalytics(t, s.fx, s.sqid, "web", seedTime())
	var touched atomic.Int32
	s.fx.srv.cfg.Releases = analyticsFailStore{Store: s.fx.srv.cfg.Releases, touched: &touched}
	for _, q := range []string{"view=tab&range=7d", "view=card"} {
		before := touched.Load()
		res, err := s.c.Get(s.u("/apps/web/analytics/live?" + q))
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, res)
		if res.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("%s: status %d, want 503", q, res.StatusCode)
		}
		if v, ok := res.Header["X-Carlos-Live"]; ok {
			t.Errorf("%s: a failed read carries X-Carlos-Live %q", q, v)
		}
		for _, bad := range []string{"an-figures", "Page views", "an-chart", "<dd>", "Updated "} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: body has %q", q, bad)
			}
		}
		if touched.Load() == before {
			t.Errorf("%s: the store was never asked for analytics data", q)
		}
	}
}

func TestOverviewTrafficSitsUnderStatus(t *testing.T) {
	s := newShopFixture(t)
	// A fresh app without any traffic omits the empty dashboard.
	seedAppAnalytics(t, s.fx, s.sqid, "web", seedTime())
	status, _, body := get(t, s.c, s.u("/apps/web"))
	if status != 200 {
		t.Fatalf("status %d", status)
	}
	st := strings.Index(body, `aria-label="App status"`)
	tr := strings.Index(body, `id="an-overview-head"`)
	vs := strings.Index(body, `aria-label="Vital statistics"`)
	if !(0 <= st && st < tr && tr < vs) {
		t.Fatalf("want status < traffic < vitals, got %d %d %d", st, tr, vs)
	}
	if fl := strings.Index(body, `class="flow"`); fl >= 0 && fl < tr {
		t.Fatalf("release flow (%d) before traffic card (%d)", fl, tr)
	}
	if n := strings.Count(body, `id="an-overview-head"`); n != 1 {
		t.Fatalf("traffic card appears %d times", n)
	}
}

// TestAppRowsLinkToAnalytics: through the fixture. The list renders the
// links without touching analytics, and the link opens a working page.
func TestAppRowsLinkToAnalytics(t *testing.T) {
	s := newShopFixture(t)
	// Star web (never deployed) so it sits in Starred.
	postForm(t, s.c, s.u("/apps/web/star"), url.Values{"csrf": {s.csrf}, "starred": {"true"}})
	var touched atomic.Int32
	real := s.fx.srv.cfg.Releases
	s.fx.srv.cfg.Releases = analyticsFailStore{Store: real, touched: &touched}
	status, _, home := get(t, s.c, s.u("/"))
	if status != http.StatusOK || touched.Load() != 0 {
		t.Fatalf("status=%d, analytics reads=%d", status, touched.Load())
	}
	c := approvedAppListCopy
	for _, want := range []string{
		`/apps/web/analytics" aria-label="` + c.AnalyticsFor("web") + `"><svg`,
		`/apps/preview/analytics" aria-label="` + c.AnalyticsFor("preview") + `"><svg`,
		`aria-label="` + c.UnstarFor("web") + `"`,
		`aria-label="` + c.StarFor("preview") + `"`,
	} {
		if !strings.Contains(home, want) {
			t.Fatalf("Apps page lacks %s", want)
		}
	}
	s.fx.srv.cfg.Releases = real
	m := regexp.MustCompile(`href="([^"]+/apps/web/analytics)"`).FindStringSubmatch(home)
	if m == nil {
		t.Fatal("no analytics link for web")
	}
	status, _, page := get(t, s.c, s.fx.ts.URL+m[1])
	if status != http.StatusOK || !strings.Contains(page, "Analytics is off for this app.") || !strings.Contains(page, "Turn on analytics") {
		t.Fatalf("the link did not open the analytics page: status=%d", status)
	}
}

// TestAppListStylesAreShared: the list's CSS is in the shared sheet.
func TestAppListStylesAreShared(t *testing.T) {
	src, err := os.ReadFile("templates/apps.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "<style") {
		t.Fatal("apps.html still carries a page-local <style>")
	}
	s := newShopFixture(t)
	_, _, body := get(t, s.c, s.u("/"))
	if !strings.Contains(cssBlock(t, body, ".app-traffic path"), "var(--rst-line-strong)") {
		t.Fatal("the dashed line is not drawn in the strong line colour")
	}
	if !strings.Contains(cssBlock(t, body, ".app-traffic"), "z-index: 2") {
		t.Fatal("the graph link does not stack above the row's name link")
	}
	for _, old := range []string{".app-analytics", ".app-facts", ".app-who"} {
		if strings.Contains(body, old) {
			t.Fatalf("the stylesheet still has rules for %s", old)
		}
	}
}

// TestAppRowVersionIsCutWithItsFullTitle: a version can be a 64 character
// digest. The row keeps it on one line, cut to the space the facts leave,
// and the whole of it is the code's title.
func TestAppRowVersionIsCutWithItsFullTitle(t *testing.T) {
	s := newShopFixture(t)
	version := strings.Repeat("3f9c1ad0", 8)
	reg, err := registry.Open(s.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Upsert(registry.Route{Host: "web.example.com", Account: s.sqid, Kind: "instance", Status: "ready",
		Version: version, App: "web", Channel: "stable", Addr: "127.0.0.1:9001"}); err != nil {
		t.Fatal(err)
	}
	_, _, body := get(t, s.c, s.u("/"))
	if want := `<code title="` + version + `">` + version + `</code>`; !strings.Contains(body, want) {
		t.Errorf("Apps page lacks %s", want)
	}
	block := cssBlock(t, body, ".app-row .app-observed code")
	if !strings.Contains(block, "max-width: 100%") {
		t.Error("the version's rule lacks max-width: 100%")
	}
	cut := cssBlock(t, body, ".app-row .app-label, .app-row .app-sub a, .app-row .app-region, .app-row .app-observed, .app-row .app-observed code, .app-row .app-test")
	for _, want := range []string{"overflow: hidden", "text-overflow: ellipsis", "white-space: nowrap"} {
		if !strings.Contains(cut, want) {
			t.Errorf("the rule that cuts the row's lines lacks %q", want)
		}
	}
	// The row's link covers the row at z-index 1; a title under it never shows.
	if !strings.Contains(spacesRE.ReplaceAllString(body, " "), "@media (hover: hover) { .app-row .app-observed code { position: relative; z-index: 2; } }") {
		t.Error("the version sits under the row's link, so its title cannot show")
	}
}

// TestAppRowsStayCompactUntilTheGridFits: the row's desktop columns leave
// the app's name about 14rem only past 1040px, so the compact row holds to
// there. The page's other phone rules keep 800px.
func TestAppRowsStayCompactUntilTheGridFits(t *testing.T) {
	s := newShopFixture(t)
	_, _, body := get(t, s.c, s.u("/"))
	css := spacesRE.ReplaceAllString(body, " ")
	for _, want := range []string{
		"@media (max-width: 800px) { .app-group { margin: 20px 0; } }",
		"@media (max-width: 1040px) { .app-row { --line: max(22px, 1.375rem); grid-template-columns: 2rem minmax(0, 1fr) 10rem 4rem;",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("the stylesheet lacks %q", want)
		}
	}
}

// TestWeekAxisLabelsBreakOnNarrowPhones: on a phone the seven day labels
// ("Sat 12") break onto two centred lines, weekday over number, so
// neighbours do not touch. Only a seven day chart carries the class: a
// month's labels are a week apart.
func TestWeekAxisLabelsBreakOnNarrowPhones(t *testing.T) {
	s := newShopFixture(t)
	s.analyticsOn(t, "web")
	seedAppAnalytics(t, s.fx, s.sqid, "web", seedTime())
	const week = `class="an-chart an-chart-day an-chart-week"`
	for path, want := range map[string]bool{
		"/apps/web":                          true,
		"/apps/web/analytics?range=7d":       true,
		"/apps/web/analytics?range=30d":      false,
		"/apps/web/analytics?range=today":    false,
		"/apps/web/analytics/live?range=7d":  true,
		"/apps/web/analytics/live?view=card": true,
		"/apps/web/analytics/live?range=30d": false,
	} {
		_, _, body := get(t, s.c, s.u(path))
		if !strings.Contains(body, `class="an-chart an-chart-`) {
			t.Errorf("%s: no chart", path)
		}
		if got := strings.Contains(body, week); got != want {
			t.Errorf("%s: week chart class = %v, want %v", path, got, want)
		}
	}
	_, _, body := get(t, s.c, s.u("/apps/web"))
	css := spacesRE.ReplaceAllString(body, " ")
	want := `@media (max-width: 430px) { .an-chart-week .an-xaxis span { white-space: normal; width: min-content; text-align: center; } }`
	if !strings.Contains(css, want) {
		t.Fatalf("no narrow-phone rule breaking the week's day labels:\n%s", want)
	}
}

func TestBotShare(t *testing.T) {
	for _, c := range []struct {
		pv, bots int64
		share    string
	}{
		{0, 0, ""}, {5, 0, ""}, {5, 1, "17%"}, {1, 1, "50%"},
		{0, 3, "100%"}, {999, 1, "under 1%"}, {1, 999, "over 99%"},
	} {
		want := ""
		if c.share != "" {
			want = strings.ReplaceAll(botShareText, "{share}", c.share)
		}
		if got := botShare(c.pv, c.bots); got != want {
			t.Errorf("botShare(%d, %d) = %q, want %q", c.pv, c.bots, got, want)
		}
	}
}

// TestTrafficChartHeadingAndHint: through the fixture, counting on, the
// seed's 5 page views and 1 bot today.
func TestTrafficChartHeadingAndHint(t *testing.T) {
	s := newShopFixture(t)
	s.analyticsOn(t, "web")
	seedAppAnalytics(t, s.fx, s.sqid, "web", seedTime())
	const hint = `<p class="small an-chart-hint">Select a day to see its hours.</p>`
	_, _, week := get(t, s.c, s.u("/apps/web/analytics?range=7d"))
	for _, want := range []string{`<h3 class="an-chart-head">Page views by day</h3>`, hint, botShare(5, 1)} {
		if !strings.Contains(week, want) {
			t.Errorf("7 days: missing %q", want)
		}
	}
	_, _, today := get(t, s.c, s.u("/apps/web/analytics?range=today"))
	if !strings.Contains(today, `<h3 class="an-chart-head">Page views by hour</h3>`) {
		t.Error("today: missing the hourly heading")
	}
	if strings.Contains(today, `class="small an-chart-hint"`) {
		t.Error("today: an hourly chart has no hint")
	}
	_, _, over := get(t, s.c, s.u("/apps/web"))
	for _, want := range []string{`<h3 class="an-chart-head">Page views by day</h3>`, `class="small an-chart-hint"`} {
		if !strings.Contains(over, want) {
			t.Errorf("Overview: missing %q", want)
		}
	}
	// The heading names no zone, so the chart's accessible name does.
	for body, want := range map[string]string{week: "day", today: "hour", over: "day"} {
		if want = `role="group" aria-label="Page views per ` + want + `, UTC">`; !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for name, body := range map[string]string{"7 days": week, "today": today, "Overview": over} {
		if strings.Contains(body, `<figcaption class="visually-hidden">`) {
			t.Errorf("%s: the chart caption is still hidden", name)
		}
	}
}

// html/template writes & in an attribute as &amp;.
func TestChartDrillDownKeepsPagesView(t *testing.T) {
	s := newShopFixture(t)
	s.analyticsOn(t, "web")
	seedAppAnalytics(t, s.fx, s.sqid, "web", seedTime())
	yesterday := seedTime().AddDate(0, 0, -1).Format("2006-01-02")
	_, _, pages := get(t, s.c, s.u("/apps/web/analytics?range=30d&show=pages"))
	for _, want := range []string{
		`/apps/web/analytics?date=` + yesterday + `&amp;show=pages"`,
		`/apps/web/analytics?range=today&amp;show=pages"`,
	} {
		if !strings.Contains(pages, want) {
			t.Errorf("pages view: missing %q", want)
		}
	}
	_, _, plain := get(t, s.c, s.u("/apps/web/analytics?range=7d"))
	if !strings.Contains(plain, `/apps/web/analytics?date=`+yesterday+`"`) {
		t.Error("plain view: missing the day link")
	}
	if strings.Contains(plain, `&amp;show=pages"`) {
		t.Error("plain view: a drill-down link carries show=pages")
	}
	_, _, day := get(t, s.c, s.u("/apps/web/analytics?date="+yesterday+"&show=pages"))
	for _, want := range []string{`&show=pages">Previous day`, `&show=pages">Next day`} {
		if !strings.Contains(day, want) {
			t.Errorf("day view: missing %q", want)
		}
	}
}

func TestAppDocTitle(t *testing.T) {
	// appTitleSep is cut from between the first two, in this order.
	if sec, app := strings.Index(appTitleFormat, "{section}"), strings.Index(appTitleFormat, "{app}"); sec != 0 || app < sec {
		t.Fatalf("appTitleFormat = %q, want {section} first, then {app}", appTitleFormat)
	}
	for _, c := range []struct{ section, want string }{
		{"Analytics", "Analytics · web · shop"},
		{"", "web · shop"},
	} {
		if got := appDocTitle(c.section, "web", "shop"); got != c.want {
			t.Errorf("appDocTitle(%q, web, shop) = %q, want %q", c.section, got, c.want)
		}
	}
}

// TestAppPageTitlesNameSectionAppAccount: the browser tab on an app's pages
// runs most specific first, like the layout's other titles.
func TestAppPageTitlesNameSectionAppAccount(t *testing.T) {
	s := newShopFixture(t)
	for path, want := range map[string]string{
		"/apps/web":                "Overview · web · shop",
		"/apps/web/analytics":      "Analytics · web · shop",
		"/apps/web/releases":       deploymentsCopy.Title + " · web · shop",
		"/apps/web/settings":       "Settings · web · shop",
		"/apps/web/index":          "web · shop",
		"/apps/web/settings/index": "Settings · web · shop",
	} {
		status, _, body := get(t, s.c, s.u(path))
		if status != 200 {
			t.Errorf("%s: status %d", path, status)
			continue
		}
		if !strings.Contains(body, "<title>"+esc(want)+" · ") {
			t.Errorf("%s: title is not %q", path, want)
		}
	}
}

// TestBreakdownColumnsFitNarrowPhones: a breakdown column is never wider
// than the page, so a 320px phone does not cut off the share figures.
func TestBreakdownColumnsFitNarrowPhones(t *testing.T) {
	s := newShopFixture(t)
	_, _, body := get(t, s.c, s.u("/apps/web/analytics"))
	if !strings.Contains(cssBlock(t, body, ".an-breakdowns"), "minmax(min(20rem, 100%), 1fr)") {
		t.Fatal("the breakdown grid has a column floor wider than a 320px page")
	}
}
