// approved_edge_protect_copy_test.go
package main

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The copy gate of edge protection Plan 2 (the block page, `carlos explain`
// and its docs), over docs/superpowers/plans/2026-10-25-edge-protection-2-copy.md.
// It reuses the moves gate's parser and checks, as the db region forward
// gate does:
//
//   - TestEdgeProtectCopyRecordIsComplete: the record names exactly
//     edgeProtectCopyIDs;
//   - TestEdgeProtectCopyHasNoEmDash;
//   - TestEdgeProtectBuiltCopyIsApproved: an id in edgeProtectCopyBuilt is an
//     approved row. No pending string reaches docs as approved text;
//   - TestEdgeProtectBuiltCopyIsApplied: a built row's text is in the file it
//     names;
//   - TestEdgeProtectWiredCopyIsPendingAndApplied: a wired id is a pending,
//     non-docs row whose text is in its file;
//   - TestEdgeProtectCopyAccounted: every id is built or wired, once;
//   - TestEdgeProtectCopyNoneWired: nothing is wired, the review being done.
const edgeProtectCopyRecordPath = "docs/superpowers/plans/2026-10-25-edge-protection-2-copy.md"

var edgeProtectCopyIDPattern = regexp.MustCompile(`^EP-[0-9]+$`)

// edgeProtectCopyIDs is the record's inventory, pinned: EP-1 to EP-14.
var edgeProtectCopyIDs = func() []string {
	ids := make([]string, 0, 14)
	for i := 1; i <= 14; i++ {
		ids = append(ids, "EP-"+strconv.Itoa(i))
	}
	return ids
}()

// edgeProtectCopyBuilt is every id whose approved text the code or docs
// carry: all fourteen since Paul's copy review of 2026-10-25, which approved
// every row unedited. EP-3 is the docs entry in docs/site/cli.md and EP-14 is
// the `explain` line of the top-level usage in main.go.
var edgeProtectCopyBuilt = []string{
	"EP-1", "EP-2", "EP-3", "EP-4", "EP-5", "EP-6", "EP-7", "EP-8", "EP-9", "EP-10", "EP-11", "EP-12", "EP-13", "EP-14",
}

// edgeProtectCopyWired is every id whose PENDING text the code already
// carries, so the branch can be built and tested before the copy review.
// It is empty now the review is done: each id moved to edgeProtectCopyBuilt
// when its row was approved. The gate stays for the next plan's copy.
var edgeProtectCopyWired = []string{}

func mustParseEdgeProtectRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(edgeProtectCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), edgeProtectCopyRecordPath, edgeProtectCopyIDPattern, "an EP-<n>")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestEdgeProtectCopyRecordIsComplete(t *testing.T) {
	reportAll(t, checkMovesInventory(mustParseEdgeProtectRecord(t), edgeProtectCopyIDs))
}

func TestEdgeProtectCopyHasNoEmDash(t *testing.T) {
	reportAll(t, checkMovesNoEmDash(mustParseEdgeProtectRecord(t)))
}

func TestEdgeProtectBuiltCopyIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(mustParseEdgeProtectRecord(t), edgeProtectCopyBuilt))
}

func TestEdgeProtectBuiltCopyIsApplied(t *testing.T) {
	rows := builtRows(mustParseEdgeProtectRecord(t), edgeProtectCopyBuilt)
	for i := range rows {
		rows[i].Text = strings.ReplaceAll(rows[i].Text, `\n`, "\n")
	}
	reportAll(t, checkRunApplied(rows, "."))
}

// checkEdgeProtectWired: a wired id is a pending row the record has, named
// once, not built as well, not a docs row, and its text is in the file it
// names (so the review's edits must reach the code).
func checkEdgeProtectWired(rows []copyRow, wired, built []string) []string {
	byID := map[string]copyRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	isBuilt := map[string]bool{}
	for _, id := range built {
		isBuilt[id] = true
	}
	var out []string
	var apply []copyRow
	seen := map[string]bool{}
	for _, id := range wired {
		if seen[id] {
			out = append(out, fmt.Sprintf("edgeProtectCopyWired names %s twice", id))
		}
		seen[id] = true
		r, ok := byID[id]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("edgeProtectCopyWired names %s, which the record has no row for", id))
			continue
		case isBuilt[id]:
			out = append(out, fmt.Sprintf("%s is both wired and built: an approved row moves to edgeProtectCopyBuilt", id))
		case r.Status != "pending":
			out = append(out, fmt.Sprintf("%s is %s: an approved row moves from edgeProtectCopyWired to edgeProtectCopyBuilt", id, r.Status))
		case strings.HasPrefix(r.Path(), "docs/"):
			out = append(out, fmt.Sprintf("%s is a docs row: pending docs text is never wired", id))
		}
		r.Status = "approved" // checkMovesApplied reads approved rows only
		apply = append(apply, r)
	}
	return append(out, checkMovesApplied(apply, ".")...)
}

func TestEdgeProtectWiredCopyIsPendingAndApplied(t *testing.T) {
	rows := mustParseEdgeProtectRecord(t)
	for i := range rows {
		rows[i].Text = strings.ReplaceAll(rows[i].Text, `\n`, "\n")
	}
	reportAll(t, checkEdgeProtectWired(rows, edgeProtectCopyWired, edgeProtectCopyBuilt))
}

// checkEdgeProtectAccounted: every id in the inventory is in exactly one of
// built and wired. The docs row is no exception now that it is approved and
// written.
func checkEdgeProtectAccounted(ids, built, wired []string) []string {
	count := map[string]int{}
	for _, id := range built {
		count[id]++
	}
	for _, id := range wired {
		count[id]++
	}
	var out []string
	for _, id := range ids {
		if n := count[id]; n != 1 {
			out = append(out, fmt.Sprintf("%s is named %d times across edgeProtectCopyBuilt and edgeProtectCopyWired, want exactly 1", id, n))
		}
	}
	return out
}

func TestEdgeProtectCopyAccounted(t *testing.T) {
	reportAll(t, checkEdgeProtectAccounted(edgeProtectCopyIDs, edgeProtectCopyBuilt, edgeProtectCopyWired))
}

// The copy review is over: no pending text is left wired, so every string
// the code speaks is an approved, built row.
func TestEdgeProtectCopyNoneWired(t *testing.T) {
	if len(edgeProtectCopyWired) != 0 {
		t.Errorf("edgeProtectCopyWired = %q, want empty: the copy review approved every row", edgeProtectCopyWired)
	}
}

// The gate bites: a wired row whose text is not in its file, an approved row
// left wired, and a docs row wired are each refused; an id in neither list
// and an id in both are each refused by the accounting.
func TestEdgeProtectGatesRefuse(t *testing.T) {
	rows := []copyRow{
		{"EP-1", "internal/edge/guard.go", "nothing like this sentence is in the file.", "pending"},
		{"EP-2", "internal/edge/guard.go", "x", "approved"},
		{"EP-3", "docs/site/cli.md", "x", "pending"},
	}
	got := checkEdgeProtectWired(rows, []string{"EP-1", "EP-2", "EP-3"}, nil)
	for _, want := range []string{"does not contain the approved text", "EP-2 is approved", "EP-3 is a docs row"} {
		found := false
		for _, g := range got {
			found = found || strings.Contains(g, want)
		}
		if !found {
			t.Errorf("no problem saying %q in %q", want, got)
		}
	}
	acc := checkEdgeProtectAccounted([]string{"EP-1", "EP-2"}, []string{"EP-1"}, []string{"EP-1"})
	if len(acc) != 2 || !strings.Contains(acc[0], "EP-1") || !strings.Contains(acc[1], "EP-2") {
		t.Errorf("accounting problems = %q, want EP-1 twice and EP-2 missing", acc)
	}
}
