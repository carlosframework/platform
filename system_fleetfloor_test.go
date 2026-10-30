package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// systemFloorCLIFixture is a fake console for `carlos system update` and
// `rollback`: it answers the status read, records each request body the two
// doors receive and answers as a finished job, with a credential pointed at
// it (doorKeysCLIFixture's shortcut).
func systemFloorCLIFixture(t *testing.T) map[string][]map[string]any {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CARLOS_CONSOLE", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Chdir(t.TempDir())
	creds := filepath.Join(home, "carlos-credentials")
	t.Setenv("CARLOS_CREDENTIALS", creds)
	bodies := map[string][]map[string]any{}
	record := func(door string, r *http.Request) {
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("%s: %v", door, err)
		}
		bodies[door] = append(bodies[door], in)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/system/status", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{})
	})
	mux.HandleFunc("POST /api/cli/system/update", func(w http.ResponseWriter, r *http.Request) {
		record("update", r)
		json.NewEncoder(w).Encode(map[string]any{"job": "j1"})
	})
	mux.HandleFunc("GET /api/cli/system/jobs/j1", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"done": true})
	})
	mux.HandleFunc("POST /api/cli/system/rollback", func(w http.ResponseWriter, r *http.Request) {
		record("rollback", r)
		json.NewEncoder(w).Encode(map[string]any{"channel": "canary", "version": "v0.31.0"})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	writeTestCredential(t, creds, ts.URL)
	return bodies
}

// `carlos system update` and `carlos system rollback` send
// allow_below_fleet_forward_floor: true with
// --allow-below-fleet-forward-floor, and leave the key out without it, so a
// request without the flag is the request it was before the flag existed.
func TestSystemUpdateSendsTheFleetFloorOverride(t *testing.T) {
	bodies := systemFloorCLIFixture(t)
	captureStdout(t)
	flag := "--" + release.FleetForwardFloorOverrideFlag
	runSystemUpdate([]string{"--channel", "canary", "--version", "v0.31.0", "--yes", flag})
	runSystemUpdate([]string{"--channel", "canary", "--version", "v0.31.0", "--yes"})
	runSystemRollback([]string{"--channel", "canary", "--yes", flag})
	runSystemRollback([]string{"--channel", "canary", "--yes"})
	for _, door := range []string{"update", "rollback"} {
		got := bodies[door]
		if len(got) != 2 {
			t.Fatalf("%s: %d requests, want 2", door, len(got))
		}
		if got[0]["allow_below_fleet_forward_floor"] != true {
			t.Errorf("%s with %s sent %v", door, flag, got[0])
		}
		if _, ok := got[1]["allow_below_fleet_forward_floor"]; ok {
			t.Errorf("%s without %s sent %v", door, flag, got[1])
		}
		for _, other := range []string{"allow_below_rootfs_floor", "allow_below_regional_floor"} {
			if _, ok := got[0][other]; ok {
				t.Errorf("%s with %s alone also sent %s: %v", door, flag, other, got[0])
			}
		}
	}
}
