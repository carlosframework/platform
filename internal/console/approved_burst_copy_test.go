package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The copy gate of the probe burst limit plan
// (docs/superpowers/plans/2026-10-31-probe-burst-limit.md). The deck is
// docs/superpowers/plans/2026-10-31-probe-burst-limit-copy.md, in the same
// shape as the Protection tab deck (approved_protection_copy_test.go). Its
// "where" paths are relative to the repository root, because the strings live
// in several packages, so the gate resolves them from there.
const (
	burstCopyRoot     = "../.."
	burstCopyDeckPath = burstCopyRoot + "/docs/superpowers/plans/2026-10-31-probe-burst-limit-copy.md"
)

// burstCopyBuilt is every deck row whose text the code or templates carry.
// The task that writes a row's text adds its id here in the same commit. From
// then on a "gate" row's new text must be in its file, and any other row's
// named test must exist.
var burstCopyBuilt = map[string]bool{
	// Task 1: the 429 body already lives in internal/edge/burst_refusal.go.
	"PB-C01": true,
	// Task 6: the burst group's name in the Protection tab's table.
	"PB-C02": true,
	// Task 5: the record-only switch, on the Protection tab, its flashes
	// and `carlos protection`.
	"PB-C03": true,
	"PB-C04": true,
	"PB-C05": true,
	"PB-C06": true,
	"PB-C07": true,
	"PB-C08": true,
	"PB-C09": true,
	"PB-C10": true,
	"PB-C11": true,
	"PB-C12": true,
	// Task 5 and the Activity line: the record-only audit rows and the
	// `--record-only` flag help (on | off).
	"PB-C13": true,
	"PB-C14": true,
	"PB-C15": true,
	"PB-C16": true,
	"PB-C17": true,
	// The block-probes switch (spec §5b): `carlos protection`'s answers, the
	// Activity lines and the docs page.
	"PB-C18": true,
	"PB-C19": true,
	"PB-C20": true,
	"PB-C21": true,
	"PB-C22": true,
	"PB-C23": true,
	"PB-C24": true,
	// Exceptions to it (spec §5c).
	"PB-C25": true,
	"PB-C26": true,
	"PB-C27": true,
	"PB-C28": true,
	"PB-C29": true,
	"PB-C30": true,
	"PB-C31": true,
}

func parseBurstCopyDeck(t *testing.T) []navCopyRow {
	t.Helper()
	raw, err := os.ReadFile(burstCopyDeckPath)
	if err != nil {
		t.Fatal(err)
	}
	var rows []navCopyRow
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "| PB-") {
			continue
		}
		line = strings.TrimSpace(line)
		line = strings.TrimSuffix(strings.TrimPrefix(line, "| "), " |")
		cells := strings.Split(line, " | ")
		if len(cells) != 6 {
			t.Fatalf("deck row has %d cells, want 6: %.60q", len(cells), line)
		}
		// A pipe inside a cell is escaped as `\|` so the split above leaves it
		// alone; put the literal pipe back before the text is compared.
		for i := range cells {
			cells[i] = strings.ReplaceAll(strings.TrimSpace(cells[i]), `\|`, "|")
		}
		rows = append(rows, navCopyRow{
			ID: cells[0], Where: cells[1], Old: cells[2], New: cells[3],
			CheckedBy: cells[4], Status: cells[5],
		})
	}
	return rows
}

func TestBurstCopyDeckIsApprovedAndApplied(t *testing.T) {
	rows := parseBurstCopyDeck(t)
	if len(rows) < 12 {
		t.Fatalf("deck parsed %d rows, want at least 12", len(rows))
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
	for id := range burstCopyBuilt {
		if _, ok := byID[id]; !ok {
			t.Errorf("burstCopyBuilt names %s, which has no deck row", id)
		}
	}

	// A named test can live in any package of the repository, so look through
	// every test file under the root rather than only this package's.
	var sources string
	testSources := func() string {
		if sources == "" {
			var b strings.Builder
			err := filepath.WalkDir(burstCopyRoot, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() && (d.Name() == ".git" || d.Name() == ".superpowers") {
					return filepath.SkipDir
				}
				if d.IsDir() || !strings.HasSuffix(p, "_test.go") {
					return nil
				}
				raw, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				b.Write(raw)
				b.WriteByte('\n')
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			sources = b.String()
		}
		return sources
	}

	for _, r := range rows {
		if !burstCopyBuilt[r.ID] {
			continue
		}
		if r.CheckedBy != "gate" {
			if !strings.Contains(testSources(), "func "+r.CheckedBy+"(") {
				t.Errorf("%s: its test %s does not exist", r.ID, r.CheckedBy)
			}
			continue
		}
		file, _, _ := strings.Cut(r.Where, " ")
		raw, err := os.ReadFile(filepath.Join(burstCopyRoot, file))
		if err != nil {
			t.Errorf("%s: %v", r.ID, err)
			continue
		}
		if !strings.Contains(navSpace(string(raw)), navSpace(r.New)) {
			t.Errorf("%s: %s does not contain %q", r.ID, file, r.New)
		}
	}
}
