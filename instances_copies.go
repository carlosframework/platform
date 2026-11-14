package main

// The copies table under `carlos instances list` (stateless replicas Plan
// 4, Task 3): one row per copy of an instance with more than one copy, from
// the console's live view (the list's copies key). The main table keeps one
// row per host, its columns unchanged, so set and delete still name a host
// and a list with no such instance prints exactly what it always did.

import (
	"fmt"
	"io"

	"github.com/carlosframework/platform/internal/replicas"
)

// The copies table's heading and words. Copy: pending Paul's copy review.
const (
	copiesColBox     = "BOX"       // copy SR-4-C02
	copiesColBuild   = "BUILD"     // copy SR-4-C03
	copiesColState   = "STATE"     // copy SR-4-C04
	copiesColHealth  = "HEALTH"    // copy SR-4-C05
	copyRunning      = "running"   // copy SR-4-C07
	copyDown         = "down"      // copy SR-4-C08
	copyFailed       = "failed"    // copy SR-4-C09
	copyUnknown      = "unknown"   // copy SR-4-C10
	copyMissing      = "missing"   // copy SR-4-C11
	copyStarting     = "starting"  // copy SR-6-C02
	copyHealthy      = "Healthy"   // copy SR-4-C49
	copyUnhealthy    = "Unhealthy" // copy SR-4-C50
	copyCellMaxBytes = 128
)

// replicaCopyRow is one printed copy. It is for printing only: nothing addresses
// a copy by it.
type replicaCopyRow struct {
	Host, Box, Build, State, Health, Workers string
}

// copyRows expands r's copies into printed rows, in the console's order:
// assigned boxes, then missing slots. Every cell is checked before it is
// printed: a state word this client does not know reads unknown, and a box
// label or build unfit for a terminal reads as a dash.
func copyRows(r apiInstanceRecord) []replicaCopyRow {
	rows := make([]replicaCopyRow, 0, len(r.Copies))
	for _, c := range r.Copies {
		row := replicaCopyRow{Host: r.Host, Box: copyCell(c.Box), Build: copyCell(c.Version), State: copyState(c), Health: "-", Workers: "-"}
		switch row.State {
		case copyMissing:
			row.Box, row.Build = "-", "-"
		case copyRunning:
			row.Health = copyHealthy
		case copyDown, copyFailed:
			row.Health = copyUnhealthy
		default:
			row.Health = copyLabelUnknown
		}
		if (row.State == copyRunning || row.State == copyDown || row.State == copyFailed) &&
			c.WorkersDeclared > 0 && c.WorkersRunning >= 0 && c.WorkersRunning <= c.WorkersDeclared {
			row.Workers = fmt.Sprintf("%d/%d", c.WorkersRunning, c.WorkersDeclared)
		}
		rows = append(rows, row)
	}
	return rows
}

// copyState is a copy's state word: the console's, when it is one this
// client knows. A copy is running only when the console also calls it
// healthy.
func copyState(c replicas.Copy) string {
	switch c.State {
	case copyRunning:
		if c.Healthy {
			return copyRunning
		}
	case copyDown, copyFailed, copyMissing, copyStarting:
		return c.State
	}
	return copyUnknown
}

// Words shown in the State column. The console's wire states stay lower
// case above; these are the approved labels (SR-4-C06 to SR-4-C11), and
// Starting (SR-6-C02, #1061) for a copy that has not yet passed its health
// check. Its health cell is the one an Unknown copy shows.
const (
	copyLabelRunning  = "Running"  // copy SR-4-C07
	copyLabelDown     = "Down"     // copy SR-4-C08
	copyLabelFailed   = "Failed"   // copy SR-4-C09
	copyLabelUnknown  = "Unknown"  // copy SR-4-C10
	copyLabelMissing  = "Missing"  // copy SR-4-C11
	copyLabelStarting = "Starting" // copy SR-6-C02
)

// copyStateLabel is the printed label for a state word.
func copyStateLabel(state string) string {
	switch state {
	case copyRunning:
		return copyLabelRunning
	case copyDown:
		return copyLabelDown
	case copyFailed:
		return copyLabelFailed
	case copyMissing:
		return copyLabelMissing
	case copyStarting:
		return copyLabelStarting
	}
	return copyLabelUnknown
}

func copyCell(s string) string {
	if v := cleanConsoleText(s, copyCellMaxBytes); v != "" {
		return v
	}
	return "-"
}

// printCopiesTable prints the copies table under the main one, after a
// blank line, when any listed instance has more than one copy; otherwise
// nothing at all.
func printCopiesTable(out io.Writer, recs []apiInstanceRecord) {
	var rows []replicaCopyRow
	for _, r := range recs {
		rows = append(rows, copyRows(r)...)
	}
	if len(rows) == 0 {
		return
	}
	fmt.Fprintln(out)
	w := newTable(out)
	fmt.Fprintln(w, "HOST\t"+copiesColBox+"\t"+copiesColBuild+"\t"+copiesColState+"\t"+copiesColHealth+"\t"+instancesColWorkers)
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Host, r.Box, r.Build, copyStateLabel(r.State), r.Health, r.Workers)
	}
	w.Flush()
}
