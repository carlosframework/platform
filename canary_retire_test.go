package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

// The digests listing prints what the box reports say about each app with
// no console entry: the boxes that last reported running it, the ones that
// cannot say, or that none reports it; and that reports are snapshots.
func TestChannelsDigestsPrintsNoAppEvidence(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	now := time.Now().UTC()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"accounts": []map[string]any{{"account": "bab", "on": true, "since": "2026-10-07T00:00:00Z"}},
			"repairs": []map[string]any{
				{"account": "bab", "app": "old", "channel": "canary/rc", "version": "v1", "no_record": true, "no_app": true},
				{"account": "bab", "app": "gone", "channel": "canary/x", "version": "v1", "no_record": true, "no_app": true},
			},
			"no_app": []map[string]any{
				{"account": "bab", "app": "old", "complete": true, "boxes": 3,
					"running": []map[string]any{{"box": "box-a", "channel": "canary/rc", "at": now.Add(-4 * time.Minute).Format(time.RFC3339)}},
					"silent":  []map[string]any{{"box": "box-b", "at": now.Add(-3 * time.Hour).Format(time.RFC3339)}}},
				{"account": "bab", "app": "gone", "complete": true, "boxes": 3},
				{"account": "bab", "app": "partial", "complete": false, "boxes": 2},
				{"account": "bab", "app": "quiet", "complete": true, "boxes": 1,
					"silent": []map[string]any{{"box": "box-c", "at": now.Add(-time.Hour).Format(time.RFC3339)}}},
				{"account": "bab", "app": "empty", "complete": true, "boxes": 0},
			},
		})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")
	out := captureStdout(t)
	if err := runChannelsDigests(nil); err != nil {
		t.Fatalf("digests: %v", err)
	}
	for _, want := range []string{
		textNoAppHeader,
		fmt.Sprintf(textNoAppRunning, "bab", "old", "box-a", "canary/rc", "4m"),
		fmt.Sprintf(textNoAppSilent, "bab", "old", "box-b", "3h"),
		fmt.Sprintf(textNoAppNone, "bab", "gone", 3),
		fmt.Sprintf(textNoAppIncomplete, "bab", "partial"),
		fmt.Sprintf(textNoAppSilent, "bab", "quiet", "box-c", "1h"),
		fmt.Sprintf(textNoAppNoReports, "bab", "empty"),
		textNoAppSnapshot,
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("listing lacks %q:\n%s", want, out.String())
		}
	}
	// An app a box runs, an incomplete read, a box that cannot say and no
	// reports at all never read as "no box reports running it".
	for _, app := range []string{"old", "partial", "quiet", "empty"} {
		if strings.Contains(out.String(), "  bab/"+app+": no box reports running it") {
			t.Fatalf("%s was said to run nowhere:\n%s", app, out.String())
		}
	}
}

func TestReportAge(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	for at, want := range map[string]string{
		now.Add(-20 * time.Second).Format(time.RFC3339): "<1m",
		now.Add(-4 * time.Minute).Format(time.RFC3339):  "4m",
		now.Add(-3 * time.Hour).Format(time.RFC3339):    "3h",
		now.Add(-50 * time.Hour).Format(time.RFC3339):   "2d",
		"not a time": "not a time",
	} {
		if got := reportAge(at, now); got != want {
			t.Errorf("reportAge(%q) = %q, want %q", at, got, want)
		}
	}
}
