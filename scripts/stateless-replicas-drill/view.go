package main

import "strings"

// The words carlos instances list prints that the drill reads. They are
// the CLI's printed labels, not the console's wire states: the copies
// table's State and Health cells (instances_copies.go, copyLabelRunning
// and copyHealthy, rows SR-4-C07 and SR-4-C49) and the main table's
// HEALTH cell (internal/console healthWord). The parser is tested against
// testdata/view, which the root package's
// TestReplicaDrillViewFixturesMatchRenderer keeps equal to the real
// renderer's output.
const (
	viewRunning = "Running"
	viewHealthy = "Healthy"
)

// The replicated deploy's state, as the REASON cell prints it
// (internal/console/replicadeploy.go replicaDeployDone and
// replicaDeployFailed, rows SR-4-C37 and SR-4-C15).
// TestReplicaDrillDeployStatusWords checks they are still the console's.
const (
	deployDoneStatus   = "deploy complete"
	deployFailedStatus = "the release command failed, so no copy switched to the new build"
)

// cliTable is one table carlos printed: its header's column names and the
// rune column each starts at, and its rows as cells. The CLI's tables come
// from a tabwriter that pads every cell of a column to one width, counting
// runes, so a row's cell is the text under its header word. That keeps a
// cell of several words ("Not responding", a REASON sentence) or an empty
// one (POOL) in its own column.
type cliTable struct {
	cols   []string
	starts []int
	rows   [][]string
}

// col is the index of the column named name, or -1.
func (t cliTable) col(name string) int {
	for i, c := range t.cols {
		if c == name {
			return i
		}
	}
	return -1
}

// cell is row's cell in the column named name, or "".
func (t cliTable) cell(row []string, name string) string {
	if i := t.col(name); i >= 0 && i < len(row) {
		return row[i]
	}
	return ""
}

// parseTables reads every table in out whose header starts with HOST: its
// rows are the lines under it up to a blank line or the end. A line after a
// table that is not one (a note under it) is never read as a row by the
// drill, which only reads rows whose HOST cell is its host.
func parseTables(out string) []cliTable {
	var tables []cliTable
	var cur *cliTable
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			cur = nil
			continue
		}
		if f := strings.Fields(line); len(f) > 1 && f[0] == "HOST" && strings.HasPrefix(line, "HOST") {
			tables = append(tables, headerOf(line))
			cur = &tables[len(tables)-1]
			continue
		}
		if cur == nil {
			continue
		}
		runes := []rune(line)
		row := make([]string, len(cur.starts))
		for i, start := range cur.starts {
			end := len(runes)
			if i+1 < len(cur.starts) {
				end = min(cur.starts[i+1], len(runes))
			}
			if start < end {
				row[i] = strings.TrimSpace(string(runes[start:end]))
			}
		}
		cur.rows = append(cur.rows, row)
	}
	return tables
}

// headerOf is a header line's columns. A header word is separated from the
// next by at least two spaces (the tabwriter's padding), so a column name
// of two words ("LAST ERROR") stays one.
func headerOf(line string) cliTable {
	var t cliTable
	runes := []rune(line)
	for i := 0; i < len(runes); {
		if runes[i] == ' ' {
			i++
			continue
		}
		j := i
		for j < len(runes) && !(runes[j] == ' ' && (j+1 >= len(runes) || runes[j+1] == ' ')) {
			j++
		}
		t.cols = append(t.cols, string(runes[i:j]))
		t.starts = append(t.starts, i)
		i = j
	}
	return t
}

// copyView is one host's rows in carlos instances list.
type copyView struct {
	healthy, total int    // its rows in the copies table, and the healthy ones
	mainRunning    bool   // its main row's HEALTH reads Running
	reason         string // its main row's REASON cell
}

// copiesOf reads carlos instances list for host. The copies table is the
// one whose header has BOX and HEALTH (HOST BOX BUILD STATE HEALTH
// WORKERS; a missing copy shows "-" for box and build); a host with one
// copy has none. A copy is healthy only when its State is Running and its
// Health is Healthy.
func copiesOf(out, host string) copyView {
	var v copyView
	for _, t := range parseTables(out) {
		copies := t.col("BOX") >= 0 && t.col("STATE") >= 0
		for _, row := range t.rows {
			if len(row) == 0 || row[0] != host {
				continue
			}
			if !copies {
				v.mainRunning = t.cell(row, "HEALTH") == viewRunning
				v.reason = t.cell(row, "REASON")
				continue
			}
			v.total++
			if t.cell(row, "STATE") == viewRunning && t.cell(row, "HEALTH") == viewHealthy {
				v.healthy++
			}
		}
	}
	return v
}
