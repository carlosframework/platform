package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The #892 copy deck (stateless replicas at production scale).
const statelessScaleCopyDeck = "docs/superpowers/plans/2026-11-11-stateless-replicas-scale-copy.md"

var statelessScaleBuiltCopy = []string{"PS-1-C01", "PS-2-C01", "PS-2-C02", "PS-2-C03", "PS-2-C04", "PS-2-C05", "PS-2-C06", "PS-2-C07", "PS-2-C08", "PS-2-C09", "PS-2-C10", "PS-2-C11", "PS-2-C12", "PS-2-C13", "PS-2-C14", "PS-2-C15", "PS-2-C16", "PS-2-C17", "PS-2-C18", "PS-2-C19", "PS-2-C20"}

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

// PS-2-C08 also applies to `instances set` with its own prefix.
func TestStatelessScaleC08AppliesToInstancesSet(t *testing.T) {
	var c08 string
	for _, r := range statelessScaleCopyRows(t) {
		if r.ID == "PS-2-C08" {
			c08 = r.Text
		}
	}
	const prefix = "apps set: "
	if !strings.HasPrefix(c08, prefix) {
		t.Fatalf("PS-2-C08 = %q, want the %q prefix", c08, prefix)
	}
	if want := "instances set: " + strings.TrimPrefix(c08, prefix); instancesSetBadSize != want {
		t.Fatalf("instancesSetBadSize = %q, want %q", instancesSetBadSize, want)
	}
	if appsSetBadSize != c08 {
		t.Fatalf("appsSetBadSize = %q, want %q", appsSetBadSize, c08)
	}
}
