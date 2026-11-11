//go:build linux

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ingresshealth"
)

// serveTestSocket serves h on a unix socket in a fresh short directory and
// returns its path; nil h leaves the path with nobody listening.
func serveTestSocket(t *testing.T, h http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ig")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "drain.sock")
	if h == nil {
		return path
	}
	l, err := net.Listen("unix", path)
	must(t, err)
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return path
}

func answerIngress(rep ingressReport) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/ingress/drain" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rep)
	})
}

// __ingress-drain (spec §5.2 "Never blocks a stop", §9): every way the
// call can end without a report prints exactly one line saying why; a
// report prints a summary line and the whole report as one compact JSON
// line, for the journal (§4.2 step 4). The entry returns (exits 0)
// whatever happened.
func TestIngressDrainEntryPrintsOnEveryPath(t *testing.T) {
	defer shorten(&ingressAskBound, 300*time.Millisecond)()
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	refused := ingressReport{V: 1, Result: "refused", Reason: "a region HA drain is running"}
	notArmed := ingressReport{V: 1, Result: ingressNotArmed, Reason: "CARLOS_INGRESS_TARGET_GROUPS is not set"}
	withdrawn := ingressReport{V: 1, Result: "done", Verdict: ingressWithdrawn}
	full := fullIngressReport()
	for _, tc := range []struct {
		name   string
		h      http.Handler
		report *ingressReport
		want   []string
	}{
		{"no socket", nil, nil, []string{"not answering", "nothing to drain"}},
		{"old agent (404)", http.NotFoundHandler(), nil, []string{"no ingress drain", "older release"}},
		{"error answer", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(drainError{Error: "the agent broke"})
		}), nil, []string{"no report", "the agent broke"}},
		{"timeout", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-hang:
			case <-r.Context().Done():
			}
		}), nil, []string{"no report", "deadline exceeded"}},
		{"refused", answerIngress(refused), &refused, []string{"result refused", "a region HA drain is running"}},
		{"not armed", answerIngress(notArmed), &notArmed, []string{"result not_armed", "CARLOS_INGRESS_TARGET_GROUPS is not set"}},
		{"withdrawn", answerIngress(withdrawn), &withdrawn, []string{"result done", "verdict withdrawn"}},
		{"unverified, full report", answerIngress(*full), full,
			[]string{"result done", "verdict unverified", "no other healthy target; tg-a: healthy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := serveTestSocket(t, tc.h)
			var out bytes.Buffer
			start := time.Now()
			ingressDrainEntry(nil, 1000, path, &out)
			if time.Since(start) > 5*time.Second {
				t.Fatalf("took %v", time.Since(start))
			}
			got := out.String()
			lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
			want := 1
			if tc.report != nil {
				want = 2
			}
			if !strings.HasSuffix(got, "\n") || len(lines) != want || !strings.HasPrefix(lines[0], "ingress drain: ") {
				t.Fatalf("want %d line(s), got %q", want, got)
			}
			for _, w := range tc.want {
				if !strings.Contains(lines[0], w) {
					t.Fatalf("%q lacks %q", lines[0], w)
				}
			}
			if tc.report != nil {
				assertReportLine(t, lines[1], tc.report)
			}
		})
	}
}

// Root never dials the socket (hadrain_call.go), and the entry takes no
// arguments: either one prints its line and dials nothing.
func TestIngressDrainEntryRefusesRootAndArguments(t *testing.T) {
	asked := false
	path := serveTestSocket(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	for _, tc := range []struct {
		args []string
		euid int
		want string
	}{
		{nil, 0, "not as root"},
		{[]string{"now"}, 1000, "takes no arguments"},
	} {
		var out bytes.Buffer
		ingressDrainEntry(tc.args, tc.euid, path, &out)
		if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, tc.want) {
			t.Fatalf("%v as %d: %q", tc.args, tc.euid, got)
		}
	}
	if asked {
		t.Fatal("the agent was asked")
	}
}

// The verbs' call: the drain-call child's ingress op, through the real
// child from the pinned executable (the test binary, whose init in
// hadrain_call_linux_test.go runs the body against the test's socket).
func TestDrainCallIngressThroughTheChild(t *testing.T) {
	cmd, err := drainCallExec("ingress", "", nil)
	must(t, err)
	if strings.Join(cmd.Args[1:], " ") != "__drain-call ingress -" {
		t.Fatalf("args %q", cmd.Args)
	}
	if _, err := execDrainCall(context.Background(), "ingress", "", []string{"adi"}); err == nil {
		t.Fatal("ingress with peers ran a child")
	}
	child := func(path string) (drainCallResult, error) {
		c, err := drainCallExec("ingress", "", nil)
		if err != nil {
			return drainCallResult{}, err
		}
		c.Env = []string{"HADRAIN_CALL_TEST_SOCKET=" + path}
		return runDrainCallChild(context.Background(), c)
	}

	// A W6 agent's whole drain, served as the agent serves it.
	f := newIngressFixture(t, healthyUntil(4*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	setDrainPeer(t, func(uint32) bool { return true })
	dir, err := os.MkdirTemp("", "ic")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s", "drain.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); serveHADrainSocket(ctx, path, &haDrainSocket{ingress: f.d}) }()
	t.Cleanup(func() { cancel(); <-done })
	waitSocket(t, path)
	r, err := child(path)
	if err != nil || r.err() != nil || r.Ingress == nil || r.Ingress.Result != "done" || r.Ingress.Verdict != ingressWithdrawn {
		t.Fatalf("drain through the child: %+v %v", r, err)
	}

	// An older agent (a group member's socket without the route): no_route.
	if r, err = child(serveTestSocket(t, http.NotFoundHandler())); err != nil || !r.NoRoute || r.AgentDown || r.Ingress != nil {
		t.Fatalf("old agent: %+v %v", r, err)
	}
	// No agent, or an older fixed box's agent that serves no socket.
	if r, err = child(serveTestSocket(t, nil)); err != nil || !r.AgentDown || r.NoRoute {
		t.Fatalf("no agent: %+v %v", r, err)
	}
}

func TestDrainCallArgsIngress(t *testing.T) {
	if op, txn, peers, err := drainCallArgs([]string{"ingress", "-"}); err != nil || op != "ingress" || txn != "" || peers != nil {
		t.Fatalf("ingress: %q %q %v %v", op, txn, peers, err)
	}
	for _, bad := range [][]string{{"ingress"}, {"ingress", "t1"}, {"ingress", "-", "--peers="}} {
		if _, _, _, err := drainCallArgs(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if r, err := parseDrainCall([]byte(`{"v":1,"no_route":true}`)); err != nil || !r.NoRoute {
		t.Fatalf("no_route: %+v %v", r, err)
	}
	if r, err := parseDrainCall([]byte(`{"v":1,"ingress":{"v":1,"incarnation":"i","result":"done","verdict":"withdrawn","reads":0,"held_closed":0,"finished":0,"closed":0}}`)); err != nil || r.Ingress == nil || r.Ingress.Verdict != ingressWithdrawn {
		t.Fatalf("ingress: %+v %v", r, err)
	}
}
