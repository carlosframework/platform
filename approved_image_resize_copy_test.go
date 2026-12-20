// approved_image_resize_copy_test.go
package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The copy gate of edge image resizing plan 1 (spec 2026-11-10). The record
// is docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md. It reuses
// the asset cache gate's helpers (entryBuiltRows) and the moves gate's
// (parseCopyTable, checkMovesInventory, checkMovesNoEmDash,
// checkMovesApplied), so the parser, the em dash rule and the "text is in the
// file" match are the record formats' already.
//
//   - TestImageResizeCopyInventory: the record names exactly
//     imageResizeCopyIDs, and no row holds an em dash;
//   - TestImageResizeCopyBuiltRowsAreApprovedAndPresent: an id in
//     imageResizeCopyBuilt is an approved row, and its text is in the file it
//     names. No pending string reaches code or docs.
const imageResizeCopyRecordPath = "docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md"

var imageResizeCopyIDPattern = regexp.MustCompile(`^IMG-[0-9]+$`)

// imageResizeCopyIDs is the record's inventory, pinned: IMG-1 to IMG-28 and
// IMG-41 to IMG-54 are plan 1's, IMG-29 to IMG-40 plan 2's docs page, and
// IMG-55 that page's line in the docs menu.
var imageResizeCopyIDs = func() []string {
	ids := make([]string, 0, 55)
	for i := 1; i <= 55; i++ {
		ids = append(ids, "IMG-"+strconv.Itoa(i))
	}
	return ids
}()

// imageResizeCopyBuilt is every row whose text the code or docs carry. The
// task that writes a row's text adds its entry here in the same commit, once
// Paul has approved the row. An entry is "IMG-n", checked in the row's first
// file, or "IMG-n@<path>", checked in that file (entryBuiltRows): IMG-1 gets
// one "@" entry per file as each is written.
var imageResizeCopyBuilt = []string{
	// Task 4: declared sizes on ship, deploy and the console's ship door.
	"IMG-1", "IMG-2", "IMG-3", "IMG-4", "IMG-5", "IMG-6", "IMG-7", "IMG-8", "IMG-9", "IMG-10", "IMG-11",
	// Task 6: the console's image key refusals.
	"IMG-16", "IMG-17", "IMG-28", "IMG-41",
	// Task 14: carlos images, the status columns and the docs.
	"IMG-12", "IMG-13", "IMG-14", "IMG-15", "IMG-18", "IMG-19", "IMG-20", "IMG-21", "IMG-22", "IMG-23",
	"IMG-24", "IMG-25", "IMG-26", "IMG-27", "IMG-42", "IMG-43", "IMG-44", "IMG-45", "IMG-46", "IMG-47",
	"IMG-48", "IMG-49", "IMG-50", "IMG-51", "IMG-52", "IMG-53", "IMG-54",
	// Plan 2, Task 8: the "Resizing images" page, its line in the docs menu
	// and the link to it under carlos images.
	"IMG-29", "IMG-30", "IMG-31", "IMG-32", "IMG-33", "IMG-34", "IMG-35", "IMG-36", "IMG-37", "IMG-38",
	"IMG-39", "IMG-40", "IMG-55",
}

// imageResizeCopyParts are the rows whose parts, cut at the record's \n\n,
// sit apart in their file: IMG-25's column heads and its "no key" cell are
// separate literals in assets_cli.go, and IMG-27's first paragraph is under
// carlos ship in docs/site/cli.md and its second under carlos deploy.
// IMG-34's prose, the comment lines heading each signing recipe and the
// recipes' error message sit apart on docs/site/images.md, the recipes'
// code between them. Each part is checked on its own: in a Go file it must
// be inside some string literal (goLiteralMatches), never only in a
// comment; in any other file it must be present as written.
var imageResizeCopyParts = map[string]bool{"IMG-25": true, "IMG-27": true, "IMG-34": true}

func mustParseImageResizeCopyRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(imageResizeCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), imageResizeCopyRecordPath, imageResizeCopyIDPattern, "an IMG-<n>")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestImageResizeCopyInventory(t *testing.T) {
	rows := mustParseImageResizeCopyRecord(t)
	reportAll(t, checkMovesInventory(rows, imageResizeCopyIDs))
	reportAll(t, checkMovesNoEmDash(rows))
}

func TestImageResizeCopyBuiltRowsAreApprovedAndPresent(t *testing.T) {
	built, problems := entryBuiltRows(mustParseImageResizeCopyRecord(t), imageResizeCopyBuilt, "imageResizeCopyBuilt")
	// The record is a markdown table, where a literal pipe in a cell is
	// written \|; the code and docs carry the plain pipe.
	var whole []copyRow
	for _, r := range built {
		r.Text = strings.ReplaceAll(r.Text, `\|`, "|")
		if !imageResizeCopyParts[r.ID] {
			whole = append(whole, r)
			continue
		}
		if r.Status != "approved" {
			continue // entryBuiltRows has reported it
		}
		body, err := os.ReadFile(r.Path())
		if err != nil {
			problems = append(problems, r.ID+": "+err.Error())
			continue
		}
		for _, part := range strings.Split(r.Text, "\n\n") {
			var ok bool
			if strings.HasSuffix(r.Path(), ".go") {
				ok = goLiteralMatches(body, func(v string) bool { return strings.Contains(v, part) })
			} else {
				ok = strings.Contains(string(body), part)
			}
			if !ok {
				problems = append(problems, r.ID+": "+r.Path()+" does not hold the approved part "+strconv.Quote(part))
			}
		}
	}
	reportAll(t, append(problems, checkMovesApplied(whole, ".")...))
}
