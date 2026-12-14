package console

// The Analytics tab and the Overview's traffic card keep themselves current,
// and a day on either chart opens that day on the tab (Paul, 2026-10-29).
//
// A view is a query: one of the three ranges, or one UTC day in the last 30
// (?date=YYYY-MM-DD), which draws that day's hours. The part of each page
// that holds numbers is rendered from an analyticsLive, by the page and by
// the live door alike, so a refresh swaps in exactly what a reload would
// show. The page's script asks the door once a minute while the page is
// visible and someone has used it in the last 30 minutes; the door answers
// through the traffic memo, so every open tab on one app shares one read a
// minute. Request budget: no timer on the server; per visible, active tab,
// one live request a minute, which costs the two setting reads and, at most
// once a minute per app and view, the window's read (a LIST and today's and
// yesterday's day file per box; settled days come from the usage cache).

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/carlosframework/platform/internal/telemetry"
)

// rangeDay is the query's range when it names one day.
const rangeDay = "day"

// analyticsDays is how far back a day can be opened: the 30-day range's
// first day, which is also as far back as the usage cache keeps days.
const analyticsDays = 30

// analyticsQuery is what one view asks for.
type analyticsQuery struct {
	Range string // today | 7d | 30d | day
	Date  string // YYYY-MM-DD when Range is day
	Show  string // "pages" for every page in the period; "" for the tab
}

// showPages is the Show of the pages view.
const showPages = "pages"

// parseAnalyticsQuery reads ?date and ?range. A date in the last 30 UTC days
// is that day; today's date is the today range; anything else falls back to
// the range, and an unknown range to today. A page never 400s over its own
// query string.
func parseAnalyticsQuery(q url.Values, now time.Time) analyticsQuery {
	out := parsePeriod(q, now)
	if q.Get("show") == showPages {
		out.Show = showPages
	}
	return out
}

// parsePeriod is the period half of parseAnalyticsQuery.
func parsePeriod(q url.Values, now time.Time) analyticsQuery {
	if d := q.Get("date"); d != "" {
		if t, err := time.Parse("2006-01-02", d); err == nil && t.Format("2006-01-02") == d {
			today := now.UTC().Truncate(24 * time.Hour)
			switch {
			case t.Equal(today):
				return analyticsQuery{Range: rangeToday}
			case t.Before(today) && !t.Before(today.AddDate(0, 0, -(analyticsDays-1))):
				return analyticsQuery{Range: rangeDay, Date: d}
			}
		}
	}
	if r := q.Get("range"); validRange(r) {
		return analyticsQuery{Range: r}
	}
	return analyticsQuery{Range: rangeToday}
}

// values is the query as URL parameters, for the live door's address.
func (q analyticsQuery) values() url.Values {
	v := url.Values{"range": {q.Range}}
	if q.Range == rangeDay {
		v = url.Values{"date": {q.Date}}
	}
	if q.Show != "" {
		v.Set("show", q.Show)
	}
	return v
}

// PagesLink and TabLink are the query strings of this period's pages view
// and of its tab, for the "See all" and "Back" links.
func (q analyticsQuery) PagesLink() string {
	q.Show = showPages
	return "?" + q.values().Encode()
}

func (q analyticsQuery) TabLink() string {
	q.Show = ""
	return "?" + q.values().Encode()
}

// dayNeighbours are the days either side of date that can be opened: ""
// where the window ends, and "today" for the day after yesterday.
func dayNeighbours(date string, now time.Time) (prev, next string) {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return "", ""
	}
	today := now.UTC().Truncate(24 * time.Hour)
	if p := t.AddDate(0, 0, -1); !p.Before(today.AddDate(0, 0, -(analyticsDays - 1))) {
		prev = p.Format("2006-01-02")
	}
	if n := t.AddDate(0, 0, 1); n.Equal(today) {
		next = rangeToday
	} else if n.Before(today) {
		next = n.Format("2006-01-02")
	}
	return prev, next
}

// linkChartDays makes each column of a daily chart a link to that day on the
// Analytics tab at base ("/a/<seg>/apps/<app>/analytics"). Today's column
// opens the today range. An hourly chart has nothing to open. With show the
// pages view, the links keep it, as the period and day links do.
func linkChartDays(c *trafficChart, base, show string, now time.Time) {
	if c == nil || c.Unit != "day" {
		return
	}
	today := now.UTC().Format("2006-01-02")
	keep := ""
	if show == showPages {
		keep = "&show=" + showPages
	}
	for i := range c.Cols {
		col := &c.Cols[i]
		switch {
		case col.Date == "":
		case col.Date == today:
			col.Href = base + "?range=today" + keep
		default:
			col.Href = base + "?date=" + col.Date + keep
		}
	}
}

// analyticsLive is the refreshable part of the Analytics tab (Card false)
// or of the Overview's traffic card (Card true).
type analyticsLive struct {
	Win     *analyticsWindow // nil: the read failed
	Slow    bool             // the Overview gave up waiting for the read
	Card    bool
	AppName string
	Nav     string // "/a/<segment>", what links use
	Query   analyticsQuery
	Src     string // the live door for this view
	Updated string // "10:42 UTC", when these numbers were read
}

// newAnalyticsLive assembles one view's live part from a read.
func newAnalyticsLive(win *analyticsWindow, card bool, app, nav string, q analyticsQuery, now time.Time) *analyticsLive {
	base := nav + "/apps/" + url.PathEscape(app) + "/analytics"
	v := q.values()
	view := "tab"
	if card {
		view = "card"
	}
	v.Set("view", view)
	l := &analyticsLive{Win: win, Card: card, AppName: app, Nav: nav, Query: q,
		Src: base + "/live?" + v.Encode(), Updated: now.UTC().Format("15:04") + " UTC"}
	if win != nil {
		linkChartDays(win.Chart, base, q.Show, now)
	}
	return l
}

// handleAnalyticsLive is the live door: the numbers part of the Analytics tab
// (?view=tab with the tab's own query) or of the Overview card (?view=card),
// for a signed-in member of the app's account, through the traffic memo. A
// failed read answers 503 and the page keeps what it shows.
func (s *Server) handleAnalyticsLive(w http.ResponseWriter, r *http.Request) {
	_, _, acct, _, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	now := time.Now()
	card := r.URL.Query().Get("view") == "card"
	q := parseAnalyticsQuery(r.URL.Query(), now)
	if card {
		q = analyticsQuery{Range: range7d}
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	win, err := s.readAnalyticsFor(ctx, acct.Sqid, app, q, now, &s.trafficMemo)
	if err != nil {
		log.Printf("console: analytics live %s/%s: %v", acct.Sqid, app, err)
		http.Error(w, "analytics unavailable", http.StatusServiceUnavailable)
		return
	}
	// Links keep the account segment the page itself was opened under.
	nav := "/a/" + url.PathEscape(r.PathValue("sqid"))
	w.Header().Set("Cache-Control", "no-store")
	// The page's script uses an answer only when it carries this header, so
	// a sign-in page (or anything else a redirect lands on) is never pasted
	// into the page.
	w.Header().Set("X-Carlos-Live", "1")
	name := "analyticsdata"
	if card {
		name = "trafficcard"
	}
	_ = s.writeTemplate(w, http.StatusOK, name, newAnalyticsLive(&win, card, app, nav, q, now))
}

// trafficCardLive is the Overview card's live part from handleApp's read.
func trafficCardLive(win *analyticsWindow, slow bool, app, nav string, now time.Time) *analyticsLive {
	l := newAnalyticsLive(win, true, app, nav, analyticsQuery{Range: range7d}, now)
	l.Slow = slow
	return l
}

// resolveDefaults is the setting a failed read leaves the page with: the
// defaults a nil store resolves to.
func resolveDefaults(ctx context.Context, sqid, app string) telemetry.Resolved {
	res, _ := telemetry.Resolve(ctx, nil, sqid, app)
	return res
}
