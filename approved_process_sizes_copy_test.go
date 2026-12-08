// approved_process_sizes_copy_test.go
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

// The copy gate of process sizes (#1743: `carlos apps set --process`, the
// console's refusals it relays, the publication states, the audit rows,
// the docs paragraphs, and the root and agent lines), over
// docs/superpowers/plans/2026-12-07-process-sizes-copy.md. It follows the
// edge rules gate (approved_edge_rules_copy_test.go) and reuses the moves
// gate's parser:
//
//   - the record names exactly processSizesCopyIDs, and every row is
//     approved;
//   - no row holds an em dash;
//   - each row's text is in the file it names, byte for byte: in a Go file
//     as one whole string literal, with the row's id in a comment ("//
//     PZ-03"); in a docs page as a run of its prose. A row the code fills
//     with fmt (processSizesCopyVerbs) is compared with each {name} word
//     read as the verb the code holds there.
const processSizesCopyRecordPath = "docs/superpowers/plans/2026-12-07-process-sizes-copy.md"

var processSizesCopyIDPattern = regexp.MustCompile(`^PZ-R?[0-9]+$`)

// processSizesCopyIDs is the record's inventory, pinned: PZ-01 to PZ-62
// without PZ-11 (a size that does not fit one box reuses PS-2-C01), and
// PZ-R1 to PZ-R46.
var processSizesCopyIDs = func() []string {
	var ids []string
	for i := 1; i <= 62; i++ {
		if i != 11 {
			ids = append(ids, fmt.Sprintf("PZ-%02d", i))
		}
	}
	for i := 1; i <= 46; i++ {
		ids = append(ids, "PZ-R"+strconv.Itoa(i))
	}
	return ids
}()

// processSizesCopyVerbs is, for each row the code fills with fmt, the verb
// the code holds where the row has a {name} word.
var processSizesCopyVerbs = map[string]map[string]string{
	"PZ-12": {"{floor}": "%s"},
	"PZ-17": {"{box}": "%s", "{committed}": "%d", "{budget}": "%d"},
	"PZ-18": {"{floor}": "%s"},
	"PZ-19": {"{worker}": "%s", "{app}": "%s", "{size}": "%s"},
	"PZ-33": {"{key}": "%s", "{floor}": "%s"},
}

// processSizesCopyArriving is the approved rows whose code is on a fix
// branch not yet cherry-picked here. The gate checks such a row is NOT yet
// in its file, so the cherry-pick that brings the code fails here until the
// row leaves this list and is checked as every other is. Empty: PZ-R46
// arrived with the agent fix.
var processSizesCopyArriving = map[string]bool{}

var processSizesPlaceholder = regexp.MustCompile(`\{[a-z]+\}`)

func mustParseProcessSizesRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(processSizesCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), processSizesCopyRecordPath, processSizesCopyIDPattern, "a PZ-<n> or PZ-R<n>")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// processSizesCodeText is a row's text as its file holds it: the record's
// \n and \x20 decoded (edgeRulesCellText), and, for a row filled by fmt,
// each {name} word as its verb. ok is false when such a row has a {name}
// word the map does not name, or the map names one the row lacks.
func processSizesCodeText(r copyRow) (string, bool) {
	text := edgeRulesCellText(r.Text)
	verbs, filled := processSizesCopyVerbs[r.ID]
	if !filled {
		return text, true
	}
	for name := range verbs {
		if !strings.Contains(text, name) {
			return "", false
		}
	}
	pairs := make([]string, 0, 2*len(verbs))
	for name, verb := range verbs {
		pairs = append(pairs, name, verb)
	}
	text = strings.NewReplacer(pairs...).Replace(text)
	return text, !processSizesPlaceholder.MatchString(text)
}

// checkProcessSizesApplied: every row's text is in its file under root.
func checkProcessSizesApplied(rows []copyRow, root string) []string {
	var out []string
	for _, r := range rows {
		id := edgeRulesCopyID(r)
		if id != r.ID {
			out = append(out, fmt.Sprintf("%s: the file cell %q does not name %s", r.ID, r.File, r.ID))
			continue
		}
		text, ok := processSizesCodeText(r)
		if !ok {
			out = append(out, fmt.Sprintf("%s: processSizesCopyVerbs does not map every {name} word of %q", r.ID, r.Text))
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, r.Path()))
		if err != nil {
			out = append(out, fmt.Sprintf("%s: %v", r.ID, err))
			continue
		}
		if !strings.HasSuffix(r.Path(), ".go") {
			if !strings.Contains(string(body), text) {
				out = append(out, fmt.Sprintf("%s: %s does not hold the approved text %q", r.ID, r.Path(), text))
			}
			continue
		}
		applied := goLiteralMatches(body, func(v string) bool { return v == text })
		if processSizesCopyArriving[r.ID] {
			if applied || strings.Contains(string(body), "// "+id+"\n") {
				out = append(out, fmt.Sprintf("%s: %s now carries it; apply the approved text there and take the row out of processSizesCopyArriving", r.ID, r.Path()))
			}
			continue
		}
		if !applied {
			out = append(out, fmt.Sprintf("%s: %s has no string literal equal to the approved text %q", r.ID, r.Path(), text))
		}
		if !strings.Contains(string(body), "// "+id+"\n") {
			out = append(out, fmt.Sprintf("%s: %s does not name %s in a comment", r.ID, r.Path(), id))
		}
	}
	return out
}

func TestApprovedProcessSizesCopy(t *testing.T) {
	rows := mustParseProcessSizesRecord(t)
	t.Run("complete", func(t *testing.T) { reportAll(t, checkMovesInventory(rows, processSizesCopyIDs)) })
	t.Run("approved", func(t *testing.T) { reportAll(t, checkRunBuilt(rows, processSizesCopyIDs)) })
	t.Run("no em dash", func(t *testing.T) { reportAll(t, checkMovesNoEmDash(rows)) })
	t.Run("applied", func(t *testing.T) { reportAll(t, checkProcessSizesApplied(rows, ".")) })
}

// The gate bites: a letter changed, a verb where the code holds another, a
// {name} word the verb map does not name, a missing id comment and a docs
// page without the paragraph are each refused; the exact texts pass.
func TestApprovedProcessSizesCopyGateRefuses(t *testing.T) {
	root := t.TempDir()
	src := "package p\n\nconst (\n\ta = \"process size of {worker} set\" // PZ-03\n" +
		"\tb = \"cannot move below %s. clear\" // PZ-18\n)\n"
	for name, body := range map[string]string{"p.go": src, "d.md": "One. On your own fleet, a worker. Two.\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pass := []copyRow{
		{"PZ-03", "p.go (PZ-03)", "process size of {worker} set", "approved"},
		{"PZ-18", "p.go (PZ-18)", "cannot move below {floor}. clear", "approved"},
		{"PZ-29", "d.md (PZ-29)", "On your own fleet, a worker.", "approved"},
	}
	if got := checkProcessSizesApplied(pass, root); len(got) != 0 {
		t.Fatalf("the exact texts were refused: %q", got)
	}
	for _, c := range []struct {
		row  copyRow
		want string
	}{
		{copyRow{"PZ-03", "p.go (PZ-03)", "process size of {worker} Set", "approved"}, "no string literal equal"},
		{copyRow{"PZ-18", "p.go (PZ-18)", "cannot move below {floor}. clear!", "approved"}, "no string literal equal"},
		{copyRow{"PZ-12", "p.go (PZ-12)", "cannot move below {box}. clear", "approved"}, "does not map every"},
		{copyRow{"PZ-04", "p.go (PZ-04)", "process size of {worker} set", "approved"}, "does not name PZ-04"},
		{copyRow{"PZ-05", "p.go (PZ-03)", "process size of {worker} set", "approved"}, "does not name PZ-05"},
		{copyRow{"PZ-30", "d.md (PZ-30)", "On your own fleet, a job.", "approved"}, "does not hold"},
	} {
		got := checkProcessSizesApplied([]copyRow{c.row}, root)
		if len(got) != 1 || !strings.Contains(got[0], c.want) {
			t.Errorf("%s: problems = %q, want one saying %q", c.row.ID, got, c.want)
		}
	}
}
