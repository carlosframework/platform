package console

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

func TestSectionOf(t *testing.T) {
	for p, want := range map[string]string{
		"/":                       "/",
		"/ai.html":                "/",
		"/faq/":                   "/faq/",
		"/blog/":                  "/blog/",
		"/blog/deshittification/": "/blog/",
		"/posts/27.html":          "/posts/",
		analytics.OtherKey:        analytics.OtherKey,
	} {
		if got := sectionOf(p); got != want {
			t.Errorf("sectionOf(%q) = %q, want %q", p, got, want)
		}
	}
}

// Pages group by top folder, biggest first; a folder holding only its own
// index joins the top level; each page of a multi-day window has a line.
func TestBuildPageSections(t *testing.T) {
	pages := map[string]int64{"/": 20, "/faq/": 2, "/ai.html": 1, "/blog/": 1, "/blog/a/": 12, "/blog/b/": 4}
	for i := 1; i <= 30; i++ {
		pages[fmt.Sprintf("/posts/%d.html", i)] = 1
	}
	days := []analytics.DaySummary{{Date: "2026-10-28", Pages: map[string]int64{"/blog/a/": 2}}, {Date: "2026-10-29", Pages: map[string]int64{"/blog/a/": 10}}}
	secs := buildPageSections(analytics.Summary{Pages: pages, Days: days}, true)
	if len(secs) != 3 || secs[0].Name != "/posts/" || secs[1].Name != "/" || secs[2].Name != "/blog/" {
		t.Fatalf("sections = %v", sectionNames(secs))
	}
	// The biggest group is open even with more than 10 pages; others that
	// size start closed.
	if secs[0].Count != 30 || secs[0].Views != 30 || !secs[0].Open {
		t.Errorf("/posts/ = %d pages %d views open %v, want 30, 30, open", secs[0].Count, secs[0].Views, secs[0].Open)
	}
	top := secs[1]
	if top.Label != "Top level" || top.Count != 3 || top.Pages[0].Path != "/" {
		t.Errorf("top level = %+v", top)
	}
	blog := secs[2]
	if blog.Count != 3 || blog.Pages[0].Path != "/blog/a/" || blog.Pages[0].Spark != "0,12.2 60,1" {
		t.Errorf("/blog/ = %+v", blog)
	}
	if one := buildPageSections(analytics.Summary{Pages: pages, Days: days[:1]}, false); one[2].Pages[0].Spark != "" {
		t.Error("a one-day view drew a line")
	}
}

// The overflow row is unattributed views, not a page: it stays its own
// group, last, however small, and never joins the top level.
func TestBuildPageSectionsKeepsOverflowLast(t *testing.T) {
	secs := buildPageSections(analytics.Summary{Pages: map[string]int64{"/blog/a": 1, analytics.OtherKey: 100}}, false)
	if len(secs) != 2 || secs[0].Name != "/blog/" || secs[1].Name != analytics.OtherKey || secs[1].Label != "Everything else" {
		t.Fatalf("sections = %v", sectionNames(secs))
	}
}

func sectionNames(secs []pageSection) []string {
	var out []string
	for _, s := range secs {
		out = append(out, s.Name)
	}
	return out
}

// The tab shows 25 pages and a link to all of them; the pages view lists
// every page by group, with a filter, and its period links keep the view.
// Named events are gone from the tab. Past 25 referrers the tab counts the
// rest (a page that once failed to render: ReferersMore was an int handed
// to the int64 count func).
func TestAnalyticsPagesView(t *testing.T) {
	fx, _ := instanceFixture(t, "code-analytics-pages")
	when := seedTime()
	m := analytics.NewMeter(t.TempDir(), "box1", func() time.Time { return when })
	for i := 0; i < 30; i++ {
		m.Observe(analytics.Obs{Acct: release.OpsAccount, App: "titogo", Host: "titogo.example.com", Method: "GET", Status: 200,
			ContentType: "text/html", Path: fmt.Sprintf("/posts/%d.html", i), UA: "Mozilla/5.0 Safari", ClientIP: fmt.Sprintf("203.0.113.%d", i),
			RefererHost: fmt.Sprintf("ref%d.example.net", i), When: when})
	}
	for k, ds := range m.Drain() {
		for _, d := range ds {
			if err := analytics.UpsertDay(context.Background(), fx.rel, k.Acct, k.App, d); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := telemetry.Update(context.Background(), fx.rel, telemetry.AppKey(fx.sqid, "titogo"), func(st *telemetry.Settings) {
		st.Analytics = &telemetry.Analytics{Count: telemetry.CountEdge}
	}); err != nil {
		t.Fatal(err)
	}
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-analytics-pages-browser")

	status, _, body := get(t, c, fx.u("/apps/titogo/analytics?range=7d"))
	if status != 200 {
		t.Fatalf("tab = %d: %.300s", status, body)
	}
	if !strings.Contains(body, "5 more referrers not shown.") {
		t.Error("tab does not count the referrers past 25")
	}
	if n := strings.Count(body, `<span class="an-key" title="/posts/`); n != topRows {
		t.Errorf("tab shows %d pages, want %d", n, topRows)
	}
	if !strings.Contains(body, `href="?range=7d&amp;show=pages">See all 30 pages</a>`) {
		t.Error("tab has no See all link")
	}
	if strings.Contains(body, "Named events") {
		t.Error("tab still shows Named events")
	}

	_, _, body = get(t, c, fx.u("/apps/titogo/analytics?range=7d&show=pages"))
	for _, want := range []string{"All pages", `data-section="/posts/"`, "30 pages", `data-filter`, `href="?range=7d">Back to the summary</a>`,
		`href="?range=30d&show=pages"`, `data-path="/posts/29.html"`} {
		if !strings.Contains(body, want) {
			t.Errorf("pages view missing %q", want)
		}
	}
	if n := strings.Count(body, `<li data-path="/posts/`); n != 30 {
		t.Errorf("pages view lists %d pages, want 30", n)
	}
	// The live door answers the pages view too.
	status, _, live := get(t, c, fx.u("/apps/titogo/analytics/live?view=tab&range=7d&show=pages"))
	if status != 200 || !strings.Contains(live, "All pages") {
		t.Errorf("live pages view = %d", status)
	}
}

func TestCapRows(t *testing.T) {
	rows := make([]shareRow, 30)
	got, more := capRows(rows, 25)
	if len(got) != 25 || more != 5 {
		t.Fatalf("capRows = %d rows, %d more", len(got), more)
	}
	if got, more := capRows(rows[:3], 25); len(got) != 3 || more != 0 {
		t.Fatalf("short list = %d rows, %d more", len(got), more)
	}
}

// Browsers, devices and bots by name show once an edge counts them.
func TestAnalyticsAgentCards(t *testing.T) {
	fx, _ := instanceFixture(t, "code-analytics-agents")
	seedAnalytics(t, fx, seedTime()) // five Safari-ish views and a Googlebot
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-analytics-agents-browser")
	_, _, body := get(t, c, fx.u("/apps/titogo/analytics"))
	for _, want := range []string{">Browsers</h3>", ">Devices</h3>", "Desktop", ">Bots</h3>", "Googlebot", "They are not counted as page views or visitors."} {
		if !strings.Contains(body, want) {
			t.Errorf("tab missing %q", want)
		}
	}
}
