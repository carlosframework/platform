package console

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/telemetry"
)

func TestParseAnalyticsQuery(t *testing.T) {
	now := time.Date(2026, 10, 29, 15, 0, 0, 0, time.UTC)
	for raw, want := range map[string]analyticsQuery{
		"":                          {Range: rangeToday},
		"range=7d":                  {Range: range7d},
		"range=bogus":               {Range: rangeToday},
		"date=2026-10-28":           {Range: rangeDay, Date: "2026-10-28"},
		"date=2026-09-30":           {Range: rangeDay, Date: "2026-09-30"}, // the 30-day window's first day
		"date=2026-09-29":           {Range: rangeToday},                   // past the window
		"date=2026-09-29&range=30d": {Range: range30d},                     // falls back to the range
		"date=2026-10-29":           {Range: rangeToday},                   // today is the today range
		"date=2026-10-30":           {Range: rangeToday},                   // the future is not a day
		"date=2026-10-28T00:00":     {Range: rangeToday},
		"date=2026-1-2":             {Range: rangeToday},
	} {
		v, _ := url.ParseQuery(raw)
		if got := parseAnalyticsQuery(v, now); got != want {
			t.Errorf("parseAnalyticsQuery(%q) = %+v, want %+v", raw, got, want)
		}
	}
}

func TestDayNeighbours(t *testing.T) {
	now := time.Date(2026, 10, 29, 15, 0, 0, 0, time.UTC)
	for date, want := range map[string][2]string{
		"2026-10-28": {"2026-10-27", rangeToday},
		"2026-10-20": {"2026-10-19", "2026-10-21"},
		"2026-09-30": {"", "2026-10-01"},
	} {
		if p, n := dayNeighbours(date, now); p != want[0] || n != want[1] {
			t.Errorf("dayNeighbours(%s) = %q %q, want %q %q", date, p, n, want[0], want[1])
		}
	}
}

// A daily chart's columns open their day; today's opens the today range; an
// hourly chart opens nothing.
func TestLinkChartDays(t *testing.T) {
	now := time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)
	days := []analytics.DaySummary{{Date: "2026-10-28", PV: 3}, {Date: "2026-10-29", PV: 1}}
	c := buildTrafficChart(range7d, analytics.Summary{Days: days}, now)
	linkChartDays(c, "/a/shop/apps/site/analytics", "", now)
	if c.Cols[0].Href != "/a/shop/apps/site/analytics?date=2026-10-28" || c.Cols[1].Href != "/a/shop/apps/site/analytics?range=today" {
		t.Fatalf("hrefs = %q %q", c.Cols[0].Href, c.Cols[1].Href)
	}
	p := buildTrafficChart(range7d, analytics.Summary{Days: days}, now)
	linkChartDays(p, "/a/shop/apps/site/analytics", showPages, now)
	if p.Cols[0].Href != "/a/shop/apps/site/analytics?date=2026-10-28&show=pages" || p.Cols[1].Href != "/a/shop/apps/site/analytics?range=today&show=pages" {
		t.Fatalf("pages hrefs = %q %q", p.Cols[0].Href, p.Cols[1].Href)
	}
	var d analytics.DaySummary
	d.Date, d.Hours[9] = "2026-10-29", 2
	h := buildTrafficChart(rangeToday, analytics.Summary{Days: []analytics.DaySummary{d}}, now)
	linkChartDays(h, "/a/shop/apps/site/analytics", "", now)
	for _, col := range h.Cols {
		if col.Href != "" {
			t.Fatalf("an hourly column links to %q", col.Href)
		}
	}
}

// The live door answers the tab's or the card's numbers part, marked so the
// page's script will use it, to a member; through the memo, so a second
// refresh within the minute reads no day file.
func TestAnalyticsLiveDoor(t *testing.T) {
	fx, _ := instanceFixture(t, "code-analytics-live")
	seedAnalytics(t, fx, seedTime())
	if err := telemetry.Update(context.Background(), fx.rel, telemetry.AppKey(fx.sqid, "titogo"), func(st *telemetry.Settings) {
		st.Analytics = &telemetry.Analytics{Count: telemetry.CountEdge}
	}); err != nil {
		t.Fatal(err)
	}
	cs := &analyticsCountStore{Store: fx.rel}
	fx.srv.cfg.Releases = cs
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-analytics-live-browser")

	res, err := c.Get(fx.u("/apps/titogo/analytics/live?view=tab&range=7d"))
	if err != nil {
		t.Fatal(err)
	}
	body := readBody(t, res)
	if res.StatusCode != http.StatusOK || res.Header.Get("X-Carlos-Live") != "1" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("live tab = %d live=%q cache=%q", res.StatusCode, res.Header.Get("X-Carlos-Live"), res.Header.Get("Cache-Control"))
	}
	for _, want := range []string{"<dt>Page views</dt>", "<dd>5</dd>", "Updated ", `class="an-chart an-chart-day an-chart-week"`} {
		if !strings.Contains(body, want) {
			t.Errorf("live tab missing %q", want)
		}
	}
	if !strings.Contains(body, "/analytics?range=today") {
		t.Error("today's column does not open the today range")
	}
	if strings.Contains(body, "<html") || strings.Contains(body, "an-off") || !strings.Contains(body, `<nav class="an-range" aria-label="Period">`) {
		t.Error("live answer carries page chrome, or lacks its period row")
	}
	before := cs.dayReads()
	res, err = c.Get(fx.u("/apps/titogo/analytics/live?view=tab&range=7d"))
	if err != nil {
		t.Fatal(err)
	}
	readBody(t, res)
	if got := cs.dayReads() - before; got != 0 {
		t.Errorf("second refresh within the minute read %d day files, want 0 (memo)", got)
	}

	res, err = c.Get(fx.u("/apps/titogo/analytics/live?view=card"))
	if err != nil {
		t.Fatal(err)
	}
	if body := readBody(t, res); res.StatusCode != 200 || !strings.Contains(body, `class="an-chart an-chart-day an-chart-week"`) || strings.Contains(body, "Top pages") {
		t.Errorf("live card = %d, want the card body only", res.StatusCode)
	}

	// Signed out: no live answer, so the script keeps what it shows.
	anon := newBrowser(t)
	res, err = anon.Get(fx.u("/apps/titogo/analytics/live?view=tab"))
	if err != nil {
		t.Fatal(err)
	}
	readBody(t, res)
	if res.StatusCode == http.StatusOK || res.Header.Get("X-Carlos-Live") == "1" {
		t.Errorf("signed-out live = %d live=%q, want no live answer", res.StatusCode, res.Header.Get("X-Carlos-Live"))
	}
	// An app the account does not have: 404, as every app door answers.
	if status, _, _ := get(t, c, fx.u("/apps/nosuch/analytics/live?view=tab")); status != http.StatusNotFound {
		t.Errorf("live for an unknown app = %d, want 404", status)
	}
}

// ?date= opens one day: its hours, the day's name, its neighbours, and no
// terminal hint (the CLI has no day view).
func TestAnalyticsTabDayView(t *testing.T) {
	fx, _ := instanceFixture(t, "code-analytics-day")
	yesterday := seedTime().AddDate(0, 0, -1)
	seedAnalytics(t, fx, yesterday)
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-analytics-day-browser")
	date := yesterday.Format("2006-01-02")
	status, _, body := get(t, c, fx.u("/apps/titogo/analytics?date="+date))
	if status != http.StatusOK {
		t.Fatalf("day view = %d", status)
	}
	for _, want := range []string{`class="an-chart an-chart-hour"`, fmtDate(date, "Mon 2 Jan 2006") + " UTC", "Previous day", `href="?range=today">Next day`, "Estimated.", "<dd>5</dd>"} {
		if !strings.Contains(body, want) {
			t.Errorf("day view missing %q", want)
		}
	}
	if strings.Contains(body, "carlos analytics --app") {
		t.Error("day view shows a terminal hint the CLI cannot follow")
	}
	if strings.Contains(body, `aria-current="page">Today`) {
		t.Error("day view marks Today as the current period")
	}
}

// One tooltip at a time: the rule that hides a focused column's tip while
// another is hovered is in the stylesheet.
func TestOneTooltipAtATime(t *testing.T) {
	fx, _ := instanceFixture(t, "code-analytics-onetip")
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-analytics-onetip-browser")
	_, _, body := get(t, c, fx.u("/apps/titogo/analytics"))
	if !strings.Contains(body, ".an-cols:hover .an-col:focus:not(:hover) .an-tip { display: none; }") {
		t.Fatal("the one-tooltip rule is missing from the page's styles")
	}
}

func readBody(t *testing.T, res *http.Response) string {
	t.Helper()
	defer res.Body.Close()
	var b strings.Builder
	buf := make([]byte, 32<<10)
	for {
		n, err := res.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return b.String()
}

// Concurrent misses on one key make one read: the live door's budget is one
// read a minute per app and view, however many tabs refresh at once.
func TestAnalyticsMemoCoalescesConcurrentMisses(t *testing.T) {
	var m analyticsMemo
	now := time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)
	var reads atomic.Int32
	release := make(chan struct{})
	read := func() (analytics.Summary, error) {
		reads.Add(1)
		<-release
		return analytics.Summary{PV: 9}, nil
	}
	var wg sync.WaitGroup
	got := make([]int64, 8)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sum, err := m.load(context.Background(), "k", now, read)
			if err != nil {
				t.Error(err)
			}
			got[i] = sum.PV
		}(i)
	}
	time.Sleep(50 * time.Millisecond) // let every caller arrive while the read runs
	close(release)
	wg.Wait()
	if n := reads.Load(); n != 1 {
		t.Fatalf("8 concurrent misses made %d reads, want 1", n)
	}
	for i, pv := range got {
		if pv != 9 {
			t.Fatalf("caller %d got %d, want the shared read's 9", i, pv)
		}
	}
	// A waiter gives up with its own context.
	block := make(chan struct{})
	defer close(block)
	go m.load(context.Background(), "slow", now, func() (analytics.Summary, error) { <-block; return analytics.Summary{}, nil })
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := m.load(ctx, "slow", now, read); err == nil {
		t.Fatal("a waiter outlived its context")
	}
}

// The page script never refreshes closer than a minute apart, whatever asks
// (the interval, or coming back to the tab).
func TestAnalyticsScriptRefreshesAtMostOnceAMinute(t *testing.T) {
	fx, _ := instanceFixture(t, "code-analytics-script")
	seedAnalytics(t, fx, seedTime())
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-analytics-script-browser")
	_, _, body := get(t, c, fx.u("/apps/titogo/analytics"))
	if !strings.Contains(body, "if (Date.now() - lastRun < 55000) return;") {
		t.Fatal("the refresh's minimum interval is missing")
	}
}
