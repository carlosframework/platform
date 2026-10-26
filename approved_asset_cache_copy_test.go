// approved_asset_cache_copy_test.go
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The copy gate of the edge asset cache plans (spec 2026-10-24). The record
// is docs/superpowers/plans/2026-10-24-edge-asset-cache-copy.md. It reuses
// the moves gate's helpers (parseCopyTable, checkMovesInventory,
// checkMovesNoEmDash, checkRunBuilt, builtRows, checkRunApplied), so the
// parser, the em dash rule and the "text is in the file" match are the
// record formats' already.
//
//   - TestAssetCacheCopyInventory: the record names exactly
//     assetCacheCopyIDs, and no row holds an em dash;
//   - TestAssetCacheCopyBuiltRowsAreApprovedAndPresent: an id in
//     assetCacheCopyBuilt is an approved row, and its text is in the file it
//     names. No pending string reaches code or docs.
const assetCacheCopyRecordPath = "docs/superpowers/plans/2026-10-24-edge-asset-cache-copy.md"

var assetCacheCopyIDPattern = regexp.MustCompile(`^EAC-[0-9]+$`)

// assetCacheCopyIDs is the record's inventory, pinned: EAC-1 to EAC-26.
// EAC-23 and EAC-24 are plan 3 Task 10's two docs rows, EAC-25 the status
// list cut short (added in plan 1 task 10's review) and EAC-26 the status
// table's unknown (plan 3 Task 12).
var assetCacheCopyIDs = func() []string {
	ids := make([]string, 0, 26)
	for i := 1; i <= 26; i++ {
		ids = append(ids, "EAC-"+strconv.Itoa(i))
	}
	return ids
}()

// assetCachePlan3ApprovalPath is Paul's plan 3 copy review (2026-10-25): the
// texts of EAC-23, EAC-24, EAC-26 and the revised EAC-16.
const assetCachePlan3ApprovalPath = "docs/superpowers/plans/2026-10-24-edge-asset-cache-copy-approved-plan3.json"

// assetCacheCopyBuilt is every row whose text the code or docs carry. The task
// that writes a row's text adds its entry here in the same commit, once Paul
// has approved the row. An entry is "EAC-n", checked in the row's first file,
// or "EAC-n@<path>", checked in that file: a row that names several files
// (EAC-1, EAC-8) gets one "@" entry per file as each is written. The record's
// file cell is metadata and is never edited for this.
var assetCacheCopyBuilt = []string{
	"EAC-3", "EAC-4", "EAC-5", "EAC-6", "EAC-7",
	"EAC-8@internal/release/release.go",
	"EAC-1", "EAC-8@cli.go", "EAC-8@internal/console/apiship_assets.go",
	"EAC-21", "EAC-22",
	"EAC-2", "EAC-9", "EAC-20",
	"EAC-15",
	"EAC-10", "EAC-11", "EAC-12", "EAC-13", "EAC-14",
	"EAC-16", "EAC-17", "EAC-18", "EAC-19",
	"EAC-25",
	"EAC-26",
	"EAC-23", "EAC-24",
}

// assetCacheBuiltRows is entryBuiltRows for assetCacheCopyBuilt.
func assetCacheBuiltRows(rows []copyRow, entries []string) ([]copyRow, []string) {
	return entryBuiltRows(rows, entries, "assetCacheCopyBuilt")
}

// entryBuiltRows turns built entries into the rows to check: one per entry,
// its file replaced by the entry's "@path" if it has one, and the record's \n
// and \t (a cell holds one line) turned into the real characters. It also
// reports an entry named twice (as "<listName> names <entry> twice"), and
// (checkRunBuilt) an id with no row or a row that is not approved. The edge
// asset cache and console perf copy gates both build their checks on it.
func entryBuiltRows(rows []copyRow, entries []string, listName string) ([]copyRow, []string) {
	byID := map[string]copyRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	var out []copyRow
	var problems []string
	var ids []string
	seenEntry, seenID := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		if seenEntry[e] {
			problems = append(problems, listName+" names "+e+" twice")
			continue
		}
		seenEntry[e] = true
		id, path, at := strings.Cut(e, "@")
		if !seenID[id] {
			seenID[id] = true
			ids = append(ids, id)
		}
		r, ok := byID[id]
		if !ok {
			continue // checkRunBuilt reports it
		}
		if at {
			r.File = path
		}
		r.Text = strings.ReplaceAll(r.Text, `\n`, "\n")
		r.Text = strings.ReplaceAll(r.Text, `\t`, "\t")
		out = append(out, r)
	}
	return out, append(problems, checkRunBuilt(rows, ids)...)
}

// checkAssetCacheBuilt is every problem with the built entries: not approved,
// no row, named twice, or the text absent from the entry's file under root.
func checkAssetCacheBuilt(rows []copyRow, entries []string, root string) []string {
	built, problems := assetCacheBuiltRows(rows, entries)
	return append(problems, checkRunApplied(built, root)...)
}

func mustParseAssetCacheCopyRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(assetCacheCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), assetCacheCopyRecordPath, assetCacheCopyIDPattern, "an EAC-<n>")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAssetCacheCopyInventory(t *testing.T) {
	rows := mustParseAssetCacheCopyRecord(t)
	reportAll(t, checkMovesInventory(rows, assetCacheCopyIDs))
	reportAll(t, checkMovesNoEmDash(rows))
}

func TestAssetCacheCopyBuiltRowsAreApprovedAndPresent(t *testing.T) {
	reportAll(t, checkAssetCacheBuilt(mustParseAssetCacheCopyRecord(t), assetCacheCopyBuilt, "."))
}

// TestAssetCacheCopyRecordsThePlan3Approval: every id Paul approved in the
// plan 3 review that the record already carries has the approved text,
// verbatim, so the revised EAC-16 cannot drift back to the plan 1 wording
// (and, through TestAssetCacheCopyBuiltRowsAreApprovedAndPresent, neither
// can docs/site/cli.md). An approved id the record does not carry is not
// checked here; the inventory pins when it arrives.
func TestAssetCacheCopyRecordsThePlan3Approval(t *testing.T) {
	raw, err := os.ReadFile(assetCachePlan3ApprovalPath)
	if err != nil {
		t.Fatal(err)
	}
	var approval struct {
		Action  string `json:"action"`
		Strings []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"strings"`
	}
	if err := json.Unmarshal(raw, &approval); err != nil {
		t.Fatal(err)
	}
	if approval.Action != "approve" {
		t.Fatalf("%s: action %q, want approve", assetCachePlan3ApprovalPath, approval.Action)
	}
	byID := map[string]string{}
	for _, r := range mustParseAssetCacheCopyRecord(t) {
		byID[r.ID] = strings.ReplaceAll(r.Text, `\n`, "\n")
	}
	for _, id := range []string{"EAC-16", "EAC-23", "EAC-24", "EAC-26"} {
		if _, ok := byID[id]; !ok {
			t.Errorf("the record has no %s row", id)
		}
	}
	for _, s := range approval.Strings {
		got, ok := byID[s.ID]
		if !ok {
			continue
		}
		if got != s.Text {
			t.Errorf("%s: the record says %q, Paul approved %q", s.ID, got, s.Text)
		}
	}
}

// The gate itself: an "@path" entry is checked in that file, and the record's
// \n and \t are real characters when matched against a Go literal.
func TestAssetCacheCopyGateChecksTheNamedFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("has.go", "package p\n\nvar one = \"the first sentence goes here.\"\n")
	write("lacks.go", "package p\n\nvar one = \"some other sentence entirely.\"\n")
	write("multi.go", "package p\n\nvar m = \"HOST\\tFOLDERS\\n\\nthe table is done when it says so.\"\n")
	write("altered.go", "package p\n\nvar m = \"HOST\\tFOLDERS\\n\\nthe table is done when it says so!\"\n")
	write("spaces.go", "package p\n\nvar m = \"HOST FOLDERS\\n\\nthe table is done when it says so.\"\n")
	rows := []copyRow{
		{ID: "T-1", File: "lacks.go (also has.go)", Text: "the first sentence goes here.", Status: "approved"},
		{ID: "T-2", File: "multi.go", Text: `HOST\tFOLDERS\n\nthe table is done when it says so.`, Status: "approved"},
		{ID: "T-3", File: "x.go", Text: "a pending sentence goes here.", Status: "pending"},
	}
	cases := []struct {
		name    string
		entries []string
		want    string // "" passes; else a substring of the one problem
	}{
		{"@path with the text passes", []string{"T-1@has.go"}, ""},
		{"@path without the text fails", []string{"T-1@lacks.go"}, "T-1: lacks.go does not contain"},
		{"a bare id checks the row's first file", []string{"T-1"}, "T-1: lacks.go does not contain"},
		{"two files, one missing", []string{"T-1@has.go", "T-1@lacks.go"}, "T-1: lacks.go does not contain"},
		{"a missing file fails", []string{"T-1@nope.go"}, "T-1:"},
		{"escaped tab and newlines match the literal", []string{"T-2"}, ""},
		{"an altered literal is rejected", []string{"T-2@altered.go"}, "T-2: altered.go does not contain"},
		{"a tab turned into a space is rejected", []string{"T-2@spaces.go"}, "T-2: spaces.go does not contain"},
		{"an entry named twice", []string{"T-1@has.go", "T-1@has.go"}, "twice"},
		{"a pending row", []string{"T-3"}, "T-3 is built but pending"},
		{"an id with no row", []string{"T-9"}, "no row for"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := checkAssetCacheBuilt(rows, c.entries, dir)
			switch {
			case c.want == "" && len(got) != 0:
				t.Errorf("problems = %q, want none", got)
			case c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)):
				t.Errorf("problems = %q, want one containing %q", got, c.want)
			}
		})
	}
}
