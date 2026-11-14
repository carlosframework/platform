// Tests for `carlos instances label`, the client of the console's label door
// (fleet record labels spec §5 and §9, internal/console/instancelabel.go).
// The verb runs as a real subprocess against an httptest console stub:
// refusals exit non-zero through log.Fatal, and every subprocess goes
// through carlosTestEnv with cmd.Dir set to scratch (AGENTS.md). The one
// in-process case is the unknown outcome's deadline, which needs the test
// to end the request's context at a channel barrier.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// labelStub is a console that answers the label door with a canned body
// and status, and keeps the path and body of the last request.
type labelStub struct {
	ts     *httptest.Server
	mu     sync.Mutex
	status int
	answer string // the JSON body
	path   string
	body   map[string]any
	calls  int
}

func newLabelStub(t *testing.T, status int, answer string) *labelStub {
	t.Helper()
	s := &labelStub{status: status, answer: answer}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/cli/apps/{account}/{app}/instances/{host}/label", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		s.path, s.body, s.calls = r.URL.Path, body, s.calls+1
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		io.WriteString(w, s.answer)
	})
	s.ts = httptest.NewServer(mux)
	t.Cleanup(s.ts.Close)
	return s
}

func (s *labelStub) last() (string, map[string]any, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.path, s.body, s.calls
}

// runLabelCLI runs `carlos instances label <args>` against console, signed
// in with a credential written to a scratch home. It returns the combined
// output and whether the process exited 0.
func runLabelCLI(t *testing.T, console string, args ...string) (string, bool) {
	t.Helper()
	bin := buildCarlos(t)
	scratch := t.TempDir()
	creds := filepath.Join(scratch, "credentials")
	writeTestCredential(t, creds, console)
	cmd := exec.Command(bin, append([]string{"instances", "label"}, args...)...)
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "HOME="+scratch)
	cmd.Dir = scratch
	out, err := cmd.CombinedOutput()
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("carlos did not run: %v", err)
		}
	}
	return string(out), err == nil
}

// labelAnswerJSON is an eligible dry-run answer for shop.example.com on
// fleet pi, with agreeing evidence for box-1, then the overrides.
func labelAnswerJSON(t *testing.T, over map[string]any) string {
	t.Helper()
	a := map[string]any{
		"host": "shop.example.com", "fleet": "pi", "label": "",
		"binding": map[string]any{"box": "box-1", "bound_at": time.Now().Add(-3 * time.Minute).UnixMilli(), "after_create": true},
		"hub_box": "box-1", "agree": true, "serving_box": "box-1", "box": "box-1",
		"eligible": true, "why_not": "", "applied": false,
	}
	for k, v := range over {
		a[k] = v
	}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const (
	labelC13 = "this is what the boxes reported, not proof of which box runs it now"
	labelC16 = "dry run. nothing changed"
	labelC17 = "tied shop.example.com to box-1. the other boxes stop carrying it once they update, usually within seconds"
	labelC38 = "the result is unknown: it may or may not be tied. to see which, run:\n  carlos instances label --account bab --app shop shop.example.com"
)

// With no --box the request is a dry run, and the answer's evidence is
// printed with what it is not (C13) and that nothing changed (C16).
func TestInstancesLabelDryRunByDefault(t *testing.T) {
	stub := newLabelStub(t, http.StatusOK, labelAnswerJSON(t, nil))
	out, ok := runLabelCLI(t, stub.ts.URL, "--app", "shop", "--account", "bab", "shop.example.com")
	if !ok {
		t.Fatalf("exited non-zero:\n%s", out)
	}
	path, body, _ := stub.last()
	if path != "/api/cli/apps/bab/shop/instances/shop.example.com/label" {
		t.Fatalf("path = %q", path)
	}
	if body["dry_run"] != true || body["box"] != "" {
		t.Fatalf("body = %v, want dry_run true and no box", body)
	}
	for _, want := range []string{
		"shop.example.com is not tied to a box of fleet pi",
		"last report from box-1 (",
		"the hub sends its requests to box-1",
		"these agree: box-1 looks like the box serving it",
		labelC13,
		"box-1 can take it\n" +
			"if the report is wrong, tying it moves the instance. it stops on the serving box and starts on box-1 from its last saved copy\n" +
			"to tie it, run:\n" +
			"  carlos instances label --account bab --app shop shop.example.com --box box-1\n" +
			labelC16 + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "the other boxes stop carrying it") {
		t.Errorf("a dry run printed C17:\n%s", out)
	}
}

// --box with --dry-run is still a dry run, naming the box.
func TestInstancesLabelBoxDryRunSendsBoth(t *testing.T) {
	stub := newLabelStub(t, http.StatusOK, labelAnswerJSON(t, nil))
	out, ok := runLabelCLI(t, stub.ts.URL, "shop.example.com", "--app", "shop", "--account", "bab", "--box", "box-1", "--dry-run")
	if !ok {
		t.Fatalf("exited non-zero:\n%s", out)
	}
	_, body, _ := stub.last()
	if body["dry_run"] != true || body["box"] != "box-1" {
		t.Fatalf("body = %v, want dry_run true and box box-1", body)
	}
	if !strings.Contains(out, labelC16) {
		t.Fatalf("output missing C16:\n%s", out)
	}
}

// An applied answer prints C17, and only C17.
func TestInstancesLabelAppliedPrintsTied(t *testing.T) {
	stub := newLabelStub(t, http.StatusOK, labelAnswerJSON(t, map[string]any{"applied": true, "label": "box-1"}))
	out, ok := runLabelCLI(t, stub.ts.URL, "--app", "shop", "--account", "bab", "--box", "box-1", "shop.example.com")
	if !ok {
		t.Fatalf("exited non-zero:\n%s", out)
	}
	_, body, _ := stub.last()
	if body["dry_run"] != false || body["box"] != "box-1" {
		t.Fatalf("body = %v, want a write to box-1", body)
	}
	if !strings.Contains(out, labelC17) {
		t.Fatalf("output missing C17:\n%s", out)
	}
	if strings.Contains(out, labelC16) || strings.Contains(out, "is not tied to a box") {
		t.Fatalf("an applied write printed dry-run lines:\n%s", out)
	}
}

// A 200 is not "applied": without applied true, C17 never prints, for a
// write or a dry run. A write the door answered eligible but not applied
// has an unknown outcome.
func TestInstancesLabelUnappliedIsNotTied(t *testing.T) {
	stub := newLabelStub(t, http.StatusOK, labelAnswerJSON(t, map[string]any{"applied": false}))
	for _, tc := range []struct {
		args  []string
		write bool
	}{
		{[]string{"--app", "shop", "--account", "bab", "--box", "box-1", "shop.example.com"}, true},
		{[]string{"--app", "shop", "--account", "bab", "shop.example.com"}, false},
		{[]string{"--app", "shop", "--account", "bab", "--box", "box-1", "--dry-run", "shop.example.com"}, false},
	} {
		out, ok := runLabelCLI(t, stub.ts.URL, tc.args...)
		if strings.Contains(out, "the other boxes stop carrying it") || strings.Contains(out, "tied shop.example.com to") {
			t.Errorf("%v printed C17 without applied:\n%s", tc.args, out)
		}
		if tc.write && (ok || !strings.Contains(out, labelC38)) {
			t.Errorf("%v: a write not applied exited 0 or missed C38:\n%s", tc.args, out)
		}
		if !tc.write && !ok {
			t.Errorf("%v: an eligible dry run exited non-zero:\n%s", tc.args, out)
		}
	}
}

// Every why_not code prints its copy and exits non-zero.
func TestInstancesLabelRefusalExitsNonZero(t *testing.T) {
	refused := func(code string, over map[string]any) map[string]any {
		m := map[string]any{"why_not": code, "eligible": false}
		for k, v := range over {
			m[k] = v
		}
		return m
	}
	early := map[string]any{"binding": nil, "hub_box": "", "agree": false, "serving_box": ""}
	withEarly := func(code string, extra map[string]any) map[string]any {
		m := refused(code, early)
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	write := []string{"--box", "box-1"}
	for _, tc := range []struct {
		name string
		over map[string]any
		args []string
		want string
	}{
		{"not_fleet", withEarly("not_fleet", map[string]any{"fleet": ""}), nil, "shop.example.com is not on a fleet"},
		{"labelled before the read", withEarly("labelled", map[string]any{"label": "box-2"}), write,
			"shop.example.com is already tied to box-2. to move it, drain that box with carlos fleets drain"},
		{"labelled by a competing write", refused("labelled_first", map[string]any{"label": "box-2"}), write,
			"another change tied shop.example.com to box-2 first. nothing more changed"},
		{"labelled_first naming the same box", refused("labelled_first", map[string]any{"label": "box-1"}), write,
			"another change tied shop.example.com to box-1 first. nothing more changed"},
		// M2 review P3-4: labelled is C20 whatever serving_box says; only
		// labelled_first is C34.
		{"labelled with evidence", refused("labelled", map[string]any{"label": "box-2"}), write,
			"shop.example.com is already tied to box-2. to move it, drain that box with carlos fleets drain"},
		{"assigned", withEarly("assigned", nil), nil, "shop.example.com runs as copies, so placement chooses its boxes"},
		{"move", withEarly("move", nil), nil, "shop.example.com has a move in progress. finish it before tying it to a box"},
		{"import", withEarly("import", nil), nil, "shop.example.com has an import in progress. finish it before tying it to a box"},
		{"coordinated", refused("coordinated", map[string]any{"coordinator_box": "box-2"}), nil,
			"shop.example.com is being handled by box-2 right now. try again in a few minutes"},
		{"not_active", refused("not_active", nil), nil, "box-1 is not an active box of fleet pi"},
		{"draining", refused("draining", nil), nil, "box-1 is draining. it cannot take an instance"},
		{"stale", refused("stale", nil), nil, "box-1 has not reported in recently"},
		{"runtime", refused("runtime", nil), nil, "box-1 cannot run this app's runtime yet"},
		{"floor: a box", refused("floor", map[string]any{"floor_box": "box-2", "floor_release": "v0.34.0", "floor": "v9.9.9"}), nil,
			"box-2 runs v0.34.0. tying instances to boxes needs v9.9.9 or later on the console and every active box of fleet pi"},
		{"floor: the console", refused("floor", map[string]any{"floor_box": "console", "floor_release": "v0.34.0", "floor": "v9.9.9"}), nil,
			"the console runs v0.34.0. tying instances to boxes needs v9.9.9 or later on the console and every active box of fleet pi"},
		// #1060: a release never reported keeps C29; a build that is not a
		// release says so (SR-6-C04), for a box or for the console.
		{"floor: unknown", refused("floor", map[string]any{"floor_box": "box-2", "floor_release": "unknown", "floor": "v9.9.9"}), nil,
			"box-2 runs unknown. tying instances to boxes needs v9.9.9 or later on the console and every active box of fleet pi"},
		{"floor: a box not on a release build", refused("floor", map[string]any{"floor_box": "box-2", "floor_release": "ac9ee36", "floor": "v9.9.9"}), nil,
			"box-2 runs ac9ee36, which is not a release version. tying instances to boxes needs release v9.9.9 or later on the console and every active box of fleet pi"},
		{"floor: the console not on a release build", refused("floor", map[string]any{"floor_box": "console", "floor_release": "ac9ee36", "floor": "v9.9.9"}), nil,
			"the console runs ac9ee36, which is not a release version. tying instances to boxes needs release v9.9.9 or later on the console and every active box of fleet pi"},
		{"not_serving", refused("not_serving", map[string]any{"box": "box-2"}), []string{"--box", "box-2"},
			"box-2 is not the box serving it now. only that box can be named for now"},
		{"disagree", refused("disagree", map[string]any{"hub_box": "box-2", "agree": false, "serving_box": "", "box": ""}), nil,
			"these disagree. wait for it to settle, or open it once, then try again in about 10 minutes"},
		{"no_evidence: no binding", refused("no_evidence", map[string]any{"binding": nil, "agree": false, "serving_box": "", "box": ""}), nil,
			"nothing shows which box serves it yet. open it once, then try again in about 10 minutes"},
		{"no_evidence: no hub row", refused("no_evidence", map[string]any{"hub_box": "", "agree": false, "serving_box": "", "box": ""}), nil,
			"nothing shows which box serves it yet. open it once, then try again in about 10 minutes"},
		{"unmovable:static", withEarly("unmovable:static", nil), nil, "shop.example.com cannot be tied to one box: every box serves a static site"},
		{"unmovable:addr", refused("unmovable:addr", nil), nil, "shop.example.com cannot be tied to one box: it is served from an address the platform does not manage"},
		{"unmovable:always_on", refused("unmovable:always_on", nil), nil, "shop.example.com cannot be tied to one box: it never sleeps and keeps a local database"},
		{"unmovable:unit", refused("unmovable:unit", nil), nil, "shop.example.com cannot be tied to one box: it runs as a system unit"},
		{"unmovable:ha", refused("unmovable:ha", nil), nil, "shop.example.com cannot be tied to one box: it is a high availability instance"},
		{"unmovable:demo", refused("unmovable:demo", nil), nil, "shop.example.com cannot be tied to one box: it is a demo"},
		{"sidecars", refused("sidecars", nil), nil, "fleet pi has sidecars, so its instances cannot be tied to boxes yet"},
		{"incomplete", refused("incomplete", nil), nil, "could not read the instance or its fleet, so it was not tied. try again"},
		{"changed", refused("changed", nil), write, "shop.example.com changed while it was being tied, so it was not tied. try again"},
		{"mark_failed", refused("mark_failed", nil), write, "could not record that box-1 holds this instance, so it was not tied. try again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := newLabelStub(t, http.StatusOK, labelAnswerJSON(t, tc.over))
			args := append([]string{"--app", "shop", "--account", "bab"}, tc.args...)
			out, ok := runLabelCLI(t, stub.ts.URL, append(args, "shop.example.com")...)
			if ok {
				t.Fatalf("exited 0 on why_not %s:\n%s", tc.name, out)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("output missing %q:\n%s", tc.want, out)
			}
			if strings.Contains(out, labelC16) || strings.Contains(out, "can take it") {
				t.Fatalf("a refusal printed the eligible lines:\n%s", out)
			}
		})
	}
}

// Asking again about an instance already tied (the re-run C38 points to)
// says so and exits 0: the state asked about holds.
func TestInstancesLabelAlreadyTiedIsNothingToDo(t *testing.T) {
	ans := labelAnswerJSON(t, map[string]any{"why_not": "labelled", "eligible": false, "label": "box-1",
		"binding": nil, "hub_box": "", "agree": false, "serving_box": ""})
	stub := newLabelStub(t, http.StatusOK, ans)
	for _, args := range [][]string{
		{"--app", "shop", "--account", "bab", "shop.example.com"},
		{"--app", "shop", "--account", "bab", "--box", "box-1", "shop.example.com"},
	} {
		out, ok := runLabelCLI(t, stub.ts.URL, args...)
		if !ok || !strings.Contains(out, "shop.example.com is already tied to box-1. nothing to do") {
			t.Errorf("%v: want C07 and exit 0, got ok=%v:\n%s", args, ok, out)
		}
	}
}

// A write whose outcome is unknown prints C38 and exits non-zero: the
// context ending while the console holds the request (the deadline), the
// connection lost after the request was sent, and the door's own 502.
func TestInstancesLabelUnknownOutcome(t *testing.T) {
	// hanging is a console that, once it has read the whole request, holds
	// it until the client goes away: arrived is the barrier.
	hanging := func(t *testing.T) (*httptest.Server, chan struct{}) {
		arrived := make(chan struct{}, 1)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			arrived <- struct{}{}
			<-r.Context().Done()
		}))
		t.Cleanup(ts.Close)
		return ts, arrived
	}

	t.Run("deadline", func(t *testing.T) {
		ts, arrived := hanging(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-arrived
			cancel() // the deadline passes while the console holds the write
		}()
		var out bytes.Buffer
		err := instancesLabel(ctx, &out, newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "shop.example.com", "box-1", false, []string{"--account", "bab"}, time.Now())
		if err == nil || err.Error() != labelC38 {
			t.Fatalf("err = %v, want C38", err)
		}
		if strings.Contains(out.String(), "tied shop.example.com to") {
			t.Fatalf("printed C17:\n%s", out.String())
		}
	})

	t.Run("dry run past the deadline is not C38", func(t *testing.T) {
		ts, arrived := hanging(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-arrived
			cancel()
		}()
		var out bytes.Buffer
		err := instancesLabel(ctx, &out, newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "shop.example.com", "", true, []string{"--account", "bab"}, time.Now())
		if err == nil || err.Error() == labelC38 {
			t.Fatalf("err = %v, want a plain error (nothing was written)", err)
		}
	})

	t.Run("connection lost after the write was sent", func(t *testing.T) {
		ts, arrived := hanging(t)
		go func() {
			<-arrived
			ts.CloseClientConnections()
		}()
		out, ok := runLabelCLI(t, ts.URL, "--app", "shop", "--account", "bab", "--box", "box-1", "shop.example.com")
		if ok || !strings.Contains(out, labelC38) {
			t.Fatalf("want C38 and a non-zero exit, got ok=%v:\n%s", ok, out)
		}
	})

	// A gateway answer is classified by the CLI, not passed through: the
	// stub's body says nothing of C38.
	for _, code := range []int{http.StatusBadGateway, http.StatusGatewayTimeout} {
		t.Run(fmt.Sprintf("a %d", code), func(t *testing.T) {
			stub := newLabelStub(t, code, `{"error":"upstream went away"}`)
			out, ok := runLabelCLI(t, stub.ts.URL, "--app", "shop", "--account", "bab", "--box", "box-1", "shop.example.com")
			if ok || !strings.Contains(out, labelC38) || strings.Contains(out, "upstream went away") {
				t.Fatalf("want C38 and a non-zero exit, got ok=%v:\n%s", ok, out)
			}
		})

		// The status line arrives, then the body is cut off: the status
		// still decides, so C38 rather than the read error.
		t.Run(fmt.Sprintf("a %d with its body cut off", code), func(t *testing.T) {
			sent := make(chan struct{}, 1)
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(code)
				io.WriteString(w, `{"error":"upstr`)
				w.(http.Flusher).Flush()
				sent <- struct{}{}
				<-r.Context().Done()
			}))
			t.Cleanup(ts.Close)
			go func() {
				<-sent
				ts.CloseClientConnections()
			}()
			out, ok := runLabelCLI(t, ts.URL, "--app", "shop", "--account", "bab", "--box", "box-1", "shop.example.com")
			if ok || !strings.Contains(out, labelC38) {
				t.Fatalf("want C38 and a non-zero exit, got ok=%v:\n%s", ok, out)
			}
		})
	}

	// M2 review P3-1: the door's 503 is a read that failed before any
	// write. The CLI prints its C37 and exits non-zero, not C38.
	t.Run("a write's 503 is the console's own text", func(t *testing.T) {
		stub := newLabelStub(t, http.StatusServiceUnavailable, `{"error":"could not read the instance or its fleet, so it was not tied. try again"}`)
		out, ok := runLabelCLI(t, stub.ts.URL, "--app", "shop", "--account", "bab", "--box", "box-1", "shop.example.com")
		if ok || strings.Contains(out, labelC38) || !strings.Contains(out, "could not read the instance or its fleet, so it was not tied. try again") {
			t.Fatalf("want C37 and a non-zero exit, got ok=%v:\n%s", ok, out)
		}
	})

	t.Run("a dry run's 502 is the console's own text", func(t *testing.T) {
		stub := newLabelStub(t, http.StatusBadGateway, `{"error":"could not read the instance or its fleet, so it was not tied. try again"}`)
		out, ok := runLabelCLI(t, stub.ts.URL, "--app", "shop", "--account", "bab", "shop.example.com")
		if ok || strings.Contains(out, labelC38) || !strings.Contains(out, "could not read the instance") {
			t.Fatalf("want the console's text and a non-zero exit, got ok=%v:\n%s", ok, out)
		}
	})
}

// The host may sit between flags, in the order C01 shows and C14 prints:
// flags after it are still read.
func TestInstancesLabelFlagsAfterTheHost(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		answer map[string]any
		dryRun bool
		want   string
	}{
		{[]string{"--app", "shop", "--account", "bab", "shop.example.com", "--box", "box-1"},
			map[string]any{"applied": true, "label": "box-1"}, false, labelC17},
		{[]string{"--app", "shop", "--account", "bab", "shop.example.com", "--box", "box-1", "--dry-run"},
			nil, true, labelC16},
		{[]string{"--app", "shop", "shop.example.com", "--dry-run", "--box", "box-1", "--account", "bab"},
			nil, true, labelC16},
	} {
		stub := newLabelStub(t, http.StatusOK, labelAnswerJSON(t, tc.answer))
		out, ok := runLabelCLI(t, stub.ts.URL, tc.args...)
		if !ok || !strings.Contains(out, tc.want) {
			t.Fatalf("%q: want %q and exit 0, got ok=%v:\n%s", tc.args, tc.want, ok, out)
		}
		path, body, _ := stub.last()
		if path != "/api/cli/apps/bab/shop/instances/shop.example.com/label" || body["box"] != "box-1" || body["dry_run"] != tc.dryRun {
			t.Fatalf("%q: request %s %v", tc.args, path, body)
		}
	}
}

// The host is trimmed and lowercased before it reaches the path (plan
// review focus), as instances retry does.
func TestInstancesLabelNormalisesTheHost(t *testing.T) {
	stub := newLabelStub(t, http.StatusOK, labelAnswerJSON(t, nil))
	for _, args := range [][]string{
		{"  Shop.Example.COM ", "--app", "shop", "--account", "bab"},
		{"--app", "shop", "--account", "bab", " SHOP.example.com  "},
	} {
		out, ok := runLabelCLI(t, stub.ts.URL, args...)
		if !ok {
			t.Fatalf("%q exited non-zero:\n%s", args, out)
		}
		if path, _, _ := stub.last(); path != "/api/cli/apps/bab/shop/instances/shop.example.com/label" {
			t.Fatalf("%q: path = %q", args, path)
		}
	}
}

// No host, or two, is C05, and nothing is sent.
func TestInstancesLabelArgErrors(t *testing.T) {
	stub := newLabelStub(t, http.StatusOK, labelAnswerJSON(t, nil))
	for _, args := range [][]string{
		{"--app", "shop", "--account", "bab"},
		{"--app", "shop", "--account", "bab", "shop.example.com", "other.example.com"},
		{"shop.example.com", "--app", "shop", "--account", "bab", "other.example.com"},
		{"   ", "--app", "shop", "--account", "bab"},
		{"--app", "shop", "shop.example.com", "--box", "box-1", "other.example.com"},
	} {
		out, ok := runLabelCLI(t, stub.ts.URL, args...)
		if ok || !strings.Contains(out, "name one instance host") {
			t.Errorf("%q: want C05 and a non-zero exit, got ok=%v:\n%s", args, ok, out)
		}
	}
	if _, _, calls := stub.last(); calls != 0 {
		t.Fatalf("the console saw %d requests, want 0", calls)
	}
}

// The command C14 hands back carries the console and account the operator
// named, so it reaches the same place; a flag left to its default stays out.
func TestInstancesLabelCommandKeepsConsoleAndAccount(t *testing.T) {
	stub := newLabelStub(t, http.StatusOK, labelAnswerJSON(t, nil))
	out, ok := runLabelCLI(t, stub.ts.URL, "--console", stub.ts.URL, "--app", "shop", "--account", "bab", "shop.example.com")
	want := "  carlos instances label --console " + stub.ts.URL + " --account bab --app shop shop.example.com --box box-1\n"
	if !ok || !strings.Contains(out, want) {
		t.Fatalf("want %q and exit 0, got ok=%v:\n%s", want, ok, out)
	}
	if got := labelCommand("shop", "shop.example.com", "", []string{"--account", labelShellWord("my team")}); got != "carlos instances label --account 'my team' --app shop shop.example.com" {
		t.Fatalf("labelCommand = %q", got)
	}
}

// A no_evidence refusal says what to do, and does not repeat the missing
// report the evidence block already names.
func TestInstancesLabelNoEvidenceSaysItOnce(t *testing.T) {
	for _, tc := range []struct {
		over map[string]any
		line string
	}{
		{map[string]any{"binding": nil}, "no box has reported running it since it was created"},
		{map[string]any{"hub_box": ""}, "the hub has no box for it yet"},
	} {
		over := map[string]any{"why_not": "no_evidence", "eligible": false, "agree": false, "serving_box": "", "box": ""}
		for k, v := range tc.over {
			over[k] = v
		}
		stub := newLabelStub(t, http.StatusOK, labelAnswerJSON(t, over))
		out, ok := runLabelCLI(t, stub.ts.URL, "--app", "shop", "--account", "bab", "shop.example.com")
		if ok || strings.Count(out, tc.line) != 1 || !strings.Contains(out, "nothing shows which box serves it yet") {
			t.Fatalf("want %q once, C47, and a non-zero exit, got ok=%v:\n%s", tc.line, ok, out)
		}
	}
}

// M2 review P2 (Astra, Fable P3-5): a string flag's value "--" is its
// value, not the end of the flags; a "--" in a flag's place is.
func TestInstancesLabelDashDashValue(t *testing.T) {
	parse := func(args ...string) (words []string, account, box string) {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		acct := fs.String("account", "", "")
		b := fs.String("box", "", "")
		fs.Bool("dry-run", false, "")
		words = interleavedArgs(fs, args)
		return words, *acct, *b
	}
	for _, tc := range []struct {
		args         []string
		words        []string
		account, box string
	}{
		{[]string{"--account", "--", "shop.example.com", "--box", "box-1"}, []string{"shop.example.com"}, "--", "box-1"},
		{[]string{"--account=--", "shop.example.com", "--box", "box-1"}, []string{"shop.example.com"}, "--", "box-1"},
		{[]string{"--account", "bab", "--", "shop.example.com", "--box"}, []string{"shop.example.com", "--box"}, "bab", ""},
		{[]string{"--dry-run", "--", "--box"}, []string{"--box"}, "", ""},
		{[]string{"shop.example.com", "--box", "box-1", "--", "x"}, []string{"shop.example.com", "x"}, "", "box-1"},
	} {
		words, account, box := parse(tc.args...)
		if !slices.Equal(words, tc.words) || account != tc.account || box != tc.box {
			t.Errorf("%q: words %q account %q box %q; want %q %q %q", tc.args, words, account, box, tc.words, tc.account, tc.box)
		}
	}

	// Through the verb: the account "--" reaches the path, the host is the
	// one word, and --box after it is still a flag.
	stub := newLabelStub(t, http.StatusOK, labelAnswerJSON(t, map[string]any{"applied": true, "label": "box-1"}))
	out, ok := runLabelCLI(t, stub.ts.URL, "--app", "shop", "--account-id", "bab", "--account", "--", "shop.example.com", "--box", "box-1")
	if !ok || !strings.Contains(out, labelC17) {
		t.Fatalf("want C17 and exit 0, got ok=%v:\n%s", ok, out)
	}
	if path, body, _ := stub.last(); path != "/api/cli/apps/bab/shop/instances/shop.example.com/label" || body["box"] != "box-1" {
		t.Fatalf("request %s %v", path, body)
	}
}
