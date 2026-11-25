package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFleetsShowCLI(t *testing.T) {
	for _, exact := range []bool{false, true} {
		t.Run(fmt.Sprint(exact), func(t *testing.T) {
			malformed := false
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/cli/fleets/chosen/production" || (r.URL.Query().Get("exact") == "sqid") != exact {
					t.Errorf("request: %s %s", r.Method, r.URL)
				}
				if malformed {
					fmt.Fprint(w, `{"boxes":`)
					return
				}
				fmt.Fprint(w, `{"name":"production","managed":false,"boxes":[{"label":"box-1","state":"active","version":"v1.2.3","last_error":"","checks":{}}]}`)
			}))
			defer ts.Close()
			s := newTestSession(ts.URL)
			out, err := s.showFleet(context.Background(), apiAcct{Seg: "chosen", Exact: exact}, "production")
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			printFleetShow(&buf, out)
			for _, text := range []string{"production", "box-1", "active", "v1.2.3"} {
				if !strings.Contains(buf.String(), text) {
					t.Fatalf("missing %s: %s", text, buf.String())
				}
			}
			malformed = true
			if _, err = s.showFleet(context.Background(), apiAcct{Seg: "chosen", Exact: exact}, "production"); err == nil {
				t.Fatal("malformed reply accepted")
			}
		})
	}
}

func TestFleetsShowCLICommand(t *testing.T) {
	fx := fskCLIFixture(t)
	buf := captureStdout(t)
	for _, args := range [][]string{{"show", "--account", "ops", "home"}, {"show", "--account", "wrong", "--account-id", fx.account, "home"}} {
		buf.Reset()
		RunFleets(args)
		if !strings.Contains(buf.String(), "home\nno boxes") {
			t.Fatalf("show: %s", buf.String())
		}
	}
}

func TestFleetsShowCLIRefusesDirectMode(t *testing.T) {
	bin := buildCarlos(t)
	dir := t.TempDir()
	cmd := exec.Command(bin, "fleets", "show", "production")
	cmd.Dir = dir
	cmd.Env = carlosTestEnv(t, "CARLOS_DEPLOYMENT_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "no bucket-direct fallback") {
		t.Fatalf("direct show: %v %s", err, out)
	}
}

func TestManagedCLIPreviewAndRetry(t *testing.T) {
	var buf bytes.Buffer
	posts, previews := 0, 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("exact") != "sqid" {
			t.Error("lost exact account selector")
		}
		if strings.HasSuffix(r.URL.Path, "managed-plan") {
			previews++
			fmt.Fprint(w, `{"region":"eu-west-1","size":"large","instance_type":"m7g.large","boxes":2}`)
			return
		}
		posts++
		if !strings.Contains(buf.String(), "m7g.large") {
			t.Error("POST before preview printed")
		}
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		if in["request_id"] != "aaaaaaaaaaaaaaaaaaaaaa" {
			t.Error("lost request id")
		}
		if posts == 1 {
			h := w.(http.Hijacker)
			c, _, _ := h.Hijack()
			c.Close()
			return
		}
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"name":"production","managed":true,"boxes":[],"operation":{"id":"op","state":"done","outcome":"success","plan":{"region":"eu-west-1","size":"large","instance_type":"m8g.large","boxes":2}}}`)
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)
	err := s.runManagedFleet(context.Background(), apiAcct{Seg: "chosen", Exact: true}, "production", "create", "eu-west-1", "large", "aaaaaaaaaaaaaaaaaaaaaa", 2, &buf)
	if err != nil {
		t.Fatal(err)
	}
	if posts != 2 || previews != 1 || !strings.Contains(buf.String(), "m8g.large") {
		t.Fatalf("posts %d previews %d output %s", posts, previews, &buf)
	}
}
func TestManagedCLIFollow(t *testing.T) {
	var polls int
	var times []time.Time
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls++
		times = append(times, time.Now())
		state := "open"
		outcome := ""
		if polls == 2 {
			state = "done"
			outcome = "failed"
		}
		fmt.Fprintf(w, `{"name":"production","managed":true,"boxes":[{"label":"box-1","state":"ready"},{"label":"box-2","state":"failed","last_error":"failed"}],"operation":{"id":"op","state":%q,"outcome":%q}}`, state, outcome)
	}))
	defer ts.Close()
	var buf bytes.Buffer
	err := newTestSession(ts.URL).followManagedFleet(context.Background(), apiAcct{Seg: "chosen"}, "production", &buf)
	if err == nil || polls != 2 || times[1].Sub(times[0]) < 2*time.Second || !strings.Contains(buf.String(), "box-1") || !strings.Contains(buf.String(), "box-2") {
		t.Fatalf("follow %v %d %s", err, polls, &buf)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	buf.Reset()
	err = newTestSession(ts.URL).followManagedFleet(ctx, apiAcct{Seg: "chosen"}, "production", &buf)
	if !errors.Is(err, context.Canceled) || !strings.Contains(buf.String(), "carlos fleets show production") {
		t.Fatalf("cancel %v %s", err, &buf)
	}
}

func TestManagedCLISelectors(t *testing.T) {
	bin := buildCarlos(t)
	path := useTempCredentials(t)
	clearDeploymentEnv(t)
	var mu sync.Mutex
	polls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/fleets/abc/production" || r.URL.Query().Get("exact") != "sqid" || r.Header.Get("Authorization") != "Bearer cli-token" {
			t.Errorf("wrong selector or credential: %s", r.URL)
		}
		mu.Lock()
		polls++
		state := "open"
		if polls >= 2 {
			state = "done"
		}
		mu.Unlock()
		fmt.Fprintf(w, `{"name":"production","managed":true,"boxes":[],"operation":{"id":"op","state":%q,"outcome":"success"}}`, state)
	}))
	defer ts.Close()
	creds, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	creds.put(credential{Console: ts.URL, Address: "member@example.com", Token: "cli-token", ExpiresAt: time.Now().Add(time.Hour)})
	if err = creds.save(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "fleets", "show", "--console", ts.URL, "--account", "wrong", "--account-id", "abc", "production")
	cmd.Dir = t.TempDir()
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	mu.Lock()
	defer mu.Unlock()
	if polls != 2 || !strings.Contains(string(out), "done") {
		t.Fatal(polls, string(out))
	}
}

func TestManagedCLIFollowSuccessfulPreparationRetry(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"name":"production","managed":true,"boxes":[{"label":"box-1","state":"ready"}],"operation":{"id":"op","state":"done","outcome":"success","error":""}}`)
	}))
	defer ts.Close()
	var buf bytes.Buffer
	if err := newTestSession(ts.URL).followManagedFleet(context.Background(), apiAcct{Seg: "chosen"}, "production", &buf); err != nil {
		t.Fatal(err)
	}
}

// TestFleetsShowCredentialState decodes the console's show reply for a fleet
// waiting for an operator, with its operation closed, and renders the state.
// A fleet with no credential state renders exactly as before.
func TestFleetsShowCredentialState(t *testing.T) {
	// The console's wire shape, pinned on the server side by
	// TestManagedDeliveredKeySet.
	needs := `{"name":"production","managed":true,"boxes":[{"label":"box-1","state":"ready","version":"v0.34.0","last_error":"","checks":{"owner_record":{"state":"pass","reason":""},"version":{"state":"pass","reason":""}}},{"label":"box-3","state":"terminated","version":"","last_error":"delivered_key_other_than_keep_still_live","checks":{}}],"operation":{"plan":{"region":"eu-west-1","size":"large","instance_type":"m7g.large","boxes":1},"id":"3b23fa442c2eb348f8df1d60ac1b07e9","kind":"add","state":"failed","outcome":"failed","error":"delivered_key_other_than_keep_still_live","requested":1},"credential_state":"needs-operator","credential_reason":"delivered_key_other_than_keep_still_live"}`
	normal := `{"name":"production","managed":true,"boxes":[{"label":"box-1","state":"ready","version":"v0.34.0","last_error":"","checks":{"owner_record":{"state":"pass","reason":""},"version":{"state":"pass","reason":""}}},{"label":"box-3","state":"terminated","version":"","last_error":"managed_launch_rejected","checks":{}}],"operation":{"plan":{"region":"eu-west-1","size":"large","instance_type":"m7g.large","boxes":1},"id":"3b23fa442c2eb348f8df1d60ac1b07e9","kind":"add","state":"done","outcome":"failed","error":"managed_partial_failure","requested":2}}`
	render := func(reply string) string {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, reply) }))
		defer ts.Close()
		out, err := newTestSession(ts.URL).showFleet(context.Background(), apiAcct{Seg: "chosen"}, "production")
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		printFleetShow(&buf, out)
		return buf.String()
	}
	got := render(needs)
	if !strings.Contains(got, "production\n"+msgFleetNeedsOperator+"\n") || strings.Contains(got, "key-") {
		t.Fatalf("needs-operator not shown: %s", got)
	}
	if got = render(strings.Replace(needs, `"operation":{"plan":{"region":"eu-west-1","size":"large","instance_type":"m7g.large","boxes":1},"id":"3b23fa442c2eb348f8df1d60ac1b07e9","kind":"add","state":"failed","outcome":"failed","error":"delivered_key_other_than_keep_still_live","requested":1},`, "", 1)); !strings.Contains(got, msgFleetNeedsOperator) {
		t.Fatalf("needs-operator hidden without an operation: %s", got)
	}
	const want = "production\nOperation 3b23fa442c2eb348f8df1d60ac1b07e9: done failed managed_partial_failure\nPlan: 1 boxes, region eu-west-1, size large, instance type m7g.large\nBOX    STATE       VERSION  LAST ERROR\nbox-1  ready       v0.34.0  \nbox-3  terminated  unknown  managed_launch_rejected\n  box-1 owner_record: pass \n  box-1 version: pass \n"
	if got = render(normal); got != want {
		t.Fatalf("normal fleet render changed:\n%q\nwant\n%q", got, want)
	}
}

// TestFleetsShowBootAndKeyMissing: the console's boot sentence for a box
// that missed its readiness deadline is printed under the box, and a fleet
// whose current access key is gone prints its own needs-operator line.
func TestFleetsShowBootAndKeyMissing(t *testing.T) {
	reply := `{"name":"production","managed":true,"boxes":[{"label":"box-1","state":"terminating","version":"","last_error":"managed_readiness_timeout","checks":{"storage":{"state":"fail","reason":"key"}},"boot":"the box could not enrol with the console"}],"credential_state":"needs-operator","credential_reason":"fleet_access_key_missing"}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, reply) }))
	defer ts.Close()
	out, err := newTestSession(ts.URL).showFleet(context.Background(), apiAcct{Seg: "chosen"}, "production")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printFleetShow(&buf, out)
	got := buf.String()
	for _, want := range []string{"production\n" + msgFleetKeyMissing + "\n", "  box-1 storage: fail key\n  box-1 boot: the box could not enrol with the console\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, msgFleetNeedsOperator) {
		t.Fatal("the delivered-key line for a missing key")
	}
	inactive := strings.Replace(reply, "fleet_access_key_missing", "fleet_access_key_inactive", 1)
	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, inactive) }))
	defer ts2.Close()
	out, err = newTestSession(ts2.URL).showFleet(context.Background(), apiAcct{Seg: "chosen"}, "production")
	if err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	printFleetShow(&buf, out)
	if got = buf.String(); !strings.Contains(got, "production\n"+msgFleetKeyInactive+"\n") || strings.Contains(got, msgFleetNeedsOperator) {
		t.Fatalf("inactive:\n%s", got)
	}
}
