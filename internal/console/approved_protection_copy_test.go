package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The copy gate of the console Protection tab plan
// (docs/superpowers/plans/2026-10-30-console-protection-tab.md). The deck is
// docs/superpowers/plans/2026-10-30-console-protection-tab-copy.md, in the
// same shape as the analytics on-ramp deck
// (approved_analytics_onramp_copy_test.go): one table with the columns id,
// where, old, new, checked by, status.
const protectionCopyDeckPath = "../../docs/superpowers/plans/2026-10-30-console-protection-tab-copy.md"

// protectionCopyBuilt is every deck row whose text the code or templates
// carry. The task that writes a row's text adds its id here in the same
// commit. From then on a "gate" row's new text must be in its file, and any
// other row's named test must exist.
var protectionCopyBuilt = map[string]bool{
	// Task 6: the per-app tab, its group names and the Logs filter.
	"PT-C01": true, "PT-C02": true, "PT-C03": true, "PT-C04": true, "PT-C05": true, "PT-C06": true,
	"PT-C10": true, "PT-C11": true, "PT-C12": true, "PT-C13": true, "PT-C14": true, "PT-C15": true,
	"PT-C16": true, "PT-C17": true, "PT-C18": true, "PT-C19": true, "PT-C20": true, "PT-C21": true,
	"PT-C22": true, "PT-C23": true, "PT-C24": true, "PT-C25": true, "PT-C26": true, "PT-C27": true,
	"PT-C28": true, "PT-C29": true, "PT-C30": true, "PT-C31": true, "PT-C32": true, "PT-C33": true,
	"PT-C34": true, "PT-C35": true, "PT-C36": true, "PT-C37": true,
	// Task 7: the operator page.
	"PT-C40": true, "PT-C41": true, "PT-C42": true, "PT-C43": true,
	// The singular headlines, the operator empty state and the range label.
	"PT-C50": true, "PT-C51": true, "PT-C52": true, "PT-C53": true,
	"PT-C54": true, "PT-C55": true, "PT-C56": true, "PT-C57": true,
}

func parseProtectionCopyDeck(t *testing.T) []navCopyRow {
	t.Helper()
	raw, err := os.ReadFile(protectionCopyDeckPath)
	if err != nil {
		t.Fatal(err)
	}
	var rows []navCopyRow
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "| PT-") {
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

func TestProtectionCopyDeckIsApprovedAndApplied(t *testing.T) {
	rows := parseProtectionCopyDeck(t)
	if len(rows) < 38 {
		t.Fatalf("deck parsed %d rows, want at least 38", len(rows))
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
	for id := range protectionCopyBuilt {
		if _, ok := byID[id]; !ok {
			t.Errorf("protectionCopyBuilt names %s, which has no deck row", id)
		}
	}

	var sources string
	testSources := func() string {
		if sources == "" {
			var b strings.Builder
			files, err := filepath.Glob("*_test.go")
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
			sources = b.String()
		}
		return sources
	}

	for _, r := range rows {
		if !protectionCopyBuilt[r.ID] {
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
