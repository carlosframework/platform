package store

import (
	"reflect"
	"strings"
	"testing"
)

func TestPublishedRecordRoundTrips(t *testing.T) {
	st, _ := openTestStore(t, "contributor")

	empty, err := st.Published()
	if err != nil {
		t.Fatalf("Published (fresh): %v", err)
	}
	if len(empty.Entries) != 0 {
		t.Errorf("fresh Published has entries: %+v", empty)
	}

	e1 := PublishedEntry{
		TS:             "2026-08-04T00:00:00Z",
		Account:        "ops",
		App:            "platform",
		Ledger:         "prompts",
		ManifestSHA256: strings.Repeat("a", 64),
		Files:          map[string]string{"index.json": strings.Repeat("1", 64)},
	}
	if err := st.RecordPublish(e1); err != nil {
		t.Fatalf("RecordPublish: %v", err)
	}

	e2 := PublishedEntry{
		TS:             "2026-08-05T00:00:00Z",
		Account:        "ops",
		App:            "platform",
		Ledger:         "prompts",
		ManifestSHA256: strings.Repeat("b", 64),
		Files: map[string]string{
			"index.json":       strings.Repeat("2", 64),
			"prompts-000.json": strings.Repeat("3", 64),
		},
	}
	if err := st.RecordPublish(e2); err != nil {
		t.Fatalf("RecordPublish (2nd): %v", err)
	}

	p, err := st.Published()
	if err != nil {
		t.Fatalf("Published: %v", err)
	}
	if len(p.Entries) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(p.Entries), p.Entries)
	}
	if !reflect.DeepEqual(p.Entries[0], e1) {
		t.Errorf("entry 0 = %+v, want %+v", p.Entries[0], e1)
	}
	if !reflect.DeepEqual(p.Entries[1], e2) {
		t.Errorf("entry 1 = %+v, want %+v", p.Entries[1], e2)
	}
}

// TestRecordPublishReplacesAnUnreadableRecord: the entry being recorded has
// already landed on a chain with no delete verb, and this file is an
// optimisation by its own doc. Refusing here would make one corrupt local file
// a permanent publishing blocker over bytes that are only ever an upload
// shortcut.
func TestRecordPublishReplacesAnUnreadableRecord(t *testing.T) {
	st, _ := openTestStore(t, "contributor")
	if err := writeFileAtomic(st.publishedPath(), []byte("{not json"), fileMode); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Published(); err == nil {
		t.Fatal("the fixture is not actually corrupt")
	}

	e := PublishedEntry{TS: "2026-08-04T00:00:00Z", Account: "ops", App: "platform", Ledger: "prompts"}
	if err := st.RecordPublish(e); err != nil {
		t.Fatalf("RecordPublish over a corrupt record: %v", err)
	}
	p, err := st.Published()
	if err != nil {
		t.Fatalf("Published after the replacement: %v", err)
	}
	if len(p.Entries) != 1 || p.Entries[0].TS != e.TS {
		t.Fatalf("entries = %+v, want just the one that was recorded", p.Entries)
	}
}

// TestPublishedLastForIsScopedToItsTarget: blob storage is per app, so a
// record from one target must never be read as "already uploaded" for
// another. The zero value is the answer for an unknown target, and it skips
// nothing.
func TestPublishedLastForIsScopedToItsTarget(t *testing.T) {
	p := Published{Entries: []PublishedEntry{
		{TS: "1", Account: "ops", App: "platform", Ledger: "prompts", ManifestSHA256: strings.Repeat("a", 64)},
		{TS: "2", Account: "ops", App: "sidecar", Ledger: "prompts", ManifestSHA256: strings.Repeat("b", 64)},
		{TS: "3", Account: "ops", App: "platform", Ledger: "prompts", ManifestSHA256: strings.Repeat("c", 64)},
	}}

	if got := p.LastFor("ops", "platform", "prompts"); got.TS != "3" {
		t.Errorf("LastFor(platform) = %+v, want the NEWEST platform entry", got)
	}
	if got := p.LastFor("ops", "sidecar", "prompts"); got.TS != "2" {
		t.Errorf("LastFor(sidecar) = %+v, want the sidecar entry", got)
	}
	for _, miss := range [][3]string{
		{"other", "platform", "prompts"},
		{"ops", "unknown-app", "prompts"},
		{"ops", "platform", "roadmap"},
	} {
		if got := p.LastFor(miss[0], miss[1], miss[2]); len(got.Files) != 0 || got.TS != "" {
			t.Errorf("LastFor%v = %+v, want the zero entry — an unknown target skips nothing", miss, got)
		}
	}
}
