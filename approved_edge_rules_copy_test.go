// approved_edge_rules_copy_test.go
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The copy gate of the app edge rules (#1689: `carlos reserved`, the
// console's refusals it relays, the audit rows), over
// docs/superpowers/plans/2026-12-04-edge-reserved-rules-copy.md. It reuses
// the moves gate's parser and checks, as the edge protection gate does:
//
//   - TestEdgeRulesCopyRecordIsComplete: the record names exactly
//     edgeRulesCopyIDs;
//   - TestEdgeRulesCopyHasNoEmDash;
//   - TestEdgeRulesCopyIsApproved: every row is approved. Paul approved all
//     of them unedited, so no row is pending and none is wired early;
//   - TestEdgeRulesCopyIsApplied: each row's text is one string literal of
//     the file it names, byte for byte ({name} words and all), and that
//     file names the row's copy-review id in a comment.
const edgeRulesCopyRecordPath = "docs/superpowers/plans/2026-12-04-edge-reserved-rules-copy.md"

var edgeRulesCopyIDPattern = regexp.MustCompile(`^ER-[0-9]+$`)

// edgeRulesCopyIDs is the record's inventory, pinned: ER-1 to ER-35.
var edgeRulesCopyIDs = func() []string {
	ids := make([]string, 0, 35)
	for i := 1; i <= 35; i++ {
		ids = append(ids, "ER-"+strconv.Itoa(i))
	}
	return ids
}()

func mustParseEdgeRulesRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(edgeRulesCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), edgeRulesCopyRecordPath, edgeRulesCopyIDPattern, "an ER-<n>")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// edgeRulesCellText is a text cell as the code speaks it: the record writes
// a line break as \n and a leading space as \x20, since a cell is one
// trimmed line.
func edgeRulesCellText(cell string) string {
	return strings.NewReplacer(`\n`, "\n", `\x20`, " ").Replace(cell)
}

// edgeRulesCopyID is the copy-review id a row's file cell names in
// brackets, "" when it names none.
func edgeRulesCopyID(r copyRow) string {
	if p := r.Path(); p != r.File {
		return strings.TrimSuffix(strings.TrimPrefix(r.File[len(p):], " ("), ")")
	}
	return ""
}

// checkEdgeRulesApplied: every row's text is one string literal of its file
// under root, exactly, and the file carries the row's copy-review id as a
// comment ("// <id>").
func checkEdgeRulesApplied(rows []copyRow, root string) []string {
	var out []string
	for _, r := range rows {
		id := edgeRulesCopyID(r)
		if id == "" {
			out = append(out, fmt.Sprintf("%s: the file cell %q names no copy-review id", r.ID, r.File))
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, r.Path()))
		if err != nil {
			out = append(out, fmt.Sprintf("%s: %v", r.ID, err))
			continue
		}
		text := edgeRulesCellText(r.Text)
		if !goLiteralMatches(body, func(v string) bool { return v == text }) {
			out = append(out, fmt.Sprintf("%s: %s has no string literal equal to the approved text %q", r.ID, r.Path(), text))
		}
		if !strings.Contains(string(body), "// "+id+"\n") {
			out = append(out, fmt.Sprintf("%s: %s does not name %s in a comment", r.ID, r.Path(), id))
		}
	}
	return out
}

func TestEdgeRulesCopyRecordIsComplete(t *testing.T) {
	reportAll(t, checkMovesInventory(mustParseEdgeRulesRecord(t), edgeRulesCopyIDs))
}

func TestEdgeRulesCopyHasNoEmDash(t *testing.T) {
	reportAll(t, checkMovesNoEmDash(mustParseEdgeRulesRecord(t)))
}

func TestEdgeRulesCopyIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(mustParseEdgeRulesRecord(t), edgeRulesCopyIDs))
}

func TestEdgeRulesCopyIsApplied(t *testing.T) {
	reportAll(t, checkEdgeRulesApplied(mustParseEdgeRulesRecord(t), "."))
}

// The gate bites: a text the file only holds a piece of, a text with a
// letter changed, a missing id comment and a file cell with no id are each
// refused; the exact literal with its comment passes.
func TestEdgeRulesCopyGateRefuses(t *testing.T) {
	root := t.TempDir()
	src := "package p\n\nconst (\n\ta = \"  none\" // x.none\n\tb = \"one\" + \" two\" // x.two\n)\n"
	if err := os.WriteFile(filepath.Join(root, "p.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := checkEdgeRulesApplied([]copyRow{{"ER-1", "p.go (x.none)", `\x20\x20none`, "approved"}}, root); len(got) != 0 {
		t.Fatalf("the exact literal was refused: %q", got)
	}
	for _, c := range []struct {
		row  copyRow
		want string
	}{
		{copyRow{"ER-2", "p.go (x.two)", "one two", "approved"}, "no string literal equal"},
		{copyRow{"ER-3", "p.go (x.none)", "none", "approved"}, "no string literal equal"},
		{copyRow{"ER-4", "p.go (x.none)", `\x20\x20None`, "approved"}, "no string literal equal"},
		{copyRow{"ER-5", "p.go (x.other)", `\x20\x20none`, "approved"}, "does not name x.other"},
		{copyRow{"ER-6", "p.go", `\x20\x20none`, "approved"}, "names no copy-review id"},
	} {
		got := checkEdgeRulesApplied([]copyRow{c.row}, root)
		if len(got) != 1 || !strings.Contains(got[0], c.want) {
			t.Errorf("%s: problems = %q, want one saying %q", c.row.ID, got, c.want)
		}
	}
}
