// approved_operator_pages_copy_test.go
package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The copy gate of the operator pages plan (spec 2026-10-25, Part 3). The
// record is docs/superpowers/plans/2026-10-25-operator-pages-copy.md, and
// the operator people detail change's record continues its ids
// (2026-10-27-operator-people-detail-copy.md, OPS-155 to OPS-181). It
// reuses the moves gate's helpers (parseCopyTable, checkMovesInventory,
// checkMovesNoEmDash, checkRunBuilt, checkRunApplied) as the edge asset cache
// gate does.
//
//   - TestOperatorPagesCopyInventory: the record names exactly
//     operatorPagesCopyIDs (OPS-1 to OPS-154), and no row holds an em dash;
//   - TestOperatorPagesCopyBuiltRowsAreApprovedAndPresent: an id in
//     operatorPagesCopyBuilt is an approved row, and its text is in the file
//     it names. No pending string reaches code or templates.
//   - TestOperatorPeopleDetailCopyInventory and
//     TestOperatorPeopleDetailCopyBuiltRowsAreApprovedAndPresent: the same
//     two checks for the second record, its rows OPS-155 to OPS-181 and its
//     built list operatorPeopleDetailCopyBuilt.
//
// A row's file is a path relative to internal/console/, so the built rows are
// checked under operatorPagesCopyRoot.
const operatorPagesCopyRecordPath = "docs/superpowers/plans/2026-10-25-operator-pages-copy.md"

// operatorPeopleDetailCopyRecordPath is the second record: the person page,
// Activity's person filter and what an audit row says.
const operatorPeopleDetailCopyRecordPath = "docs/superpowers/plans/2026-10-27-operator-people-detail-copy.md"

const operatorPagesCopyRoot = "internal/console"

var operatorPagesCopyIDPattern = regexp.MustCompile(`^OPS-[0-9]+$`)

// operatorPagesCopyIDs is the record's inventory, pinned: OPS-1 to OPS-154.
var operatorPagesCopyIDs = func() []string {
	ids := make([]string, 0, 154)
	for i := 1; i <= 154; i++ {
		ids = append(ids, "OPS-"+strconv.Itoa(i))
	}
	return ids
}()

// operatorPeopleDetailCopyIDs is the second record's inventory, pinned:
// OPS-155 to OPS-181.
var operatorPeopleDetailCopyIDs = func() []string {
	ids := make([]string, 0, 27)
	for i := 155; i <= 181; i++ {
		ids = append(ids, "OPS-"+strconv.Itoa(i))
	}
	return ids
}()

// operatorPeopleDetailCopyBuilt is every row of the second record the code
// or templates carry: all of them. OPS-174, OPS-177 and OPS-180 are checked through
// operatorPagesShortGoText.
var operatorPeopleDetailCopyBuilt = []string{
	// The person page (opperson.go, templates/ops_person.html).
	"OPS-155", "OPS-156", "OPS-157", "OPS-158", "OPS-159", "OPS-160",
	// Activity's person filter (templates/ops_activity.html).
	"OPS-161", "OPS-162",
	// What an audit row says (auditdetail.go).
	"OPS-163", "OPS-164", "OPS-165", "OPS-166", "OPS-167", "OPS-168", "OPS-169", "OPS-170",
	"OPS-171", "OPS-172", "OPS-173", "OPS-174", "OPS-175", "OPS-176",
	// A service's run (auditdetail.go).
	"OPS-177",
	// Review fixes: uploaded files, the box's explanation, no exit code.
	"OPS-178", "OPS-179", "OPS-180", "OPS-181",
}

// operatorPagesCopyBuilt is every row whose text the code or templates carry.
// The task that writes a row's text adds its entry here in the same commit.
// An entry is "OPS-n", checked in the row's file, or "OPS-n@<path>", checked
// in that file (a path under internal/console/).
var operatorPagesCopyBuilt = []string{
	// Task 3: the shell, its partials, the index, Storage requests.
	// OPS-3 ("Menu") left the shell on 2026-12-13: the operator shell is
	// Fiesta's one header row, with no Menu button (dashboard r1, Task 1b).
	"OPS-1", "OPS-2", "OPS-4", "OPS-5", "OPS-6", "OPS-7",
	"OPS-8", "OPS-9", "OPS-10", "OPS-11", "OPS-12", "OPS-13", "OPS-14", "OPS-15",
	"OPS-16", "OPS-17", "OPS-18", "OPS-19", "OPS-138",
	// Task 6: the stored Detail text of the account-level audit actions.
	"OPS-131", "OPS-132", "OPS-133", "OPS-134", "OPS-135", "OPS-136",
	// Task 7: the background jobs table, its status words and job labels.
	// OPS-80 ("OK") is checked through operatorPagesShortGoText.
	"OPS-32", "OPS-77", "OPS-78", "OPS-79", "OPS-80", "OPS-81", "OPS-82",
	"OPS-83", "OPS-84", "OPS-85", "OPS-86", "OPS-87", "OPS-88", "OPS-89", "OPS-90",
	"OPS-91", "OPS-92", "OPS-93", "OPS-94", "OPS-95", "OPS-96", "OPS-97", "OPS-98",
	"OPS-99", "OPS-100", "OPS-101", "OPS-102",
	"OPS-149", "OPS-150", "OPS-151", "OPS-152",
	// OPS-153 ("Outbound transfer report") became jobs.label.egress,
	// "Outbound address checks", on 2026-12-13 (dashboard r1, Task 4).
	// Task 8: Boxes.
	"OPS-137", "OPS-146", "OPS-147",
	// Task 9: the dashboard. OPS-8 and OPS-32 are above.
	"OPS-20", "OPS-21", "OPS-22", "OPS-23", "OPS-24", "OPS-25", "OPS-26", "OPS-27",
	// OPS-28 replaced by the r1 deck's dash.alert.* (2026-12-12 plan, Task 2).
	"OPS-29", "OPS-30", "OPS-31",
	"OPS-33", "OPS-34", "OPS-35", "OPS-36", "OPS-37", "OPS-38", "OPS-39", "OPS-40",
	"OPS-41", "OPS-42", "OPS-43", "OPS-44", "OPS-45", "OPS-46", "OPS-47", "OPS-48",
	"OPS-49", "OPS-50", "OPS-51", "OPS-52", "OPS-53", "OPS-54", "OPS-55", "OPS-56",
	"OPS-57", "OPS-58", "OPS-59", "OPS-60", "OPS-61", "OPS-62", "OPS-63", "OPS-64",
	"OPS-65", "OPS-66", "OPS-67", "OPS-68", "OPS-70", "OPS-71", "OPS-72",
	// OPS-69 ("Load") left on 2026-12-13: the Boxes column is now
	// dash.boxes.col.memory, "Memory used" (dashboard r1, Task 5).
	"OPS-73", "OPS-74", "OPS-75", "OPS-76",
	// Task 9 review fix: the box reports could not be read.
	"OPS-154",
	// Task 10: People and accounts. The tabs, the search placeholders and
	// the band's labels are built in oppeople.go (peopleView's data).
	"OPS-103", "OPS-104@oppeople.go", "OPS-105@oppeople.go", "OPS-106@oppeople.go",
	"OPS-107@oppeople.go", "OPS-108@oppeople.go", "OPS-109@oppeople.go", "OPS-110@oppeople.go",
	"OPS-111", "OPS-112", "OPS-113", "OPS-114", "OPS-115", "OPS-116", "OPS-117", "OPS-118",
	// Task 11: Activity. The dropdown's accessible name and the pager's
	// Newest and Older are built in opactivity.go (feedView's data).
	"OPS-119", "OPS-120@opactivity.go", "OPS-121", "OPS-122", "OPS-123", "OPS-124", "OPS-125",
	"OPS-126", "OPS-127", "OPS-128@opactivity.go", "OPS-129@opactivity.go", "OPS-130", "OPS-148",
	// Task 12: Metrics, Economics and Architecture in the shell. The
	// economics tabs and the accounts filter's accessible name are built
	// in opeconomics.go (econTabs, econListBar).
	"OPS-139", "OPS-140", "OPS-141@opeconomics.go", "OPS-142@opeconomics.go",
	"OPS-143@opeconomics.go", "OPS-144@opeconomics.go", "OPS-145",
}

// operatorPagesBuiltRows is entryBuiltRows for operatorPagesCopyBuilt.
func operatorPagesBuiltRows(rows []copyRow, entries []string) ([]copyRow, []string) {
	return entryBuiltRows(rows, entries, "operatorPagesCopyBuilt")
}

// operatorPagesShortGoText is the built rows whose text is too short for the
// shared Go text check, which reads a pattern only when it holds three
// letters or more (informative). Each must be the whole value of a string
// literal in its Go file, exactly: a two-letter word is checked as a literal,
// never as a fragment of a longer one.
var operatorPagesShortGoText = map[string]bool{
	"OPS-80":  true, // "OK", jobs.go
	"OPS-174": true, // "<run> on <box>", auditdetail.go's "%s on %s"
	"OPS-177": true, // "<sentence>. <requester>", auditdetail.go's "%s. %s"
	"OPS-180": true, // "<run>. <detail>", auditdetail.go's "%s. %s"
}

// checkOperatorPagesBuilt is every problem with the built entries: not
// approved, no row, named twice, or the text absent from the entry's file
// under root.
func checkOperatorPagesBuilt(rows []copyRow, entries []string, root string) []string {
	built, problems := operatorPagesBuiltRows(rows, entries)
	var rest []copyRow
	for _, r := range built {
		if !operatorPagesShortGoText[r.ID] {
			rest = append(rest, r)
			continue
		}
		problems = append(problems, checkShortGoText(r, root)...)
	}
	return append(problems, checkRunApplied(rest, root)...)
}

// checkShortGoText is the check for an operatorPagesShortGoText row: an
// approved row whose Go file has a string literal equal to its text, or,
// for a row with a placeholder, one whole text pattern of the file (a
// literal or a format, with the file's consts read in place) that speaks
// the row exactly.
func checkShortGoText(r copyRow, root string) []string {
	if r.Status != "approved" {
		return nil // entryBuiltRows has already refused it
	}
	if !strings.HasSuffix(r.Path(), ".go") {
		return []string{r.ID + ": a short text is checked only in a Go file, not " + r.Path()}
	}
	body, err := os.ReadFile(filepath.Join(root, r.Path()))
	if err != nil {
		return []string{r.ID + ": " + err.Error()}
	}
	if goLiteralMatches(body, func(v string) bool { return v == r.Text }) {
		return nil
	}
	if copyPlaceholder.MatchString(r.Text) {
		for _, p := range goTextPatterns(r.Path(), body) {
			if movesRowSpoken(r.Text, p) {
				return nil
			}
		}
	}
	return []string{r.ID + ": " + r.Path() + " has no string literal that is exactly " + strconv.Quote(r.Text)}
}

func mustParseOperatorPagesCopyRecord(t *testing.T) []copyRow {
	t.Helper()
	return mustParseOperatorCopyRecordAt(t, operatorPagesCopyRecordPath)
}

func mustParseOperatorCopyRecordAt(t *testing.T, path string) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), path, operatorPagesCopyIDPattern, "an OPS-<n>")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestOperatorPagesCopyInventory(t *testing.T) {
	rows := mustParseOperatorPagesCopyRecord(t)
	reportAll(t, checkMovesInventory(rows, operatorPagesCopyIDs))
	reportAll(t, checkMovesNoEmDash(rows))
	if len(rows) != 154 {
		t.Errorf("the record has %d rows, want 154", len(rows))
	}
}

func TestOperatorPagesCopyBuiltRowsAreApprovedAndPresent(t *testing.T) {
	reportAll(t, checkOperatorPagesBuilt(mustParseOperatorPagesCopyRecord(t), operatorPagesCopyBuilt, operatorPagesCopyRoot))
}

func TestOperatorPeopleDetailCopyInventory(t *testing.T) {
	rows := mustParseOperatorCopyRecordAt(t, operatorPeopleDetailCopyRecordPath)
	reportAll(t, checkMovesInventory(rows, operatorPeopleDetailCopyIDs))
	reportAll(t, checkMovesNoEmDash(rows))
	if len(rows) != 27 {
		t.Errorf("the record has %d rows, want 27", len(rows))
	}
}

func TestOperatorPeopleDetailCopyBuiltRowsAreApprovedAndPresent(t *testing.T) {
	rows := mustParseOperatorCopyRecordAt(t, operatorPeopleDetailCopyRecordPath)
	reportAll(t, checkOperatorPagesBuilt(rows, operatorPeopleDetailCopyBuilt, operatorPagesCopyRoot))
}

// The gate itself (not acceptance: a unit test of the helper): an entry is
// checked in the row's file under the root, a pending row, an unknown id and
// a missing text are each refused, and a placeholder row matches on its fixed
// text.
func TestOperatorPagesCopyGateChecksTheRowsFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("page.html", "<p>Nobody has signed up yet.</p>\n<p>2 things need attention</p>\n")
	write("other.html", "<p>Something else entirely.</p>\n")
	write("short.go", "package p\n\nconst word = \"OK\"\n\nconst on = \"%s on %s\"\n")
	write("long.go", "package p\n\nconst word = \"OKAY\" // OK\n")
	rows := []copyRow{
		{ID: "OPS-1", File: "page.html (the empty state)", Text: "Nobody has signed up yet.", Status: "approved"},
		{ID: "OPS-2", File: "page.html", Text: "<n> things need attention", Status: "approved"},
		{ID: "OPS-3", File: "page.html", Text: "A pending sentence goes here.", Status: "pending"},
		{ID: "OPS-80", File: "short.go (status word)", Text: "OK", Status: "approved"},
		{ID: "OPS-174", File: "short.go (a tail)", Text: "<run> on <box>", Status: "approved"},
	}
	cases := []struct {
		name    string
		entries []string
		want    string // "" passes; else a substring of the one problem
	}{
		{"the row's file holds the text", []string{"OPS-1"}, ""},
		{"a placeholder row matches on its fixed text", []string{"OPS-2"}, ""},
		{"the named file lacks the text", []string{"OPS-1@other.html"}, "OPS-1: other.html does not contain"},
		{"a pending row", []string{"OPS-3"}, "OPS-3 is built but pending"},
		{"an id with no row", []string{"OPS-9"}, "no row for"},
		{"an entry named twice", []string{"OPS-1", "OPS-1"}, "twice"},
		{"a short text is a whole literal", []string{"OPS-80"}, ""},
		{"a short text inside a longer literal or a comment", []string{"OPS-80@long.go"}, "no string literal that is exactly"},
		{"a short placeholder row is a whole format", []string{"OPS-174"}, ""},
		{"a short placeholder row with no such format", []string{"OPS-174@long.go"}, "no string literal that is exactly"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := checkOperatorPagesBuilt(rows, c.entries, dir)
			switch {
			case c.want == "" && len(got) != 0:
				t.Errorf("problems = %q, want none", got)
			case c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)):
				t.Errorf("problems = %q, want one containing %q", got, c.want)
			}
		})
	}
}
