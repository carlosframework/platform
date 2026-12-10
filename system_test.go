package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSystemVerbAcceptsTheComponentForm(t *testing.T) {
	cases := []struct {
		in         []string
		verb, comp string
		rest       int
	}{
		{[]string{"update", "--channel", "canary"}, "update", "router", 2},
		{[]string{"router", "update"}, "update", "router", 0},
		{[]string{"router", "status"}, "status", "router", 0},
		{[]string{"apply", "--recover"}, "apply", "router", 1},
		// The system units' floor gate: both file paths stay in rest.
		{[]string{"floor-allows-prev", "/data/.moves/floor.min-release", "/opt/carlos/carlos.prev.allowed"}, "floor-allows-prev", "router", 2},
		// antivirus is a family: its sub-verb stays in rest untouched.
		{[]string{"pdf", "status"}, "pdf", "router", 1},
		{[]string{"antivirus", "status"}, "antivirus", "router", 1},
		{[]string{"antivirus", "enable", "--console", "x"}, "antivirus", "router", 3},
		{[]string{"antivirus"}, "antivirus", "router", 0},
		{[]string{"files", "seed", "--host", "b.example"}, "files", "router", 3},
		// layout is a family too: its sub-verb and flags stay in rest.
		{[]string{"layout", "migrate", "--box", "x"}, "layout", "router", 3},
		{[]string{"layout", "revert", "--force", "--yes"}, "layout", "router", 3},
		{[]string{"layout", "status"}, "layout", "router", 1},
		// Region HA (spec 2 §5): host-env is a family; install-channel
		// takes no arguments.
		{[]string{"host-env", "write", "--deployment", "flagship", "--region", "ie"}, "host-env", "router", 5},
		{[]string{"install-channel"}, "install-channel", "router", 0},
		{[]string{"managed-boot", "--input", "/var/lib/carlos-managed-boot/boot-input.json"}, "managed-boot", "router", 2},
		// lifetimes is a family: cutover and its flag stay in rest.
		{[]string{"lifetimes", "cutover", "--no-wait"}, "lifetimes", "router", 2},
		{[]string{}, "", "router", 0},
		{[]string{"router"}, "", "router", 0},
	}
	for _, c := range cases {
		verb, rest, comp := systemVerb(c.in)
		if verb != c.verb || comp != c.comp || len(rest) != c.rest {
			t.Errorf("systemVerb(%v) = %q %v %q", c.in, verb, rest, comp)
		}
	}
	if verb, _, _ := systemVerb([]string{"console", "update"}); verb != "" {
		t.Errorf("an unknown component must not be a verb: got %q", verb)
	}
}

// TestSystemUnknownVerbMessageNamesTheVerbNotTheComponent holds the one thing
// the message must never do: report `carlos system router console` as an
// unknown verb "router". systemVerb has already eaten the component by then,
// so the message has to read what is LEFT, not what arrived.
func TestSystemUnknownVerbMessageNamesTheVerbNotTheComponent(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"console"}, `system: unknown verb "console"`},
		{[]string{"router", "console"}, `system: unknown verb "console"`},
		{[]string{"router"}, "system: no verb given"},
		{[]string{}, ""},
	}
	for _, c := range cases {
		_, rest, _ := systemVerb(c.in)
		if got := systemUnknownVerbMessage(c.in, rest); got != c.want {
			t.Errorf("carlos system %v: message = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestPrintSystemStatusSaysWhatEachBoxIsDoing(t *testing.T) {
	resp := systemStatusResponse{
		Pointers: map[string]*systemPointerRow{"canary": {Version: "v2", Spread: "5m0s"}, "stable": nil},
		Boxes: []systemBoxRow{
			{Label: "ie", Platform: "linux-arm64", Channel: "canary", Release: "v2", Target: "v2"},
			{Label: "us", Platform: "linux-arm64", Channel: "canary", Release: "v1", Target: "v2",
				System: &systemStateRow{Version: "v2", Outcome: "rolled-back", Reason: "gate: carlos-edge is failed"}},
			{Label: "au", Platform: "", Channel: "stable", Release: "v1", Target: "", Stale: true},
			// Two separate facts, so two separate boxes: "au" is stale and
			// nothing it last said can be trusted, including its blank
			// platform; "old" is answering, on a build that predates the
			// platform field. A box that is both must read as UNREACHABLE.
			{Label: "old", Platform: "", Channel: "stable", Release: "v0", Target: "v1"},
		},
	}
	var b strings.Builder
	printSystemStatus(&b, resp, "")
	out := b.String()
	for _, want := range []string{"canary  v2", "stable  (no pointer)", "ie ", "current", "us ", "rolled-back", "gate: carlos-edge is failed", "au ", "UNREACHABLE", "pre-upgrade"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output lacks %q:\n%s", want, out)
		}
	}
	var only strings.Builder
	printSystemStatus(&only, resp, "stable")
	if strings.Contains(only.String(), "ie ") {
		t.Error("--channel stable still listed a canary box")
	}
}

// TestPrintSystemStatusShowsWhatItCouldNotRead is the other half: a pointer
// this console cannot verify and a fleet it could not reach are the two
// answers an operator must never read as "fine". Neither may render as the
// thing it is not — a bad pointer as "never promoted", a short box list as
// the whole fleet.
func TestPrintSystemStatusShowsWhatItCouldNotRead(t *testing.T) {
	resp := systemStatusResponse{
		Pointers: map[string]*systemPointerRow{
			"canary": {Error: "signature does not verify"},
			"stable": {Version: "v1", Spread: "5m0s"},
		},
		Boxes:   []systemBoxRow{{Label: "ie", Platform: "linux-arm64", Channel: "stable", Release: "v1", Target: "v1"}},
		Partial: true,
	}
	var b strings.Builder
	printSystemStatus(&b, resp, "")
	out := b.String()
	for _, want := range []string{"canary  (pointer does not verify: signature does not verify)", "fleet boxes could not all be read"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "no pointer") {
		t.Errorf("an unverifiable pointer must not read as an absent one:\n%s", out)
	}

	var quiet strings.Builder
	printSystemStatus(&quiet, systemStatusResponse{Boxes: resp.Boxes}, "")
	if strings.Contains(quiet.String(), "could not all be read") {
		t.Errorf("a complete fleet warned anyway:\n%s", quiet.String())
	}
}

func TestSystemLadderWarning(t *testing.T) {
	onCanary := map[string]*systemPointerRow{"canary": {Version: "v9"}}
	never := map[string]*systemPointerRow{}
	older := map[string]*systemPointerRow{"canary": {Version: "v8"}}
	const want = "warning: v9 has not been on canary; promoting straight to stable"
	for _, c := range []struct {
		name             string
		pointers         map[string]*systemPointerRow
		channel, version string
		warn             string
	}{
		{"the version soaked on canary", onCanary, "stable", "v9", ""},
		{"canary has never been promoted", never, "stable", "v9", want},
		{"canary is on a different version", older, "stable", "v9", want},
		// Promoting TO canary is the rung below; nothing to skip.
		{"promoting to canary", never, "canary", "v9", ""},
		// No --version: the tag is "the latest public release", which only
		// the server resolves, so there is nothing to compare and a warning
		// would be a guess.
		{"the latest public release", never, "stable", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := systemLadderWarning(c.pointers, c.channel, c.version); got != c.warn {
				t.Errorf("systemLadderWarning = %q, want %q", got, c.warn)
			}
		})
	}
	// A nil map is what an unreadable status body leaves behind: it warns
	// rather than panicking.
	if got := systemLadderWarning(nil, "stable", "v9"); got != want {
		t.Errorf("nil pointers = %q, want %q", got, want)
	}
}

// Wiring and policy are two facts, and the output keeps them apart. An
// operator debugging "nothing is scanning" needs to know which half is
// missing; one "healthy" line would send half of them to the wrong place.
func TestPrintSystemAntivirusSeparatesWiringFromPolicy(t *testing.T) {
	fresh := "ClamAV 1.4.1/27500/" + time.Now().Format(time.ANSIC)

	// Not wired at all.
	var b bytes.Buffer
	printSystemAntivirus(&b, apiSystemAntivirusReply{})
	if out := b.String(); !strings.Contains(out, "no engine is wired") ||
		!strings.Contains(out, "CARLOS_CLAMD_ADDR") {
		t.Fatalf("unwired output does not name the wiring:\n%s", out)
	}

	// Wired, switched off. Names the COMMAND, not the variable — this half is
	// restartless and an operator sent to a unit file would be sent wrong.
	var b2 bytes.Buffer
	printSystemAntivirus(&b2, apiSystemAntivirusReply{
		Wired: true, EngineWired: "clamav", Signature: fresh, Enabled: false,
	})
	out2 := b2.String()
	if !strings.Contains(out2, "scanning is OFF") ||
		!strings.Contains(out2, "carlos system antivirus enable") {
		t.Fatalf("disabled output does not name the command:\n%s", out2)
	}
	if strings.Contains(out2, "CARLOS_CLAMD_ADDR") {
		t.Fatalf("a wired-but-off deployment was told to fix its wiring:\n%s", out2)
	}

	// Wired and on.
	var b3 bytes.Buffer
	printSystemAntivirus(&b3, apiSystemAntivirusReply{
		Wired: true, EngineWired: "clamav", Signature: fresh,
		Enabled: true, By: "op@example.com", At: "2026-09-02T08:00:00Z",
	})
	out3 := b3.String()
	if !strings.Contains(out3, "scanning is ON") || !strings.Contains(out3, "op@example.com") {
		t.Fatalf("enabled output:\n%s", out3)
	}
	// And it must not imply anything is being scanned yet.
	if !strings.Contains(out3, "scans nothing") {
		t.Fatalf("enabled output implies coverage it does not have:\n%s", out3)
	}
}

// An engine that is wired but not answering is its own state, distinct from
// both "no engine" and "switched off".
func TestPrintSystemAntivirusReportsUnreachableEngine(t *testing.T) {
	var b bytes.Buffer
	printSystemAntivirus(&b, apiSystemAntivirusReply{
		Wired: true, EngineError: "dial tcp scanner:3310: connection refused", Enabled: true,
	})
	out := b.String()
	if !strings.Contains(out, "not answering") {
		t.Fatalf("an unreachable engine was not reported:\n%s", out)
	}
	// The policy half still reports, because it is still true.
	if !strings.Contains(out, "scanning is ON") {
		t.Fatalf("an engine failure hid the recorded policy:\n%s", out)
	}
}

// A record the console could not read is not "off". Reporting it as off would
// be a guess, on the one command an operator runs to find out what is true.
func TestPrintSystemAntivirusReportsUnreadableRecord(t *testing.T) {
	var b bytes.Buffer
	printSystemAntivirus(&b, apiSystemAntivirusReply{
		Wired: true, EngineWired: "clamav", RecordError: "schema 99 is not 1",
	})
	out := b.String()
	if !strings.Contains(out, "could not be read") {
		t.Fatalf("an unreadable record was not reported:\n%s", out)
	}
	if strings.Contains(out, "scanning is OFF") {
		t.Fatalf("an unreadable record was reported as off:\n%s", out)
	}
}

// Stale definitions are called out here too, not only in store scan status: a
// deployment-wide view is where an operator would notice freshclam had died.
func TestPrintSystemAntivirusWarnsOnStaleSignatures(t *testing.T) {
	old := "ClamAV 1.4.1/27000/" + time.Now().Add(-90*24*time.Hour).Format(time.ANSIC)
	var b bytes.Buffer
	printSystemAntivirus(&b, apiSystemAntivirusReply{
		Wired: true, EngineWired: "clamav", Signature: old, Enabled: true,
		MaxSignatureAgeSeconds: int64((168 * time.Hour) / time.Second),
	})
	if !strings.Contains(b.String(), "days old") {
		t.Fatalf("stale definitions were not called out:\n%s", b.String())
	}
}

func TestPrintSystemLayoutStatus(t *testing.T) {
	var b strings.Builder
	printSystemLayoutStatus(&b, systemLayoutResponse{Mode: "none"})
	for _, want := range []string{"no layout intent recorded; boxes use the nested layout by default once their isolation is ready", "CARLOS_LAYOUT_DEFAULT=flat", "carlos system layout revert", "carlos status --layout"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("none lacks %q: %q", want, b.String())
		}
	}
	b.Reset()
	printSystemLayoutStatus(&b, systemLayoutResponse{Mode: "nested", Box: "kass-1", RequestedAt: "2026-10-06T10:00:00Z", Force: true})
	for _, want := range []string{"intent: nested for box kass-1", "2026-10-06T10:00:00Z, force", "carlos status --layout"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, b.String())
		}
	}
	b.Reset()
	printSystemLayoutStatus(&b, systemLayoutResponse{Mode: "flat", RequestedAt: "2026-10-06T10:00:00Z"})
	if !strings.Contains(b.String(), "intent: flat for every box (recorded 2026-10-06T10:00:00Z)") {
		t.Errorf("fleet: %q", b.String())
	}
}

func TestSystemFilesSeedCommandEntryRefusesBeforeEffects(t *testing.T) {
	bin := buildCarlos(t)
	for _, flags := range []string{"", "1"} {
		cmd := exec.Command(bin, "system", "files", "seed", "--host", "seed.example")
		cmd.Dir = t.TempDir()
		cmd.Env = carlosTestEnv(t, "CARLOS_HOST_CLAIM="+flags, "CARLOS_HOST_CLAIM_ORIGINS="+flags, "CARLOS_MOVES_PHASE1=", "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR="+t.TempDir(), "AWS_EC2_METADATA_DISABLED=true")
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "Files seed failed:") {
			t.Fatalf("dispatch: %v %s", err, out)
		}
	}
}

// Issue #316: status says when bootstrap/carlos is not stable's build, and is
// quiet when it is, when there is nothing to compare, and under --channel
// canary.
func TestPrintSystemStatusSaysWhenBootstrapLags(t *testing.T) {
	stable := map[string]*systemPointerRow{"stable": {Version: "v0.28.0"}}
	behind := "bootstrap/carlos is not stable's build (v0.28.0), so a new box would boot a different one. Copy bootstrap/router/v0.28.0/carlos-linux-arm64 over it."
	for _, tc := range []struct {
		name, channel, want string
		row                 *systemBootstrapRow
	}{
		{"behind", "", behind, &systemBootstrapRow{Version: "v0.28.0", Key: "bootstrap/router/v0.28.0/carlos-linux-arm64", State: "behind"}},
		{"behind, stable only", "stable", behind, &systemBootstrapRow{Version: "v0.28.0", Key: "bootstrap/router/v0.28.0/carlos-linux-arm64", State: "behind"}},
		{"unreadable", "", "bootstrap/carlos could not be read, so this can't say what a new box would boot: access denied",
			&systemBootstrapRow{Version: "v0.28.0", State: "unreadable", Error: "access denied"}},
		{"current", "", "", &systemBootstrapRow{Version: "v0.28.0", State: "current"}},
		{"nothing to compare", "", "", nil},
		{"canary only", "canary", "", &systemBootstrapRow{Version: "v0.28.0", State: "behind"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b strings.Builder
			printSystemStatus(&b, systemStatusResponse{Pointers: stable, Bootstrap: tc.row}, tc.channel)
			out := b.String()
			if tc.want == "" {
				if strings.Contains(out, "bootstrap/carlos") {
					t.Fatalf("output mentions bootstrap/carlos:\n%s", out)
				}
				return
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("output lacks %q:\n%s", tc.want, out)
			}
		})
	}
}

// Without --version the CLI resolves the feed's latest.txt itself, so the
// prompt names the tag the operator is about to confirm (hunt H6-M3); the
// request still leaves the version out for the console to resolve and
// judge. A feed that cannot be reached is a refusal that points at
// --version, never a blind promote.
func TestSystemUpdateTargetNamesTheResolvedLatest(t *testing.T) {
	typed, err := systemUpdateTarget("v0.30.1", func() (string, error) { t.Fatal("a typed version must not resolve"); return "", nil })
	if err != nil || typed != (systemTarget{tag: "v0.30.1", what: "v0.30.1", typed: true}) {
		t.Fatalf("typed = %+v, %v", typed, err)
	}
	resolved, err := systemUpdateTarget("", func() (string, error) { return "v0.30.1", nil })
	if err != nil || resolved != (systemTarget{tag: "v0.30.1", what: "v0.30.1 (the latest public release)"}) {
		t.Fatalf("resolved = %+v, %v", resolved, err)
	}
	_, err = systemUpdateTarget("", func() (string, error) { return "", errors.New("dial tcp: no route") })
	if err == nil || !strings.Contains(err.Error(), "--version") || !strings.Contains(err.Error(), "no route") {
		t.Fatalf("unreachable feed = %v, want a refusal that names --version and the cause", err)
	}
}

// Region HA P1a Task 2: carlos system join is gone with joining mode.
func TestSystemJoinVerbGone(t *testing.T) {
	if v, _, _ := systemVerb([]string{"join"}); v != "" {
		t.Fatalf("join still a verb: %q", v)
	}
}

func TestPrintSystemPDF(t *testing.T) {
	for _, tc := range []struct {
		name string
		st   systemPDFStatus
		want string
	}{
		{"unconfigured", systemPDFStatus{}, "engine: not configured\nlast 24 hours: 0 rendered, 0 refused, 0 failed\n"},
		{"healthy", systemPDFStatus{Configured: true, Addr: "http://pdf:3000", Healthy: true, Version: "8.21.1", Rendered24h: 12, Refused24h: 3, Failed24h: 4}, "engine: configured at http://pdf:3000\nhealth: ok (Gotenberg 8.21.1)\nlast 24 hours: 12 rendered, 3 refused, 4 failed\n"},
		{"unhealthy", systemPDFStatus{Configured: true, Addr: "http://pdf:3000", Error: "connection refused", Rendered24h: 7}, "engine: configured at http://pdf:3000\nhealth: not answering (connection refused)\nlast 24 hours: 7 rendered, 0 refused, 0 failed\n"},
		{"version controls", systemPDFStatus{Configured: true, Addr: "http://pdf:3000", Healthy: true, Version: "8.\x0021.\x1b1\r\n\t\x7f\u0085"}, "engine: configured at http://pdf:3000\nhealth: ok (Gotenberg 8.21.1)\nlast 24 hours: 0 rendered, 0 refused, 0 failed\n"},
		{"limits", systemPDFStatus{Configured: true, Addr: "http://pdf:3000", Healthy: true, Version: "8.39.0", Limits: systemPDFLimits{AppInflight: 4, AccountInflight: 8, PerMinute: 60, Burst: 20, TotalInflight: 16}, Running: 3, Rendered24h: 5}, "engine: configured at http://pdf:3000\nhealth: ok (Gotenberg 8.39.0)\nlimits: 4 running per app, 8 per account, 16 across the deployment; 60 a minute per account, burst 20\nrunning now: 3\nlast 24 hours: 5 rendered, 0 refused, 0 failed\n"},
		{"limits no account cap", systemPDFStatus{Configured: true, Addr: "http://pdf:3000", Healthy: true, Version: "8.39.0", Limits: systemPDFLimits{AppInflight: 6, PerMinute: 120, Burst: 40, TotalInflight: 24}}, "engine: configured at http://pdf:3000\nhealth: ok (Gotenberg 8.39.0)\nlimits: 6 running per app, no account cap, 24 across the deployment; 120 a minute per account, burst 40\nrunning now: 0\nlast 24 hours: 0 rendered, 0 refused, 0 failed\n"},
		{"error controls", systemPDFStatus{Configured: true, Addr: "http://pdf:3000", Error: "conn\x1bection\r\n refused\t\x7f\u009b — réessayer"}, "engine: configured at http://pdf:3000\nhealth: not answering (connection refused — réessayer)\nlast 24 hours: 0 rendered, 0 refused, 0 failed\n"},
		// #1870: the refused breakdown. A reason this CLI does not know
		// prints as sent; "" is a row from before #1870; caller-chosen
		// text loses its control characters.
		{"refused breakdown", systemPDFStatus{Refused24h: 3201,
			RefusedByReason: []systemPDFReasonCount{{"unknown_route", 3189}, {"rate", 9}, {"novel", 2}, {"", 1}},
			RefusedByApp: []systemPDFRefusedSource{
				{"bae", "titogo", "pdf-titogo", "unknown_route", "health", 3189},
				{"bae", "titogo", "pdf-titogo", "rate", "forms/chromium/convert/html", 9},
				{"bap", "pull\x1bup", "pdf", "novel", "he\tal\nth", 2},
				{"bae", "titogo", "", "", "", 1},
			}},
			"engine: not configured\nlast 24 hours: 0 rendered, 3201 refused, 0 failed\n" +
				"refused by reason:\n" +
				"  not a PDF route      3189\n" +
				"  over the rate limit  9\n" +
				"  novel                2\n" +
				"  reason not recorded  1\n" +
				"refused by app and credential, most first:\n" +
				"  bae/titogo  pdf-titogo  not a PDF route      health                       3189\n" +
				"  bae/titogo  pdf-titogo  over the rate limit  forms/chromium/convert/html  9\n" +
				"  bap/pullup  pdf         novel                health                       2\n" +
				"  bae/titogo              reason not recorded                               1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			printSystemPDF(&out, tc.st)
			if out.String() != tc.want {
				t.Fatalf("output = %q, want %q", out.String(), tc.want)
			}
		})
	}
}

func TestSystemPDFClient(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr bool
	}{
		{"ok", http.StatusOK, `{"configured":true,"addr":"http://pdf:3000","healthy":true,"version":"8.21.1","error":"","rendered_24h":12,"refused_24h":3,"failed_24h":4,"limits":{"app_inflight":4,"account_inflight":8,"per_minute":60,"burst":20,"total_inflight":16},"running":2,"refused_by_reason_24h":[{"reason":"rate","count":3}],"refused_by_app_24h":[{"account":"bae","app":"titogo","credential":"pdf","reason":"rate","route":"forms/chromium/convert/html","count":3}]}`, false},
		{"forbidden", http.StatusForbidden, `{"error":"operator required"}`, true},
		{"malformed", http.StatusOK, `{`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/cli/system/pdf" || r.Header.Get("Authorization") != "Bearer cli-token" {
					t.Errorf("request = %s %s, auth = %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer ts.Close()
			st, err := newTestSession(ts.URL).systemPDFStatus(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("status = %+v, error = %v", st, err)
			}
			if want := (systemPDFStatus{Configured: true, Addr: "http://pdf:3000", Healthy: true, Version: "8.21.1", Rendered24h: 12, Refused24h: 3, Failed24h: 4, Limits: systemPDFLimits{AppInflight: 4, AccountInflight: 8, PerMinute: 60, Burst: 20, TotalInflight: 16}, Running: 2,
				RefusedByReason: []systemPDFReasonCount{{"rate", 3}},
				RefusedByApp:    []systemPDFRefusedSource{{"bae", "titogo", "pdf", "rate", "forms/chromium/convert/html", 3}}}); !tc.wantErr && !reflect.DeepEqual(st, want) {
				t.Fatalf("decoded status = %+v", st)
			}
		})
	}
}

func TestSystemPDFThroughTheBinary(t *testing.T) {
	bin := buildCarlos(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/cli/system/pdf" || r.Header.Get("Authorization") != "Bearer tok-operator" {
			t.Errorf("request = %s %s, auth = %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, systemPDFBinaryBody)
	}))
	defer ts.Close()
	credPath := filepath.Join(t.TempDir(), "credentials")
	if err := os.WriteFile(credPath, []byte(`{"version":1,"credentials":[{"console":"`+ts.URL+`","address":"paul@keymail.dev","token":"tok-operator"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "system", "pdf", "status", "--console", ts.URL)
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+credPath)
	cmd.Dir = t.TempDir()
	out, err := cmd.Output()
	want := "engine: configured at http://pdf:3000\nhealth: ok (Gotenberg 8.21.1)\nlimits: 4 running per app, 8 per account, 16 across the deployment; 60 a minute per account, burst 20\nrunning now: 2\nlast 24 hours: 12 rendered, 3 refused, 4 failed\n" +
		"refused by reason:\n  not a PDF route  3\nrefused by app and credential, most first:\n  bae/titogo  pdf-titogo  not a PDF route  health  3\n"
	if err != nil || string(out) != want {
		t.Fatalf("command = %v, output = %q; want %q", err, out, want)
	}
	// --json prints the console's answer as it came (#1870).
	cmd = exec.Command(bin, "system", "pdf", "status", "--console", ts.URL, "--json")
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+credPath)
	cmd.Dir = t.TempDir()
	out, err = cmd.Output()
	if err != nil || string(out) != systemPDFBinaryBody+"\n" {
		t.Fatalf("--json = %v, output = %q", err, out)
	}
}

const systemPDFBinaryBody = `{"configured":true,"addr":"http://pdf:3000","healthy":true,"version":"8.21.1","error":"","rendered_24h":12,"refused_24h":3,"failed_24h":4,"limits":{"app_inflight":4,"account_inflight":8,"per_minute":60,"burst":20,"total_inflight":16},"running":2,"refused_by_reason_24h":[{"reason":"unknown_route","count":3}],"refused_by_app_24h":[{"account":"bae","app":"titogo","credential":"pdf-titogo","reason":"unknown_route","route":"health","count":3}]}`

func TestSystemGroupMaintenanceVerb(t *testing.T) {
	for _, leaf := range []string{"status", "permit", "revoke"} {
		verb, rest, _ := systemVerb([]string{"group-maintenance", leaf})
		if verb != "group-maintenance" || len(rest) != 1 || rest[0] != leaf {
			t.Fatalf("dispatch: %q %v", verb, rest)
		}
	}
}

// TestSystemUpdateJobRefusesNoJob: the console's 200 answer to a promote
// must name a job. An unreadable answer or one with no id is refused with
// where to follow the promote instead; before, both came out as "" and the
// CLI polled /api/cli/system/jobs/ for 15 minutes.
func TestSystemUpdateJobRefusesNoJob(t *testing.T) {
	for _, body := range []string{`{}`, `{"job":""}`, `not json`, ``} {
		job, err := systemUpdateJob([]byte(body), "canary")
		if err == nil {
			t.Fatalf("answer %q gave job %q, want a refusal", body, job)
		}
		if !strings.Contains(err.Error(), "carlos system status --channel canary") {
			t.Fatalf("answer %q: %v, want it to say where to follow the promote", body, err)
		}
	}
	if job, err := systemUpdateJob([]byte(`{"job":"j1"}`), "canary"); err != nil || job != "j1" {
		t.Fatalf("job = %q, %v; want j1", job, err)
	}
}

// TestWatchSystemJobStopsOnNoJobOrUnreadableReport: watchSystemJob never polls
// an empty id, and a progress report it cannot read ends the watch at once
// instead of polling an answer that will never say done for 15 minutes.
func TestWatchSystemJobStopsOnNoJobOrUnreadableReport(t *testing.T) {
	var emptyPolls, jobPolls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/cli/system/jobs/":
			emptyPolls.Add(1)
			w.Write([]byte(`{}`))
		case "/api/cli/system/jobs/j1":
			jobPolls.Add(1)
			w.Write([]byte(`<html>not a job</html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	sess := &apiSession{c: newConsoleClient(ts.URL, "tok"), console: ts.URL}

	watch := func(id string) error {
		done := make(chan error, 1)
		go func() { done <- sess.watchSystemJob(context.Background(), id, io.Discard) }()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatalf("watchSystemJob(%q) still polling after 5s", id)
			return nil
		}
	}
	if err := watch(""); err == nil {
		t.Fatal("watched a job with no id")
	}
	if n := emptyPolls.Load(); n != 0 {
		t.Fatalf("polled /api/cli/system/jobs/ %d times for an empty id", n)
	}
	err := watch("j1")
	if err == nil || !strings.Contains(err.Error(), "could not read") {
		t.Fatalf("unreadable report: %v, want a could-not-read error", err)
	}
	if n := jobPolls.Load(); n != 1 {
		t.Fatalf("polled j1 %d times, want 1", n)
	}
}

// TestSystemRollbackReportsAnUnreadableAnswer: a rollback the console has
// done is reported as done even when its answer names no version, and the
// line says where to read the version rather than ending in a blank arrow.
func TestSystemRollbackReportsAnUnreadableAnswer(t *testing.T) {
	for _, body := range []string{`{}`, `not json`} {
		var out bytes.Buffer
		printSystemRolledBack(&out, "canary", []byte(body))
		if !strings.Contains(out.String(), "rolled back canary;") || !strings.Contains(out.String(), "carlos system status --channel canary") {
			t.Fatalf("answer %q printed %q", body, out.String())
		}
	}
	var out bytes.Buffer
	printSystemRolledBack(&out, "canary", []byte(`{"version":"v0.31.0"}`))
	if !strings.Contains(out.String(), "canary → v0.31.0") {
		t.Fatalf("printed %q", out.String())
	}
}
