package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeMaintenanceConsole answers the maintenance doors and show: show
// serves the next of states for box pi-2 each call (the last repeats).
type fakeMaintenanceConsole struct {
	mu     sync.Mutex
	states []string // JSON of pi-2's maintenance, or "" for none
	paths  []string
	reply  string
	code   int
}

func maintenanceCLIFixture(t *testing.T, fc *fakeMaintenanceConsole) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CARLOS_CONSOLE", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Chdir(t.TempDir())
	creds := filepath.Join(home, "carlos-credentials")
	t.Setenv("CARLOS_CREDENTIALS", creds)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/maintenance/{verb}", func(w http.ResponseWriter, r *http.Request) {
		fc.mu.Lock()
		fc.paths = append(fc.paths, r.URL.Path)
		code, reply := fc.code, fc.reply
		fc.mu.Unlock()
		if code == 0 {
			code = http.StatusOK
		}
		w.WriteHeader(code)
		fmt.Fprint(w, reply)
	})
	mux.HandleFunc("GET /api/cli/fleets/{account}/{fleet}", func(w http.ResponseWriter, r *http.Request) {
		fc.mu.Lock()
		state := fc.states[0]
		if len(fc.states) > 1 {
			fc.states = fc.states[1:]
		}
		fc.mu.Unlock()
		box := `{"label":"pi-2","state":"active","version":"v0.57.0","last_error":"","checks":{}}`
		if state != "" {
			box = `{"label":"pi-2","state":"active","version":"v0.57.0","last_error":"","checks":{},"maintenance":` + state + `}`
		}
		fmt.Fprintf(w, `{"name":%q,"managed":false,"boxes":[{"label":"pi-1","state":"active","version":"v0.57.0","last_error":"","checks":{}},%s]}`, r.PathValue("fleet"), box)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	writeTestCredential(t, creds, ts.URL)
	old := fleetMaintenanceFollowEvery
	fleetMaintenanceFollowEvery = time.Millisecond
	t.Cleanup(func() { fleetMaintenanceFollowEvery = old })
}

// TestRunFleetsMaintenanceStartFollowsUntilEmpty: start posts the start
// door, prints the approved first line, a progress line only when the
// counts change, the waiting app, then the empty and next lines.
func TestRunFleetsMaintenanceStartFollowsUntilEmpty(t *testing.T) {
	fc := &fakeMaintenanceConsole{reply: `{"already":false}`, states: []string{
		`{"state":"emptying","instances":1,"copies":2,"waiting":["classic"],"since":"2026-12-12T00:00:00Z"}`,
		`{"state":"emptying","instances":1,"copies":2,"waiting":["classic"],"since":"2026-12-12T00:00:00Z"}`,
		`{"state":"emptying","instances":0,"copies":1,"since":"2026-12-12T00:00:00Z"}`,
		`{"state":"empty","instances":0,"copies":0,"since":"2026-12-12T00:00:00Z"}`,
	}}
	maintenanceCLIFixture(t, fc)
	buf := captureStdout(t)
	if err := runFleetsMaintenanceStart([]string{"-account", "bab", "tito", "pi-2"}); err != nil {
		t.Fatal(err)
	}
	if len(fc.paths) != 1 || fc.paths[0] != "/api/cli/fleets/bab/tito/boxes/pi-2/maintenance/start" {
		t.Fatalf("paths = %v", fc.paths)
	}
	out := buf.String()
	want := strings.Join([]string{
		fmt.Sprintf(msgMaintenanceStarted, "tito", "pi-2"),
		fmt.Sprintf(msgMaintenanceProgress, "pi-2", 1, 2),
		fmt.Sprintf(msgMaintenanceWaiting, "classic"),
		fmt.Sprintf(msgMaintenanceProgress, "pi-2", 0, 1),
		fmt.Sprintf(msgMaintenanceEmpty, "tito", "pi-2"),
		fmt.Sprintf(msgMaintenanceNext, "tito", "pi-2"),
	}, "\n") + "\n"
	if !strings.HasSuffix(out, want) {
		t.Fatalf("stdout =\n%s\nwant it to end with\n%s", out, want)
	}
}

// TestRunFleetsMaintenanceStartAgainSaysAlready, and stops following when
// the box is no longer in maintenance.
func TestRunFleetsMaintenanceStartAgainSaysAlready(t *testing.T) {
	fc := &fakeMaintenanceConsole{reply: `{"already":true}`, states: []string{""}}
	maintenanceCLIFixture(t, fc)
	buf := captureStdout(t)
	if err := runFleetsMaintenanceStart([]string{"-account", "bab", "tito", "pi-2"}); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.HasSuffix(out, fmt.Sprintf(msgMaintenanceAlready, "tito", "pi-2")+"\n") {
		t.Fatalf("stdout = %q", out)
	}
}

// TestRunFleetsMaintenanceEnd prints the approved lines, the pending one
// only when the console says so, and relays a refusal.
func TestRunFleetsMaintenanceEnd(t *testing.T) {
	for _, pending := range []bool{false, true} {
		fc := &fakeMaintenanceConsole{reply: fmt.Sprintf(`{"pending":%v}`, pending), states: []string{""}}
		maintenanceCLIFixture(t, fc)
		buf := captureStdout(t)
		if err := runFleetsMaintenanceEnd([]string{"-account", "bab", "tito", "pi-2"}); err != nil {
			t.Fatal(err)
		}
		if fc.paths[0] != "/api/cli/fleets/bab/tito/boxes/pi-2/maintenance/end" {
			t.Fatalf("paths = %v", fc.paths)
		}
		want := fmt.Sprintf(msgMaintenanceEnded, "tito", "pi-2") + "\n"
		if pending {
			want += fmt.Sprintf(msgMaintenanceEndPending, "tito") + "\n"
		}
		if out := buf.String(); !strings.HasSuffix(out, want) {
			t.Fatalf("pending %v: stdout = %q, want suffix %q", pending, out, want)
		}
	}

	refusal := "pi/pi-2 is not in maintenance. there is nothing to end"
	raw, _ := json.Marshal(map[string]string{"error": refusal})
	fc := &fakeMaintenanceConsole{code: http.StatusConflict, reply: string(raw), states: []string{""}}
	maintenanceCLIFixture(t, fc)
	captureStdout(t)
	err := runFleetsMaintenanceEnd([]string{"-account", "bab", "tito", "pi-2"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 || ee.err == nil || !strings.Contains(ee.err.Error(), refusal) {
		t.Fatalf("refused end = %v; want exit 1 carrying the console's sentence", err)
	}
}

// TestMaintenanceStateCells: show's STATE cell for each state.
func TestMaintenanceStateCells(t *testing.T) {
	for _, tc := range []struct {
		in   apiFleetMaintenance
		want string
	}{
		{apiFleetMaintenance{State: "emptying", Instances: 1, Copies: 2}, "maintenance: 1 instances and 2 copies left"},
		{apiFleetMaintenance{State: "empty"}, "maintenance: empty"},
		{apiFleetMaintenance{State: "ending", Instances: 0, Copies: 3}, "maintenance: ending, 0 instances and 3 copies to put back"},
		{apiFleetMaintenance{State: "unknown"}, "maintenance"},
	} {
		if got := maintenanceState(tc.in); got != tc.want {
			t.Errorf("%+v = %q, want %q", tc.in, got, tc.want)
		}
	}
}
