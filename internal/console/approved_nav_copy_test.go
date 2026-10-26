package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The copy gate of the console navigation plan
// (docs/superpowers/plans/2026-10-25-console-ux-nav.md). The deck is
// docs/superpowers/plans/2026-10-25-console-ux-nav-copy.md: one table with the
// columns id, where, old, new, checked by, status.
//
// The root-level copy gates share entryBuiltRows (approved_asset_cache_copy_test.go,
// package main). This gate lives in package console and cannot import it, and
// its deck has a different shape (old and new cells, a checked-by column), so
// it parses its own table.
const navCopyDeckPath = "../../docs/superpowers/plans/2026-10-25-console-ux-nav-copy.md"

// navCopyBuilt is every deck row whose text the code or templates carry. The
// task that writes a row's text adds its id here in the same commit, once the
// row is approved. From then on a "gate" row's new text must be in its file,
// and any other row's named test must exist.
var navCopyBuilt = map[string]bool{
	"NAV-C01": true, "NAV-C02": true, "NAV-C03": true, "NAV-C04": true,
	"NAV-C21": true, "NAV-C22": true, "NAV-C23": true, "NAV-C24": true,
	"NAV-C25": true, "NAV-C26": true, "NAV-C27": true, "NAV-C28": true,
	"NAV-C29": true, "NAV-C30": true, "NAV-C31": true, "NAV-C32": true,
	"NAV-C33": true, "NAV-C34": true, "NAV-C35": true, "NAV-C36": true,
	"NAV-C37": true, "NAV-C38": true, "NAV-C39": true, "NAV-C40": true,
	"NAV-C41": true, "NAV-C42": true, "NAV-C43": true, "NAV-C44": true,
	"NAV-C45": true,
	"NAV-C10": true, "NAV-C11": true, "NAV-C12": true, "NAV-C13": true,
	"NAV-C14": true, "NAV-C15": true, "NAV-C16": true,
	"NAV-C50": true,
	"NAV-C60": true, "NAV-C61": true, "NAV-C62": true, "NAV-C63": true,
	"NAV-C64": true, "NAV-C65": true, "NAV-C66": true,
}

type navCopyRow struct{ ID, Where, Old, New, CheckedBy, Status string }

// parseNavCopyDeck reads the deck: every line that starts "| NAV-" is a row of
// six cells.
func parseNavCopyDeck(t *testing.T) []navCopyRow {
	t.Helper()
	raw, err := os.ReadFile(navCopyDeckPath)
	if err != nil {
		t.Fatal(err)
	}
	var rows []navCopyRow
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "| NAV-") {
			continue
		}
		line = strings.TrimSpace(line)
		line = strings.TrimSuffix(strings.TrimPrefix(line, "| "), " |")
		cells := strings.Split(line, " | ")
		if len(cells) != 6 {
			t.Fatalf("deck row has %d cells, want 6: %.60q", len(cells), line)
		}
		rows = append(rows, navCopyRow{
			ID: strings.TrimSpace(cells[0]), Where: strings.TrimSpace(cells[1]),
			Old: strings.TrimSpace(cells[2]), New: strings.TrimSpace(cells[3]),
			CheckedBy: strings.TrimSpace(cells[4]), Status: strings.TrimSpace(cells[5]),
		})
	}
	return rows
}

// navSpace collapses every run of whitespace to one space.
func navSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestNavCopyDeckIsApprovedAndApplied(t *testing.T) {
	rows := parseNavCopyDeck(t)
	if len(rows) < 40 {
		t.Fatalf("deck parsed %d rows, want at least 40", len(rows))
	}

	seen := map[string]bool{}
	byID := map[string]navCopyRow{}
	for _, r := range rows {
		if seen[r.ID] {
			t.Errorf("%s appears twice in the deck", r.ID)
		}
		seen[r.ID] = true
		byID[r.ID] = r
		if r.Status != "approved" && r.Status != "removed" {
			t.Errorf("%s status is %q, want approved or removed", r.ID, r.Status)
		}
		if strings.Contains(r.New, "—") {
			t.Errorf("%s: new text holds an em dash", r.ID)
		}
	}
	for id := range navCopyBuilt {
		if _, ok := byID[id]; !ok {
			t.Errorf("navCopyBuilt names %s, which has no deck row", id)
		}
	}

	// Test sources, read once and only if some built row names a test.
	var sources string
	testSources := func() string {
		if sources == "" {
			files, err := filepath.Glob("*_test.go")
			if err != nil {
				t.Fatal(err)
			}
			var b strings.Builder
			for _, f := range files {
				raw, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				b.Write(raw)
				b.WriteByte('\n')
			}
			sources = b.String()
		}
		return sources
	}

	for _, r := range rows {
		if !navCopyBuilt[r.ID] {
			continue
		}
		if r.CheckedBy != "gate" {
			if !strings.Contains(testSources(), "func "+r.CheckedBy+"(") {
				t.Errorf("%s: its test %s does not exist", r.ID, r.CheckedBy)
			}
			continue
		}
		file, _, _ := strings.Cut(r.Where, " ")
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Errorf("%s: %v", r.ID, err)
			continue
		}
		if !strings.Contains(navSpace(string(raw)), navSpace(r.New)) {
			t.Errorf("%s: %s does not contain %q", r.ID, file, r.New)
		}
	}
}
