// approved_regional_domains_copy_test.go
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

// The copy gate of regional custom-domain placements (#447, plan Task 11),
// modelled on the db region forward gate:
//
//   - TestRegionalDomainsCopyRecordIsComplete: the record names exactly
//     regionalDomainsCopyIDs;
//   - TestRegionalDomainsCopyHasNoEmDash;
//   - TestRegionalDomainsBuiltCopyIsApproved: an id in
//     regionalDomainsCopyBuilt is an approved row;
//   - TestRegionalDomainsBuiltCopyIsApplied: a built row's text is in the
//     file it names. Whitespace is collapsed on both sides, so a row inside
//     a multi-line usage block matches, and each <placeholder> stands for
//     the code's format verb.
const regionalDomainsCopyRecordPath = "docs/superpowers/plans/2026-10-28-regional-domains-447-copy.md"

var regionalDomainsCopyIDPattern = regexp.MustCompile(`^RD-[0-9]+$`)

// regionalDomainsCopyIDs is the record's inventory, pinned: RD-1 to RD-46.
var regionalDomainsCopyIDs = regionalDomainsIDRange(46)

// regionalDomainsCopyBuilt is every id whose approved text the code or docs
// carry: RD-1 to RD-46. Luna's pass 3 approved RD-1 to RD-45 (2026-10-29,
// Paul's delegation for large decks) and Task 11 applied them verbatim. RD-46
// came after (whole-branch R1 P2-2) and had its own single-row Luna pass.
var regionalDomainsCopyBuilt = regionalDomainsIDRange(46)

func regionalDomainsIDRange(n int) []string {
	ids := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		ids = append(ids, "RD-"+strconv.Itoa(i))
	}
	return ids
}

func mustParseRegionalDomainsRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(regionalDomainsCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTableStatuses(string(raw), regionalDomainsCopyRecordPath, regionalDomainsCopyIDPattern, "an RD-<n>",
		"pending", "approved")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestRegionalDomainsCopyRecordIsComplete(t *testing.T) {
	reportAll(t, checkMovesInventory(mustParseRegionalDomainsRecord(t), regionalDomainsCopyIDs))
}

func TestRegionalDomainsCopyHasNoEmDash(t *testing.T) {
	reportAll(t, checkMovesNoEmDash(mustParseRegionalDomainsRecord(t)))
}

func TestRegionalDomainsBuiltCopyIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(mustParseRegionalDomainsRecord(t), regionalDomainsCopyBuilt))
}

// collapseSpace reads runs of whitespace as one space.
func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// checkRegionalDomainsApplied checks each approved row against the file it
// names under root. A Go file's row is one literal or one format, as
// movesTextApplied reads it, or (a row whose file cell says "a fragment") a
// piece of a larger literal; a docs row is raw text. All of them are matched
// with whitespace collapsed on both sides, and the deck's `\n` and `\t`
// escapes read as the characters they stand for.
func checkRegionalDomainsApplied(rows []copyRow, root string) []string {
	var out []string
	for _, r := range rows {
		if r.Status != "approved" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, r.Path()))
		if err != nil {
			out = append(out, fmt.Sprintf("%s: %v", r.ID, err))
			continue
		}
		text := collapseSpace(strings.NewReplacer(`\n`, "\n", `\t`, "\t").Replace(r.Text))
		if !regionalDomainsTextApplied(r, text, body) {
			out = append(out, fmt.Sprintf("%s: %s does not contain the approved text %q", r.ID, r.Path(), r.Text))
		}
	}
	return out
}

func regionalDomainsTextApplied(r copyRow, text string, body []byte) bool {
	switch {
	case !strings.HasSuffix(r.Path(), ".go"):
		rest := collapseSpace(string(body))
		for _, s := range copyPlaceholder.Split(text, -1) {
			i := strings.Index(rest, s)
			if i < 0 {
				return false
			}
			rest = rest[i+len(s):]
		}
		return true
	case runFragment(r):
		return goLiteralMatches(body, func(v string) bool { return strings.Contains(collapseSpace(v), text) })
	}
	for _, p := range goTextPatterns(r.Path(), body) {
		if p = collapseSpace(p); informative(p) && movesRowSpoken(text, p) {
			return true
		}
	}
	return false
}

func TestRegionalDomainsBuiltCopyIsApplied(t *testing.T) {
	reportAll(t, checkRegionalDomainsApplied(builtRows(mustParseRegionalDomainsRecord(t), regionalDomainsCopyBuilt), "."))
}

// The gate bites: a row whose text is not in its file, and a fragment that
// is only in a comment, are refused; a row inside a multi-line literal and a
// placeholder row are accepted.
func TestRegionalDomainsApplyGateBites(t *testing.T) {
	dir := t.TempDir()
	src := "package p\n\n// not in the code: the sentence only in a comment.\nvar u = `usage\n  line one\n  runs on\n  two lines`\n\nconst m = \"%s is served from %s.\"\n"
	if err := os.WriteFile(filepath.Join(dir, "f.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	rows := []copyRow{
		{"RD-1", "f.go (a fragment of the usage text)", "line one runs on two lines", "approved"},
		{"RD-2", "f.go", "<host> is served from <route>.", "approved"},
		{"RD-3", "f.go", "the sentence only in a comment.", "approved"},
		{"RD-4", "f.go", "<host> is served from nowhere.", "approved"},
		{"RD-5", "f.go (a fragment of the usage text)", "the sentence only in a comment", "approved"},
	}
	got := checkRegionalDomainsApplied(rows, dir)
	if len(got) != 3 {
		t.Fatalf("problems = %q, want RD-3, RD-4 and RD-5 only", got)
	}
	for i, id := range []string{"RD-3", "RD-4", "RD-5"} {
		if !strings.HasPrefix(got[i], id+":") {
			t.Errorf("problem %d = %q, want %s", i, got[i], id)
		}
	}
}
