package console

// The per-app Protection tab and its JSON door: what the edge guard looked
// at, recorded and blocked for one app over the last 7 or 30 whole UTC days.
// Both read the edge days through readEdgeDays, scoped to the account, so
// only its own fleets are touched, and sum them with sumProtection. The
// page is built from the Analytics tab's parts (its range links, chart,
// share lists and banners); the words are the approved copy deck's
// (docs/superpowers/plans/2026-10-30-console-protection-tab-copy.md).

import (
	"context"
	"errors"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/reqrec"
)

// protectionLogsKeep is how far back Logs reach (the logs keep 7 days), so
// the tab's link to the requests behind its counts starts no earlier.
const protectionLogsKeep = 168 * time.Hour

// protectionView is the tab's page: Err set means the read failed and the
// page says only that. Otherwise Sum is the window's counts, and the rest is
// how the template draws them.
type protectionView struct {
	Range string // "7d" | "30d"
	Days  int
	Err   string
	Sum   protectionSummary
	// Caught is everything recorded or blocked, and Share its part of what
	// was checked, worded so it never reads 0%.
	Caught int64
	Share  string
	Chart  *protectionChart
	Groups []shareRow
	// LogsURL opens Logs filtered to the same requests the counts cover.
	LogsURL string
	// RecordOnly is the app's record-only switch (probe-burst spec §5a),
	// and RecordOnlyKnown whether it could be read: the notice and the
	// owner's control show only when it was.
	RecordOnly, RecordOnlyKnown bool
}

// protectionRange reads the tab's range: 30d, or 7d for anything else. A
// page never 400s over its own query string, as handleAppAnalytics.
func protectionRange(q url.Values) (string, int) {
	if q.Get("range") == "30d" {
		return "30d", 30
	}
	return "7d", 7
}

// readProtection is acct's app's counts over the last days whole UTC days,
// read under instanceStoreTimeout. Any read error fails it: a short total
// must never look complete.
func (s *Server) readProtection(ctx context.Context, sqid, app string, dates []string, now time.Time) (protectionSummary, error) {
	if s.cfg.Releases == nil {
		return protectionSummary{}, errors.New("no bucket")
	}
	ctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	defer cancel()
	srcs, _, err := s.readEdgeDays(ctx, s.usageDayReader(now), dates, sqid)
	if err != nil {
		return protectionSummary{}, err
	}
	return sumProtection(srcs, dates, sqid, app), nil
}

// handleAppProtection renders the Protection tab. Access is the Analytics
// tab's: appPage's member gate and byte-identical 404.
func (s *Server) handleAppProtection(w http.ResponseWriter, r *http.Request) {
	p, acct, ok := s.appPage(w, r, "protection")
	if !ok {
		return
	}
	now := time.Now()
	rng, days := protectionRange(r.URL.Query())
	v := &protectionView{Range: rng, Days: days}
	v.RecordOnly, v.RecordOnlyKnown = s.readRecordOnly(r.Context(), acct.Sqid, p.AppName)
	dates := protectionDates(days, now)
	sum, err := s.readProtection(r.Context(), acct.Sqid, p.AppName, dates, now)
	if err != nil {
		log.Printf("console: app protection %s/%s: %v", acct.Sqid, p.AppName, err)
		v.Err = protectionReadErr
	} else {
		v.Sum = sum
		v.Caught = sum.Watch + sum.Block
		if sum.Checked > 0 && v.Caught > 0 {
			v.Share = protectionShare(v.Caught, sum.Checked)
		}
		v.Chart = buildProtectionChart(sum.Days, now)
		v.Groups = shareRows(protectionGroups(sum.Groups), protectionGroupLabel)
		v.LogsURL = protectionLogsURL(p.Nav, p.AppName, dates, now)
	}
	p.Protection = v
	s.render(w, http.StatusOK, "app_protection", p)
}

// handleAppProtectionData is the tab's JSON door: the same summary, groups
// keyed as the tallies key them. Same gate as the page; a failed read is a
// 502, never zeros.
func (s *Server) handleAppProtectionData(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_, _, acct, _, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	now := time.Now()
	_, days := protectionRange(r.URL.Query())
	sum, err := s.readProtection(r.Context(), acct.Sqid, app, protectionDates(days, now), now)
	if err != nil {
		log.Printf("console: app protection data %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the protection counts")
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

// protectionShare is caught as a whole percentage of checked. A share below
// one percent says "under 1%" rather than rounding to nothing, and a share
// short of all of them never rounds up to 100%.
func protectionShare(caught, checked int64) string {
	p := float64(caught) / float64(checked) * 100
	if p < 1 {
		return "under 1%"
	}
	n := int64(math.Round(p))
	if n >= 100 && caught < checked {
		n = 99
	}
	return strconv.FormatInt(n, 10) + "%"
}

// protectionGroups folds every group key the tab has no name for into one
// "Other" row, kept under analytics.OtherKey so sortedKV pins it last. A
// group with nothing in it is no row.
func protectionGroups(groups map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(groups))
	for k, n := range groups {
		if n <= 0 {
			continue
		}
		if _, named := protectionGroupNames[k]; !named {
			k = analytics.OtherKey
		}
		out[k] += n
	}
	return out
}

// protectionGroupLabel words a groups row; "Other" is muted, as the
// Analytics tab's overflow rows are.
func protectionGroupLabel(k string) (string, string, bool) {
	if k == analytics.OtherKey {
		return protectionOtherGroup, "", true
	}
	return protectionGroupName(k), "", false
}

// protectionLogsURL opens the app's Logs at the edge records the counts
// cover: watch and block matches on rules that act on a single request
// (protection=1), from the window's first midnight, or from as far back as
// Logs keep when that is later.
func protectionLogsURL(nav, app string, dates []string, now time.Time) string {
	since := now.UTC().Add(-protectionLogsKeep)
	if len(dates) > 0 {
		if first, err := time.Parse("2006-01-02", dates[0]); err == nil && first.After(since) {
			since = first
		}
	}
	return nav + "/apps/" + url.PathEscape(app) + "/logs?stream=" + applog.StreamEdge +
		"&protection=1&since=" + url.QueryEscape(since.Format(time.RFC3339))
}

// protectionLogRecord reports whether rec is one of the requests the tab
// counts as caught: an edge record of a watch or block match on a catalogue
// rule that acts on a single request. Burst-mode rules (admin pages) are
// checked but never caught, so their records are not the tab's. The
// probe-burst rule is a watch or block like any other, so its refusals (and
// record-only would-be refusals) are kept; its trip records are kind "trip",
// not a request caught, and stay out. Only the edge
// stream counts: an app's own output can carry any fields it likes.
func protectionLogRecord(rec applog.Record) bool {
	if rec.Stream != applog.StreamEdge {
		return false
	}
	if k := rec.Fields["kind"]; k != string(reqrec.KindWatch) && k != string(reqrec.KindBlock) {
		return false
	}
	rule, ok := edgeguard.RuleByID(rec.Fields["rule"])
	return ok && rule.Mode != edgeguard.ModeBurst
}

// protectionChart is the tab's day bars, laid out for the Analytics tab's
// chart markup: one column per day, its bar what was caught that day, the
// blocked part at its foot.
type protectionChart struct {
	Cols    []protectionCol
	Ticks   []chartTick
	XLabels []chartXLabel
}

// N is the column count, for the grid template.
func (c *protectionChart) N() int { return len(c.Cols) }

// protectionCol is one day. HPct is the bar's height against the axis top;
// BlockPct the blocked part's height within the bar.
type protectionCol struct {
	When     string
	Lines    []string
	Label    string
	HPct     float64
	BlockPct float64
	Partial  bool // today: still being counted
	Edge     string
}

// buildProtectionChart lays out days. A window with nothing caught returns
// nil: the page draws no flat line.
func buildProtectionChart(days []protectionDay, now time.Time) *protectionChart {
	today := now.UTC().Format("2006-01-02")
	var c protectionChart
	var peak int64
	axis := make([]analytics.DaySummary, len(days))
	for i, d := range days {
		axis[i].Date = d.Date
		if n := d.Watch + d.Block; n > peak {
			peak = n
		}
	}
	if peak == 0 {
		return nil
	}
	top := niceCeil(peak)
	for i, d := range days {
		col := protectionCol{When: longDay(d.Date), Partial: d.Date == today}
		col.Lines = []string{groupedCount(d.Block) + " blocked", groupedCount(d.Watch) + " recorded"}
		if n := d.Watch + d.Block; n > 0 {
			col.HPct = round2(float64(n) / float64(top) * 100)
			col.BlockPct = round2(float64(d.Block) / float64(n) * 100)
		}
		col.Label = col.When + ": " + strings.Join(col.Lines, ", ")
		// As the Analytics chart: the outer columns anchor their tooltip
		// to their own side, so it never spills off the chart.
		switch n := len(days); {
		case i < n/6:
			col.Edge = "start"
		case i >= n-n/6:
			col.Edge = "end"
		}
		c.Cols = append(c.Cols, col)
	}
	c.XLabels = dayXLabels(axis)
	c.Ticks = []chartTick{{Pct: 0, Label: "0"}, {Pct: 100, Label: compactCount(top)}}
	if top%2 == 0 {
		c.Ticks = []chartTick{c.Ticks[0], {Pct: 50, Label: compactCount(top / 2)}, c.Ticks[1]}
	}
	return &c
}

// fleetProtectionView is the operator page: Err set means a root box could
// not be read and the page says only that. Otherwise Sum is the platform's
// counts, Rows the apps that had anything caught (largest first), and
// Unread the fleets whose days were left out.
type fleetProtectionView struct {
	Range  string
	Days   int
	Tabs   opTabs
	Err    string
	Sum    protectionSummary
	Caught int64
	Share  string
	Rows   []fleetProtectionRow
	// DayRows is every date of the window, oldest first, and Groups what they
	// were after, largest first, named as the per-app tab names them.
	DayRows []protectionDay
	Groups  []shareRow
	Unread  string // fleet names, comma-separated
}

// caughtApps is rows without the apps that had nothing caught, so the page's
// table and the JSON door list the same apps. Order is kept.
func caughtApps(rows []protectionAppRow) []protectionAppRow {
	out := make([]protectionAppRow, 0, len(rows))
	for _, r := range rows {
		if r.Watch+r.Block > 0 {
			out = append(out, r)
		}
	}
	return out
}

// fleetProtectionRow is one app's line: its caught count (recorded plus
// blocked) and its share of what was checked for it.
type fleetProtectionRow struct {
	Account, App string
	Caught       int64
	Block        int64
	Share        string
}

// readFleetProtection is every app's counts over dates, read under
// instanceStoreTimeout through the operator's view of readEdgeDays: a fleet
// whose days cannot be read is left out and named, a root box's error fails
// the read.
func (s *Server) readFleetProtection(ctx context.Context, dates []string, now time.Time) (protectionSummary, []protectionAppRow, []string, error) {
	if s.cfg.Releases == nil {
		return protectionSummary{}, nil, nil, errors.New("no bucket")
	}
	ctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	defer cancel()
	srcs, unread, err := s.readEdgeDays(ctx, s.usageDayReader(now), dates, "")
	if err != nil {
		return protectionSummary{}, nil, nil, err
	}
	sum, rows := sumProtectionAll(srcs, dates)
	return sum, rows, unread, nil
}

// handleFleetProtection renders the operator's Protection page. Access is
// the Economics page's: operatorOnly, so anyone else gets its 404.
func (s *Server) handleFleetProtection(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	now := time.Now()
	rng, days := protectionRange(r.URL.Query())
	p := s.opPage(addr, raw, "protection")
	v := &fleetProtectionView{Range: rng, Days: days}
	v.Tabs = opTabs{Label: p.Title, Items: []opTab{
		{Label: "7 days", Href: "?range=7d", Current: rng == "7d"},
		{Label: "30 days", Href: "?range=30d", Current: rng == "30d"},
	}}
	sum, rows, unread, err := s.readFleetProtection(r.Context(), protectionDates(days, now), now)
	if err != nil {
		log.Printf("console: fleet protection: %v", err)
		v.Err = protectionReadErr
	} else {
		v.Sum = sum
		v.Caught = sum.Watch + sum.Block
		if sum.Checked > 0 && v.Caught > 0 {
			v.Share = protectionShare(v.Caught, sum.Checked)
		}
		v.DayRows = sum.Days
		v.Groups = shareRows(protectionGroups(sum.Groups), protectionGroupLabel)
		for _, row := range caughtApps(rows) {
			caught := row.Watch + row.Block
			share := ""
			if row.Checked > 0 {
				share = protectionShare(caught, row.Checked)
			}
			v.Rows = append(v.Rows, fleetProtectionRow{Account: row.Account, App: row.App, Caught: caught, Block: row.Block, Share: share})
		}
		v.Unread = strings.Join(unread, ", ")
	}
	p.FleetProtection = v
	s.render(w, http.StatusOK, "fleet_protection", p)
}

// handleFleetProtectionData is the page's JSON door: the platform's summary,
// a row for every app with anything caught, largest first (the page's
// table), and the fleets left out. The same gate; a failed read is a 502.
func (s *Server) handleFleetProtectionData(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, _, ok := s.operatorOnly(w, r); !ok {
		return
	}
	now := time.Now()
	_, days := protectionRange(r.URL.Query())
	sum, rows, unread, err := s.readFleetProtection(r.Context(), protectionDates(days, now), now)
	if err != nil {
		log.Printf("console: fleet protection data: %v", err)
		jsonError(w, http.StatusBadGateway, "could not read the protection counts")
		return
	}
	rows = caughtApps(rows)
	if unread == nil {
		unread = []string{}
	}
	writeJSON(w, http.StatusOK, struct {
		Summary    protectionSummary  `json:"summary"`
		Apps       []protectionAppRow `json:"apps"`
		Unreadable []string           `json:"unreadable_fleets"`
	}{sum, rows, unread})
}
