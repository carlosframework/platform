package console

import (
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// The Protection tab and the operator's protection page count what the edge
// guard looked at, noted and refused over whole UTC days. These are the sums
// they render, over the sources readEdgeDays returns. A sum says only what
// the tallies held: it makes no claim that the window was fully counted,
// partly counted or when counting began, so none of its fields can be read
// as one.

// protectionReadErr is what the Protection tab says when the edge days could
// not be read (PT-C18). It stands alone: a failed read shows no headline and
// no zeros.
const protectionReadErr = "Protection counts could not be read just now. Try again in a moment."

// protectionDay is one UTC date's counts.
type protectionDay struct {
	Date    string `json:"date"`
	Checked int64  `json:"checked"`
	Watch   int64  `json:"watch"`
	Block   int64  `json:"block"`
}

// protectionSummary is a window's counts. From and To are its first and last
// dates, and Days lists every date between, oldest first, zeros included.
// Groups is never nil: a window with nothing counted holds the empty map, so
// the JSON is always {} and a reader needs no nil case.
type protectionSummary struct {
	From    string           `json:"from"`
	To      string           `json:"to"`
	Days    []protectionDay  `json:"days"`
	Checked int64            `json:"checked"`
	Watch   int64            `json:"watch"`
	Block   int64            `json:"block"`
	Groups  map[string]int64 `json:"groups"`
}

// protectionAppRow is one app's totals on the operator's page.
type protectionAppRow struct {
	Account string `json:"account"`
	App     string `json:"app"`
	Checked int64  `json:"checked"`
	Watch   int64  `json:"watch"`
	Block   int64  `json:"block"`
}

// protectionDates is the last days UTC dates up to and including now's,
// oldest first. The window is 7 or 30 whole days; any other value reads as 7.
func protectionDates(days int, now time.Time) []string {
	if days != 7 && days != 30 {
		days = 7
	}
	today := now.UTC()
	out := make([]string, days)
	for i := range out {
		out[i] = today.AddDate(0, 0, i-(days-1)).Format("2006-01-02")
	}
	return out
}

// protectionWindow builds summaries over one set of dates: it holds the
// date-to-slot index so each tally lands in its day.
type protectionWindow struct {
	sum  protectionSummary
	slot map[string]int
}

func newProtectionWindow(dates []string) *protectionWindow {
	w := &protectionWindow{
		sum:  protectionSummary{Days: make([]protectionDay, len(dates)), Groups: map[string]int64{}},
		slot: make(map[string]int, len(dates)),
	}
	for i, d := range dates {
		w.sum.Days[i].Date = d
		w.slot[d] = i
	}
	if len(dates) > 0 {
		w.sum.From, w.sum.To = dates[0], dates[len(dates)-1]
	}
	return w
}

// add folds one accepted tally from the day date into the window and returns
// the checked, watch and block counts it added there. A tally for a date
// outside the window adds nothing.
func (w *protectionWindow) add(date string, t usage.GuardTally) (checked, watch, block int64) {
	i, ok := w.slot[date]
	if !ok {
		return 0, 0, 0
	}
	for _, h := range t.Hours {
		checked += h.Checked
		watch += h.Watch
		block += h.Block
	}
	d := &w.sum.Days[i]
	d.Checked += checked
	d.Watch += watch
	d.Block += block
	w.sum.Checked += checked
	w.sum.Watch += watch
	w.sum.Block += block
	for g, n := range t.Groups {
		w.sum.Groups[g] += n
	}
	return checked, watch, block
}

// sumProtection is acct's app's counts over dates. Only tallies tallyCounts
// accepts for (acct, app) count: a fleet's tally counts for its fleet's
// owner and no one else, and a host that changed hands keeps each owner's
// tally apart, so neither sees the other's.
func sumProtection(srcs []edgeDaySource, dates []string, acct, app string) protectionSummary {
	w := newProtectionWindow(dates)
	for _, src := range srcs {
		for _, t := range src.Day.Guard {
			if tallyCounts(src, t, acct, app) {
				w.add(src.Day.Date, t)
			}
		}
	}
	return w.sum
}

// sumProtectionAll is every app's counts over dates: the window's total, and
// a row per app sorted by watch plus block, highest first, then account,
// then app. A tally is taken at its own account and app, and only where
// tallyCounts accepts it there, so a fleet's tally for an account that does
// not own the fleet is left out of the total as well as the rows. A tally
// naming no account is the ops account's, as on a route; one naming no app
// belongs to no app and is left out.
func sumProtectionAll(srcs []edgeDaySource, dates []string) (protectionSummary, []protectionAppRow) {
	w := newProtectionWindow(dates)
	type appKey struct{ account, app string }
	byApp := map[appKey]*protectionAppRow{}
	for _, src := range srcs {
		for _, t := range src.Day.Guard {
			acct := t.Account
			if acct == "" {
				acct = release.OpsAccount
			}
			if t.App == "" || !tallyCounts(src, t, acct, t.App) {
				continue
			}
			checked, watch, block := w.add(src.Day.Date, t)
			if _, in := w.slot[src.Day.Date]; !in {
				continue
			}
			k := appKey{acct, t.App}
			row := byApp[k]
			if row == nil {
				row = &protectionAppRow{Account: acct, App: t.App}
				byApp[k] = row
			}
			row.Checked += checked
			row.Watch += watch
			row.Block += block
		}
	}
	rows := make([]protectionAppRow, 0, len(byApp))
	for _, r := range byApp {
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if ca, cb := a.Watch+a.Block, b.Watch+b.Block; ca != cb {
			return ca > cb
		}
		if a.Account != b.Account {
			return a.Account < b.Account
		}
		return a.App < b.App
	})
	return w.sum, rows
}
