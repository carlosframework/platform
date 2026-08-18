package release

import (
	"encoding/json"
	"testing"
)

// TestSidecarWakeKeyIsAnAppSibling pins the key's shape: a SIBLING prefix
// under the app's own account-scoped prefix, deliberately not a key under
// sidecars/ — provision.ParseSidecarKey's "exactly one non-empty segment
// after sidecars/" rule stays exactly as strict as it reads only if nothing
// else ever lands under that prefix.
func TestSidecarWakeKeyIsAnAppSibling(t *testing.T) {
	got, want := SidecarWakeKey("bdm", "eleven", "bot"), "apps/bdm/eleven/sidecar-wake/bot.json"
	if got != want {
		t.Fatalf("SidecarWakeKey = %q, want %q", got, want)
	}
}

// TestSidecarWakeJSONShape pins the wire shape against the exact example the
// design settled on, so a field rename or a json-tag typo fails loudly
// instead of silently breaking every box's etag comparison (which never
// parses the body at all) while still breaking a human reading the object
// during an incident.
func TestSidecarWakeJSONShape(t *testing.T) {
	w := SidecarWake{
		Schema:     1,
		Generation: 3,
		At:         "2026-08-17T23:05:00Z",
		By:         "member:bdm",
		Reason:     "operator wake",
	}
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"schema":1,"generation":3,"at":"2026-08-17T23:05:00Z","by":"member:bdm","reason":"operator wake"}`
	if string(raw) != want {
		t.Fatalf("SidecarWake JSON = %s, want %s", raw, want)
	}
	var back SidecarWake
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back != w {
		t.Fatalf("round trip = %+v, want %+v", back, w)
	}
}
