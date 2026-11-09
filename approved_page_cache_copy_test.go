// approved_page_cache_copy_test.go
package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The copy gate of the edge page cache plan 1 (spec 2026-11-08). The record
// is docs/superpowers/plans/2026-11-08-edge-page-cache-copy.md. It reuses the
// asset cache gate's helpers (entryBuiltRows) and the moves gate's, so the
// parser, the em dash rule and the "text is in the file" match are the record
// formats' already.
//
//   - TestPageCacheCopyInventory: the record names exactly pageCacheCopyIDs,
//     and no row holds an em dash;
//   - TestPageCacheCopyBuiltRowsAreApprovedAndPresent: an id in
//     pageCacheCopyBuilt is an approved row, and its text is in the file it
//     names. No pending string reaches code or docs.
const pageCacheCopyRecordPath = "docs/superpowers/plans/2026-11-08-edge-page-cache-copy.md"

var pageCacheCopyIDPattern = regexp.MustCompile(`^EPC-[0-9]+$`)

// pageCacheCopyIDs is the record's inventory, pinned: EPC-1 to EPC-17.
var pageCacheCopyIDs = func() []string {
	ids := make([]string, 0, 17)
	for i := 1; i <= 17; i++ {
		ids = append(ids, "EPC-"+strconv.Itoa(i))
	}
	return ids
}()

// pageCacheCopyBuilt is every row whose text the code or docs carry. The task
// that writes a row's text adds its entry here in the same commit.
var pageCacheCopyBuilt = []string{
	"EPC-1", "EPC-2", "EPC-3", "EPC-4", "EPC-5", "EPC-6", "EPC-7",
	"EPC-8", "EPC-9", "EPC-10", "EPC-11", "EPC-12", "EPC-13", "EPC-14",
	"EPC-15", "EPC-16", "EPC-17",
}

func mustParsePageCacheCopyRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(pageCacheCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), pageCacheCopyRecordPath, pageCacheCopyIDPattern, "an EPC-<n>")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestPageCacheCopyInventory(t *testing.T) {
	rows := mustParsePageCacheCopyRecord(t)
	reportAll(t, checkMovesInventory(rows, pageCacheCopyIDs))
	// EPC-7 keeps the em dash already in today's help text (Paul left it).
	var rest []copyRow
	for _, r := range rows {
		if r.ID != "EPC-7" {
			rest = append(rest, r)
		}
	}
	reportAll(t, checkMovesNoEmDash(rest))
}

// pageCacheFragments are the rows whose text sits inside a larger literal
// (the usage constant ends in a newline, the two help lines are lines of a
// raw string). They must be inside some string literal of their file, never
// only in a comment (goLiteralMatches, approved_copy_test.go).
var pageCacheFragments = map[string]bool{"EPC-2": true, "EPC-6": true, "EPC-7": true}

func TestApprovedPageCacheCopy(t *testing.T) {
	built, problems := entryBuiltRows(mustParsePageCacheCopyRecord(t), pageCacheCopyBuilt, "pageCacheCopyBuilt")
	// The record is a markdown table, where a literal pipe in a cell is
	// written \|; the code and docs carry the plain pipe.
	var whole []copyRow
	for _, r := range built {
		r.Text = strings.ReplaceAll(r.Text, `\|`, "|")
		if !pageCacheFragments[r.ID] {
			whole = append(whole, r)
			continue
		}
		body, err := os.ReadFile(r.Path())
		if err != nil {
			problems = append(problems, r.ID+": "+err.Error())
			continue
		}
		if !goLiteralMatches(body, func(v string) bool { return strings.Contains(v, r.Text) }) {
			problems = append(problems, r.ID+": "+r.Path()+" has no string literal holding the approved text "+strconv.Quote(r.Text))
		}
	}
	reportAll(t, append(problems, checkMovesApplied(whole, ".")...))
}
