package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// `carlos canary retire` posts the name to the member door and prints the
// channel the console retired; a refusal comes back as the command's error,
// in the console's words, and prints no success line.
func TestCanaryRetireAPIMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	path := "/api/cli/apps/" + apiTestAccount + "/shop/canary/retire"
	var posted []map[string]string
	refuse := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path || r.Method != http.MethodPost {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		var b map[string]string
		json.NewDecoder(r.Body).Decode(&b)
		posted = append(posted, b)
		if refuse {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]string{"error": "canary rc still has a host (eu.shop.example.com) following it"})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"result": "retired", "channel": "canary/rc"})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")
	out := captureStdout(t)

	if err := runCanaryRetire([]string{"--app", "shop", "--account", apiTestAccount, "--name", "rc"}); err != nil {
		t.Fatalf("retire: %v", err)
	}
	if len(posted) != 1 || posted[0]["name"] != "rc" {
		t.Fatalf("posted %v", posted)
	}
	if want := fmt.Sprintf(textCanaryRetired, "canary/rc"); !strings.Contains(out.String(), want) {
		t.Fatalf("output lacks %q:\n%s", want, out.String())
	}

	out.Reset()
	refuse = true
	err := runCanaryRetire([]string{"--app", "shop", "--account", apiTestAccount, "--name", "rc"})
	if err == nil || !strings.Contains(err.Error(), "still has a host (eu.shop.example.com)") {
		t.Fatalf("a refused retire = %v", err)
	}
	if strings.Contains(out.String(), "retired") {
		t.Fatalf("a refused retire printed success:\n%s", out.String())
	}

	posted = nil
	if err := runCanaryRetire([]string{"--app", "shop", "--account", apiTestAccount}); err == nil || !strings.Contains(err.Error(), textCanaryRetireNeedName) {
		t.Fatalf("retire with no --name = %v", err)
	}
	if len(posted) != 0 {
		t.Fatalf("retire with no --name posted %v", posted)
	}
}

// Direct bucket mode has no console to check followers, so the verb
// refuses rather than touch the bucket.
func TestCanaryRetireRefusesDirectBucketMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
	if err := runCanaryRetire([]string{"--app", "shop", "--name", "rc"}); err == nil || !strings.Contains(err.Error(), "direct bucket mode") {
		t.Fatalf("canary retire in direct bucket mode = %v", err)
	}
}

// A line of an app the console has no app for keeps its repair, with the
// mark after it; a line of an app the console has is unchanged.
func TestRepairCellMarksAppsWithNoRow(t *testing.T) {
	head := apiDigestRepair{Account: "bab", App: "old", Channel: "canary/rc", Version: "v1", NoRecord: true, NoApp: true}
	if got, want := repairCell(head), textRepairNoRecord+" (no app on this console)"; got != want {
		t.Fatalf("no-app head = %q, want %q", got, want)
	}
	rec := apiDigestRepair{Account: "bab", App: "old", Version: "v1", Record: true, NoApp: true}
	if got, want := repairCell(rec), textRepairRecordUnbound+" (no app on this console)"; got != want {
		t.Fatalf("no-app record line = %q, want %q", got, want)
	}
	live := head
	live.NoApp = false
	if got := repairCell(live); got != textRepairNoRecord {
		t.Fatalf("a head of an app with a row = %q", got)
	}
}
