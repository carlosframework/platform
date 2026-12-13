package console

import (
	"fmt"
	"strings"
	"time"
)

// How the operator pages group audit rows for display (Paul, 2026-10-31):
// one person's burst of actions should not hide everyone else's. Three
// display-only rules, none of which changes a stored row:
//
//   - a ship followed by the promote of the same build, by the same actor
//     on the same app within activityBurstGap, shows as one row
//     (mergeShipPromote): the dashboard, Activity and the person page;
//   - on Activity, a run of rows by the same actor on the same app (or
//     with no app), each within activityBurstGap of the row above it,
//     folds into one row that opens onto them (foldBursts);
//   - the dashboard's Latest activity is one row per person (dashActors).
//
// Everything works on rows already read, newest first by id: nothing here
// reads the store.

// activityBurstGap is the longest gap between two rows of one burst, and
// between a ship and the promote it merges with.
const activityBurstGap = 10 * time.Minute

// activityRow is one row as an operator list shows it: a stored audit row,
// or a ship and the promote of its build merged into one (Detail then
// holds the merged sentence, and the row is the promote's: its id, time
// and action). N is how many stored rows it stands for, 1 or 2.
type activityRow struct {
	FeedRow
	N int
	// Oldest is the time of the oldest stored row the line stands for:
	// a merged ship and promote is timed at the promote (At) but began at
	// the ship, and a burst is judged on the gap from there.
	Oldest time.Time
}

// oldest is when the line's first stored row happened (At for a line of
// one row).
func (r activityRow) oldest() time.Time {
	if r.Oldest.IsZero() {
		return r.At
	}
	return r.Oldest
}

// The source markers a merged row accepts: the ship's (apicli.go's ship,
// apiship_rootfs.go's rootfs ship) and the promote's (apicli.go's promote).
// A console promote (no marker) or a confirmed proposal ("(proposed by
// ...)") is never merged: the merged sentence could not say both sources.
var (
	activityShipSources   = map[string]bool{"(cli)": true, "(cli, rootfs)": true}
	activityPromoteSource = "(cli)"
)

// activityParseShip reads a ship row's stored Detail, "shipped <build>
// <marker>": ok only for that exact shape with a known marker.
func activityParseShip(r FeedRow) (build, marker string, ok bool) {
	if r.Action != "ship" {
		return "", "", false
	}
	rest, ok := strings.CutPrefix(r.Detail, "shipped ")
	if !ok {
		return "", "", false
	}
	build, marker, ok = strings.Cut(rest, " ")
	if !ok || build == "" || !activityShipSources[marker] {
		return "", "", false
	}
	return build, marker, true
}

// activityParsePromote reads a promote row's stored Detail, "promoted
// <build> to <channel> (cli)": ok only for that exact shape.
func activityParsePromote(r FeedRow) (build, channel string, ok bool) {
	if r.Action != "promote" {
		return "", "", false
	}
	build, channel, ok = parsePromoteDetail(r.Detail)
	if !ok || r.Detail != "promoted "+build+" to "+channel+" "+activityPromoteSource {
		return "", "", false
	}
	return build, channel, true
}

// parsePromoteDetail reads a promote's stored detail, "promoted <build> to
// <channel>", alone or followed by one parenthesised note after a space
// (the CLI's "(cli)", a proposal's "(proposed by ...)"). The build holds no
// white space; the channel is up to the first space. ok only for that
// shape.
func parsePromoteDetail(detail string) (build, channel string, ok bool) {
	rest, ok := strings.CutPrefix(detail, "promoted ")
	if !ok {
		return "", "", false
	}
	build, rest, ok = strings.Cut(rest, " to ")
	if !ok || build == "" || strings.ContainsAny(build, " \t\n") {
		return "", "", false
	}
	channel, note, hasNote := strings.Cut(rest, " ")
	if channel == "" || (hasNote && (len(note) < 2 || note[0] != '(' || note[len(note)-1] != ')')) {
		return "", "", false
	}
	return build, channel, true
}

// activityMerge is the one row a promote and the row below it (older)
// show as, when that row is the ship of the same build by the same actor
// on the same app of the same account, no more than activityBurstGap
// before it.
func activityMerge(promote, ship FeedRow) (activityRow, bool) {
	build, channel, ok := activityParsePromote(promote)
	if !ok {
		return activityRow{}, false
	}
	shipped, marker, ok := activityParseShip(ship)
	if !ok || shipped != build {
		return activityRow{}, false
	}
	if promote.Address != ship.Address || promote.AccountSqid != ship.AccountSqid || promote.App != ship.App || promote.App == "" {
		return activityRow{}, false
	}
	if gap := promote.At.Sub(ship.At); gap < 0 || gap > activityBurstGap {
		return activityRow{}, false
	}
	merged := promote
	merged.Detail = fmt.Sprintf(activityShippedPromoted, build, channel, marker)
	return activityRow{FeedRow: merged, N: 2, Oldest: ship.At}, true
}

// mergeShipPromote is rows (newest first) as a list shows them: each
// promote directly above the ship it merges with (activityMerge) becomes
// one row, timed at the promote; every other row stands as it is.
func mergeShipPromote(rows []FeedRow) []activityRow {
	out := make([]activityRow, 0, len(rows))
	for i := 0; i < len(rows); i++ {
		if i+1 < len(rows) {
			if m, ok := activityMerge(rows[i], rows[i+1]); ok {
				out = append(out, m)
				i++
				continue
			}
		}
		out = append(out, activityRow{FeedRow: rows[i], N: 1})
	}
	return out
}

// activityEntry is one line of Activity: a row, or a burst folded into
// one (Rows holds the burst's rows, newest first, and the line is its
// newest). Actions is the stored rows the line stands for.
type activityEntry struct {
	activityRow
	Rows    []activityRow
	Actions int
}

// Folded is whether the line is a burst of two rows or more.
func (e activityEntry) Folded() bool { return len(e.Rows) > 1 }

// FoldText is a burst's What: how many actions, and on which app.
func (e activityEntry) FoldText() string {
	if e.App != "" {
		return fmt.Sprintf(activityFoldOnApp, e.Actions, e.App)
	}
	return fmt.Sprintf(activityFoldBare, e.Actions)
}

// activitySameBurst is whether b, the row below a, continues a's burst:
// the same actor, account and app (or both with no app), no more than
// activityBurstGap apart. The gap is between consecutive stored rows: from
// a's oldest (a merged line's ship) to b's newest (a merged line's
// promote), so merging never splits a burst the stored rows make.
func activitySameBurst(a, b activityRow) bool {
	if a.Address != b.Address || a.AccountSqid != b.AccountSqid || a.App != b.App {
		return false
	}
	gap := a.oldest().Sub(b.At)
	if gap < 0 {
		gap = -gap
	}
	return gap <= activityBurstGap
}

// foldBursts is rows (newest first) as Activity's lines, in the same
// order: each run of rows where every row continues the burst of the one
// above it (activitySameBurst) is one line; a run of one is a plain line.
func foldBursts(rows []activityRow) []activityEntry {
	var out []activityEntry
	for i := 0; i < len(rows); {
		j := i + 1
		for j < len(rows) && activitySameBurst(rows[j-1], rows[j]) {
			j++
		}
		e := activityEntry{activityRow: rows[i]}
		for _, r := range rows[i:j] {
			e.Actions += r.N
		}
		if j-i > 1 {
			e.Rows = rows[i:j]
		}
		out = append(out, e)
		i = j
	}
	return out
}

// dashActor is one person on the dashboard's Latest activity: their newest
// row's time, how many actions they made in the window, their latest
// action (ship and promote merged) and the apps they touched.
type dashActor struct {
	Address string
	At      time.Time
	Actions int
	Latest  activityRow
	// RecentSqid and RecentApp name the most recent app they touched ("" when
	// no row of theirs names an app); More is how many others.
	RecentSqid, RecentApp string
	More                  int
	// Open is the recent app's public address, "" when it is not deployed.
	Open string
}

// recent is the most recent app they touched.
func (a dashActor) recent() AppRef { return AppRef{Sqid: a.RecentSqid, App: a.RecentApp} }

// AppHref is the recent app's row on Apps.
func (a dashActor) AppHref() string { return opAppHref(a.RecentSqid, a.RecentApp) }

// MoreText is the count of other apps, after the app's name: " and 2 more";
// "" when there are none.
func (a dashActor) MoreText() string {
	if a.More == 0 {
		return ""
	}
	return fmt.Sprintf(activityAppsMore, "", a.More)
}

// OpenLabel is the Open link's accessible name.
func (a dashActor) OpenLabel() string { return fmt.Sprintf(dashActivityOpenLabel, a.RecentApp) }

// OpenText is the Open link's text.
func (dashActor) OpenText() string { return dashActivityOpen }

// ActionsText is the Actions cell.
func (a dashActor) ActionsText() string {
	if a.Actions == 1 {
		return activityActionsOne
	}
	return fmt.Sprintf(activityActionsMany, a.Actions)
}

// dashActors is up to limit people from rows (newest first), one each,
// in the order of their newest row. An app is its account and name: two
// accounts' apps of one name are two apps.
func dashActors(rows []FeedRow, limit int) []dashActor {
	var order []string
	byActor := map[string][]FeedRow{}
	for _, r := range rows {
		if _, ok := byActor[r.Address]; !ok {
			order = append(order, r.Address)
		}
		byActor[r.Address] = append(byActor[r.Address], r)
	}
	if len(order) > limit {
		order = order[:limit]
	}
	out := make([]dashActor, 0, len(order))
	for _, who := range order {
		mine := byActor[who]
		a := dashActor{Address: who, At: mine[0].At, Actions: len(mine), Latest: mergeShipPromote(mine)[0]}
		type appKey struct{ acct, app string }
		seen := map[appKey]bool{}
		for _, r := range mine {
			if r.App == "" {
				continue
			}
			if len(seen) == 0 {
				a.RecentSqid, a.RecentApp = r.AccountSqid, r.App
			}
			seen[appKey{r.AccountSqid, r.App}] = true
		}
		if len(seen) > 1 {
			a.More = len(seen) - 1
		}
		out = append(out, a)
	}
	return out
}
