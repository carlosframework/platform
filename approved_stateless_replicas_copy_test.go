package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

const statelessReplicaCopyDeck = "docs/superpowers/plans/2026-11-01-stateless-replicas-copy.md"

var statelessReplicaBuiltCopy = []string{"SR-2-C11", "SR-2-C01", "SR-2-C02", "SR-2-C03", "SR-2-C04", "SR-2-C05", "SR-2-C06", "SR-2-C07", "SR-2-C08", "SR-2-C09", "SR-2-C12", "SR-2-C13", "SR-2-C14", "SR-2-C15", "SR-2-C16", "SR-2-C17", "SR-1-C08", "SR-1-C06", "SR-1-C07", "SR-1-C01", "SR-1-C02", "SR-1-C03", "SR-1-C04", "SR-1-C05", "SR-1-C12", "SR-1-C09", "SR-1-C10", "SR-1-C13", "SR-1-C14"}

// SR-4-C95 and SR-4-C96 left the built list when fleet record labels
// replaced their text with C41 and C40, which point at carlos instances
// label. Luna approved C40 and C41 by Paul's delegation (2026-11-14), and
// TestFleetRecordLabelsApprovedCopyApplied holds their applied text.

func statelessReplicaCopyRows(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(statelessReplicaCopyDeck)
	if err != nil {
		t.Fatal(err)
	}
	// Normalize only the status column. Approval notes are never applied text.
	lines := strings.Split(string(raw), "\n")
	for i, line := range lines {
		cells := strings.Split(line, "|")
		if len(cells) >= 6 {
			status := strings.TrimSpace(cells[len(cells)-2])
			if strings.HasPrefix(status, "approved") {
				cells[len(cells)-2] = " approved "
			} else if strings.HasPrefix(status, "pending (") || strings.HasPrefix(status, "deferred (") || strings.HasPrefix(status, "diagnostic, not user copy") {
				// Deferred and diagnostic rows are not built here.
				cells[len(cells)-2] = " pending "
			}
			lines[i] = strings.Join(cells, "|")
		}
	}
	// A blank line between tables ends the shared parser's table context.
	// The deck contains a continued table after a blank line (SR-2-C17).
	normalized := strings.Join(lines, "\n")
	normalized = strings.ReplaceAll(normalized, "\n\n| SR-", "\n| SR-")
	rows, err := parseCopyTableStatuses(normalized, statelessReplicaCopyDeck, regexp.MustCompile(`^SR-[1-6]-C[0-9]{2}$`), "an SR-<plan>-C<nn>", "pending", "approved")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
func TestStatelessReplicaBuiltCopyIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(statelessReplicaCopyRows(t), statelessReplicaBuiltCopy))
}
func TestStatelessReplicaCopyIsApplied(t *testing.T) {
	rows := builtRows(statelessReplicaCopyRows(t), statelessReplicaBuiltCopy)
	for i := range rows {
		rows[i].Text = rootfsAppliedText(rows[i].Text)
	}
	reportAll(t, checkRunApplied(rows, "."))
}
func TestStatelessReplicaCopyHasNoEmDash(t *testing.T) {
	raw, err := os.ReadFile(statelessReplicaCopyDeck)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "—") {
		t.Fatal("copy deck contains an em dash")
	}
}
