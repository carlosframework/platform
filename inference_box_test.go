package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inferencebox"
)

// fakeControl is a stand-in gateway on a unix socket: it answers every
// request with status and body, and records what it was sent.
type fakeControl struct {
	status int
	body   string

	mu    sync.Mutex
	paths []string
	sent  []string
}

func (f *fakeControl) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.paths = append(f.paths, r.Method+" "+r.URL.Path)
	f.sent = append(f.sent, string(b))
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(f.status)
	io.WriteString(w, f.body)
}

// shortSocketDir is a 0700 directory short enough for a socket path.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// serveFake runs f on a unix socket until the test ends and returns a
// dialer for it.
func serveFake(t *testing.T, f *fakeControl) func(context.Context) (net.Conn, error) {
	t.Helper()
	sock := filepath.Join(shortSocketDir(t), "c.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http.Server{Handler: f, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() { srv.Serve(ln); close(done) }()
	t.Cleanup(func() { srv.Close(); <-done })
	return func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "unix", sock) }
}

// runConfirm runs the leaf as root and returns stdout and its error.
func runConfirm(t *testing.T, dial func(context.Context) (net.Conn, error), args ...string) (string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := inferenceRestoreConfirm(context.Background(), args, &out, &errOut, 0, dial)
	return out.String(), err
}

// ids is n distinct credit ids starting at from.
func ids(from, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%032x", from+i)
	}
	return out
}

// noteExampleEvidence is the evidence behind the copy note's example
// printout, field for field.
func noteExampleEvidence() *inferencebox.Evidence {
	at := func(h, m, s int) time.Time { return time.Date(2026, 11, 30, h, m, s, 0, time.UTC) }
	k, p, z := ids(0, 12), ids(100, 4), ids(200, 40)
	return &inferencebox.Evidence{
		Reason: inferencebox.ReasonRestored,
		Restored: store.RestoreFacts{
			LastSettlementAt: at(14, 2, 11),
			Balances: map[string]store.Balance{
				"k3x9a": {Currency: "eur", Available: 41_250_000},
				"p7q2m": {Currency: "usd", Available: 0},
				"zz81c": {Currency: "eur", Available: 1_200_500_000},
			},
			CreditsApplied: map[string][]string{"k3x9a": k, "p7q2m": p[:3], "zz81c": z},
			SeenRevision:   412,
		},
		Refused:     map[string][]string{"k3x9a": ids(900, 1)},
		Fingerprint: "3f9a0c1d2e4b5a69",
		Object: &inferencebox.ObjectFacts{
			Revision: 412, SignedAt: at(14, 0, 0), ExpiresAt: at(15, 0, 0), GatewayBox: "box-old",
			Credits: map[string][]string{"k3x9a": k, "p7q2m": p, "zz81c": z},
		},
		BoxLabel: "box-a1",
		Heartbeats: map[string]inferencebox.HeartbeatRead{
			"box-old": {Body: &authority.Heartbeat{
				V: 1, Box: "box-old", AuthorityRevision: 412, WrittenAt: at(14, 3, 5),
				Balances: map[string]authority.HeartbeatBalance{
					"k3x9a": {Currency: "eur", Available: 41_250_000},
					"p7q2m": {Currency: "usd", Available: 0},
					"zz81c": {Currency: "eur", Available: 1_180_500_000},
				},
				CreditsApplied: map[string][]string{"k3x9a": k, "p7q2m": p[:3], "zz81c": z},
			}},
			"box-a1": {Missing: true},
		},
		CapturedAt: at(14, 5, 40),
	}
}

// notePrintout is the copy note's approved printout block.
func notePrintout(t *testing.T) string {
	t.Helper()
	f, err := os.Open("docs/superpowers/notes/inference-box-copy.md")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var b strings.Builder
	state := 0 // 0 before the section, 1 in it, 2 in the block
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case state == 0 && line == "## The printout, as approved (Task 2)":
			state = 1
		case state == 1 && line == "```text":
			state = 2
		case state == 2 && line == "```":
			return b.String()
		case state == 2:
			b.WriteString(line + "\n")
		}
	}
	t.Fatal("no printout block in the copy note")
	return ""
}

func TestRestoreConfirmPrints(t *testing.T) {
	ev, err := json.Marshal(map[string]any{"pending": true, "evidence": noteExampleEvidence()})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeControl{status: http.StatusOK, body: string(ev)}
	out, err := runConfirm(t, serveFake(t, f))
	if err != nil {
		t.Fatalf("restore confirm: %v", err)
	}
	if want := notePrintout(t); out != want {
		t.Fatalf("printout differs from the approved layout\n got:\n%s\nwant:\n%s", out, want)
	}
	for _, l := range strings.Split(out, "\n") {
		if len(l) > 80 {
			t.Errorf("line over 80 columns: %q", l)
		}
	}
	if len(f.paths) != 1 || f.paths[0] != "GET /restore" {
		t.Fatalf("requests %v, want one GET /restore", f.paths)
	}

	// Nothing pending: the approved line, exit 0.
	f = &fakeControl{status: http.StatusOK, body: `{"pending":false}`}
	out, err = runConfirm(t, serveFake(t, f))
	if err != nil || out != "nothing to confirm: the database on this box is already confirmed\n" {
		t.Fatalf("not pending: %q, %v", out, err)
	}

	// Pending with no facts captured: the gateway answers 503 with the
	// approved reason.changed line, printed inside flush.confirm_error's.
	f = &fakeControl{status: http.StatusServiceUnavailable,
		body: `{"state":"unknown","error":"the file changed, or the gateway restarted before a confirm"}`}
	out, err = runConfirm(t, serveFake(t, f))
	const want = "cannot read whether the database is confirmed: the file changed, or the gateway restarted before a confirm"
	if err == nil || err.Error() != want || out != "" {
		t.Fatalf("no evidence: %q, %v; want %q", out, err, want)
	}
}

func TestRestoreConfirmAccept(t *testing.T) {
	f := &fakeControl{status: http.StatusOK, body: `{"confirmed":true}`}
	out, err := runConfirm(t, serveFake(t, f), "-accept", "3f9a0c1d2e4b5a69")
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if out != "confirmed: the gateway starts serving this database, and the replicator ships it within 10 s\n" {
		t.Fatalf("accept printed %q", out)
	}
	if len(f.sent) != 1 || f.paths[0] != "POST /restore/confirm" || f.sent[0] != `{"fingerprint":"3f9a0c1d2e4b5a69"}` {
		t.Fatalf("sent %v %v", f.paths, f.sent)
	}

	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"not pending", `{"pending":false,"error":"not_pending"}`, http.StatusConflict,
			"nothing to confirm: the database on this box is already confirmed"},
		{"mismatch", `{"pending":true,"error":"fingerprint_mismatch"}`, http.StatusConflict,
			"that fingerprint does not match this database; run carlos inference restore confirm and check the facts again"},
		{"not confirmed", `{"confirmed":false,"error":"disk full"}`, http.StatusServiceUnavailable,
			"not confirmed: disk full; the database does not show as confirmed yet; run carlos inference restore confirm again to see its state"},
		{"unknown", `{"state":"unknown","error":"locked"}`, http.StatusServiceUnavailable,
			"confirm sent, but the result is unknown: locked; run carlos inference restore confirm to check the state"},
		{"forbidden", `{"error":"forbidden"}`, http.StatusForbidden,
			"the gateway refused this user; only root can confirm a restore"},
		{"unreadable answer", `{"confirmed":`, http.StatusOK,
			"confirm sent, but the result is unknown: "},
		{"escape in the error", `{"confirmed":false,"error":"a\u001b[2Jb\nc"}`, http.StatusServiceUnavailable,
			"not confirmed: a?[2Jb c; the database does not show as confirmed yet; run carlos inference restore confirm again to see its state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeControl{status: tc.status, body: tc.body}
			out, err := runConfirm(t, serveFake(t, f), "-accept", "3f9a0c1d2e4b5a69")
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) || out != "" {
				t.Fatalf("got %q, %v; want no output and an error starting %q", out, err, tc.want)
			}
			if !strings.HasSuffix(tc.want, ": ") && err.Error() != tc.want {
				t.Fatalf("error %q, want exactly %q", err, tc.want)
			}
		})
	}
}

func TestRestoreConfirmRecoveryFailed(t *testing.T) {
	f := &fakeControl{status: http.StatusOK, body: `{"confirmed":true,"recovery_error":"settle hold: vendor timeout"}`}
	out, err := runConfirm(t, serveFake(t, f), "-accept", "3f9a0c1d2e4b5a69")
	want := "confirmed, but recovery failed: settle hold: vendor timeout; the gateway retries every 30 s and " +
		"the replicator ships the database meanwhile; see journalctl -u carlos-inference.service"
	if err == nil || err.Error() != want || out != "" {
		t.Fatalf("got %q, %v; want the recovery-failed line as the error (exit 1)", out, err)
	}
	var ee *exitError
	if errors.As(err, &ee) {
		t.Fatalf("recovery failed exits %d; want the error printed and exit 1", ee.code)
	}
}

func TestRestoreConfirmGatewayDown(t *testing.T) {
	const want = "the gateway is not running on this box; start carlos-inference.service, then run this again"
	dir := shortSocketDir(t)
	absent := filepath.Join(dir, "absent.sock")
	// A socket file nobody listens on: bound, then its listener closed.
	stale := filepath.Join(dir, "stale.sock")
	ln, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	for name, path := range map[string]string{"absent": absent, "refused": stale} {
		dial := func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "unix", path) }
		for _, args := range [][]string{nil, {"-accept", "3f9a0c1d2e4b5a69"}} {
			out, err := runConfirm(t, dial, args...)
			if err == nil || err.Error() != want || out != "" {
				t.Fatalf("%s %v: %q, %v; want %q", name, args, out, err, want)
			}
		}
	}
}

func TestRestoreConfirmRefusesNonRoot(t *testing.T) {
	dialed := false
	dial := func(context.Context) (net.Conn, error) { dialed = true; return nil, errors.New("dialed") }
	for _, args := range [][]string{nil, {"-accept", "3f9a0c1d2e4b5a69"}} {
		var out, errOut bytes.Buffer
		err := inferenceRestoreConfirm(context.Background(), args, &out, &errOut, 1000, dial)
		if err == nil || err.Error() != "run this as root: only root can confirm a restore" {
			t.Fatalf("%v as uid 1000: %v", args, err)
		}
	}
	if dialed {
		t.Fatal("dialed the socket before refusing a non-root user")
	}
}

func TestRestoreConfirmUsage(t *testing.T) {
	dial := func(context.Context) (net.Conn, error) { return nil, errors.New("dialed") }
	var out, errOut bytes.Buffer
	if err := inferenceRestoreConfirm(context.Background(), []string{"-h"}, &out, &errOut, 0, dial); err != nil {
		t.Fatalf("-h: %v", err)
	}
	help := errOut.String()
	if !strings.Contains(help, inferencebox.UsageRestore) || !strings.Contains(help, inferencebox.FlagAccept) {
		t.Fatalf("-h printed %q", help)
	}
	for _, args := range [][]string{{"extra"}, {"-bogus"}} {
		errOut.Reset()
		err := inferenceRestoreConfirm(context.Background(), args, &out, &errOut, 0, dial)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 || !strings.Contains(errOut.String(), inferencebox.UsageRestore) {
			t.Fatalf("%v: %v, stderr %q; want exit 2 and the usage", args, err, errOut.String())
		}
	}
}

// TestInferenceNodeAudiences: the inference node is plan 3's, audience
// customer, so plan 4's verbs sit under it (R4): plan 3's three leaves are
// box-local, plan 4's member verbs customer and its operator verbs
// operator, and nothing else runs under it.
func TestInferenceNodeAudiences(t *testing.T) {
	var node *clireg.Node
	for _, c := range commandRoot().Children {
		if c.Name == "inference" {
			node = c
		}
	}
	if node == nil {
		t.Fatal("no inference node")
	}
	if node.Audience != clireg.Customer {
		t.Errorf("inference is %q, want customer", node.Audience)
	}
	got := map[string]clireg.Audience{}
	for _, e := range clireg.Runnable(commandRoot()) {
		if strings.HasPrefix(e.ID, "inference ") {
			got[e.ID] = e.Node.Audience
		}
	}
	want := map[string]clireg.Audience{
		"inference serve":           clireg.BoxLocal,
		"inference replicate":       clireg.BoxLocal,
		"inference restore confirm": clireg.BoxLocal,
		"inference fake-vendor":     clireg.BoxLocal, // dev only
		// Plan 4's console verbs.
		"inference enable":            clireg.Customer,
		"inference disable":           clireg.Customer,
		"inference status":            clireg.Customer,
		"inference models":            clireg.Customer,
		"inference credit":            clireg.Operator,
		"inference credit wait":       clireg.Operator,
		"inference alias set":         clireg.Operator,
		"inference price set":         clireg.Operator,
		"inference authority recover": clireg.Operator,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("inference leaves %v, want %v", got, want)
	}
}
