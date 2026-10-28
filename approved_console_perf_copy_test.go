// approved_console_perf_copy_test.go
package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The copy gate of the console perf plans (spec 2026-10-25, Part 2). The
// record is docs/superpowers/plans/2026-10-25-console-perf-copy.md. It reuses
// the moves gate's helpers (parseCopyTable, checkMovesInventory,
// checkMovesNoEmDash, checkRunBuilt, checkRunApplied), exactly as the edge
// asset cache gate does, so the parser, the em dash rule and the "text is in
// the file" match are the record formats' already. The two-tier budget's rows
// (CPF-20 on) are a second record, 2026-10-28-console-budget-copy.md, read
// beside the first as one inventory.
//
//   - TestConsolePerfCopyInventory: the record names exactly
//     consolePerfCopyIDs, and no row holds an em dash;
//   - TestConsolePerfCopyBuiltRowsAreApprovedAndPresent: an id in
//     consolePerfCopyBuilt is an approved row, and its text is in the file it
//     names. No pending string reaches code or templates.
const consolePerfCopyRecordPath = "docs/superpowers/plans/2026-10-25-console-perf-copy.md"

// consoleBudgetCopyRecordPath is the two-tier budget's record (CPF-20 on).
const consoleBudgetCopyRecordPath = "docs/superpowers/plans/2026-10-28-console-budget-copy.md"

var consolePerfCopyIDPattern = regexp.MustCompile(`^CPF-[0-9]+$`)

// consolePerfCopyIDs is the records' inventory, pinned: CPF-1 to CPF-11
// (plan 1) and CPF-20 to CPF-30 (the two-tier budget).
var consolePerfCopyIDs = func() []string {
	ids := make([]string, 0, 22)
	for i := 1; i <= 11; i++ {
		ids = append(ids, "CPF-"+strconv.Itoa(i))
	}
	for i := 20; i <= 30; i++ {
		ids = append(ids, "CPF-"+strconv.Itoa(i))
	}
	return ids
}()

// consolePerfCopyBuilt is every row whose text the code or templates carry.
// The task that writes a row's text adds its entry here in the same commit,
// once the row is approved. An entry is "CPF-n", checked in the row's first
// file, or "CPF-n@<path>", checked in that file. The record's file cell is
// metadata and is never edited for this.
//
// CPF-2 and CPF-11 are retired: the two-tier budget replaced them with CPF-20
// and CPF-27, and their rows stay in the first record as history. CPF-20 is
// retired in turn by CPF-30 (it miscounted the window), its row kept as
// history in the second record.
var consolePerfCopyBuilt = []string{
	"CPF-1", "CPF-3", "CPF-4", "CPF-5", "CPF-6",
	"CPF-7", "CPF-8", "CPF-9", "CPF-10",
	"CPF-21", "CPF-22", "CPF-23", "CPF-24",
	"CPF-25", "CPF-26", "CPF-27", "CPF-28", "CPF-29", "CPF-30",
}

// consolePerfBuiltRows is entryBuiltRows (approved_asset_cache_copy_test.go)
// for consolePerfCopyBuilt: the same entry resolution, so the two gates cannot
// drift apart.
func consolePerfBuiltRows(rows []copyRow, entries []string) ([]copyRow, []string) {
	return entryBuiltRows(rows, entries, "consolePerfCopyBuilt")
}

// checkConsolePerfBuilt is every problem with the built entries: not
// approved, no row, named twice, or the text absent from the entry's file
// under root.
func checkConsolePerfBuilt(rows []copyRow, entries []string, root string) []string {
	built, problems := consolePerfBuiltRows(rows, entries)
	return append(problems, checkRunApplied(built, root)...)
}

// mustParseConsolePerfCopyRecord reads both records as one, refusing an id
// that is in both.
func mustParseConsolePerfCopyRecord(t *testing.T) []copyRow {
	t.Helper()
	var rows []copyRow
	seen := map[string]string{}
	for _, path := range []string{consolePerfCopyRecordPath, consoleBudgetCopyRecordPath} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		part, err := parseCopyTable(string(raw), path, consolePerfCopyIDPattern, "a CPF-<n>")
		if err != nil {
			t.Fatal(err)
		}
		if len(part) == 0 {
			t.Fatalf("%s has no rows", path)
		}
		for _, r := range part {
			if prev, dup := seen[r.ID]; dup {
				t.Fatalf("copy id %s is in both %s and %s", r.ID, prev, path)
			}
			seen[r.ID] = path
		}
		rows = append(rows, part...)
	}
	return rows
}

func TestConsolePerfCopyInventory(t *testing.T) {
	rows := mustParseConsolePerfCopyRecord(t)
	reportAll(t, checkMovesInventory(rows, consolePerfCopyIDs))
	reportAll(t, checkMovesNoEmDash(rows))
}

func TestConsolePerfCopyBuiltRowsAreApprovedAndPresent(t *testing.T) {
	reportAll(t, checkConsolePerfBuilt(mustParseConsolePerfCopyRecord(t), consolePerfCopyBuilt, "."))
}

// The gate itself: text missing from its file, a pending row, an id with
// no row and a repeated entry are refused. No case here uses "@path": that
// entry form is the shared entryBuiltRows', tested with the asset cache
// gate (TestAssetCacheCopyGateChecksTheNamedFile).
func TestConsolePerfCopyGateRefusesWhatItShould(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/has.html", []byte("<h2>Console speed</h2>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rows := []copyRow{
		{ID: "T-1", File: "has.html", Text: "Console speed", Status: "approved"},
		{ID: "T-2", File: "has.html", Text: "Something else", Status: "approved"},
		{ID: "T-3", File: "has.html", Text: "Console speed", Status: "pending"},
	}
	cases := []struct {
		name    string
		entries []string
		want    string // "" passes; else a substring of the one problem
	}{
		{"text in the file passes", []string{"T-1"}, ""},
		{"text absent fails", []string{"T-2"}, "T-2:"},
		{"a pending row", []string{"T-3"}, "T-3 is built but pending"},
		{"an id with no row", []string{"T-9"}, "no row for"},
		{"an entry named twice", []string{"T-1", "T-1"}, "twice"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := checkConsolePerfBuilt(rows, c.entries, dir)
			switch {
			case c.want == "" && len(got) != 0:
				t.Errorf("problems = %q, want none", got)
			case c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)):
				t.Errorf("problems = %q, want one containing %q", got, c.want)
			}
		})
	}
}
