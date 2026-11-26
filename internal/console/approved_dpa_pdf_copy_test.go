package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The copy gate of the DPA PDF plan
// (docs/superpowers/plans/2026-11-26-dpa-pdf.md), in the burst deck's
// shape (approved_burst_copy_test.go). Its "where" paths are relative to the
// repository root.
const (
	dpaPDFCopyRoot     = "../.."
	dpaPDFCopyDeckPath = dpaPDFCopyRoot + "/docs/superpowers/plans/2026-11-26-dpa-pdf-copy.md"
)

// dpaPDFCopyBuilt is every deck row whose text the code or templates carry.
// The task that writes a row's text adds its id here in the same commit. From
// then on a "gate" row's new text must be in its file, and any other row's
// named test must exist.
var dpaPDFCopyBuilt = map[string]bool{
	// Tasks 1 and 3 add their ids here as they write the text.
	// Task 1: the PDF's HTML (dpapdf.go and templates/dpa_pdf*.html).
	"PDF-C01": true, "PDF-C02": true, "PDF-C03": true, "PDF-C04": true,
	"PDF-C05": true, "PDF-C06": true, "PDF-C07": true, "PDF-C08": true,
	"PDF-C09": true, "PDF-C10": true, "PDF-C11": true, "PDF-C12": true,
	"PDF-C13": true, "PDF-C14": true,
	// Task 3: the download's filename and failure (dpapdfroute.go), the
	// record page's button and the confirmation email's line.
	"PDF-C15": true, "PDF-C16": true, "PDF-C17": true, "PDF-C18": true,
}

func parseDPAPDFCopyDeck(t *testing.T) []navCopyRow {
	t.Helper()
	raw, err := os.ReadFile(dpaPDFCopyDeckPath)
	if err != nil {
		t.Fatal(err)
	}
	var rows []navCopyRow
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "| PDF-") {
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

func TestDPAPDFCopyDeckIsApprovedAndApplied(t *testing.T) {
	rows := parseDPAPDFCopyDeck(t)
	if len(rows) < 18 {
		t.Fatalf("deck parsed %d rows, want at least 18", len(rows))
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
	for id := range dpaPDFCopyBuilt {
		if _, ok := byID[id]; !ok {
			t.Errorf("dpaPDFCopyBuilt names %s, which has no deck row", id)
		}
	}

	// A named test can live in any package of the repository, so look through
	// every test file under the root rather than only this package's.
	var sources string
	testSources := func() string {
		if sources == "" {
			var b strings.Builder
			err := filepath.WalkDir(dpaPDFCopyRoot, func(p string, d os.DirEntry, err error) error {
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
		if !dpaPDFCopyBuilt[r.ID] {
			continue
		}
		if r.CheckedBy != "gate" {
			if !strings.Contains(testSources(), "func "+r.CheckedBy+"(") {
				t.Errorf("%s: its test %s does not exist", r.ID, r.CheckedBy)
			}
			continue
		}
		file, _, _ := strings.Cut(r.Where, " ")
		raw, err := os.ReadFile(filepath.Join(dpaPDFCopyRoot, file))
		if err != nil {
			t.Errorf("%s: %v", r.ID, err)
			continue
		}
		if !strings.Contains(navSpace(string(raw)), navSpace(r.New)) {
			t.Errorf("%s: %s does not contain %q", r.ID, file, r.New)
		}
	}
}
