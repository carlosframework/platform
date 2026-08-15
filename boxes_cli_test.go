// Tests for the `carlos boxes` verbs — the CLI door onto Task 10's managed
// box doors (internal/console/boxes.go). Same three-layer shape
// fleets_cli_test.go uses: apiSession-level wire round trips, RunBoxes-level
// full-verb tests against an httptest fake console, and one subprocess test
// for the bad-argument paths.
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ---- pure function: humanAge's format parsed back on the client side -----

func TestParseHeartbeatAge(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"", 0, false},
		{"0m", 0, true},
		{"5m", 5 * time.Minute, true},
		{"1h30m", time.Hour + 30*time.Minute, true},
		{"2d3h", 2*24*time.Hour + 3*time.Hour, true},
		{"bogus", 0, false},
	}
	for _, c := range cases {
		got, ok := parseHeartbeatAge(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("parseHeartbeatAge(%q) = (%v, %v), want (%v, %v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

// ---- apiSession-level: path + body + wire-shape round trips ---------------

func TestAPISessionBoxesCreateListRm(t *testing.T) {
	var gotCreatePath, gotCreateMethod string
	var gotCreateBody map[string]any
	var gotListPath string
	var gotRmPath string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/cli/boxes/{account}", func(w http.ResponseWriter, r *http.Request) {
		gotCreatePath, gotCreateMethod = r.URL.Path, r.Method
		json.NewDecoder(r.Body).Decode(&gotCreateBody)
		json.NewEncoder(w).Encode(map[string]any{
			"boxes": []map[string]any{
				{"fleet": "acme", "label": "b1", "provider": "aws", "region": "eu-west-1",
					"instance_type": "t3.small", "cloud_id": "i-1", "hourly_usd": 0.0208,
					"provisioned_at": "2026-08-13T10:00:00Z"},
			},
		})
	})
	mux.HandleFunc("GET /api/cli/boxes/{account}", func(w http.ResponseWriter, r *http.Request) {
		gotListPath = r.URL.Path
		json.NewEncoder(w).Encode(map[string]any{
			"boxes": []map[string]any{
				{"fleet": "acme", "label": "b1", "provider": "aws", "region": "eu-west-1",
					"instance_type": "t3.small", "cloud_id": "i-1", "hourly_usd": 0.0208,
					"provisioned_at": "2026-08-13T10:00:00Z", "heartbeat_age": "0m"},
			},
		})
	})
	mux.HandleFunc("POST /api/cli/boxes/{account}/{fleet}/{label}/rm", func(w http.ResponseWriter, r *http.Request) {
		gotRmPath = r.URL.Path
		json.NewEncoder(w).Encode(map[string]any{
			"fleet": "acme", "label": "b1", "terminated": true, "parked_until": "2026-09-12T10:00:00Z",
		})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	s := newTestSession(ts.URL)
	acct := apiAcct{Seg: "bab"}

	boxes, err := s.boxesCreate(context.Background(), acct, "acme", "eu-west-1", "t3.small", 1)
	if err != nil {
		t.Fatalf("boxesCreate: %v", err)
	}
	if gotCreatePath != "/api/cli/boxes/bab" || gotCreateMethod != http.MethodPost {
		t.Fatalf("request = %s %s, want POST /api/cli/boxes/bab", gotCreateMethod, gotCreatePath)
	}
	if gotCreateBody["fleet"] != "acme" || gotCreateBody["region"] != "eu-west-1" || gotCreateBody["instance_type"] != "t3.small" {
		t.Fatalf("body = %v", gotCreateBody)
	}
	if len(boxes) != 1 || boxes[0].Label != "b1" || boxes[0].InstanceType != "t3.small" {
		t.Fatalf("boxesCreate result = %+v", boxes)
	}

	listed, err := s.boxesList(context.Background(), acct)
	if err != nil {
		t.Fatalf("boxesList: %v", err)
	}
	if gotListPath != "/api/cli/boxes/bab" {
		t.Fatalf("list path = %s", gotListPath)
	}
	if len(listed) != 1 || listed[0].HeartbeatAge != "0m" {
		t.Fatalf("boxesList result = %+v", listed)
	}

	res, err := s.boxesRm(context.Background(), acct, "acme", "b1")
	if err != nil {
		t.Fatalf("boxesRm: %v", err)
	}
	if gotRmPath != "/api/cli/boxes/bab/acme/b1/rm" {
		t.Fatalf("rm path = %s", gotRmPath)
	}
	if !res.Terminated || res.ParkedUntil != "2026-09-12T10:00:00Z" {
		t.Fatalf("boxesRm result = %+v", res)
	}
}

// TestAPISessionBoxesDoorsSurfaceServerErrors: a non-200 surfaces the
// server's own message through every box client method.
func TestAPISessionBoxesDoorsSurfaceServerErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"error": "box quota reached"})
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)
	acct := apiAcct{Seg: "bab"}

	if _, err := s.boxesCreate(context.Background(), acct, "acme", "eu-west-1", "t3.small", 1); err == nil ||
		err.Error() != "box quota reached" {
		t.Fatalf("boxesCreate over quota = %v, want the server's sentence", err)
	}
	if _, err := s.boxesList(context.Background(), acct); err == nil {
		t.Fatal("boxesList against a non-200 must error")
	}
	if _, err := s.boxesRm(context.Background(), acct, "acme", "b1"); err == nil {
		t.Fatal("boxesRm against a non-200 must error")
	}
}

// ---- RunBoxes-level: full verb, good args, real printing ------------------

// fakeBoxesConsole answers the CLI endpoints RunBoxes reaches. listAge is
// swapped mid-test to drive the poll loop's "not yet fresh" -> "fresh" flip,
// or held permanently empty to drive the timeout path.
type fakeBoxesConsole struct {
	ts *httptest.Server

	listAge  atomic.Value // string, the heartbeat_age ls answers with
	listHits atomic.Int64 // how many times GET ls was hit (poll-count proof)

	lastRmPath atomic.Value // string
}

func newFakeBoxesConsole(t *testing.T) *fakeBoxesConsole {
	t.Helper()
	fc := &fakeBoxesConsole{}
	fc.listAge.Store("")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/cli/boxes/{account}", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Fleet        string
			Region       string
			InstanceType string
			Count        int
		}
		json.NewDecoder(r.Body).Decode(&req)
		n := req.Count
		if n <= 0 {
			n = 1
		}
		boxes := make([]map[string]any, 0, n)
		for i := 1; i <= n; i++ {
			boxes = append(boxes, map[string]any{
				"fleet": req.Fleet, "label": "b" + strconv.Itoa(i), "provider": "aws",
				"region": req.Region, "instance_type": req.InstanceType, "cloud_id": "i-" + strconv.Itoa(i),
				"hourly_usd": 0.0208, "provisioned_at": "2026-08-13T10:00:00Z",
			})
		}
		json.NewEncoder(w).Encode(map[string]any{"boxes": boxes})
	})
	mux.HandleFunc("GET /api/cli/boxes/{account}", func(w http.ResponseWriter, r *http.Request) {
		fc.listHits.Add(1)
		age, _ := fc.listAge.Load().(string)
		json.NewEncoder(w).Encode(map[string]any{
			"boxes": []map[string]any{
				{"fleet": "myfleet", "label": "b1", "provider": "aws", "region": "eu-west-1",
					"instance_type": "t3.small", "cloud_id": "i-1", "hourly_usd": 0.0208,
					"provisioned_at": "2026-08-13T10:00:00Z", "heartbeat_age": age},
			},
		})
	})
	mux.HandleFunc("POST /api/cli/boxes/{account}/{fleet}/{label}/rm", func(w http.ResponseWriter, r *http.Request) {
		fc.lastRmPath.Store(r.URL.Path)
		json.NewEncoder(w).Encode(map[string]any{
			"fleet": r.PathValue("fleet"), "label": r.PathValue("label"),
			"terminated": true, "parked_until": "2026-09-12T10:00:00Z",
		})
	})
	fc.ts = httptest.NewServer(mux)
	t.Cleanup(fc.ts.Close)
	return fc
}

// boxesCLIFixture mirrors fleetsCLIFixture: a fake console plus a
// credential pointed at it, in-process.
func boxesCLIFixture(t *testing.T) *fakeBoxesConsole {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CARLOS_CONSOLE", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Chdir(t.TempDir())
	creds := home + "/carlos-credentials"
	t.Setenv("CARLOS_CREDENTIALS", creds)
	fc := newFakeBoxesConsole(t)
	writeTestCredential(t, creds, fc.ts.URL)
	return fc
}

// shrinkBoxPoll overrides the package-level poll cadence/ceiling (boxes.go)
// to test-sized values and restores them on cleanup — same seam
// shipHTTPClientTimeout's own test (apimode_test.go) uses to avoid a real
// wait, applied here so the timeout case doesn't actually take 5 minutes.
func shrinkBoxPoll(t *testing.T, interval, timeout time.Duration) {
	t.Helper()
	oldI, oldT := boxCreatePollInterval, boxCreatePollTimeout
	boxCreatePollInterval, boxCreatePollTimeout = interval, timeout
	t.Cleanup(func() { boxCreatePollInterval, boxCreatePollTimeout = oldI, oldT })
}

// TestRunBoxesCreatePollsUntilFreshThenPrintsPlacementHint: create posts the
// right JSON, then polls ls; the fake flips heartbeat_age from "" to "0m"
// after a couple of hits (proving the poll loop actually re-checks rather
// than trusting the create response), and the success line names the box
// and the fleet placement hint.
func TestRunBoxesCreatePollsUntilFreshThenPrintsPlacementHint(t *testing.T) {
	fc := boxesCLIFixture(t)
	shrinkBoxPoll(t, 5*time.Millisecond, time.Second)
	buf := captureStdout(t)

	go func() {
		for fc.listHits.Load() < 3 {
			time.Sleep(time.Millisecond)
		}
		fc.listAge.Store("0m")
	}()

	RunBoxes([]string{"create", "-fleet", "myfleet", "-region", "eu-west-1", "-type", "t3.small",
		"-account", "bab"})

	out := buf.String()
	if !strings.Contains(out, "myfleet/b1") {
		t.Fatalf("stdout missing the box name:\n%s", out)
	}
	if !strings.Contains(out, "carlos apps place") || !strings.Contains(out, "-target fleet/myfleet") {
		t.Fatalf("stdout missing the placement hint:\n%s", out)
	}
	if fc.listHits.Load() < 3 {
		t.Fatalf("ls was hit %d times, want at least 3 (the loop must actually poll)", fc.listHits.Load())
	}
}

// TestRunBoxesCreateTimeoutPrintsReCheckGuidance: the fake ls door NEVER
// reports a fresh heartbeat, so the poll ceiling is reached. The command
// must say what it checked and point at `carlos boxes ls` to re-check —
// and must NEVER suggest an SSM session or the AWS console (CLAUDE.md: a
// carlos command never hands off to raw infra access).
func TestRunBoxesCreateTimeoutPrintsReCheckGuidance(t *testing.T) {
	boxesCLIFixture(t)
	shrinkBoxPoll(t, 2*time.Millisecond, 20*time.Millisecond)
	buf := captureStdout(t)

	RunBoxes([]string{"create", "-fleet", "myfleet", "-region", "eu-west-1", "-type", "t3.small",
		"-account", "bab"})

	out := buf.String()
	if !strings.Contains(out, "carlos boxes ls") {
		t.Fatalf("stdout missing the re-check guidance:\n%s", out)
	}
	if !strings.Contains(strings.ToLower(out), "boot") {
		t.Fatalf("stdout missing the still-booting caveat:\n%s", out)
	}
	lower := strings.ToLower(out)
	if strings.Contains(lower, "ssm") || strings.Contains(lower, "aws console") || strings.Contains(lower, "session manager") {
		t.Fatalf("stdout leaked box-local/infra guidance, never allowed here:\n%s", out)
	}
}

// TestRunBoxesListRendersColumns: ls renders fleet/label/type/region/rate/age,
// including the "-" placeholder for a box with no heartbeat yet.
func TestRunBoxesListRendersColumns(t *testing.T) {
	fc := boxesCLIFixture(t)
	fc.listAge.Store("5m")
	buf := captureStdout(t)

	RunBoxes([]string{"ls", "-account", "bab"})

	out := buf.String()
	for _, want := range []string{"FLEET", "LABEL", "TYPE", "REGION", "myfleet", "b1", "t3.small", "eu-west-1", "5m"} {
		if !strings.Contains(out, want) {
			t.Fatalf("boxes ls stdout missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "0.0208") {
		t.Fatalf("boxes ls stdout missing the hourly rate:\n%s", out)
	}
}

// TestRunBoxesRmPrintsBothFacts: rm must print BOTH the terminate-now fact
// and the bucket-parked-until fact — the CLAUDE.md rule that a command
// alone must complete the job, applied to the one destructive box verb.
func TestRunBoxesRmPrintsBothFacts(t *testing.T) {
	fc := boxesCLIFixture(t)
	buf := captureStdout(t)

	RunBoxes([]string{"rm", "-fleet", "myfleet", "-label", "b1", "-account", "bab"})

	if got := fc.lastRmPath.Load(); got != "/api/cli/boxes/bab/myfleet/b1/rm" {
		t.Fatalf("rm path = %v, want the labelled rm door", got)
	}
	out := buf.String()
	if !strings.Contains(out, "terminated") || !strings.Contains(out, "myfleet/b1") {
		t.Fatalf("stdout missing the terminate-now fact:\n%s", out)
	}
	if !strings.Contains(out, "parked") || !strings.Contains(out, "2026-09-12") {
		t.Fatalf("stdout missing the bucket-parked-until fact:\n%s", out)
	}
}

// ---- subprocess: the usage-error / bad-argument paths ---------------------

// TestBoxesCLIUsageErrors drives every boxes verb with missing/malshaped
// arguments as a real subprocess (buildCarlos) — a log.Fatal path would
// otherwise kill the in-process test binary. carlosTestEnv masks
// CARLOS_CREDENTIALS/HOME/CARLOS_CONSOLE and cmd.Dir is a scratch dir
// (CLAUDE.md's rule): every case here must fail before it ever dials out.
func TestBoxesCLIUsageErrors(t *testing.T) {
	bin := buildCarlos(t)
	scratch := t.TempDir()
	env := carlosTestEnv(t)

	run := func(args ...string) (string, error) {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		cmd.Dir = scratch
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"boxes no args", []string{"boxes"}, "usage: carlos boxes"},
		{"boxes bogus verb", []string{"boxes", "bogus"}, "usage: carlos boxes"},
		{"create no args", []string{"boxes", "create"}, "usage: carlos boxes create"},
		{"create missing region", []string{"boxes", "create", "-fleet", "acme", "-type", "t3.small"}, "usage: carlos boxes create"},
		{"create missing type", []string{"boxes", "create", "-fleet", "acme", "-region", "eu"}, "usage: carlos boxes create"},
		{"create bad fleet name", []string{"boxes", "create", "-fleet", "Bad Name", "-region", "eu", "-type", "t3.small"}, "not a usable fleet name"},
		{"create bad count", []string{"boxes", "create", "-fleet", "acme", "-region", "eu", "-type", "t3.small", "-count", "0"}, "count"},
		{"rm no args", []string{"boxes", "rm"}, "usage: carlos boxes rm"},
		{"rm missing label", []string{"boxes", "rm", "-fleet", "acme"}, "usage: carlos boxes rm"},
		{"rm bad label", []string{"boxes", "rm", "-fleet", "acme", "-label", "Bad Label"}, "not a usable box label"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := run(tc.args...)
			if err == nil {
				t.Fatalf("carlos %s exited 0, want a nonzero (usage/refusal) exit:\n%s", strings.Join(tc.args, " "), out)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("carlos %s output missing %q:\n%s", strings.Join(tc.args, " "), tc.want, out)
			}
		})
	}
}
