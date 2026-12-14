package console

// The Analytics switch (spec 2026-09-07 §3.3, §3.6): the two settings
// forms that turn edge counting on, at app and account level. The switch
// is the whole feature's consent — counting is off until an owner turns it
// on — so these two doors are the owner's alone, and every write moves the
// serial: a box acts on this setting, unlike the Errors log level, which
// only the console reads.

import (
	"context"
	"errors"
	"log"
	"math"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/geoip"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

// validCount and validDoor name the two keys' vocabularies, the way
// telemetry.ValidLogLevel names the errors half's. "browser" is a mode the
// spec reserves and no box acts on yet, so it is NOT valid here: a setting
// nothing honours must not be storable.
func validCount(s string) bool { return s == telemetry.CountEdge || s == telemetry.CountOff }
func validDoor(s string) bool  { return s == telemetry.DoorOn || s == telemetry.DoorOff }

// mergeAnalytics folds the keys a caller actually sent into st, keeping the
// one they did not: an owner flipping counting on must not silently reset a
// door someone set from the CLI. An empty string means "leave alone", which
// is also how the stored shape spells "not set here" (telemetry.Analytics).
func mergeAnalytics(st *telemetry.Settings, count, door string) {
	if st.Analytics == nil {
		st.Analytics = &telemetry.Analytics{}
	}
	if count != "" {
		st.Analytics.Count = count
	}
	if door != "" {
		st.Analytics.Door = door
	}
}

// analyticsFormValues reads the two form fields both switches share. An
// empty field leaves that key unchanged; a form that names neither changed
// nothing, and says so rather than writing an empty object and bumping the
// serial over it.
func analyticsFormValues(r *http.Request) (count, door, bad string) {
	count, door = r.FormValue("count"), r.FormValue("door")
	if count == "" && door == "" {
		return "", "", "Choose what to change."
	}
	if count != "" && !validCount(count) {
		return "", "", "Choose edge or off for counting."
	}
	if door != "" && !validDoor(door) {
		return "", "", "Choose on or off for the browser door."
	}
	return count, door, ""
}

// The two places besides the settings pages an analytics switch may send the
// browser back to (the "back" form field): the app's Analytics tab, and the
// Create an app form. Anything else is the settings page, as before.
const (
	analyticsBackTab    = "analytics"
	analyticsBackNewApp = "new-app"
)

// The on-ramp's flashes (copy deck 2026-10-26-analytics-onramp-copy.md,
// AN-C06, AN-C19, AN-C20): said where the button was pressed, in words
// rather than the settings vocabulary.
const (
	analyticsTurnedOnFlash          = "Analytics is on for this app. Page views appear here as they are counted."
	analyticsAccountDefaultOnFlash  = "Analytics is now on for every app in this account without its own setting."
	analyticsAccountDefaultOffFlash = "Analytics is now off for every app in this account without its own setting."
)

// analyticsFlash is what the owner is told after a save: what is now true,
// named, rather than "saved".
func analyticsFlash(count, door, scope string) string {
	switch {
	case count != "" && door != "":
		return "Analytics counting is now " + count + " and the browser door " + door + " " + scope + "."
	case door != "":
		return "The analytics browser door is now " + door + " " + scope + "."
	default:
		return "Analytics counting is now " + count + " " + scope + "."
	}
}

// handleAppAnalyticsSetting is the app Settings tab's form: owner, CSRF,
// the two analytics keys. It mirrors handleAppErrorLevel gate for gate —
// the session first, then the constant-time CSRF compare, then the bare
// 404 a non-owner gets, so nobody learns from here what they could not
// already see.
func (s *Server) handleAppAnalyticsSetting(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if role != RoleOwner {
		http.NotFound(w, r)
		return
	}
	count, door, bad := analyticsFormValues(r)
	back := appSettingsURL(acct.Sqid, app, "errors-analytics")
	// The Analytics tab's Turn on analytics button names the tab as where to
	// come back to, on success and refusal alike. A token, never a URL: the
	// door picks the path, so no form can send the browser anywhere else.
	fromTab := r.FormValue("back") == analyticsBackTab
	if fromTab {
		back = "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app) + "/analytics"
	}
	// The setting lives in the deployment bucket, so a console without one
	// has nowhere to put it — refused before the write rather than panicking
	// inside it, exactly as the errors level is.
	if s.cfg.Releases == nil {
		s.setFlash(w, "err", "No deployment bucket on this host, so this setting cannot be stored.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if bad != "" {
		s.setFlash(w, "err", bad)
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if err := s.appSettingWrite(r.Context(), acct, app, "analytics-setting", func(st *telemetry.Settings) {
		mergeAnalytics(st, count, door)
	}); errors.Is(err, errSettingAppGone) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		log.Printf("console: analytics setting %s/%s: %v", acct.Sqid, app, err)
		s.setFlash(w, "err", "The setting could not be saved — try again in a moment.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	s.audit(acct, app, addr, "analytics-setting", "set "+analyticsAudit(count, door)+" for this app")
	// Box-consumed: the edge starts or stops counting on the next pass, so
	// the serial moves rather than leaving it to the hourly floor.
	s.bumpSerial(r.Context())
	flash := analyticsFlash(count, door, "for this app")
	if fromTab && count == telemetry.CountEdge && door == "" {
		flash = analyticsTurnedOnFlash
	}
	s.setFlash(w, "ok", flash)
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// handleAccountAnalyticsSetting is the account settings form: the default
// every app without its own setting inherits.
func (s *Server) handleAccountAnalyticsSetting(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if role != RoleOwner {
		http.NotFound(w, r)
		return
	}
	count, door, bad := analyticsFormValues(r)
	back := "/a/" + url.PathEscape(acct.Sqid) + "/settings"
	// The Create an app form's Make this the account default button comes
	// back to that form, by token for the reason the app door gives.
	fromNewApp := r.FormValue("back") == analyticsBackNewApp
	if fromNewApp {
		back = "/a/" + url.PathEscape(acct.Sqid) + "/apps/new"
	}
	if s.cfg.Releases == nil {
		s.setFlash(w, "err", "No deployment bucket on this host, so this setting cannot be stored.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if bad != "" {
		s.setFlash(w, "err", bad)
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if err := telemetry.Update(r.Context(), s.cfg.Releases, telemetry.AccountKey(acct.Sqid), func(st *telemetry.Settings) {
		mergeAnalytics(st, count, door)
	}); err != nil {
		log.Printf("console: account analytics setting %s: %v", acct.Sqid, err)
		s.setFlash(w, "err", "The setting could not be saved — try again in a moment.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	// Filed under the account subject rather than an empty app column, for
	// the reason handleAccountErrorLevel spells out.
	s.audit(acct, accountAuditSubject, addr, "analytics-setting", "set the account's "+analyticsAudit(count, door))
	s.bumpSerial(r.Context())
	flash := analyticsFlash(count, door, "for every app without its own setting")
	if fromNewApp && door == "" {
		flash = analyticsAccountDefaultOffFlash
		if count == telemetry.CountEdge {
			flash = analyticsAccountDefaultOnFlash
		}
	}
	s.setFlash(w, "ok", flash)
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// analyticsAudit names the change for the activity feed: only the keys the
// form actually carried.
func analyticsAudit(count, door string) string {
	switch {
	case count != "" && door != "":
		return "analytics counting to " + count + " and the browser door to " + door
	case door != "":
		return "the analytics browser door to " + door
	default:
		return "analytics counting to " + count
	}
}

// ---- the Analytics tab's read (spec §3.6) -----------------------------------
//
// The tab and `carlos analytics` are the same read: readAnalytics assembles
// the window, the page renders it and apianalytics.go serialises it, exactly
// as readErrors serves both ends of the Errors pair.

// analyticsWindow is one assembled read: the summary, the range it covers,
// the resolved setting (so the page can say counting is off, and where that
// came from), and what the page draws from it (analyticsdisplay.go).
type analyticsWindow struct {
	Sum      analytics.Summary
	Range    string
	On       bool
	Setting  telemetry.Resolved
	Span     string
	Chart    *trafficChart
	Insights []string
	Pages    []shareRow
	Referers []shareRow
	// Countries is the top 10 plus the rest (geoip spec §9).
	Countries []shareRow
	// Restarts is restartNote's sentence, "" when no edge restarted.
	Restarts string
	// BotShare is botShare's sentence, "" when no bot was seen.
	BotShare string
	// Date is the day a day view shows (Range "day"), with the days either
	// side that can be opened (dayNeighbours).
	Date, Prev, Next string
	// PagesMore and ReferersMore are the rows past the tab's first 25,
	// shown in full by the pages view (Sections) or counted. int64, as
	// the count template func takes nothing else.
	PagesMore, ReferersMore int64
	PagesTotal              int64 // pages counted, not the overflow row
	// Browsers and Devices are page views by browser family and device
	// class; Bots is bot requests by name (internal/analytics agents.go).
	Browsers, Devices, Bots []shareRow
	Sections                []pageSection
}

// HasData reports whether the window holds anything counted. With analytics
// off the tab hides its tables and chart unless it does: numbers collected
// while it was on stay visible, and an app that never counted shows only the
// switch rather than empty tables.
func (w analyticsWindow) HasData() bool {
	s := w.Sum
	return s.PV > 0 || s.Bots > 0 || s.Bytes > 0 || s.Visitors > 0 ||
		len(s.Pages) > 0 || len(s.Referers) > 0 || len(s.Events) > 0 || len(s.Countries) > 0
}

// The three windows the tab and the API accept. Anything else is a mistake
// worth naming at the API and worth ignoring at the page.
const (
	rangeToday = "today"
	range7d    = "7d"
	range30d   = "30d"
)

// analyticsMemo holds the Overview traffic card's counts per app for
// analyticsMemoTTL, so an Overview opened again within a minute reads no
// day files at all: the edge writes them every five minutes, so a minute
// old is as fresh as the bucket. The Analytics tab and the CLI do not use
// it; someone looking at analytics gets the bucket as it is. A held
// Summary is shared between views and must not be changed.
type analyticsMemo struct {
	mu       sync.Mutex
	m        map[string]analyticsMemoEntry
	inflight map[string]*analyticsMemoCall
}

// analyticsMemoCall is one read in progress, which every caller asking for
// the same key while it runs waits on rather than starting its own.
type analyticsMemoCall struct {
	done chan struct{}
	sum  analytics.Summary
	err  error
}

// load is key's counts: from the memo when held, else from the one read
// in progress for key, else from read, which this caller runs and keeps.
// Concurrent misses on one key (two tabs refreshing in the same second)
// make one read, so the budget is one read a minute per app and view
// however many pages ask. A waiter gives up with its own context; a failed
// read is not kept, and the next caller reads again.
func (c *analyticsMemo) load(ctx context.Context, key string, now time.Time, read func() (analytics.Summary, error)) (analytics.Summary, error) {
	if sum, ok := c.get(key, now); ok {
		return sum, nil
	}
	c.mu.Lock()
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.sum, call.err
		case <-ctx.Done():
			return analytics.Summary{}, ctx.Err()
		}
	}
	if c.inflight == nil {
		c.inflight = map[string]*analyticsMemoCall{}
	}
	call := &analyticsMemoCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.inflight, key)
		c.mu.Unlock()
		close(call.done)
	}()
	call.sum, call.err = read()
	if call.err == nil {
		c.put(key, call.sum, now)
	}
	return call.sum, call.err
}

type analyticsMemoEntry struct {
	at  time.Time
	sum analytics.Summary
}

const (
	analyticsMemoTTL = time.Minute
	analyticsMemoMax = 512
)

// get is key's counts when they were read less than analyticsMemoTTL ago.
// A nil memo holds nothing.
func (c *analyticsMemo) get(key string, now time.Time) (analytics.Summary, bool) {
	if c == nil {
		return analytics.Summary{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || now.Sub(e.at) >= analyticsMemoTTL || now.Before(e.at) {
		return analytics.Summary{}, false
	}
	return e.sum, true
}

// put keeps key's counts, read at now. Expired entries go first; past
// analyticsMemoMax the oldest goes.
func (c *analyticsMemo) put(key string, sum analytics.Summary, now time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]analyticsMemoEntry{}
	}
	for k, e := range c.m {
		if now.Sub(e.at) >= analyticsMemoTTL {
			delete(c.m, k)
		}
	}
	for len(c.m) >= analyticsMemoMax {
		oldest := ""
		for k, e := range c.m {
			if oldest == "" || e.at.Before(c.m[oldest].at) {
				oldest = k
			}
		}
		delete(c.m, oldest)
	}
	c.m[key] = analyticsMemoEntry{at: now, sum: sum}
}

// overviewTrafficTimeout bounds the Overview's traffic card read, and
// overviewTrafficBudget is the latest, counted from the start of the
// request (perf.Started), that the Overview waits for it (handleApp):
// inside the 500 ms cold budget with room to render. A warm
// read takes a few concurrent GETs, well inside it; a cold one past it
// shows the card as still loading, and leaves its settled days in the
// cache for the next view.
const (
	overviewTrafficTimeout = 2 * time.Second
	overviewTrafficBudget  = 300 * time.Millisecond
)

// trafficWait is how long the Overview may still wait for the traffic card
// at now, for a request that started at start: what is left of
// overviewTrafficBudget, never negative. A page whose other reads already
// used the budget does not wait at all.
func trafficWait(start, now time.Time) time.Duration {
	return max(0, overviewTrafficBudget-now.Sub(start))
}

func validRange(s string) bool { return s == rangeToday || s == range7d || s == range30d }

// analyticsSpan turns a range name into a UTC span. Truncate(24h) lands on
// midnight because Go's zero instant is midnight UTC. The end is now, not
// the end of the day: a window never claims to cover hours that have not
// happened yet.
func analyticsSpan(rng string, now time.Time) (from, to time.Time) {
	to = now.UTC()
	midnight := to.Truncate(24 * time.Hour)
	switch rng {
	case range7d:
		return midnight.AddDate(0, 0, -6), to
	case range30d:
		return midnight.AddDate(0, 0, -29), to
	default:
		return midnight, to
	}
}

// analyticsQuerySpan is analyticsSpan for a query: a day view covers that
// whole UTC day, which is over (parseAnalyticsQuery makes today a range).
func analyticsQuerySpan(q analyticsQuery, now time.Time) (from, to time.Time) {
	if q.Range == rangeDay {
		if d, err := time.Parse("2006-01-02", q.Date); err == nil {
			return d, d.Add(24*time.Hour - time.Nanosecond)
		}
	}
	return analyticsSpan(q.Range, now)
}

// readAnalytics assembles the window. It resolves the setting first and then
// reads whichever way that came out: numbers already collected are still
// shown after an owner turns counting off, because they were collected while
// it was on and hiding them would read as data loss.
func (s *Server) readAnalytics(ctx context.Context, sqid, app, rng string, now time.Time) (analyticsWindow, error) {
	return s.readAnalyticsFor(ctx, sqid, app, analyticsQuery{Range: rng}, now, nil)
}

// readAnalyticsFor is readAnalytics for any query, a day included, with the
// counts taken from memo when it holds them for this window (the Overview's
// traffic card and the live door). The setting is read every time either
// way: an owner who turns analytics on sees it on at once.
func (s *Server) readAnalyticsFor(ctx context.Context, sqid, app string, q analyticsQuery, now time.Time, memo *analyticsMemo) (analyticsWindow, error) {
	rng := q.Range
	out := analyticsWindow{Range: rng, Date: q.Date}
	if rng == rangeDay {
		out.Prev, out.Next = dayNeighbours(q.Date, now)
	}
	res, err := telemetry.Resolve(ctx, s.cfg.Releases, sqid, app)
	if err != nil {
		return out, err
	}
	out.Setting, out.On = res, res.Count == telemetry.CountEdge
	// No deployment bucket on this host: there is nothing to read, and
	// ReadRange would be handed a nil store. The resolved defaults above are
	// still the honest answer to "is counting on".
	if s.cfg.Releases == nil {
		return out, nil
	}
	from, to := analyticsQuerySpan(q, now)
	key := sqid + "/" + app + "/" + rng + "/" + q.Date + "/" + q.Show + "/" + now.UTC().Format("2006-01-02")
	read := func() (analytics.Summary, error) {
		sum, err := s.readAnalyticsRange(ctx, sqid, app, from, to, now)
		// Each day's page counts are for the pages view's trends only: up
		// to 500 pages a day is not worth holding for any other view.
		if q.Show != showPages {
			for i := range sum.Days {
				sum.Days[i].Pages = nil
			}
		}
		return sum, err
	}
	var sum analytics.Summary
	if memo == nil {
		sum, err = read()
	} else {
		sum, err = memo.load(ctx, key, now, read)
	}
	if err != nil {
		return out, err
	}
	out.Sum = sum
	// A day is drawn as today is: its hours.
	shape := rng
	if rng == rangeDay {
		shape = rangeToday
		out.Span = fmtDate(q.Date, "Mon 2 Jan 2006") + " UTC"
	} else {
		out.Span = analyticsSpanText(rng, now)
	}
	out.Chart = buildTrafficChart(shape, sum, now)
	out.Insights = analyticsInsights(shape, sum, now)
	out.Pages, out.PagesMore = capRows(shareRows(sum.Pages, pageLabel), topRows)
	out.Referers, out.ReferersMore = capRows(shareRows(sum.Referers, refererLabel), topRows)
	for k := range sum.Pages {
		if k != analytics.OtherKey {
			out.PagesTotal++
		}
	}
	if q.Show == showPages {
		out.Sections = buildPageSections(sum, rng == range7d || rng == range30d)
	}
	out.Countries = shareRows(geoCountries(sum.Countries), countryLabel)
	out.Browsers = shareRows(sum.Browsers, nil)
	out.Devices = shareRows(sum.Devices, nil)
	out.Bots = shareRows(sum.BotNames, botLabel)
	out.Restarts = restartNote(sum.Days, now)
	out.BotShare = botShare(sum.PV, sum.Bots)
	return out, nil
}

// readAnalyticsRange is analytics.ReadRange through the settled-day cache
// (usagedays.go), with its reads made concurrently (hotreads.go). A day
// file stops changing a day after the day ends, so a warm 30-day view reads
// one listing and today's and yesterday's file per box; before this, every
// view read every box's file for every day of the window, one after
// another. Request budget: nothing on a timer; per view, one LIST of the
// app's boxes plus two GETs per box, and one GET per box per settled day
// at most every usageDayMaxAge.
func (s *Server) readAnalyticsRange(ctx context.Context, sqid, app string, from, to, now time.Time) (analytics.Summary, error) {
	type read struct {
		sum analytics.Summary
		err error
	}
	// "{}" is an empty day file, which ReadRange folds in as nothing.
	r := readConcurrently(ctx, s.usageDayReader(now), []byte("{}"), usageDayLimit, func(st release.Store) read {
		sum, err := analytics.ReadRange(ctx, st, sqid, app, from, to)
		return read{sum, err}
	})
	return r.sum, r.err
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }

// kv is one row of a top-keys table.
type kv struct {
	Key   string
	Value int64
}

// sortedKV orders a top-keys map for rendering: biggest first, ties broken
// by key so two runs of the same data render the same bytes, and the
// overflow row (analytics.OtherKey — "everything past the cap", not a page
// anybody visited) pinned to the bottom whatever its count is. It is a
// template func because a Go template ranges a map in KEY order, which for a
// top-pages table is the one order that hides the answer.
func sortedKV(m map[string]int64) []kv {
	out := make([]kv, 0, len(m))
	for k, v := range m {
		out = append(out, kv{Key: k, Value: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := out[i].Key == analytics.OtherKey, out[j].Key == analytics.OtherKey; a != b {
			return b
		}
		if out[i].Value != out[j].Value {
			return out[i].Value > out[j].Value
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// analyticsReadErr is what the tab says when the day files cannot be read.
const analyticsReadErr = "Analytics couldn't be read just now. Try again in a moment."

// handleAppAnalytics renders the Analytics tab: the same read the API
// answers, with the window as a GET param so a view is a URL.
func (s *Server) handleAppAnalytics(w http.ResponseWriter, r *http.Request) {
	p, acct, ok := s.appPage(w, r, "analytics")
	if !ok {
		return
	}
	// A page never 400s over its own query string: an unknown range falls
	// back to today, the way the Errors tab falls back to its default window
	// rather than refusing a URL someone mistyped (parseAnalyticsQuery).
	now := time.Now()
	q := parseAnalyticsQuery(r.URL.Query(), now)
	p.AnalyticsRange = q.Range
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	win, err := s.readAnalyticsFor(ctx, acct.Sqid, p.AppName, q, now, nil)
	if err != nil {
		log.Printf("console: app analytics %s/%s: %v", acct.Sqid, p.AppName, err)
		p.AnalyticsErr = analyticsReadErr
		// A failed read leaves no resolved setting, and the page must not
		// then say counting is off "from the " with nothing after it. The
		// defaults are what a nil store resolves to, so ask for them rather
		// than restating them here.
		win.Setting = resolveDefaults(ctx, acct.Sqid, p.AppName)
	}
	p.AnalyticsWin = win
	// A nil window is the live part's "the read failed": the template then
	// draws the period links alone, with nothing to refresh into the page.
	live := &p.AnalyticsWin
	if err != nil {
		live = nil
	}
	p.AnalyticsLive = newAnalyticsLive(live, false, p.AppName, p.Nav, q, now)
	s.render(w, http.StatusOK, "app_analytics", p)
}

// geoCountries is the Countries table (geoip spec §9): the top 10 plus
// other, with the two reserved buckets given words. nil when nothing was
// counted, so the template can say so.
func geoCountries(m map[string]int64) map[string]int64 {
	if len(m) == 0 {
		return nil
	}
	// The reserved keys stay as they are so sortedKV can put _other last;
	// geoLabel gives them words at render time (code review R1-6).
	return topWithOther(m, 10)
}

// geoLabel is a Countries row's label: the reserved buckets get words.
func geoLabel(k string) string {
	switch k {
	case "_unknown":
		return "unknown"
	case "_other":
		return "other"
	}
	return k
}

// geoAttributions is one credit line per source in the range that requires
// one (geoip spec §13), in a stable order, without repeats: two GeoLite2
// types share one line.
func geoAttributions(sources map[string]int64) []geoip.Attribution {
	var keys []string
	for k := range sources {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	seen := map[string]bool{}
	var out []geoip.Attribution
	for _, k := range keys {
		if a, ok := geoip.AttributionFor(k); ok && !seen[a.Text] {
			seen[a.Text] = true
			out = append(out, a)
		}
	}
	return out
}
