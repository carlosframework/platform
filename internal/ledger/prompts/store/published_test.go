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
		ManifestSHA256: strings.Repeat("a", 64),
		Files:          map[string]string{"index.json": strings.Repeat("1", 64)},
	}
	if err := st.RecordPublish(e1); err != nil {
		t.Fatalf("RecordPublish: %v", err)
	}

	e2 := PublishedEntry{
		TS:             "2026-08-05T00:00:00Z",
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
