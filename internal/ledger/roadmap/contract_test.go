package roadmap

import (
	"encoding/json"
	"strings"
	"testing"
)

// allowedPayloadKeys IS the wire schema for Payload. Adding a field to the
// struct without adding it here fails the build — the friction is
// deliberate, matching internal/status/contract_test.go's allowlist pattern
// (§6.5: published payload shapes get a contract test that is the
// allowlist).
var allowedPayloadKeys = []string{
	"kind", "source", "blob_sha256", "bytes", "items", "counts", "updated", "note",
}

func TestRoadmapPayloadKeysAllowlisted(t *testing.T) {
	p, err := BuildPayload(validFile(), "docs/ledgers/roadmap.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for k := range m {
		found := false
		for _, w := range allowedPayloadKeys {
			if k == w {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("payload key %q not in the allowlist %v — a new field needs a deliberate allowlist update", k, allowedPayloadKeys)
		}
	}
}

// TestRoadmapPayloadHasNoBlobKey pins the design decision (plan rulings
// #11): the payload carries blob_sha256 only, never a blob key — the
// renderer builds the key from its own URL plus the sha, so a payload can
// never steer a reader at another object.
func TestRoadmapPayloadHasNoBlobKey(t *testing.T) {
	p, err := BuildPayload(validFile(), "docs/ledgers/roadmap.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "blob_key") {
		t.Fatalf("payload contains blob_key: %s", raw)
	}
}
