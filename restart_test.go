package main

// The CLI half of `carlos restart` (issue #113): the wire shape it sends, the
// answers it can get, and the one refusal it has to explain rather than
// repeat.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

// TestAPISessionRestartWireShape pins what handleAPIRestart requires: a bearer
// POST to the app's /restart path, with the account segment carried verbatim
// (the console resolves names against the caller's own memberships — this
// client must never resolve one locally).
func TestAPISessionRestartWireShape(t *testing.T) {
	var gotPath, gotMethod, gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod, gotAuth = r.URL.RequestURI(), r.Method, r.Header.Get("Authorization")
		json.NewEncoder(w).Encode(map[string]any{"requested": true, "account": "bab", "app": "keymail"})
	}))
	defer ts.Close()

	res, err := newTestSession(ts.URL).restart(context.Background(), apiAcct{Seg: "keymail-team"}, "keymail")
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %s, want POST", gotMethod)
	}
	if gotPath != "/api/cli/apps/keymail-team/keymail/restart" {
		t.Fatalf("path = %s", gotPath)
	}
	if gotAuth != "Bearer cli-token" {
		t.Fatalf("auth = %q", gotAuth)
	}
	// The CANONICAL names come back from the console, not from what was typed.
	if res.Account != "bab" || res.App != "keymail" {
		t.Fatalf("result = %+v, want the console's canonical bab/keymail", res)
	}
}

// TestAPISessionRestartAccountIDIsExact: -account-id travels as ?exact=sqid,
// the console-side switch that matches the segment as a sqid ONLY — the
// reference an ambiguity error tells you to reach for must not itself be
// ambiguous.
func TestAPISessionRestartAccountIDIsExact(t *testing.T) {
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		json.NewEncoder(w).Encode(map[string]any{"requested": true, "account": "bab", "app": "keymail"})
	}))
	defer ts.Close()

	if _, err := newTestSession(ts.URL).restart(context.Background(), apiAcct{Seg: "bab", Exact: true}, "keymail"); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if !strings.HasSuffix(gotPath, "?exact=sqid") {
		t.Fatalf("path = %s, want the exact=sqid switch", gotPath)
	}
}

// TestAPISessionRestart404NamesBothCauses is the old-console case. net/http's
// mux answers an unregistered route with the SAME byte-identical "404 page not
// found" apiAccountApp gives a non-member, so there is nothing in the response
// to tell them apart — and a message that claimed either one alone would send
// somebody to fix the wrong thing.
func TestAPISessionRestart404NamesBothCauses(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r) // a console that predates this door, or a stranger's probe
	}))
	defer ts.Close()

	_, err := newTestSession(ts.URL).restart(context.Background(), apiAcct{Seg: "bab"}, "keymail")
	if err == nil {
		t.Fatal("a 404 must error")
	}
	if !strings.Contains(err.Error(), "-account") {
		t.Fatalf("error %q drops the membership explanation", err)
	}
	if !strings.Contains(err.Error(), "predates") || !strings.Contains(err.Error(), "redeploy the console") {
		t.Fatalf("error %q does not name the old-console cause and its fix", err)
	}
}

// TestAPISessionRestartServerErrorSurfacesVerbatim: a door that answered with
// a real diagnosis (a 429 budget, a 503 with no bucket, a 502 that wrote
// nothing) must reach the terminal in the console's own words — that text
// already says whether a retry is safe.
func TestAPISessionRestartServerErrorSurfacesVerbatim(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		json.NewEncoder(w).Encode(map[string]string{"error": "too many requests — wait a minute and try again"})
	}))
	defer ts.Close()

	_, err := newTestSession(ts.URL).restart(context.Background(), apiAcct{Seg: "bab"}, "keymail")
	if err == nil || !strings.Contains(err.Error(), "wait a minute") {
		t.Fatalf("restart 429 = %v, want the console's own text", err)
	}
}

// TestRestartVerbRefusals drives the real binary for the two ways the verb
// stops before it ever dials anything: no -app, and direct bucket mode. Both
// run through carlosTestEnv with a scratch cmd.Dir — the repo rule — so a
// logged-in laptop's real credential and console can never be what this test
// exercises.
func TestRestartVerbRefusals(t *testing.T) {
	bin := buildCarlos(t)
	scratch := t.TempDir()
	run := func(env []string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = carlosTestEnv(t, env...)
		cmd.Dir = scratch
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// -app is resolvable since the project-defaults spec (2026-08-13), so a
	// bare `carlos restart` with nothing configured stops on the REAL
	// blocker — no session — not on a usage line for a flag that is no
	// longer required.
	out, err := run(nil, "restart")
	if err == nil {
		t.Fatalf("restart with no --app exited 0:\n%s", out)
	}
	if !strings.Contains(out, "no deployment target configured") {
		t.Fatalf("bare restart = %q, want the no-target refusal", out)
	}

	// Direct bucket mode: refused in restart's OWN words, naming the login
	// that fixes it — never another verb's advice.
	out, err = run([]string{"CARLOS_DEPLOYMENT_DIR=" + t.TempDir()}, "restart", "-app", "keymail")
	if err == nil {
		t.Fatalf("restart in direct bucket mode exited 0:\n%s", out)
	}
	if !strings.Contains(out, "carlos restart works through a console") ||
		!strings.Contains(out, "carlos auth login") {
		t.Fatalf("direct-mode refusal = %q, want restart's own message and the login fix", out)
	}

	// A malshaped app name is refused at the terminal, before the console's
	// shared write budget is spent on a request it is certain to reject.
	out, err = run(nil, "restart", "-app", "Not An App")
	if err == nil {
		t.Fatalf("restart with a bad app name exited 0:\n%s", out)
	}
	if !strings.Contains(out, "not a usable app name") {
		t.Fatalf("bad app name = %q, want the name gate", out)
	}
}
