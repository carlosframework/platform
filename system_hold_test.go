package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// TestPrintSystemStatusShowsHolds: each hold is listed under its pointer
// with who set it and when it ends, a held box's row says so, and a hold
// the box's release cannot honour is flagged on both.
func TestPrintSystemStatusShowsHolds(t *testing.T) {
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	resp := systemStatusResponse{
		Pointers: map[string]*systemPointerRow{"stable": {Version: "v0.44.0", Holds: []systemHoldRow{
			{Box: "pi/a", Fleet: "pi", Label: "a", SetBy: "ops@example.com", SetAt: at, Until: at.Add(2 * time.Hour), Reason: "copies", Release: "v0.44.0", Honoured: true},
			{Box: "pi/old", Fleet: "pi", Label: "old", SetBy: "ops@example.com", SetAt: at, Until: at.Add(time.Hour), Release: "v0.43.11"},
			{Box: "pi/gone", Fleet: "pi", Label: "gone", SetBy: "ops@example.com", SetAt: at.Add(-3 * time.Hour), Until: at.Add(-time.Hour), Expired: true},
		}}},
		Boxes: []systemBoxRow{
			{Label: "a", Fleet: "pi", Platform: "linux-arm64", Channel: "stable", Release: "v0.43.0", Target: "v0.44.0"},
			{Label: "old", Fleet: "pi", Platform: "linux-arm64", Channel: "stable", Release: "v0.43.11", Target: "v0.44.0"},
			{Label: "a", Fleet: "", Platform: "linux-arm64", Channel: "stable", Release: "v0.44.0", Target: "v0.44.0"},
		},
	}
	var b strings.Builder
	printSystemStatus(&b, resp, "")
	out := b.String()
	for _, want := range []string{"pi/a", "held until", "set by ops@example.com", "(copies)", "pi/gone", "hold expired at", "hold not honoured by this box's version"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	lines := strings.Split(out, "\n")
	var rowA, rowOld, rowPlat string
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "a ") && strings.Contains(l, "behind"):
			rowA = l
		case strings.HasPrefix(l, "old "):
			rowOld = l
		case strings.HasPrefix(l, "a ") && strings.Contains(l, "current"):
			rowPlat = l
		}
	}
	if !strings.Contains(rowA, "held") || strings.Contains(rowA, "not honoured") {
		t.Errorf("held box row = %q, want held", rowA)
	}
	if !strings.Contains(rowOld, "hold not honoured") {
		t.Errorf("old box row = %q, want the not-honoured flag", rowOld)
	}
	if strings.Contains(rowPlat, "held") {
		t.Errorf("platform box a row = %q: a hold on pi/a is not a hold on platform box a", rowPlat)
	}
}

// TestSystemHoldDoorErrorNamesAnOlderConsole: an older console answers the
// hold door with a bare 404 and the update door's holds with its strict
// decoder's refusal; both read as "this console is older".
//
// Not acceptance: canned bodies; the real doors are tested in internal/console.
func TestSystemHoldDoorErrorNamesAnOlderConsole(t *testing.T) {
	for _, c := range []struct {
		st   int
		body string
	}{
		{http.StatusNotFound, "404 page not found\n"},
		{http.StatusBadRequest, `{"error":"json: unknown field \"holds\" — this door refuses a body it does not fully understand rather than acting on the part it does"}`},
	} {
		if err := systemHoldDoorError(c.st, []byte(c.body)); err == nil || !strings.Contains(err.Error(), "older than update holds") {
			t.Errorf("%d %s: err = %v, want the older-console form", c.st, c.body, err)
		}
	}
	err := systemHoldDoorError(http.StatusConflict, []byte(`{"error":"box pi/dark is not reporting"}`))
	if err == nil || !strings.Contains(err.Error(), "pi/dark is not reporting") {
		t.Errorf("a refusal = %v, want it verbatim", err)
	}
	var h holdBoxes
	if err := h.Set("pi/a, pi/b"); err != nil || len(h) != 2 {
		t.Errorf("comma list = %v %v", h, err)
	}
	if err := h.Set("Pi/A"); err == nil {
		t.Error("a bad box name was accepted")
	}
}

// TestPrintSystemHoldsSetNamesEachBoxAndWarns renders the hold door's answer
// as the console encodes it (release.SystemHoldReport from SystemHold.Report):
// each box named, and a hold the box cannot honour never shown as plainly
// held (#1442 review P2-4, P2.2).
func TestPrintSystemHoldsSetNamesEachBoxAndWarns(t *testing.T) {
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	reports := []release.SystemHoldReport{
		release.SystemHold{Fleet: "pi", Label: "a", SetBy: "ops@example.com", SetAt: at, Until: at.Add(2 * time.Hour)}.Report(release.SystemHoldsFloor, at),
		release.SystemHold{Label: "plat", SetBy: "ops@example.com", SetAt: at, Until: at.Add(2 * time.Hour)}.Report("v0.43.11", at),
	}
	body, err := json.Marshal(map[string]any{"channel": "stable", "holds": reports})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Holds []systemHoldRow `json:"holds"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	printSystemHoldsSet(&b, "stable", out.Holds)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "held pi/a on stable until") {
		t.Fatalf("output:\n%s", b.String())
	}
	if !strings.HasPrefix(lines[1], "not honoured plat on stable until") || !strings.Contains(lines[1], "does not honour holds") {
		t.Fatalf("not-honoured line = %q", lines[1])
	}
}

// TestPrintSystemStatusShowsRootsHoldAsHeldNotFailed: root's "held"
// answer is a hold, shown as held, never as a failed apply.
func TestPrintSystemStatusShowsRootsHoldAsHeldNotFailed(t *testing.T) {
	resp := systemStatusResponse{
		Pointers: map[string]*systemPointerRow{"stable": {Version: "v0.45.0"}},
		Boxes: []systemBoxRow{{Label: "a", Fleet: "pi", Platform: "linux-arm64", Channel: "stable", Release: "v0.44.0", Target: "v0.45.0",
			System: &systemStateRow{Version: "v0.45.0", Outcome: "held", Reason: "deferred: held until 2026-11-28T14:00:00Z (set by ops@example.com)"}}},
	}
	var b strings.Builder
	printSystemStatus(&b, resp, "")
	out := b.String()
	if !strings.Contains(out, "held v0.45.0: deferred: held until") {
		t.Fatalf("status:\n%s", out)
	}
	for _, failed := range []string{"refused", "rolled-back", "rollback-failed"} {
		if strings.Contains(out, failed) {
			t.Fatalf("a hold reads as %q:\n%s", failed, out)
		}
	}
}

// `carlos system hold` and `carlos system release` send
// allow_below_hold_edit_floor: true with --allow-below-hold-edit-floor and
// leave the key out without it, so a request without the flag is the one a
// console from before the floor accepts.
func TestSystemHoldAndReleaseSendTheHoldEditFloorOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CARLOS_CONSOLE", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Chdir(t.TempDir())
	creds := filepath.Join(home, "carlos-credentials")
	t.Setenv("CARLOS_CREDENTIALS", creds)
	bodies := map[string][]map[string]any{}
	mux := http.NewServeMux()
	for door, path := range map[string]string{"hold": "/api/cli/system/hold", "release": "/api/cli/system/hold/release"} {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			var in map[string]any
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Errorf("%s: %v", door, err)
			}
			bodies[door] = append(bodies[door], in)
			json.NewEncoder(w).Encode(map[string]any{"channel": "stable", "box": "pi/a", "holds": []any{}})
		})
	}
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	writeTestCredential(t, creds, ts.URL)
	captureStdout(t)
	flag := "--" + release.SystemHoldEditFloorOverrideFlag
	for _, usage := range []string{systemHoldUsage, systemReleaseUsage} {
		if !strings.Contains(usage, flag) || !strings.Contains(usage, "before "+release.SystemMovedAtFloor) {
			t.Errorf("usage %q does not name %s and the floor %s", usage, flag, release.SystemMovedAtFloor)
		}
	}
	for _, args := range [][]string{{"--box", "pi/a", flag}, {"--box", "pi/a"}} {
		if err := runSystemHold(args); err != nil {
			t.Fatalf("hold %v: %v", args, err)
		}
		if err := runSystemRelease(args); err != nil {
			t.Fatalf("release %v: %v", args, err)
		}
	}
	for _, door := range []string{"hold", "release"} {
		got := bodies[door]
		if len(got) != 2 {
			t.Fatalf("%s: %d requests, want 2", door, len(got))
		}
		if got[0]["allow_below_hold_edit_floor"] != true {
			t.Errorf("%s with %s sent %v", door, flag, got[0])
		}
		if _, ok := got[1]["allow_below_hold_edit_floor"]; ok {
			t.Errorf("%s without %s sent %v", door, flag, got[1])
		}
	}
}
