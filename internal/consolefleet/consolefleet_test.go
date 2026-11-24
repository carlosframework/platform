package consolefleet

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeRecord(t *testing.T) {
	good := `{"schema":1,"outcome":"unchanged","exclusive":true,"at":"2026-11-24T10:00:00Z"}`
	r, err := DecodeRecord([]byte(good))
	if err != nil || !r.Exclusive || r.Outcome != OutcomeUnchanged {
		t.Fatalf("good record: %+v %v", r, err)
	}
	for name, raw := range map[string]string{
		"oversize":        `{"schema":1,"outcome":"unchanged","reason":"` + strings.Repeat("x", MaxRecord) + `"}`,
		"two documents":   good + good,
		"unknown field":   `{"schema":1,"outcome":"unchanged","exclusive":true,"addr":"127.0.0.1:1"}`,
		"schema 0":        `{"outcome":"unchanged","exclusive":true}`,
		"schema 2":        `{"schema":2,"outcome":"unchanged","exclusive":true}`,
		"unknown outcome": `{"schema":1,"outcome":"maybe","exclusive":true}`,
		"not json":        `exclusive`,
		"empty":           ``,
	} {
		if _, err := DecodeRecord([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestBoxDoor keeps every case the edge's boxConsolePath had: only POSTs on
// a clean path under the two doors.
func TestBoxDoor(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{"POST", "/api/fleet/replicas/a/app/h/coordinator", true},
		{"POST", "/api/fleet/seeds/fleet/box/placed", true},
		{"GET", "/api/fleet/replicas/a/app/h/coordinator", false},
		{"POST", "/api/fleet/replicas", false},
		{"POST", "/api/fleet/replicas-other/a", false},
		{"POST", "/api/accounts", false},
		{"POST", "/api%2Ffleet%2Freplicas%2Fx", false},
		{"POST", "/api/fleet/replicas/../../cli/apps/x", false},
		{"POST", "//api/fleet/replicas/x", false},
		{"POST", "/api/fleet/replicas/%2e%2e/x", false},
		{"POST", "/api/fleet/replicas/a%2Fb/app/h/coordinator", false},
	} {
		r := httptest.NewRequest(tc.method, "https://tunnel.test"+tc.path, nil)
		if got := BoxDoor(r); got != tc.want {
			t.Errorf("%s %s: %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestDropInNamesTheDirectory(t *testing.T) {
	if DropInBody != "[Service]\nRuntimeDirectory=carlos-console\n" || Socket != "/run/carlos-console/fleet.sock" {
		t.Fatalf("drop-in %q socket %q", DropInBody, Socket)
	}
}
