package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The #892 copy deck (stateless replicas at production scale).
const statelessScaleCopyDeck = "docs/superpowers/plans/2026-11-11-stateless-replicas-scale-copy.md"

var statelessScaleBuiltCopy = []string{"PS-1-C01"}

func statelessScaleCopyRows(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(statelessScaleCopyDeck)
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
			} else if strings.HasPrefix(status, "pending (") {
				cells[len(cells)-2] = " pending "
			}
			lines[i] = strings.Join(cells, "|")
		}
	}
	rows, err := parseCopyTableStatuses(strings.Join(lines, "\n"), statelessScaleCopyDeck, regexp.MustCompile(`^PS-[1-4]-C[0-9]{2}$`), "a PS-<slice>-C<nn>", "pending", "approved")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestStatelessScaleBuiltCopyIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(statelessScaleCopyRows(t), statelessScaleBuiltCopy))
}

func TestStatelessScaleCopyIsApplied(t *testing.T) {
	rows := builtRows(statelessScaleCopyRows(t), statelessScaleBuiltCopy)
	for i := range rows {
		rows[i].Text = rootfsAppliedText(rows[i].Text)
	}
	reportAll(t, checkRunApplied(rows, "."))
}

func TestStatelessScaleCopyHasNoEmDash(t *testing.T) {
	raw, err := os.ReadFile(statelessScaleCopyDeck)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "—") {
		t.Fatal("copy deck contains an em dash")
	}
}
