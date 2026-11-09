// approved_billing_dashboard_copy_test.go
package main

import (
	"os"
	"regexp"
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
