// approved_billing_dashboard_copy_test.go
package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The copy gate of the billing dashboard plan 1 (spec 2026-11-09). The record
// is docs/superpowers/plans/2026-11-09-billing-dashboard-1-copy.md. It reuses
// the asset cache gate's entryBuiltRows, the operator pages gate's
// checkShortGoText and the moves gate's helpers, so the parser, the em dash
// rule and the "text is in the file" match are the record formats' already.
//
//   - TestBillingDashboardCopyInventory: the record names exactly
//     billingDashboardCopyIDs, and no row holds an em dash;
//   - TestApprovedBillingDashboardCopy: an id in billingDashboardCopyBuilt
//     is an approved row, and its text is in the file it names. No pending
//     string reaches code, docs or the script.
const billingDashboardCopyRecordPath = "docs/superpowers/plans/2026-11-09-billing-dashboard-1-copy.md"

var billingDashboardCopyIDPattern = regexp.MustCompile(`^BDC-[0-9]+$`)

// billingDashboardCopyIDs is the record's inventory, pinned: BDC-1 to BDC-38.
var billingDashboardCopyIDs = func() []string {
	ids := make([]string, 0, 38)
	for i := 1; i <= 38; i++ {
		ids = append(ids, "BDC-"+strconv.Itoa(i))
	}
	return ids
}()

// billingDashboardCopyBuilt is every row whose text the code, docs or script
// carry. The task that writes a row's text adds its entry here in the same
// commit.
var billingDashboardCopyBuilt = []string{
	// Task 9: carlos billing revenue and payments (billing_cli_copy.go).
	"BDC-1", "BDC-2", "BDC-3", "BDC-4", "BDC-5", "BDC-6", "BDC-7", "BDC-8",
	"BDC-9", "BDC-10", "BDC-11", "BDC-12", "BDC-13", "BDC-14", "BDC-15", "BDC-16",
	"BDC-17", "BDC-18", "BDC-19", "BDC-20",
	"BDC-21", "BDC-22", "BDC-23", "BDC-24", "BDC-25", "BDC-26", "BDC-27", "BDC-28", "BDC-29",
	// Task 9: the payments door (internal/console/apibilling_copy.go).
	"BDC-30", "BDC-31",
	// Task 9: the docs and the setup script.
	"BDC-32", "BDC-33", "BDC-34", "BDC-35", "BDC-36", "BDC-37", "BDC-38",
}

// billingDashboardShortGoText is the built rows of one short word, each
// the whole value of a string literal in its Go file (checkShortGoText), so
// a word is never matched as a fragment of a longer one.
var billingDashboardShortGoText = map[string]bool{
	"BDC-4": true, "BDC-7": true, "BDC-9": true, "BDC-14": true,
	"BDC-23": true, "BDC-24": true, "BDC-25": true, "BDC-26": true, "BDC-27": true,
}

func mustParseBillingDashboardCopyRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(billingDashboardCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), billingDashboardCopyRecordPath, billingDashboardCopyIDPattern, "a BDC-<n>")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestBillingDashboardCopyInventory(t *testing.T) {
	rows := mustParseBillingDashboardCopyRecord(t)
	reportAll(t, checkMovesInventory(rows, billingDashboardCopyIDs))
	reportAll(t, checkMovesNoEmDash(rows))
}

func TestApprovedBillingDashboardCopy(t *testing.T) {
	built, problems := entryBuiltRows(mustParseBillingDashboardCopyRecord(t), billingDashboardCopyBuilt, "billingDashboardCopyBuilt")
	// The record is a markdown table, where a literal pipe in a cell is
	// written \|; the code carries the plain pipe.
	var whole []copyRow
	for _, r := range built {
		r.Text = strings.ReplaceAll(r.Text, `\|`, "|")
		if billingDashboardShortGoText[r.ID] {
			problems = append(problems, checkShortGoText(r, ".")...)
			continue
		}
		whole = append(whole, r)
	}
	if len(built) != len(billingDashboardCopyIDs) {
		problems = append(problems, "every row of the record is built by Task 9, but billingDashboardCopyBuilt names "+strconv.Itoa(len(built)))
	}
	reportAll(t, append(problems, checkMovesApplied(whole, ".")...))
}

// The copy gate of the billing dashboard plan 2, the operator Billing pages.
// The record is docs/superpowers/plans/2026-11-09-billing-dashboard-2-copy.md:
// BDP-1 to BDP-150, whose files are relative to internal/console/, and the
// two Plan 1 rows it carried to review again (BDC-20, BDC-36).
//
//   - TestBillingPagesCopyInventory: the record names exactly
//     billingPagesCopyIDs, and no row holds an em dash;
//   - TestApprovedBillingPagesCopy: every BDP row is in billingPagesCopyBuilt,
//     is approved, and is one constant of internal/console/opbilling_copy.go
//     (named by its "// BDP-n:" comment) whose value is the row's text byte
//     for byte.
//     The record's BDC rows are the same text as Plan 1's record, which
//     TestApprovedBillingDashboardCopy checks in the code and docs.
const billingPagesCopyRecordPath = "docs/superpowers/plans/2026-11-09-billing-dashboard-2-copy.md"

const billingPagesCopyRoot = "internal/console"

var billingPagesCopyIDPattern = regexp.MustCompile(`^(BDP|BDC)-[0-9]+$`)

// billingPagesCopyIDs is the record's inventory, pinned: BDP-1 to BDP-150,
// then BDC-20 and BDC-36.
var billingPagesCopyIDs = func() []string {
	ids := make([]string, 0, 152)
	for i := 1; i <= 150; i++ {
		ids = append(ids, "BDP-"+strconv.Itoa(i))
	}
	return append(ids, "BDC-20", "BDC-36")
}()

// billingPagesCopyBuilt is every BDP row the code carries: all of them,
// since Task 2 wrote each row's constant in opbilling_copy.go. Later tasks
// only use the constants.
var billingPagesCopyBuilt = func() []string {
	ids := make([]string, 0, 150)
	for i := 1; i <= 150; i++ {
		ids = append(ids, "BDP-"+strconv.Itoa(i))
	}
	return ids
}()

// billingPagesCopyFile is where every BDP row lives, under
// billingPagesCopyRoot.
const billingPagesCopyFile = "opbilling_copy.go"

// billingPagesConstPattern is a row constant's id comment: "// BDP-n: ...".
var billingPagesConstPattern = regexp.MustCompile(`^// (BDP-[0-9]+): `)

// billingPagesConsts reads opbilling_copy.go: each constant's BDP id (from
// the comment above it) and its string value. It refuses a constant with no
// id, an id on two constants, and a value that is not one string literal.
func billingPagesConsts(src []byte) (map[string]string, []string) {
	f, err := parser.ParseFile(token.NewFileSet(), billingPagesCopyFile, src, parser.ParseComments)
	if err != nil {
		return nil, []string{err.Error()}
	}
	out := map[string]string{}
	var problems []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, sp := range g.Specs {
			vs := sp.(*ast.ValueSpec)
			name := vs.Names[0].Name
			var id string
			if vs.Doc != nil {
				for _, c := range vs.Doc.List {
					if m := billingPagesConstPattern.FindStringSubmatch(c.Text); m != nil {
						id = m[1]
					}
				}
			}
			if id == "" || len(vs.Names) != 1 || len(vs.Values) != 1 {
				problems = append(problems, name+": not one constant under one \"// BDP-n: \" comment")
				continue
			}
			lit, ok := vs.Values[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				problems = append(problems, name+" ("+id+"): its value is not one string literal")
				continue
			}
			v, err := strconv.Unquote(lit.Value)
			if err != nil {
				problems = append(problems, name+" ("+id+"): "+err.Error())
				continue
			}
			if _, dup := out[id]; dup {
				problems = append(problems, id+" is the comment of two constants")
				continue
			}
			out[id] = v
		}
	}
	return out, problems
}

func mustParseBillingPagesCopyRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(billingPagesCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), billingPagesCopyRecordPath, billingPagesCopyIDPattern, "a BDP-<n> or BDC-<n>")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestBillingPagesCopyInventory(t *testing.T) {
	rows := mustParseBillingPagesCopyRecord(t)
	reportAll(t, checkMovesInventory(rows, billingPagesCopyIDs))
	reportAll(t, checkMovesNoEmDash(rows))
}

func TestApprovedBillingPagesCopy(t *testing.T) {
	rows := mustParseBillingPagesCopyRecord(t)
	built, problems := entryBuiltRows(rows, billingPagesCopyBuilt, "billingPagesCopyBuilt")
	src, err := os.ReadFile(filepath.Join(billingPagesCopyRoot, billingPagesCopyFile))
	if err != nil {
		t.Fatal(err)
	}
	consts, cp := billingPagesConsts(src)
	problems = append(problems, cp...)
	// Every built row is its own constant, equal to the record byte for
	// byte, and the file holds no constant the record does not have.
	seen := map[string]bool{}
	for _, r := range built {
		if !strings.HasPrefix(r.ID, "BDP-") {
			problems = append(problems, "billingPagesCopyBuilt names "+r.ID+": the BDC rows are built through Plan 1's record")
			continue
		}
		if r.Path() != billingPagesCopyFile {
			problems = append(problems, r.ID+": the record's file is "+r.Path()+", not "+billingPagesCopyFile)
		}
		seen[r.ID] = true
		got, ok := consts[r.ID]
		switch {
		case !ok:
			problems = append(problems, r.ID+": "+billingPagesCopyFile+" has no constant for it")
		case got != r.Text:
			problems = append(problems, r.ID+": the constant is "+strconv.Quote(got)+", the approved text "+strconv.Quote(r.Text))
		}
	}
	var extra []string
	for id := range consts {
		if !seen[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(extra)
	for _, id := range extra {
		problems = append(problems, billingPagesCopyFile+" has a constant for "+id+", which billingPagesCopyBuilt does not name")
	}
	// The follow-ups: the approved text replaced Plan 1's row.
	plan1 := map[string]copyRow{}
	for _, r := range mustParseBillingDashboardCopyRecord(t) {
		plan1[r.ID] = r
	}
	for _, r := range rows {
		if !strings.HasPrefix(r.ID, "BDC-") || r.Status != "approved" {
			continue
		}
		if p, ok := plan1[r.ID]; !ok || p.Text != r.Text || p.Status != "approved" {
			problems = append(problems, r.ID+": Plan 1's record does not carry the approved text "+strconv.Quote(r.Text))
		}
	}
	reportAll(t, problems)
}
