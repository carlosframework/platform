package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The copy gate of the analytics on-ramp plan
// (docs/superpowers/plans/2026-10-26-analytics-onramp.md). The deck is
// docs/superpowers/plans/2026-10-26-analytics-onramp-copy.md, in the same
// shape as the console navigation deck (approved_nav_copy_test.go): one table
// with the columns id, where, old, new, checked by, status. Rows whose file
// sits outside this package name it relative to here ("../../apps.go").
const onrampCopyDeckPath = "../../docs/superpowers/plans/2026-10-26-analytics-onramp-copy.md"

// onrampCopyBuilt is every deck row whose text the code, templates or docs
// carry. The task that writes a row's text adds its id here in the same
// commit, once the row is approved. From then on a "gate" row's new text must
// be in its file, and any other row's named test must exist.
var onrampCopyBuilt = map[string]bool{
	"AN-C01": true, "AN-C02": true, "AN-C03": true, "AN-C04": true, "AN-C05": true, "AN-C06": true,
	"AN-C10": true, "AN-C11": true, "AN-C12": true, "AN-C13": true, "AN-C14": true, "AN-C15": true,
	"AN-C16": true, "AN-C17": true, "AN-C18": true, "AN-C19": true, "AN-C20": true, "AN-C21": true,
	"AN-C22": true, "AN-C30": true, "AN-C31": true, "AN-C32": true, "AN-C33": true, "AN-C34": true,
	"AN-C35": true, "AN-C36": true, "AN-C40": true, "AN-C41": true, "AN-C42": true,
}

// onrampCopyTestFiles are the test sources a non-gate row's test may live in:
// this package's, and the root package's for the CLI rows.
var onrampCopyTestFiles = []string{"*_test.go", "../../*_test.go"}

func parseOnrampCopyDeck(t *testing.T) []navCopyRow {
	t.Helper()
	raw, err := os.ReadFile(onrampCopyDeckPath)
	if err != nil {
		t.Fatal(err)
	}
	var rows []navCopyRow
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "| AN-") {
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

func TestAnalyticsOnrampCopyDeckIsApprovedAndApplied(t *testing.T) {
	rows := parseOnrampCopyDeck(t)
	if len(rows) < 25 {
		t.Fatalf("deck parsed %d rows, want at least 25", len(rows))
	}
	byID := map[string]navCopyRow{}
	for _, r := range rows {
		if _, dup := byID[r.ID]; dup {
			t.Errorf("%s appears twice in the deck", r.ID)
		}
		byID[r.ID] = r
		if r.Status != "approved" && r.Status != "removed" {
			t.Errorf("%s status is %q, want approved or removed", r.ID, r.Status)
		}
		if strings.Contains(r.New, "—") {
			t.Errorf("%s: new text holds an em dash", r.ID)
		}
	}
	for id := range onrampCopyBuilt {
		if _, ok := byID[id]; !ok {
			t.Errorf("onrampCopyBuilt names %s, which has no deck row", id)
		}
	}

	var sources string
	testSources := func() string {
		if sources == "" {
			var b strings.Builder
			for _, pat := range onrampCopyTestFiles {
				files, err := filepath.Glob(pat)
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range files {
					raw, err := os.ReadFile(f)
					if err != nil {
						t.Fatal(err)
					}
					b.Write(raw)
					b.WriteByte('\n')
				}
			}
			sources = b.String()
		}
		return sources
	}

	for _, r := range rows {
		if !onrampCopyBuilt[r.ID] {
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
