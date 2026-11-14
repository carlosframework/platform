package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestCreateAppHASendsTheFlag(t *testing.T) {
	var got map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		fmt.Fprint(w, `{"account":"acct","app":"shop","ha_pool":"ha","ha_status":"S"}`)
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)
	res, err := s.createAppHA(context.Background(), apiAcct{Seg: "acct"}, "shop", "", false, "", "us", "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if got["ha"] != true || got["region"] != "us" {
		t.Errorf("body = %v, want ha:true and region:us", got)
	}
	if res.HAPool != "ha" || res.HAStatus != "S" {
		t.Errorf("result = %+v, want the console's ha echo", res)
	}
	if _, err := s.createAppAnalytics(context.Background(), apiAcct{Seg: "acct"}, "shop", "", false, "", "us", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, present := got["ha"]; present {
		t.Errorf("plain create sent ha=%v; want the key absent", got["ha"])
	}
}

func TestHAMismatchErr(t *testing.T) {
	if err := haMismatchErr("shop", false, ""); err != nil {
		t.Errorf("not asked: %v", err)
	}
	if err := haMismatchErr("shop", true, "ha"); err != nil {
		t.Errorf("confirmed: %v", err)
	}
	err := haMismatchErr("shop", true, "")
	if err == nil || err.Error() != fmt.Sprintf(appsCreateHAUnconfirmed, "shop") {
		t.Errorf("err = %v, want the unconfirmed sentence naming shop", err)
	}
}

// runAppsCreateHA runs the built binary against a mock console and returns
// the recorded create body, the combined output and the exit error.
func runAppsCreateHA(t *testing.T, echo bool) (map[string]any, string, error) {
	t.Helper()
	var mu sync.Mutex
	var got map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/cli/apps/bab/new" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = map[string]any{}
		json.Unmarshal(raw, &got)
		mu.Unlock()
		out := map[string]any{"account": "bab", "app": "shop", "url": "https://shop.example.com", "region": "us"}
		if echo {
			out["ha_pool"], out["ha_status"] = "ha", "STATUS-SENTENCE"
		}
		json.NewEncoder(w).Encode(out)
	}))
	defer ts.Close()
	bin := buildCarlos(t)
	scratch := t.TempDir()
	creds := filepath.Join(scratch, "credentials")
	writeTestCredential(t, creds, ts.URL)
	cmd := exec.Command(bin, "apps", "create", "--app", "shop", "--region", "us", "--ha", "--account-id", "bab", "--console", ts.URL)
	cmd.Dir = scratch
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=", "CARLOS_CONFIG=")
	out, err := cmd.CombinedOutput()
	mu.Lock()
	defer mu.Unlock()
	return got, string(out), err
}

func TestAppsCreateHAAgainstOlderConsole(t *testing.T) {
	got, out, err := runAppsCreateHA(t, false)
	if got["ha"] != true {
		t.Errorf("request body = %v, want ha:true", got)
	}
	if err == nil {
		t.Fatalf("exit 0 against a console that did not confirm ha_pool; output: %s", out)
	}
	if want := fmt.Sprintf(appsCreateHAUnconfirmed, "shop"); !strings.Contains(out, want) {
		t.Errorf("output = %q, want it to contain %q", out, want)
	}

	// Control: a console that echoes ha_pool succeeds and prints its sentence.
	got, out, err = runAppsCreateHA(t, true)
	if err != nil || got["ha"] != true || !strings.Contains(out, "STATUS-SENTENCE") {
		t.Fatalf("control: err=%v body=%v output=%s", err, got, out)
	}
}

// TestApprovedAppsCreateHACopy pins the two CLI strings to Paul's approved
// text (G6 copy reviews wlbznpwwh6cd7eo3ginvljcveu and
// m4znh5chevof75qxxjtppkv5ja).
func TestApprovedAppsCreateHACopy(t *testing.T) {
	for _, c := range []struct{ id, got, want string }{
		{"cli.apps_create.ha_flag", flagHAAppsCreate, "turn on high availability (needs --region; only for accounts that have it)"},
		{"cli.apps_create.ha_unconfirmed", appsCreateHAUnconfirmed, "app %s was created without high availability, because this console doesn't support it yet. High availability can't be added to an existing app."},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want the approved %q", c.id, c.got, c.want)
		}
	}
	if n := strings.Count(appsCreateHAUnconfirmed, "%s"); n != 1 {
		t.Errorf("cli.apps_create.ha_unconfirmed has %d %%s, want 1", n)
	}
}
