package console

// What the Analytics tab and the Overview's traffic card draw from one
// analyticsWindow: the chart's columns with their tooltips, the axis, the
// two insight lines and the share rows of the breakdown tables. Everything
// here is arithmetic on a Summary already read; nothing here reads the
// store.
//
// The chart is HTML, not SVG. The old SVG scaled its viewBox to the column
// it landed in, so its caption grew with the window (a 1,900 px wide page
// drew 40 px text) and its one bar filled the plot. Columns in a CSS grid
// keep text at text size at every width, and each column is a button, so
// the tooltip is reachable by pointer, keyboard and touch alike.

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
)

// trafficChart is one plotted window: a column per hour (today) or per day.
type trafficChart struct {
	Cols    []chartCol
	Ticks   []chartTick
	XLabels []chartXLabel
	// Unit is "hour" or "day", for the caption and the CSS.
	Unit string
}

// Opens reports whether any column links to a day, which is when the chart
// says so.
func (c *trafficChart) Opens() bool {
	for _, col := range c.Cols {
		if col.Href != "" {
			return true
		}
	}
	return false
}

// N is the column count, for the grid template.
func (c *trafficChart) N() int { return len(c.Cols) }

// chartCol is one column. HPct is the bar's height as a percentage of the
// plot, scaled to the axis top (the rounded-up peak), not to the peak
// itself, so the gridlines mean what their labels say.
type chartCol struct {
	Date    string   // the column's UTC day, on a daily chart
	Href    string   // where clicking the column goes (linkChartDays), "" for none
	When    string   // "14:00 to 15:00 UTC" or "Tue 27 Oct": the tooltip's first line
	Lines   []string // the tooltip's readings, value first
	Label   string   // the whole tooltip as one sentence, for aria-label
	Value   int64
	HPct    float64
	Partial bool // the current hour or today: still being counted
	Future  bool // has not happened yet: no bar and no target
	Gap     bool // the edge restarted that day: counts may be missing
	Edge    string
}

// chartTick is one horizontal gridline, Pct up from the baseline.
type chartTick struct {
	Pct   float64
	Label string
}

// chartXLabel names the column at Col (1-based, a grid column).
type chartXLabel struct {
	Col   int
	Label string
}

// buildTrafficChart lays out the window's page views. Nothing counted in the
// window returns nil: the page says so in words rather than drawing a flat
// line under an axis that tops out at one.
func buildTrafficChart(rng string, sum analytics.Summary, now time.Time) *trafficChart {
	now = now.UTC()
	var c trafficChart
	if rng == rangeToday {
		c.Unit = "hour"
		if len(sum.Days) == 0 {
			return nil
		}
		d := sum.Days[len(sum.Days)-1]
		isToday := d.Date == now.Format("2006-01-02")
		date := shortDate(d.Date)
		for h := 0; h < 24; h++ {
			col := chartCol{Value: d.Hours[h]}
			col.Future = isToday && h > now.Hour()
			col.Partial = isToday && h == now.Hour()
			col.When = fmt.Sprintf("%s, %02d:00 to %02d:00 UTC", date, h, (h+1)%24)
			reading := plural(d.Hours[h], "page view", "page views")
			if col.Partial {
				reading += " so far"
			}
			col.Lines = []string{reading}
			c.Cols = append(c.Cols, col)
		}
		for _, h := range []int{0, 6, 12, 18} {
			c.XLabels = append(c.XLabels, chartXLabel{Col: h + 1, Label: fmt.Sprintf("%02d:00", h)})
		}
	} else {
		c.Unit = "day"
		today := now.Format("2006-01-02")
		for _, d := range sum.Days {
			col := chartCol{Date: d.Date, Value: d.PV, Partial: d.Date == today, Gap: d.Restarted}
			col.When = longDay(d.Date)
			pv := plural(d.PV, "page view", "page views")
			if col.Partial {
				pv += " so far"
			}
			col.Lines = []string{pv, plural(d.Visitors, "visitor", "visitors"), humanBytes(d.Bytes) + " served"}
			if d.Restarted {
				col.Lines = append(col.Lines, "The edge restarted that day. Some counts may be missing.")
			}
			c.Cols = append(c.Cols, col)
		}
		c.XLabels = dayXLabels(sum.Days)
	}
	var peak int64
	for _, col := range c.Cols {
		if !col.Future && col.Value > peak {
			peak = col.Value
		}
	}
	if peak == 0 {
		return nil
	}
	top := niceCeil(peak)
	for i := range c.Cols {
		col := &c.Cols[i]
		if col.Value > 0 {
			col.HPct = round2(float64(col.Value) / float64(top) * 100)
		}
		col.Label = col.When + ": " + strings.Join(col.Lines, ", ")
		// The first and last few columns anchor their tooltip to that side,
		// so it never spills off the chart.
		switch n := len(c.Cols); {
		case i < n/6:
			col.Edge = "start"
		case i >= n-n/6:
			col.Edge = "end"
		}
	}
	c.Ticks = []chartTick{{Pct: 0, Label: "0"}, {Pct: 100, Label: compactCount(top)}}
	if top%2 == 0 {
		c.Ticks = []chartTick{c.Ticks[0], {Pct: 50, Label: compactCount(top / 2)}, c.Ticks[1]}
	}
	return &c
}

// dayXLabels labels a multi-day axis: every day of a week, every seventh day
// of a month counted back from today, so today always carries its date.
func dayXLabels(days []analytics.DaySummary) []chartXLabel {
	var out []chartXLabel
	if len(days) <= 7 {
		for i, d := range days {
			out = append(out, chartXLabel{Col: i + 1, Label: weekdayDay(d.Date)})
		}
		return out
	}
	for i := len(days) - 1; i >= 0; i -= 7 {
		out = append([]chartXLabel{{Col: i + 1, Label: shortDate(days[i].Date)}}, out...)
	}
	return out
}

// niceCeil rounds v up to 1, 2, 4 or 5 times a power of ten: an axis top a
// reader can halve in their head.
func niceCeil(v int64) int64 {
	if v <= 1 {
		return 1
	}
	pow := int64(math.Pow(10, math.Floor(math.Log10(float64(v)))))
	for _, m := range []int64{1, 2, 4, 5, 10} {
		if m*pow >= v {
			return m * pow
		}
	}
	return 10 * pow
}

// analyticsInsights is the line under the chart: the busiest hour or day,
// and for a multi-day window the daily average over the days that are over.
// Today is left out of the average because it is not over, and an average
// that counts half a day reads as a drop.
func analyticsInsights(rng string, sum analytics.Summary, now time.Time) []string {
	var out []string
	today := now.UTC().Format("2006-01-02")
	if rng == rangeToday {
		if len(sum.Days) == 0 {
			return nil
		}
		d := sum.Days[len(sum.Days)-1]
		best, at := int64(0), 0
		for h, v := range d.Hours {
			// The chart's hours: none after the current one, which a box
			// with a fast clock could have written.
			if d.Date == today && h > now.UTC().Hour() {
				break
			}
			if v > best {
				best, at = v, h
			}
		}
		if best > 0 {
			lead := "Busiest hour"
			if d.Date == today {
				lead = "Busiest hour so far"
			}
			out = append(out, fmt.Sprintf("%s: %02d:00 UTC, with %s.", lead, at, plural(best, "page view", "page views")))
		}
		return out
	}
	var best analytics.DaySummary
	var done, donePV int64
	for _, d := range sum.Days {
		if d.PV > best.PV {
			best = d
		}
		if d.Date != today {
			done++
			donePV += d.PV
		}
	}
	if best.PV > 0 {
		out = append(out, fmt.Sprintf("Busiest day: %s, with %s.", longDay(best.Date), plural(best.PV, "page view", "page views")))
	}
	if done > 0 && donePV > 0 {
		out = append(out, fmt.Sprintf("An average of %s per day over the last %d full days.", averageViews(donePV, done), done))
	}
	return out
}

// averageViews is a daily average worded for its size: one decimal under
// ten, so two views over seven days is not "0 page views a day".
func averageViews(total, days int64) string {
	avg := float64(total) / float64(days)
	if avg < 10 {
		s := strconv.FormatFloat(math.Round(avg*10)/10, 'f', -1, 64)
		if s == "1" {
			return "1 page view"
		}
		return s + " page views"
	}
	return plural(int64(math.Round(avg)), "page view", "page views")
}

// shareRow is one row of a breakdown table: what, how many, and its share
// of the table's total. Bar is the row's length against the table's
// biggest row, so the longest bar is always full width.
type shareRow struct {
	Key   string
	Label string
	Flag  string
	Value int64
	Share string
	Bar   float64
	Muted bool // "other" and "unknown": not a page, a referrer or a country
}

// shareRows orders m as sortedKV does and works out each row's share.
// label turns a key into what the row says; nil shows the key.
func shareRows(m map[string]int64, label func(string) (text, flag string, muted bool)) []shareRow {
	if len(m) == 0 {
		return nil
	}
	var total, top int64
	for _, v := range m {
		total += v
		if v > top {
			top = v
		}
	}
	out := make([]shareRow, 0, len(m))
	for _, kv := range sortedKV(m) {
		r := shareRow{Key: kv.Key, Label: kv.Key, Value: kv.Value}
		if label != nil {
			r.Label, r.Flag, r.Muted = label(kv.Key)
		}
		if total > 0 {
			r.Share = sharePct(kv.Value, total)
		}
		if top > 0 {
			r.Bar = round2(float64(kv.Value) / float64(top) * 100)
		}
		out = append(out, r)
	}
	return out
}

// sharePct is a share as a whole percentage, with "<1%" for a share that
// rounds to nothing: a row that was counted never reads as 0%.
func sharePct(v, total int64) string {
	p := float64(v) / float64(total) * 100
	if p > 0 && p < 0.5 {
		return "<1%"
	}
	return strconv.Itoa(int(math.Round(p))) + "%"
}

// botShareText is the sentence after the bot count (deck analytics.botshare).
const botShareText = "That is {share} of all page requests."

// botShare says what share of the HTML page requests were bots: page views
// plus bot requests. "" when none were seen, which "No bots detected." covers.
// A share that rounds to 0 or 100 is worded so it never claims all or none.
func botShare(pv, bots int64) string {
	if bots <= 0 || pv+bots <= 0 {
		return ""
	}
	share := sharePct(bots, pv+bots)
	if share == "<1%" {
		share = "under 1%"
	}
	if share == "100%" && pv > 0 {
		share = "over 99%"
	}
	return strings.ReplaceAll(botShareText, "{share}", share)
}

// pageLabel words the overflow row of a pages or events table.
func pageLabel(k string) (string, string, bool) {
	if k == analytics.OtherKey {
		return "Everything else", "", true
	}
	return k, "", false
}

// refererLabel words the referrers table: a page view with no Referer
// header is counted as "direct".
func refererLabel(k string) (string, string, bool) {
	switch k {
	case analytics.OtherKey:
		return "Everything else", "", true
	case "direct":
		return "Direct or unknown", "", true
	}
	return k, "", false
}

// botLabel mutes the bots no list names: they are the ones to look into.
func botLabel(k string) (string, string, bool) {
	return k, "", k == analytics.BotOther || k == analytics.BotNoUserAgent
}

// countryLabel is a Countries row: the country's name and its flag, the
// two reserved buckets in words.
func countryLabel(k string) (string, string, bool) {
	switch k {
	case "_unknown":
		return "Unknown", "", true
	case "_other":
		return "Other countries", "", true
	}
	return countryName(k), countryFlag(k), false
}

// countryName is an ISO 3166-1 alpha-2 code's English name, or the code.
func countryName(code string) string {
	if n, ok := countryNames[strings.ToUpper(code)]; ok {
		return n
	}
	return code
}

// countryFlag is the code as a flag emoji: the two regional indicator
// letters, which the reader's own system draws. No image is fetched. A
// code that is not two letters has no flag.
func countryFlag(code string) string {
	if len(code) != 2 {
		return ""
	}
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		if r < 'A' || r > 'Z' {
			return ""
		}
		b.WriteRune(0x1F1E6 + (r - 'A'))
	}
	return b.String()
}

// humanBytes is a byte count in decimal units, the way a person says it:
// 812 B, 1.6 MB, 16 MB, 160 MB. One decimal below ten, none above.
func humanBytes(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(n, 10) + " B"
	}
	v := float64(n)
	for _, unit := range []string{"KB", "MB", "GB", "TB", "PB"} {
		v /= 1000
		if v < 999.5 || unit == "PB" {
			if v < 9.95 {
				return strconv.FormatFloat(v, 'f', 1, 64) + " " + unit
			}
			return strconv.FormatFloat(math.Round(v), 'f', 0, 64) + " " + unit
		}
	}
	return strconv.FormatInt(n, 10) + " B"
}

// groupedCount is n with thousands separators: 1,284.
func groupedCount(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// compactCount is an axis label: 0, 5, 400, 1.2K, 40K, 3M.
func compactCount(n int64) string {
	switch {
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case n < 1_000_000:
		return trimZero(float64(n)/1000) + "K"
	default:
		return trimZero(float64(n)/1_000_000) + "M"
	}
}

func trimZero(f float64) string {
	if f >= 10 {
		return strconv.FormatFloat(math.Round(f), 'f', 0, 64)
	}
	return strconv.FormatFloat(math.Round(f*10)/10, 'f', -1, 64)
}

// plural is n and the word for it, n grouped: "1 visitor", "1,284 visitors".
func plural(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return groupedCount(n) + " " + many
}

// The date forms the tab uses. A date that does not parse is shown as it
// came, which only a corrupt day file could produce.
func shortDate(date string) string { return fmtDate(date, "2 Jan") }
func longDay(date string) string   { return fmtDate(date, "Mon 2 Jan") }
func weekdayDay(date string) string {
	return fmtDate(date, "Mon 2")
}

func fmtDate(date, layout string) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return date
	}
	return t.Format(layout)
}

// analyticsSpanText says which days the window covers: "Today, 28 Oct
// 2026 UTC" or "22 Oct to 28 Oct 2026 UTC".
func analyticsSpanText(rng string, now time.Time) string {
	from, to := analyticsSpan(rng, now)
	if rng == rangeToday {
		return "Today, " + to.Format("2 Jan 2006") + " UTC"
	}
	if from.Year() != to.Year() {
		return from.Format("2 Jan 2006") + " to " + to.Format("2 Jan 2006") + " UTC"
	}
	return from.Format("2 Jan") + " to " + to.Format("2 Jan 2006") + " UTC"
}

// restartNote is the note for the days an edge restarted: the counts it
// had not yet saved were lost, so those days may read low. No bound is
// given: a flush runs every five minutes, but a failed flush is held for
// the next one, so a restart can lose more than one window. Up to three days are named; more are counted.
func restartNote(days []analytics.DaySummary, now time.Time) string {
	var hit []string
	for _, d := range days {
		if d.Restarted {
			hit = append(hit, longDay(d.Date))
		}
	}
	switch n := len(hit); {
	case n == 0:
		return ""
	case n == 1 && len(days) == 1 && days[0].Date == now.UTC().Format("2006-01-02"):
		return "The edge restarted today. Counts it had not saved yet may be missing."
	case n == 1:
		return "The edge restarted on " + hit[0] + ". Counts it had not saved yet may be missing for that day."
	case n <= 3:
		return "The edge restarted on " + strings.Join(hit[:n-1], ", ") + " and " + hit[n-1] + ". Counts it had not saved yet may be missing for those days."
	default:
		return fmt.Sprintf("The edge restarted on %d of these days. Counts it had not saved yet may be missing for each of them. Those days are marked under the chart.", n)
	}
}

// topRows is how many rows the tab's Top pages and Referrers show; the
// pages view shows every page.
const topRows = 25

// capRows keeps the first n rows that are pages, referrers or countries,
// and counts the rest (the overflow row included). The overflow row is the
// last row sortedKV gives, so a cut list never shows "Everything else" for
// a remainder it is not.
func capRows(rows []shareRow, n int) ([]shareRow, int64) {
	if len(rows) <= n {
		return rows, 0
	}
	return rows[:n], int64(len(rows) - n)
}

// pageSection is one group of the pages view: the pages under one top
// folder, "/" for the pages at the top level.
type pageSection struct {
	Name  string // "/blog/", or "/" for the top level
	Label string // what the heading says
	Views int64
	Share string
	Bar   float64
	Pages []pageRow
	Count int64 // len(Pages), for the heading
	Open  bool  // shown open: small groups, and the biggest
}

// pageRow is one page of a section, with its views on each day of the
// window as Spark, the points of a small line ("" for a one-day view).
type pageRow struct {
	Path  string
	Label string
	Views int64
	Share string
	Spark string
	Muted bool
}

// sectionOf is the group a page belongs to: its first folder ("/blog/",
// "/blog/post/" and "/blog/post.html" are all in "/blog/"), else the top
// level ("/", "/ai.html"). buildPageSections folds a folder that holds only
// its own index ("/faq/" alone) back into the top level. The overflow row
// is a group of its own, last.
func sectionOf(p string) string {
	if p == analytics.OtherKey {
		return analytics.OtherKey
	}
	rest := strings.TrimPrefix(p, "/")
	i := strings.IndexByte(rest, '/')
	if i < 0 {
		return "/"
	}
	return "/" + rest[:i+1]
}

// buildPageSections groups every page of the window by sectionOf, biggest
// group first, pages biggest first within a group. daily draws each page's
// line from its days (a multi-day window); a one-day view has none.
func buildPageSections(sum analytics.Summary, daily bool) []pageSection {
	var total int64
	for _, v := range sum.Pages {
		total += v
	}
	if total == 0 {
		return nil
	}
	bySection := map[string]*pageSection{}
	var order []string
	for _, kv := range sortedKV(sum.Pages) {
		name := sectionOf(kv.Key)
		sec, ok := bySection[name]
		if !ok {
			sec = &pageSection{Name: name, Label: name}
			switch name {
			case "/":
				sec.Label = "Top level"
			case analytics.OtherKey:
				sec.Label = "Everything else"
			}
			bySection[name] = sec
			order = append(order, name)
		}
		label, _, muted := pageLabel(kv.Key)
		row := pageRow{Path: kv.Key, Label: label, Views: kv.Value, Share: sharePct(kv.Value, total), Muted: muted}
		if daily && kv.Key != analytics.OtherKey {
			row.Spark = pageSpark(kv.Key, sum.Days)
		}
		sec.Pages = append(sec.Pages, row)
		sec.Views += kv.Value
	}
	out := make([]pageSection, 0, len(order))
	var top *pageSection
	for _, name := range order {
		sec := bySection[name]
		if name != "/" && name != analytics.OtherKey && len(sec.Pages) == 1 && sec.Pages[0].Path == name {
			// A folder of one, its own index: a top-level page.
			if top = bySection["/"]; top == nil {
				top = &pageSection{Name: "/", Label: "Top level"}
				bySection["/"] = top
				order = append(order, "/")
			}
			top.Pages = append(top.Pages, sec.Pages[0])
			top.Views += sec.Views
			delete(bySection, name)
		}
	}
	for _, name := range order {
		if sec, ok := bySection[name]; ok {
			sort.SliceStable(sec.Pages, func(i, j int) bool { return sec.Pages[i].Views > sec.Pages[j].Views })
			out = append(out, *sec)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := out[i].Name == analytics.OtherKey, out[j].Name == analytics.OtherKey; a != b {
			return b
		}
		return out[i].Views > out[j].Views
	})
	most := out[0].Views
	for i := range out {
		out[i].Count = int64(len(out[i].Pages))
		out[i].Share = sharePct(out[i].Views, total)
		out[i].Bar = round2(float64(out[i].Views) / float64(most) * 100)
		out[i].Open = i == 0 || len(out[i].Pages) <= 10
	}
	return out
}

// pageSpark is a page's views on each day of days as polyline points on a
// 60 x 16 box, scaled to its own busiest day. A page seen on one day only
// still draws a line, flat but for that day.
func pageSpark(p string, days []analytics.DaySummary) string {
	if len(days) < 2 {
		return ""
	}
	var peak int64
	for _, d := range days {
		if v := d.Pages[p]; v > peak {
			peak = v
		}
	}
	if peak == 0 {
		return ""
	}
	var b strings.Builder
	step := 60.0 / float64(len(days)-1)
	for i, d := range days {
		if i > 0 {
			b.WriteByte(' ')
		}
		y := 15 - float64(d.Pages[p])/float64(peak)*14
		b.WriteString(strconv.FormatFloat(round2(float64(i)*step), 'f', -1, 64))
		b.WriteByte(',')
		b.WriteString(strconv.FormatFloat(round2(y), 'f', -1, 64))
	}
	return b.String()
}
