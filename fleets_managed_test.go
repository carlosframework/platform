package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"regexp"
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
			fmt.Fprint(w, `{"region":"eu-west-1","size":"large","instance_type":"m7g.large","boxes":2,"places":{"size":"large","paid":3,"used":1}}`)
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
	if !strings.Contains(buf.String(), fmt.Sprintf(msgFleetPlaces, 3, "large boxes", 1)) {
		t.Errorf("the preview doesn't show what is paid for: %s", &buf)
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

// TestFleetShowPartialCLI: the body the console's real show handler answers
// for a two-of-three partial failure (pinned from that handler by
// internal/console's TestManagedPartialSummary) decodes into the CLI's
// wire types with no field lost, and follow prints the summary on the
// operation line and box-3's note, keeps the code in LAST ERROR, and still
// exits with a failure.
func TestFleetShowPartialCLI(t *testing.T) {
	body, err := os.ReadFile("internal/console/testdata/managed-show-partial.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var decoded apiFleetShowReply
	if err = json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	again, _ := json.Marshal(decoded)
	var sent, kept any
	if json.Unmarshal(body, &sent) != nil || json.Unmarshal(again, &kept) != nil || !reflect.DeepEqual(sent, kept) {
		t.Fatalf("the CLI types drop a field the console sends:\nsent %s\nkept %s", body, again)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(body) }))
	defer ts.Close()
	var buf bytes.Buffer
	err = newTestSession(ts.URL).followManagedFleet(context.Background(), apiAcct{Seg: "chosen"}, "shop", &buf)
	if err == nil {
		t.Fatal("a partial failure exited successfully")
	}
	got := buf.String()
	for _, want := range []string{
		"Operation op-golden: done failed 2 of 3 boxes are ready. failed: box-3. add the missing boxes with carlos fleets boxes add --boxes 1 shop\n",
		"  box-3: AWS has no capacity for this size in eu-west-1 right now. try again later or choose another size\n",
		"managed_launch_rejected",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "managed_partial_failure") || strings.Contains(got, "  box-1:") || strings.Contains(got, "  box-2:") {
		t.Fatalf("raw code or a note for a ready box:\n%s", got)
	}
}

// TestFleetsBoxesRemoveCLI: boxes remove posts an empty body to the
// labelled remove door and prints one approved sentence per outcome; it
// does not follow. Wrong arguments print C59, and the help texts hold
// C02, C04, C56 and C58 verbatim.
func TestFleetsBoxesRemoveCLI(t *testing.T) {
	fc := fleetsCLIFixture(t)
	var mu sync.Mutex
	var paths, bodies []string
	outcome := "started"
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/remove", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		paths, bodies = append(paths, r.URL.Path), append(bodies, strings.TrimSpace(string(body)))
		o := outcome
		mu.Unlock()
		if o == "refused" {
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error":"cannot remove production/box-3. no other box can take the instances of shop yet. nothing changed"}`)
			return
		}
		fmt.Fprintf(w, `{"outcome":%q}`, o)
	})
	mux.HandleFunc("GET /api/cli/fleets/{account}/{fleet}", func(w http.ResponseWriter, r *http.Request) {
		t.Error("boxes remove followed the fleet")
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	writeTestCredential(t, os.Getenv("CARLOS_CREDENTIALS"), ts.URL)
	_ = fc
	buf := captureStdout(t)
	for o, want := range map[string]string{
		"started":          "removing production/box-3. its instances move to the fleet's other boxes first. follow it with carlos fleets show production\n",
		"already_removing": "production/box-3 is already being removed. follow it with carlos fleets show production\n",
		"already_removed":  "production/box-3 is already removed\n",
	} {
		mu.Lock()
		outcome = o
		mu.Unlock()
		buf.Reset()
		if err := runFleetsManagedRemove([]string{"--account", "bab", "production", "box-3"}); err != nil {
			t.Fatal(o, err)
		}
		if !strings.HasSuffix(buf.String(), want) {
			t.Fatalf("%s: %q", o, buf.String())
		}
	}
	mu.Lock()
	if len(paths) != 3 || paths[0] != "/api/cli/fleets/bab/production/boxes/box-3/remove" || bodies[0] != "{}" {
		t.Fatalf("requests: %v %v", paths, bodies)
	}
	outcome = "refused"
	mu.Unlock()
	err := runFleetsManagedRemove([]string{"--account", "bab", "production", "box-3"})
	if err == nil || err.Error() != "fleets boxes remove: cannot remove production/box-3. no other box can take the instances of shop yet. nothing changed" {
		t.Fatalf("refusal: %v", err)
	}
	const c59 = "usage: carlos fleets boxes remove [--account <sqid|name>] [--account-id <sqid>] [--console <origin>] <fleet> <label>"
	for _, args := range [][]string{{"production"}, {}, {"production", "box-3", "extra"}} {
		if err := runFleetsManagedRemove(args); err == nil || err.Error() != c59 {
			t.Fatalf("%v: %v", args, err)
		}
	}
	// A malformed --account-id is an error, never an exit, and nothing is
	// posted (F6: the verb returns its errors).
	mu.Lock()
	posted := len(paths)
	mu.Unlock()
	for _, id := range []string{"ops", "not-a-sqid"} {
		err := runFleetsManagedRemove([]string{"--account-id", id, "production", "box-3"})
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 1 || !strings.HasPrefix(err.Error(), "--account-id ") {
			t.Fatalf("--account-id %s: %v", id, err)
		}
	}
	if _, err := checkAccountIDE("ops"); err == nil || !strings.Contains(err.Error(), `"ops" is a name — use --account ops, or --account-id bab`) {
		t.Fatalf("message changed: %v", err)
	}
	mu.Lock()
	if len(paths) != posted {
		t.Fatal("a malformed --account-id posted")
	}
	mu.Unlock()
	if err := runFleetsManagedRemove([]string{"Bad Name", "box-3"}); err == nil || !strings.HasPrefix(err.Error(), "fleets boxes remove: ") || !strings.Contains(err.Error(), "not a usable fleet name") {
		t.Fatalf("bad name: %v", err)
	}
	if !strings.Contains(fleetsUsage, `  boxes remove [--account <sqid|name>] <fleet> <label>
                  move the box's instances to the fleet's other boxes, wait up
                  to 15 minutes for them to stop, then terminate its machine
                  and detach it. the fleet's bucket is kept.
`) {
		t.Fatal("fleetsUsage lacks C02")
	}
	if fleetsBoxesUsage != "usage: carlos fleets boxes add --boxes <count> <fleet>\n       carlos fleets boxes remove <fleet> <label>" {
		t.Fatal("C04", fleetsBoxesUsage)
	}
	bin := buildCarlos(t)
	cmd := exec.Command(bin, "fleets", "boxes", "remove", "-h")
	cmd.Dir = t.TempDir()
	cmd.Env = carlosTestEnv(t)
	out, err := cmd.CombinedOutput()
	for _, want := range []string{c59, "console to remove the box through (default: the only logged-in one)",
		"account (sqid or name) the fleet belongs to (default: your only account, or the configured/chosen one)",
		"account sqid, matched as a sqid only. supersedes --account"} {
		if err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("-h lacks %q: %v\n%s", want, err, out)
		}
	}
	cmd = exec.Command(bin, "fleets", "boxes", "remove", "production")
	cmd.Dir = t.TempDir()
	cmd.Env = carlosTestEnv(t)
	if out, err = cmd.CombinedOutput(); err == nil || logLine(out) != c59 {
		t.Fatalf("wrong arguments: %v %q", err, out)
	}
	cmd = exec.Command(bin, "fleets", "boxes")
	cmd.Dir = t.TempDir()
	cmd.Env = carlosTestEnv(t)
	if out, err = cmd.CombinedOutput(); err == nil || logLine(out) != fleetsBoxesUsage {
		t.Fatalf("boxes bare: %v %q", err, out)
	}
}

// logLine is out without the log package's date and time prefix.
func logLine(out []byte) string {
	return strings.TrimSpace(regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d `).ReplaceAllString(string(out), ""))
}

// TestFleetShowFollowsRemoval: the console's real show bodies for a
// removal's phases (recorded from its handler by internal/console's
// TestFleetShowRemoving) served in order: show follows a closed, successful
// create while box-3 is removed, prints each phase's note and returns nil
// once box-3 is done; a stopped removal prints its note and returns nil;
// interrupted mid-removal it says the removal continues.
func TestFleetShowFollowsRemoval(t *testing.T) {
	raw, err := os.ReadFile("internal/console/testdata/managed-show-removal.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var phases map[string]json.RawMessage
	if err = json.Unmarshal(raw, &phases); err != nil {
		t.Fatal(err)
	}
	for phase, body := range phases {
		var decoded apiFleetShowReply
		if err = json.Unmarshal(body, &decoded); err != nil {
			t.Fatal(err)
		}
		again, _ := json.Marshal(decoded)
		var sent, kept any
		if json.Unmarshal(body, &sent) != nil || json.Unmarshal(again, &kept) != nil || !reflect.DeepEqual(sent, kept) {
			t.Fatalf("%s: the CLI types drop a field the console sends:\nsent %s\nkept %s", phase, body, again)
		}
	}
	serve := func(seq ...string) (*httptest.Server, *int) {
		var mu sync.Mutex
		n := 0
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			i := min(n, len(seq)-1)
			n++
			over := n > len(seq)+2
			mu.Unlock()
			if over { // a follow that should have ended: fail, not hang
				http.Error(w, "followed too long", http.StatusGone)
				return
			}
			w.Write(phases[seq[i]])
		}))
		t.Cleanup(ts.Close)
		return ts, &n
	}
	ts, polls := serve("moving", "terminating", "done")
	var buf bytes.Buffer
	if err = newTestSession(ts.URL).followManagedFleet(context.Background(), apiAcct{Seg: "chosen"}, "production", &buf); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if *polls != 3 {
		t.Fatalf("polls %d", *polls)
	}
	order := []string{
		"box-3  removing",
		"  box-3: moving its instances to the fleet's other boxes\n",
		"  box-3: terminating its machine\n",
		"box-3  terminated",
		"  box-3: removed. its machine is terminated and the box is detached\n",
	}
	at := 0
	for _, want := range order {
		i := strings.Index(got[at:], want)
		if i < 0 {
			t.Fatalf("missing %q (in order) in:\n%s", want, got)
		}
		at += i + len(want)
	}
	if !strings.Contains(got, "Operation op-golden: done success") {
		t.Fatalf("operation line:\n%s", got)
	}

	ts, _ = serve("moving", "stopped_instances_running")
	buf.Reset()
	if err = newTestSession(ts.URL).followManagedFleet(context.Background(), apiAcct{Seg: "chosen"}, "production", &buf); err != nil {
		t.Fatal("a stopped removal failed the command", err)
	}
	if !strings.Contains(buf.String(), "  box-3: removal stopped. instances still ran on it after 15 minutes, so its machine was not terminated. the box takes no new instances. try again with carlos fleets boxes remove production box-3\n") {
		t.Fatalf("stopped:\n%s", &buf)
	}

	// A cleanup in its hourly phase is confirming: show prints it once and
	// returns, as it does for a settled fleet.
	ts, polls = serve("hourly", "hourly")
	buf.Reset()
	if err = newTestSession(ts.URL).followManagedFleet(context.Background(), apiAcct{Seg: "chosen"}, "production", &buf); err != nil || *polls != 1 {
		t.Fatalf("hourly: %v after %d polls", err, *polls)
	}
	if !strings.Contains(buf.String(), "box-3  removing") || !strings.Contains(buf.String(), "  box-3: terminating its machine\n") {
		t.Fatalf("hourly:\n%s", &buf)
	}

	// A box removed before it was ready shows no internal reason.
	var early apiFleetShowReply
	if err = json.Unmarshal(phases["before_ready"], &early); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	printFleetShow(&buf, early)
	if strings.Contains(buf.String(), "managed_removed") || !strings.Contains(buf.String(), "box-1  removing") {
		t.Fatalf("before ready:\n%s", &buf)
	}

	ts, _ = serve("moving")
	ctx, cancel := context.WithCancel(context.Background())
	var w cancelAfterWrite
	w.cancel = cancel
	err = newTestSession(ts.URL).followManagedFleet(ctx, apiAcct{Seg: "chosen"}, "production", &w)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got := w.String(); !strings.HasSuffix(got, "following stopped. the removal continues. run carlos fleets show production to follow it again\n") || strings.Contains(got, "the operation continues") {
		t.Fatalf("interrupted:\n%s", got)
	}
}

// TestManagedCreateFollowsOnlyItsOperation: fleets create and boxes add
// return when their own operation closes, even while another box of the
// fleet is being removed (show alone follows removals).
func TestManagedCreateFollowsOnlyItsOperation(t *testing.T) {
	raw, err := os.ReadFile("internal/console/testdata/managed-show-removal.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var phases map[string]json.RawMessage
	if err = json.Unmarshal(raw, &phases); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	gets := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/managed-plan"):
			fmt.Fprint(w, `{"region":"eu-west-1","size":"large","instance_type":"m7g.large","boxes":1}`)
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"name":"production","managed":true,"boxes":[],"operation":{"id":"op-golden","state":"open","plan":{"region":"eu-west-1","size":"large","instance_type":"m7g.large","boxes":1}}}`)
		default:
			mu.Lock()
			gets++
			n := gets
			mu.Unlock()
			if n > 3 {
				t.Error("followed past its own operation")
				http.Error(w, "stop", http.StatusGone)
				return
			}
			w.Write(phases["moving"]) // op done, box-3's removal active
		}
	}))
	defer ts.Close()
	var buf bytes.Buffer
	if err = newTestSession(ts.URL).runManagedFleet(context.Background(), apiAcct{Seg: "chosen"}, "production", "add", "", "", "aaaaaaaaaaaaaaaaaaaaaa", 1, &buf); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gets != 1 {
		t.Fatalf("add polled %d times after its operation closed", gets)
	}
}

// cancelAfterWrite cancels its context after the first write: an
// interrupt while the first poll's output is being printed.
type cancelAfterWrite struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (c *cancelAfterWrite) Write(p []byte) (int, error) {
	n, err := c.Buffer.Write(p)
	c.cancel()
	return n, err
}

// TestFleetsRemoveCLI: fleets remove posts an empty body to the fleet
// remove door and prints C31, or C32 when no box is being removed; it does
// not follow. Wrong arguments print C60, a bad name C61, and the help
// texts hold C01, C03, C57 and C58 verbatim.
func TestFleetsRemoveCLI(t *testing.T) {
	fleetsCLIFixture(t)
	var mu sync.Mutex
	var paths, bodies []string
	reply := `{"started":3}`
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/cli/fleets/{account}/{fleet}/remove", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		paths, bodies = append(paths, r.URL.Path), append(bodies, strings.TrimSpace(string(body)))
		out := reply
		mu.Unlock()
		if strings.HasPrefix(out, "409 ") {
			w.WriteHeader(http.StatusConflict)
			out = strings.TrimPrefix(out, "409 ")
		}
		fmt.Fprint(w, out)
	})
	mux.HandleFunc("GET /api/cli/fleets/{account}/{fleet}", func(w http.ResponseWriter, r *http.Request) {
		t.Error("fleets remove followed the fleet")
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	writeTestCredential(t, os.Getenv("CARLOS_CREDENTIALS"), ts.URL)
	buf := captureStdout(t)
	for body, want := range map[string]string{
		`{"started":3}`: "removing every box of production. the fleet and its bucket are kept. add a box later with carlos fleets boxes add --boxes 1 production\n",
		`{"started":0}`: "fleet production has no boxes to remove\n",
	} {
		mu.Lock()
		reply = body
		mu.Unlock()
		buf.Reset()
		if err := runFleetsRemove([]string{"--account", "bab", "production"}); err != nil {
			t.Fatal(body, err)
		}
		if !strings.HasSuffix(buf.String(), want) {
			t.Fatalf("%s: %q", body, buf.String())
		}
	}
	mu.Lock()
	if len(paths) != 2 || paths[0] != "/api/cli/fleets/bab/production/remove" || bodies[0] != "{}" {
		t.Fatalf("requests: %v %v", paths, bodies)
	}
	reply = `409 {"error":"cannot remove fleet production while apps are placed on it: shop. move them with carlos apps place, then try again. nothing changed"}`
	mu.Unlock()
	err := runFleetsRemove([]string{"--account", "bab", "production"})
	if err == nil || err.Error() != "fleets remove: cannot remove fleet production while apps are placed on it: shop. move them with carlos apps place, then try again. nothing changed" {
		t.Fatalf("refusal: %v", err)
	}
	for _, body := range []string{`{}`, `{"started":-1}`, `not json`} {
		mu.Lock()
		reply = body
		mu.Unlock()
		if err := runFleetsRemove([]string{"--account", "bab", "production"}); err == nil || err.Error() != "fleets remove: could not start the removal. try again" {
			t.Fatalf("unreadable %s: %v", body, err)
		}
	}
	const c60 = "usage: carlos fleets remove [--account <sqid|name>] [--account-id <sqid>] [--console <origin>] <fleet>"
	for _, args := range [][]string{{}, {"production", "box-3"}} {
		if err := runFleetsRemove(args); err == nil || err.Error() != c60 {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if err := runFleetsRemove([]string{"Bad Name"}); err == nil || !strings.HasPrefix(err.Error(), "fleets remove: ") || !strings.Contains(err.Error(), "not a usable fleet name") {
		t.Fatalf("bad name: %v", err)
	}
	if !strings.HasPrefix(fleetsUsage, "usage: carlos fleets <create|boxes|remove|add-box|rotate-token|tag-box|drain|detach-box|secrets-key|show|ls> [flags]\n") {
		t.Fatal("fleetsUsage lacks C01")
	}
	if !strings.Contains(fleetsUsage, `                  and detach it. the fleet's bucket is kept.

  remove [--account <sqid|name>] <fleet>
                  remove every box of a managed fleet. refused while any app
                  is placed on it. the fleet and its bucket are kept, so
                  carlos fleets boxes add brings it back.
`) {
		t.Fatal("fleetsUsage lacks C03 after C02")
	}
	bin := buildCarlos(t)
	cmd := exec.Command(bin, "fleets", "remove", "-h")
	cmd.Dir = t.TempDir()
	cmd.Env = carlosTestEnv(t)
	out, err := cmd.CombinedOutput()
	for _, want := range []string{c60, "console to remove the fleet through (default: the only logged-in one)",
		"account (sqid or name) the fleet belongs to (default: your only account, or the configured/chosen one)",
		"account sqid, matched as a sqid only. supersedes --account"} {
		if err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("-h lacks %q: %v\n%s", want, err, out)
		}
	}
	cmd = exec.Command(bin, "fleets", "remove")
	cmd.Dir = t.TempDir()
	cmd.Env = carlosTestEnv(t)
	if out, err = cmd.CombinedOutput(); err == nil || logLine(out) != c60 {
		t.Fatalf("wrong arguments: %v %q", err, out)
	}
}

// TestFleetShowNoBoxesCLI: a managed fleet with no live box prints the
// console's note (C33) in place of the bare "no boxes", and after the
// table of its removed boxes.
func TestFleetShowNoBoxesCLI(t *testing.T) {
	const c33 = "no boxes. add one with carlos fleets boxes add --boxes 1 production"
	var buf bytes.Buffer
	printFleetShow(&buf, apiFleetShowReply{Name: "production", Managed: true, Note: c33})
	if buf.String() != "production\n"+c33+"\n" {
		t.Fatalf("empty fleet:\n%s", &buf)
	}
	buf.Reset()
	printFleetShow(&buf, apiFleetShowReply{Name: "production", Managed: true, Note: c33,
		Boxes: []apiFleetShowBox{{Label: "box-1", State: "terminated", Note: "removed. its machine is terminated and the box is detached"}}})
	if got := buf.String(); !strings.HasSuffix(got, "  box-1: removed. its machine is terminated and the box is detached\n"+c33+"\n") {
		t.Fatalf("removed fleet:\n%s", got)
	}
}
