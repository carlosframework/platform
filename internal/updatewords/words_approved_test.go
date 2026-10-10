package updatewords

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
)

// The settings-2 copy Paul approved (2026-10-09). The record must name exactly
// the IDs of All(), each text must be what Text returns byte for byte, and the
// CLI docs page must carry the authorize paragraph verbatim.
func TestApprovedCopyIsApplied(t *testing.T) {
	raw, err := os.ReadFile("../../docs/superpowers/plans/2026-10-07-instance-settings-2-copy.json")
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		ApprovedBy string `json:"approved_by"`
		ApprovedOn string `json:"approved_on"`
		Entries    []struct{ ID, File, Text string }
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.ApprovedBy == "" || rec.ApprovedOn == "" {
		t.Fatal("the record has no approval")
	}
	var got, want []string
	docs := ""
	for _, e := range rec.Entries {
		got = append(got, e.ID)
		if e.Text == "" {
			t.Errorf("%s: the approved text is empty", e.ID)
			continue
		}
		if e.File != "internal/updatewords/words_authorize.go" {
			t.Errorf("%s: unexpected file %s", e.ID, e.File)
		}
		if e.ID == "settings.authorize.docs" {
			docs = e.Text
		}
		if !has(e.ID) {
			continue // reported by the ID comparison below
		}
		if txt := Text(e.ID); txt != e.Text {
			t.Errorf("%s: text is %q, approved %q", e.ID, txt, e.Text)
		}
	}
	for _, d := range All() {
		want = append(want, d.ID)
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("record IDs %v, want the IDs of All() %v", got, want)
	}

	if docs == "" {
		t.Fatal("the record has no settings.authorize.docs entry")
	}
	page, err := os.ReadFile("../../docs/site/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), docs) {
		t.Errorf("docs/site/cli.md does not contain the approved authorize paragraph %q", docs)
	}
}

func has(id string) bool {
	for _, d := range All() {
		if d.ID == id {
			return true
		}
	}
	return false
}
