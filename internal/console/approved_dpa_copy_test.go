package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The copy gate of the DPA acceptance plan
// (docs/superpowers/plans/2026-11-25-dpa-acceptance.md), in the burst deck's
// shape (approved_burst_copy_test.go). Its "where" paths are relative to the
// repository root.
const (
	dpaCopyRoot     = "../.."
	dpaCopyDeckPath = dpaCopyRoot + "/docs/superpowers/plans/2026-11-25-dpa-acceptance-copy.md"
)

// dpaCopyBuilt is every deck row whose text the code or templates carry.
// The task that writes a row's text adds its id here in the same commit. From
// then on a "gate" row's new text must be in its file, and any other row's
// named test must exist.
var dpaCopyBuilt = map[string]bool{
	// Tasks 3, 5, 6 and 7 add their ids here as they write the text.
	// Task 3: /fleet/legal (opl.*).
	"DPA-C44": true, "DPA-C45": true, "DPA-C46": true, "DPA-C47": true, "DPA-C48": true,
	"DPA-C49": true, "DPA-C50": true, "DPA-C51": true, "DPA-C52": true, "DPA-C53": true,
	"DPA-C54": true, "DPA-C55": true, "DPA-C56": true, "DPA-C57": true, "DPA-C58": true,
	"DPA-C59": true, "DPA-C60": true, "DPA-C61": true, "DPA-C62": true, "DPA-C63": true,
	"DPA-C64": true, "DPA-C65": true, "DPA-C66": true, "DPA-C67": true, "DPA-C68": true,
	"DPA-C69": true, "DPA-C70": true, "DPA-C71": true, "DPA-C72": true, "DPA-C73": true,
	"DPA-C74": true, "DPA-C75": true, "DPA-C76": true, "DPA-C77": true, "DPA-C78": true,
	"DPA-C79": true, "DPA-C80": true, "DPA-C81": true, "DPA-C82": true, "DPA-C83": true,
	"DPA-C84": true, "DPA-C85": true, "DPA-C86": true, "DPA-C87": true, "DPA-C88": true,
	"DPA-C89": true, "DPA-C90": true, "DPA-C91": true, "DPA-C92": true, "DPA-C93": true,
	"DPA-C94": true, "DPA-C95": true, "DPA-C96": true, "DPA-C97": true,
	// The shared rate-limit refusal (dpa.ratelimit): the accept POST and
	// both /fleet/legal POSTs.
	"DPA-C98": true,
	// DPA follow-ups: the letterhead form's remove-logo box.
	"DPA-C99": true,
	// Task 5: the account settings pane and its email (dpa.pane.*, dpa.form.*,
	// dpa.flash.*, dpa.email.*).
	"DPA-C01": true, "DPA-C02": true, "DPA-C03": true, "DPA-C04": true, "DPA-C05": true,
	"DPA-C06": true, "DPA-C07": true, "DPA-C08": true, "DPA-C09": true, "DPA-C10": true,
	"DPA-C11": true, "DPA-C12": true, "DPA-C13": true, "DPA-C14": true, "DPA-C15": true,
	"DPA-C16": true, "DPA-C17": true, "DPA-C18": true, "DPA-C19": true, "DPA-C20": true,
	"DPA-C21": true, "DPA-C22": true, "DPA-C23": true, "DPA-C24": true, "DPA-C25": true,
	"DPA-C26": true, "DPA-C42": true, "DPA-C43": true,
	// Task 6: the record page (dpa.record.*).
	"DPA-C27": true, "DPA-C28": true, "DPA-C29": true, "DPA-C30": true, "DPA-C31": true,
	"DPA-C32": true, "DPA-C33": true, "DPA-C34": true, "DPA-C35": true, "DPA-C36": true,
	"DPA-C37": true, "DPA-C38": true, "DPA-C39": true, "DPA-C40": true, "DPA-C41": true,
}

func parseDPACopyDeck(t *testing.T) []navCopyRow {
	t.Helper()
	raw, err := os.ReadFile(dpaCopyDeckPath)
	if err != nil {
		t.Fatal(err)
	}
	var rows []navCopyRow
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "| DPA-") {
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

func TestDPACopyDeckIsApprovedAndApplied(t *testing.T) {
	rows := parseDPACopyDeck(t)
	if len(rows) < 94 {
		t.Fatalf("deck parsed %d rows, want at least 94", len(rows))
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
	for id := range dpaCopyBuilt {
		if _, ok := byID[id]; !ok {
			t.Errorf("dpaCopyBuilt names %s, which has no deck row", id)
		}
	}

	// A named test can live in any package of the repository, so look through
	// every test file under the root rather than only this package's.
	var sources string
	testSources := func() string {
		if sources == "" {
			var b strings.Builder
			err := filepath.WalkDir(dpaCopyRoot, func(p string, d os.DirEntry, err error) error {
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
		if !dpaCopyBuilt[r.ID] {
			continue
		}
		if r.CheckedBy != "gate" {
			if !strings.Contains(testSources(), "func "+r.CheckedBy+"(") {
				t.Errorf("%s: its test %s does not exist", r.ID, r.CheckedBy)
			}
			continue
		}
		file, _, _ := strings.Cut(r.Where, " ")
		raw, err := os.ReadFile(filepath.Join(dpaCopyRoot, file))
		if err != nil {
			t.Errorf("%s: %v", r.ID, err)
			continue
		}
		if !strings.Contains(navSpace(string(raw)), navSpace(r.New)) {
			t.Errorf("%s: %s does not contain %q", r.ID, file, r.New)
		}
	}
}
