package roadmap

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/ledger"
)

// validFile returns a small, valid roadmap File as bytes — the fixture every
// non-error test in this package starts from.
func validFile() []byte {
	return []byte(`{
  "schema": 1,
  "updated": "2026-08-03",
  "note": "n",
  "items": [
    {"title": "A", "state": "shipped"},
    {"title": "B", "state": "planned", "note": "note", "refs": ["docs/x.md"]}
  ]
}`)
}

// TestSeedFileParses parses the REAL docs/ledgers/roadmap.json — the seed
// this task drafts must be valid input to its own Parse, not just to a human
// reading it.
func TestSeedFileParses(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/ledgers/roadmap.json")
	if err != nil {
		t.Fatalf("reading seed file: %v", err)
	}
	f, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse(seed) = %v, want nil", err)
	}
	if len(f.Items) == 0 {
		t.Fatal("seed file has no items")
	}
	for _, it := range f.Items {
		if strings.TrimSpace(it.Title) == "" {
			t.Fatalf("seed item has empty title: %+v", it)
		}
		if len(it.Refs) == 0 {
			t.Fatalf("seed item %q has no refs", it.Title)
		}
	}
}

func TestParseRejectsUnknownField(t *testing.T) {
	raw := []byte(`{"schema":1,"updated":"2026-08-03","items":[],"bogus":true}`)
	if _, err := Parse(raw); err == nil {
		t.Fatal("Parse with unknown top-level field = nil error, want a rejection")
	}
}

func TestParseRejectsWrongSchema(t *testing.T) {
	raw := []byte(`{"schema":2,"updated":"2026-08-03","items":[]}`)
	if _, err := Parse(raw); err == nil {
		t.Fatal("Parse with schema 2 = nil error, want a rejection")
	}
}

func TestParseRejectsUnknownState(t *testing.T) {
	raw := []byte(`{"schema":1,"updated":"2026-08-03","items":[{"title":"A","state":"done"}]}`)
	if _, err := Parse(raw); err == nil {
		t.Fatal("Parse with unknown state = nil error, want a rejection")
	}
}

func TestParseRejectsEmptyTitle(t *testing.T) {
	raw := []byte(`{"schema":1,"updated":"2026-08-03","items":[{"title":"","state":"planned"}]}`)
	if _, err := Parse(raw); err == nil {
		t.Fatal("Parse with empty title = nil error, want a rejection")
	}
}

func TestParseRejectsOversizeItemCount(t *testing.T) {
	items := make([]Item, MaxItems+1)
	for i := range items {
		items[i] = Item{Title: "x", State: "planned"}
	}
	f := File{Schema: Schema, Updated: "2026-08-03", Items: items}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(raw); err == nil {
		t.Fatalf("Parse with %d items = nil error, want a rejection over MaxItems=%d", len(items), MaxItems)
	}
}

func TestParseRejectsOversizeRef(t *testing.T) {
	longRef := strings.Repeat("a", MaxRef+1)
	f := File{Schema: Schema, Updated: "2026-08-03", Items: []Item{
		{Title: "A", State: "planned", Refs: []string{longRef}},
	}}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(raw); err == nil {
		t.Fatal("Parse with oversize ref = nil error, want a rejection")
	}
}

func TestBuildPayloadHashesFileBytesVerbatim(t *testing.T) {
	raw := validFile()
	p, err := BuildPayload(raw, "docs/ledgers/roadmap.json")
	if err != nil {
		t.Fatal(err)
	}
	want := ledger.SHA256Hex(raw)
	if p.BlobSHA256 != want {
		t.Fatalf("BlobSHA256 = %q, want %q", p.BlobSHA256, want)
	}
	if p.Bytes != len(raw) {
		t.Fatalf("Bytes = %d, want %d", p.Bytes, len(raw))
	}
	if p.Kind != "roadmap" {
		t.Fatalf("Kind = %q, want %q", p.Kind, "roadmap")
	}
	if p.Source != "docs/ledgers/roadmap.json" {
		t.Fatalf("Source = %q, want the path passed in", p.Source)
	}
}

func TestBuildPayloadCountsEveryState(t *testing.T) {
	raw := validFile()
	p, err := BuildPayload(raw, "docs/ledgers/roadmap.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range States {
		if _, ok := p.Counts[s]; !ok {
			t.Fatalf("Counts missing state %q, always present with zeros: %+v", s, p.Counts)
		}
	}
	if p.Counts["shipped"] != 1 || p.Counts["planned"] != 1 || p.Counts["building"] != 0 || p.Counts["deferred"] != 0 {
		t.Fatalf("Counts = %+v, want shipped:1 planned:1 building:0 deferred:0", p.Counts)
	}
	if p.Items != 2 {
		t.Fatalf("Items = %d, want 2", p.Items)
	}
}

func TestBuildPayloadRejectsAbsoluteSource(t *testing.T) {
	if _, err := BuildPayload(validFile(), "/etc/passwd"); err == nil {
		t.Fatal("BuildPayload with absolute source = nil error, want a rejection")
	}
}

func TestBuildPayloadRejectsEscapingSource(t *testing.T) {
	if _, err := BuildPayload(validFile(), "docs/../../../etc/passwd"); err == nil {
		t.Fatal("BuildPayload with escaping source = nil error, want a rejection")
	}
	if _, err := BuildPayload(validFile(), "../etc/passwd"); err == nil {
		t.Fatal("BuildPayload with leading .. source = nil error, want a rejection")
	}
}
