package console

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

func TestHumanBytes(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0 B", 999: "999 B", 1000: "1.0 KB", 1595351: "1.6 MB", 9_949_999: "9.9 MB",
		9_950_000: "10 MB", 16_400_000: "16 MB", 999_400_000: "999 MB", 999_600_000: "1.0 GB",
		846_000_000: "846 MB", 3_200_000_000_000: "3.2 TB",
	} {
		if got := humanBytes(n); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestGroupedAndCompactCounts(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 1284: "1,284", 1234567: "1,234,567", -1234: "-1,234"} {
		if got := groupedCount(n); got != want {
			t.Errorf("groupedCount(%d) = %q, want %q", n, got, want)
		}
	}
	for n, want := range map[int64]string{5: "5", 400: "400", 1200: "1.2K", 40000: "40K", 2_000_000: "2M"} {
		if got := compactCount(n); got != want {
			t.Errorf("compactCount(%d) = %q, want %q", n, got, want)
		}
	}
	if got := plural(1, "visitor", "visitors"); got != "1 visitor" {
		t.Errorf("plural(1) = %q", got)
	}
	if got := plural(1284, "visitor", "visitors"); got != "1,284 visitors" {
		t.Errorf("plural(1284) = %q", got)
	}
}

func TestCountryLabel(t *testing.T) {
	for code, want := range map[string]string{"IE": "Ireland", "AS": "American Samoa", "GB": "United Kingdom", "MK": "North Macedonia", "ZY": "ZY"} {
		if got, _, _ := countryLabel(code); got != want {
			t.Errorf("countryLabel(%q) = %q, want %q", code, got, want)
		}
	}
	if _, flag, _ := countryLabel("IE"); flag != "\U0001F1EE\U0001F1EA" {
		t.Errorf("IE flag = %q", flag)
	}
	for _, k := range []string{"_unknown", "_other"} {
		if _, flag, muted := countryLabel(k); flag != "" || !muted {
			t.Errorf("%s: flag %q muted %v, want no flag and muted", k, flag, muted)
		}
	}
}

func TestNiceCeil(t *testing.T) {
	for v, want := range map[int64]int64{0: 1, 1: 1, 2: 2, 3: 4, 5: 5, 6: 10, 11: 20, 292: 400, 401: 500, 1000: 1000, 1001: 2000} {
		if got := niceCeil(v); got != want {
			t.Errorf("niceCeil(%d) = %d, want %d", v, got, want)
		}
	}
}

// Today's chart: hours after now are not plotted and not targets, the
// current hour is marked as still counting, and bars scale to the axis top.
func TestTrafficChartToday(t *testing.T) {
	now := time.Date(2026, 10, 28, 14, 30, 0, 0, time.UTC)
	var d analytics.DaySummary
	d.Date = "2026-10-28"
	d.Hours[9], d.Hours[14] = 3, 1
	c := buildTrafficChart(rangeToday, analytics.Summary{Days: []analytics.DaySummary{d}}, now)
	if c == nil || c.N() != 24 || c.Unit != "hour" {
		t.Fatalf("chart = %+v", c)
	}
	if !c.Cols[15].Future || c.Cols[14].Future || !c.Cols[14].Partial {
		t.Errorf("future/partial wrong: 14 %+v 15 %+v", c.Cols[14], c.Cols[15])
	}
	// Peak 3 rounds up to an axis of 4: 75% tall, ticks 0, 2, 4.
	if c.Cols[9].HPct != 75 || len(c.Ticks) != 3 || c.Ticks[2].Label != "4" {
		t.Errorf("scale: bar %v ticks %+v", c.Cols[9].HPct, c.Ticks)
	}
	if want := "28 Oct, 09:00 to 10:00 UTC: 3 page views"; c.Cols[9].Label != want {
		t.Errorf("label = %q, want %q", c.Cols[9].Label, want)
	}
	if !strings.HasSuffix(c.Cols[14].Label, "1 page view so far") {
		t.Errorf("current hour label = %q", c.Cols[14].Label)
	}
	if buildTrafficChart(rangeToday, analytics.Summary{Days: []analytics.DaySummary{{Date: "2026-10-28"}}}, now) != nil {
		t.Error("a day with nothing counted drew a chart")
	}
}

func TestTrafficChartDays(t *testing.T) {
	now := time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC)
	var days []analytics.DaySummary
	for i := 0; i < 30; i++ {
		date := now.AddDate(0, 0, i-29).Format("2006-01-02")
		days = append(days, analytics.DaySummary{Date: date, PV: int64(i + 1), Visitors: 1, Bytes: 1_600_000, Restarted: i == 3})
	}
	c := buildTrafficChart(range30d, analytics.Summary{Days: days}, now)
	if c == nil || c.N() != 30 || c.Unit != "day" {
		t.Fatalf("chart = %+v", c)
	}
	last := c.Cols[29]
	if !last.Partial || !strings.Contains(last.Label, "30 page views so far") || !strings.Contains(last.Label, "1.6 MB served") {
		t.Errorf("today's column = %+v", last)
	}
	if !c.Cols[3].Gap || c.Cols[2].Gap {
		t.Error("restart marker on the wrong day")
	}
	// Labels every seventh day back from today, so today has one.
	if got := c.XLabels[len(c.XLabels)-1]; got.Col != 30 || got.Label != "28 Oct" {
		t.Errorf("last x label = %+v", got)
	}
	if c.Cols[0].Edge != "start" || c.Cols[29].Edge != "end" || c.Cols[15].Edge != "" {
		t.Error("tooltip anchoring wrong")
	}
}

// The average leaves today out: half a day would read as a drop.
func TestAnalyticsInsights(t *testing.T) {
	now := time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC)
	days := []analytics.DaySummary{{Date: "2026-10-26", PV: 10}, {Date: "2026-10-27", PV: 30}, {Date: "2026-10-28", PV: 1}}
	got := analyticsInsights(range7d, analytics.Summary{Days: days}, now)
	want := []string{"Busiest day: Tue 27 Oct, with 30 page views.", "An average of 20 page views per day over the last 2 full days."}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("insights = %q, want %q", got, want)
	}
	if got := averageViews(2, 7); got != "0.3 page views" {
		t.Errorf("averageViews(2, 7) = %q", got)
	}
	// 14:00 is after now (10:00), so it is not a candidate: the chart does
	// not draw it either.
	var d analytics.DaySummary
	d.Date, d.Hours[9], d.Hours[14] = "2026-10-28", 2, 3
	if got := analyticsInsights(rangeToday, analytics.Summary{Days: []analytics.DaySummary{d}}, now); len(got) != 1 || got[0] != "Busiest hour so far: 09:00 UTC, with 2 page views." {
		t.Errorf("today insights = %q", got)
	}
}

func TestRestartNote(t *testing.T) {
	day := func(date string, r bool) analytics.DaySummary { return analytics.DaySummary{Date: date, Restarted: r} }
	now := time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)
	if got := restartNote([]analytics.DaySummary{day("2026-10-27", false)}, now); got != "" {
		t.Errorf("no restarts = %q", got)
	}
	if got := restartNote([]analytics.DaySummary{day("2026-10-26", true), day("2026-10-27", true)}, now); !strings.Contains(got, "Mon 26 Oct and Tue 27 Oct") {
		t.Errorf("two restarts = %q", got)
	}
	var many []analytics.DaySummary
	for i := 1; i <= 5; i++ {
		many = append(many, day("2026-10-0"+string(rune('0'+i)), true))
	}
	if got := restartNote(many, now); !strings.Contains(got, "on 5 of these days") {
		t.Errorf("five restarts = %q", got)
	}
	// One day: "today" only when it is today; a past day is named.
	if got := restartNote([]analytics.DaySummary{day("2026-10-29", true)}, now); !strings.Contains(got, "restarted today") {
		t.Errorf("today's restart = %q", got)
	}
	if got := restartNote([]analytics.DaySummary{day("2026-10-27", true)}, now); strings.Contains(got, "today") || !strings.Contains(got, "Tue 27 Oct") {
		t.Errorf("a past day's restart = %q, want it named", got)
	}
}

func TestShareRows(t *testing.T) {
	rows := shareRows(map[string]int64{"/": 300, "/a": 1, analytics.OtherKey: 400, "/b": 299}, pageLabel)
	if len(rows) != 4 || rows[0].Key != "/" || rows[3].Key != analytics.OtherKey || !rows[3].Muted || rows[3].Label != "Everything else" {
		t.Fatalf("rows = %+v", rows)
	}
	// The biggest row is the full bar even when "everything else" is bigger
	// still: bars compare rows, and the overflow row is pinned last.
	if rows[0].Share != "30%" || rows[2].Share != "<1%" || rows[3].Bar != 100 {
		t.Errorf("shares = %+v", rows)
	}
}

// The analytics day files go through the settled-day cache: a day that is
// over is read once, and a second view of 30 days reads only today's and
// yesterday's file per box. This is the request budget the tab promises.
func TestAnalyticsReadsSettledDaysOnce(t *testing.T) {
	fx, _ := instanceFixture(t, "code-analytics-cache")
	now := time.Now().UTC()
	for _, d := range []int{0, 1, 5, 20} {
		seedAnalytics(t, fx, now.Truncate(24*time.Hour).AddDate(0, 0, -d).Add(time.Hour))
	}
	cs := &analyticsCountStore{Store: fx.rel}
	fx.srv.cfg.Releases = cs
	read := func() analyticsWindow {
		win, err := fx.srv.readAnalytics(context.Background(), fx.sqid, "titogo", range30d, now)
		if err != nil {
			t.Fatal(err)
		}
		return win
	}
	first := read()
	if first.Sum.PV != 20 {
		t.Fatalf("30 days = %d page views, want 20", first.Sum.PV)
	}
	cold := cs.dayReads()
	if cold != 30 {
		t.Fatalf("cold view read %d day files, want 30 (one box, 30 days)", cold)
	}
	second := read()
	if second.Sum.PV != first.Sum.PV {
		t.Fatalf("warm view = %d page views, cold %d", second.Sum.PV, first.Sum.PV)
	}
	if warm := cs.dayReads() - cold; warm != 2 {
		t.Fatalf("warm view read %d day files, want 2 (today and yesterday)", warm)
	}
}

type analyticsCountStore struct {
	release.Store
	mu    sync.Mutex
	reads int
}

func (c *analyticsCountStore) count(key string) {
	if strings.Contains(key, "/analytics/") && strings.HasSuffix(key, ".json") {
		c.mu.Lock()
		c.reads++
		c.mu.Unlock()
	}
}

func (c *analyticsCountStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.count(key)
	return c.Store.Get(ctx, key)
}

func (c *analyticsCountStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	c.count(key)
	return release.OpenObject(ctx, c.Store, key)
}

func (c *analyticsCountStore) dayReads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

// The Overview's traffic card: the week's numbers and chart when counting is
// on, the way to turn it on when it is off.
func TestOverviewTrafficCard(t *testing.T) {
	fx, _ := instanceFixture(t, "code-analytics-overview")
	seedAnalytics(t, fx, seedTime())
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-analytics-overview-browser")
	status, _, body := get(t, c, fx.u("/apps/titogo"))
	if status != http.StatusOK {
		t.Fatalf("overview = %d", status)
	}
	for _, want := range []string{"Traffic, last 7 days", "Analytics is off for this app. These are the numbers counted while it was on.", "<dd>5</dd>", `class="an-chart an-chart-day an-chart-week"`} {
		if !strings.Contains(body, want) {
			t.Errorf("overview (off, counted) missing %q", want)
		}
	}
	if err := telemetry.Update(context.Background(), fx.rel, telemetry.AppKey(fx.sqid, "titogo"), func(st *telemetry.Settings) {
		st.Analytics = &telemetry.Analytics{Count: telemetry.CountEdge}
	}); err != nil {
		t.Fatal(err)
	}
	_, _, body = get(t, c, fx.u("/apps/titogo"))
	if strings.Contains(body, "Analytics is off") || !strings.Contains(body, "/analytics?range=7d") {
		t.Error("overview (on) still says off, or has no link to the tab")
	}
}

// A slow analytics read costs the card, not the page: the Overview renders
// once the grace runs out, with the card saying it is still loading.
func TestOverviewTrafficCardSlowRead(t *testing.T) {
	fx, _ := instanceFixture(t, "code-analytics-overview-slow")
	seedAnalytics(t, fx, seedTime())
	release := make(chan struct{})
	defer close(release)
	fx.srv.cfg.Releases = &hookStore{Store: fx.rel, onGet: func(key string) {
		if strings.Contains(key, "/analytics/") {
			<-release
		}
	}}
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-analytics-overview-slow-browser")
	start := time.Now()
	status, _, body := get(t, c, fx.u("/apps/titogo"))
	if took := time.Since(start); took >= overviewTrafficTimeout {
		t.Fatalf("overview took %v: it waited for the traffic read", took)
	}
	if status != http.StatusOK || !strings.Contains(body, "Traffic is still loading.") {
		t.Fatalf("overview = %d, want the card's still-loading line:\n%s", status, body)
	}
}

// The wait is what is left of one budget counted from the start of the
// page's reads: a page that already spent it does not wait at all.
func TestTrafficWait(t *testing.T) {
	t0 := time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC)
	for elapsed, want := range map[time.Duration]time.Duration{
		0: overviewTrafficBudget, 100 * time.Millisecond: overviewTrafficBudget - 100*time.Millisecond,
		overviewTrafficBudget: 0, 450 * time.Millisecond: 0,
	} {
		if got := trafficWait(t0, t0.Add(elapsed)); got != want {
			t.Errorf("after %v: wait %v, want %v", elapsed, got, want)
		}
	}
}

// The traffic card's memo answers for a minute, then not; a nil memo (the
// Analytics tab, the CLI) never holds anything.
func TestAnalyticsMemo(t *testing.T) {
	t0 := time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC)
	var m analyticsMemo
	m.put("k", analytics.Summary{PV: 7}, t0)
	if got, ok := m.get("k", t0.Add(59*time.Second)); !ok || got.PV != 7 {
		t.Fatalf("within the minute: %+v %v", got, ok)
	}
	if _, ok := m.get("k", t0.Add(analyticsMemoTTL)); ok {
		t.Fatal("held past its minute")
	}
	var none *analyticsMemo
	none.put("k", analytics.Summary{PV: 1}, t0)
	if _, ok := none.get("k", t0); ok {
		t.Fatal("a nil memo held something")
	}
	for i := 0; i < analyticsMemoMax+5; i++ {
		m.put(strconv.Itoa(i), analytics.Summary{}, t0.Add(time.Duration(i)*time.Millisecond))
	}
	if len(m.m) > analyticsMemoMax {
		t.Fatalf("memo holds %d entries, cap %d", len(m.m), analyticsMemoMax)
	}
}
