// Tests for API mode resolution and the console API client the other CLI
// verbs (Task 5) build on: which mode the CLI is in (direct bucket access or
// through a console it holds a credential for), and the four calls a session
// in API mode can make.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/ledger/carbon"
	"github.com/carlosframework/platform/internal/ledger/check"
	"github.com/carlosframework/platform/internal/ledger/contributors"
	"github.com/carlosframework/platform/internal/ledger/milestones"
	"github.com/carlosframework/platform/internal/ledger/prompts"
	"github.com/carlosframework/platform/internal/ledger/prompts/control"
	"github.com/carlosframework/platform/internal/ledger/prompts/leakscan"
	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
	"github.com/carlosframework/platform/internal/ledger/prompts/store"
	"github.com/carlosframework/platform/internal/ledger/roadmap"
	"github.com/carlosframework/platform/internal/release"
)

// captureStdout swaps the package-level stdout var (cli.go — the seam the
// four API-aware verbs print through) for a buffer, restoring it on cleanup.
// log.Fatal paths are untouched by this seam on purpose — those still exit
// the process, exactly as before.
func captureStdout(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := stdout
	stdout = &buf
	t.Cleanup(func() { stdout = orig })
	return &buf
}

// clearDeploymentEnv ensures none of the three env vars resolveMode/pick
// read leak in from the process running the test binary — resolveMode must
// see a clean slate to make its own env check meaningful, and CARLOS_CONSOLE
// left set would silently change which pick() branch a "" -console flag
// takes.
func clearDeploymentEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Setenv("CARLOS_CONSOLE", "")
}

func TestResolveModeDirectWins(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "some-bucket")

	// A credential is present too — direct mode must win regardless, since a
	// box can be both logged in and configured for direct bucket access, and
	// existing direct-mode behaviour must not change out from under it.
	f, _ := loadCredentials()
	f.put(credential{Console: "https://a.example", Address: "a@keymail.dev", Token: "t1", ExpiresAt: time.Now().Add(time.Hour)})
	if err := f.save(); err != nil {
		t.Fatal(err)
	}

	sess, err := resolveMode("")
	if err != nil || sess != nil {
		t.Fatalf("resolveMode with CARLOS_DEPLOYMENT_BUCKET set = (%+v, %v), want (nil, nil)", sess, err)
	}
}

func TestResolveModeDirWins(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())

	sess, err := resolveMode("")
	if err != nil || sess != nil {
		t.Fatalf("resolveMode with CARLOS_DEPLOYMENT_DIR set = (%+v, %v), want (nil, nil)", sess, err)
	}
}

func TestResolveModeAPI(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	f, _ := loadCredentials()
	f.put(credential{Console: "https://a.example", Address: "a@keymail.dev", Token: "t1", ExpiresAt: time.Now().Add(time.Hour)})
	if err := f.save(); err != nil {
		t.Fatal(err)
	}

	sess, err := resolveMode("")
	if err != nil {
		t.Fatalf("resolveMode: %v", err)
	}
	if sess == nil {
		t.Fatal("resolveMode with one credential = nil session, want one")
	}
	if sess.console != "https://a.example" {
		t.Fatalf("session console = %q, want https://a.example", sess.console)
	}
	if sess.address != "a@keymail.dev" {
		t.Fatalf("session address = %q, want a@keymail.dev", sess.address)
	}
	if sess.c == nil {
		t.Fatal("session has no console client")
	}
}

func TestResolveModeNothing(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	sess, err := resolveMode("")
	if sess != nil {
		t.Fatalf("resolveMode with nothing configured = %+v, want nil session", sess)
	}
	if err == nil {
		t.Fatal("resolveMode with nothing configured must error")
	}
	if !strings.Contains(err.Error(), "CARLOS_DEPLOYMENT_BUCKET") {
		t.Fatalf("error %q does not mention CARLOS_DEPLOYMENT_BUCKET", err)
	}
	if !strings.Contains(err.Error(), "carlos auth login") {
		t.Fatalf("error %q does not mention carlos auth login", err)
	}
}

// TestResolveModeExpiredCredentialOnly pins the minor fix: a credential that
// EXISTS but has expired is a different situation from nothing configured at
// all, and deserves a message that says so instead of offering to set up
// direct mode from scratch.
func TestResolveModeExpiredCredentialOnly(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	f, _ := loadCredentials()
	f.put(credential{Console: "https://a.example", Address: "a@keymail.dev", Token: "t1", ExpiresAt: time.Now().Add(-time.Hour)})
	if err := f.save(); err != nil {
		t.Fatal(err)
	}

	sess, err := resolveMode("")
	if sess != nil {
		t.Fatalf("resolveMode with only an expired credential = %+v, want nil session", sess)
	}
	if err == nil {
		t.Fatal("resolveMode with only an expired credential must error")
	}
	if !strings.Contains(err.Error(), "https://a.example") {
		t.Fatalf("error %q does not name the expired console", err)
	}
	if !strings.Contains(err.Error(), "expired") {
		t.Fatalf("error %q does not say the credential expired", err)
	}
	if !strings.Contains(err.Error(), "carlos auth login") {
		t.Fatalf("error %q does not name the fix", err)
	}
	if strings.Contains(err.Error(), "CARLOS_DEPLOYMENT_BUCKET") {
		t.Fatalf("error %q wrongly offers direct mode for an expired (not absent) credential", err)
	}
}

// TestResolveModeConsoleFlagRefusedWithStoreEnv pins the design ruling from
// the review round (2026-08-03): an explicit -console alongside a store env
// is refused outright, rather than silently winning as direct mode with
// -console quietly ignored — the spec's "the two modes never mix in one
// invocation" intent (§1) would otherwise be violated invisibly. Both store
// env vars are checked; a BARE env with no -console still wins silently,
// unchanged (already pinned by TestResolveModeDirectWins/TestResolveModeDirWins,
// both of which call resolveMode("")).
func TestResolveModeConsoleFlagRefusedWithStoreEnv(t *testing.T) {
	for _, tc := range []struct {
		name   string
		envVar string
	}{
		{"bucket", "CARLOS_DEPLOYMENT_BUCKET"},
		{"dir", "CARLOS_DEPLOYMENT_DIR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useTempCredentials(t)
			clearDeploymentEnv(t)
			t.Setenv(tc.envVar, "something")

			sess, err := resolveMode("https://a.example")
			if sess != nil {
				t.Fatalf("resolveMode with -console AND %s set = %+v, want nil session", tc.envVar, sess)
			}
			if err == nil {
				t.Fatalf("resolveMode with -console AND %s set must error", tc.envVar)
			}
			if !strings.Contains(err.Error(), "-console") {
				t.Fatalf("error %q does not mention -console", err)
			}
			if !strings.Contains(err.Error(), tc.envVar) {
				t.Fatalf("error %q does not mention %s", err, tc.envVar)
			}
		})
	}
}

func newTestSession(base string) *apiSession {
	return &apiSession{c: newConsoleClient(base, "cli-token"), console: base, address: "a@keymail.dev"}
}

// TestAPISessionShipMultipart pins the wire shape handleAPIShip
// (internal/console/apicli.go) requires: bearer auth, the meta part first
// with exact JSON, then artifact parts in map-key-sorted order (so the wire
// bytes are deterministic instead of depending on map iteration order).
func TestAPISessionShipMultipart(t *testing.T) {
	var gotAuth string
	var partNames []string
	var metaBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("request was not multipart: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("reading part: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			b, err := io.ReadAll(part)
			if err != nil {
				t.Errorf("reading part body: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if part.FormName() == "meta" {
				metaBody = string(b)
			}
			partNames = append(partNames, part.FormName())
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"result": "shipped", "version": "1.2.3", "artifacts": map[string]any{},
		})
	}))
	defer ts.Close()

	dir := t.TempDir()
	fileA := filepath.Join(dir, "a.bin")
	fileB := filepath.Join(dir, "b.bin")
	if err := os.WriteFile(fileA, []byte("aaa"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("bbb"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := newTestSession(ts.URL)
	res, err := s.ship(context.Background(), "acct", "app", "1.2.3", "binary", map[string]string{
		"zeta-amd64":  fileB,
		"alpha-amd64": fileA,
	})
	if err != nil {
		t.Fatalf("ship: %v", err)
	}
	if res.NoOp {
		t.Fatal("a fresh (201) ship must not report NoOp")
	}
	if gotAuth != "Bearer cli-token" {
		t.Fatalf("Authorization header = %q, want %q", gotAuth, "Bearer cli-token")
	}
	if want := `{"version":"1.2.3","kind":"binary"}`; metaBody != want {
		t.Fatalf("meta part = %q, want %q", metaBody, want)
	}
	wantOrder := []string{"meta", "alpha-amd64", "zeta-amd64"}
	if len(partNames) != len(wantOrder) {
		t.Fatalf("part names = %v, want %v", partNames, wantOrder)
	}
	for i := range wantOrder {
		if partNames[i] != wantOrder[i] {
			t.Fatalf("part order = %v, want %v", partNames, wantOrder)
		}
	}
}

// TestAPISessionShipNoOp pins handleAPIShip's identical-reship response
// exactly as apicli.go sends it: still "result": "shipped" — 200 rather
// than 201 is the ONLY signal that nothing new was written, so NoOp must be
// keyed off status, not the result string.
func TestAPISessionShipNoOp(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("request was not multipart: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		for {
			_, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("reading part: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"result": "shipped", "version": "1.2.3", "artifacts": map[string]any{},
		})
	}))
	defer ts.Close()

	dir := t.TempDir()
	file := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(file, []byte("aaa"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newTestSession(ts.URL)
	res, err := s.ship(context.Background(), "acct", "app", "1.2.3", "binary", map[string]string{"alpha-amd64": file})
	if err != nil {
		t.Fatalf("ship: %v", err)
	}
	if !res.NoOp {
		t.Fatalf("ship result = %+v, want NoOp true for a 200 identical re-ship", res)
	}
}

func TestAPISessionShipErrorSurfacesServerMessage(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{
			"error": "version 1.2.3 was already shipped with different content",
		})
	}))
	defer ts.Close()

	dir := t.TempDir()
	file := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(file, []byte("aaa"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newTestSession(ts.URL)
	_, err := s.ship(context.Background(), "acct", "app", "1.2.3", "binary", map[string]string{"alpha-amd64": file})
	if err == nil || !strings.Contains(err.Error(), "already shipped with different content") {
		t.Fatalf("ship error = %v, want the server's conflict message", err)
	}
}

// TestAPISessionShipSurvivesSlowServer is the CRITICAL fix's proof: a slow
// server holds the connection open longer than an old-style absolute client
// Timeout would tolerate, but well within ship's own generous context.
// shipHTTPClientTimeout (auth.go) is the injectable seam that lets both
// halves of the point run fast, without an actual multi-minute sleep:
// shrunk to a few milliseconds, the request fails exactly the way the
// pre-fix code (which reused the JSON verbs' 30s-Timeout client) would have
// on a real large upload; restored to its production zero value, the same
// slow server succeeds because only the context bounds the request.
func TestAPISessionShipSurvivesSlowServer(t *testing.T) {
	t.Run("an absolute client Timeout fails against a slow server", func(t *testing.T) {
		release := make(chan struct{})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"result": "shipped", "version": "1.2.3", "artifacts": map[string]any{}})
		}))
		defer func() {
			close(release)
			ts.Close()
		}()

		dir := t.TempDir()
		file := filepath.Join(dir, "a.bin")
		if err := os.WriteFile(file, []byte("aaa"), 0o600); err != nil {
			t.Fatal(err)
		}
		s := newTestSession(ts.URL)

		old := shipHTTPClientTimeout
		shipHTTPClientTimeout = 30 * time.Millisecond
		defer func() { shipHTTPClientTimeout = old }()

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err := s.ship(ctx, "acct", "app", "1.2.3", "binary", map[string]string{"alpha-amd64": file})
		if err == nil {
			t.Fatal("ship with a tiny absolute client Timeout against a slow-to-answer server must fail")
		}
	})

	t.Run("no absolute timeout survives the same slow server", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(150 * time.Millisecond) // longer than the tiny timeout above; well inside ship's context
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"result": "shipped", "version": "1.2.3", "artifacts": map[string]any{}})
		}))
		defer ts.Close()

		dir := t.TempDir()
		file := filepath.Join(dir, "a.bin")
		if err := os.WriteFile(file, []byte("aaa"), 0o600); err != nil {
			t.Fatal(err)
		}
		s := newTestSession(ts.URL)
		// shipHTTPClientTimeout is back at its zero production default here
		// (the sibling subtest above restored it) — only the context bounds
		// this call.
		res, err := s.ship(context.Background(), "acct", "app", "1.2.3", "binary", map[string]string{"alpha-amd64": file})
		if err != nil {
			t.Fatalf("ship against a slow-but-healthy server = %v, want success", err)
		}
		if res.NoOp {
			t.Fatal("a fresh (201) ship must not report NoOp")
		}
	})
}

// TestAPISessionStableRefusal pins handleAPIPromote's 403 shape: the CLI
// never resolves stable itself — it surfaces the console's own error AND the
// console_url it hands back, because do() only keeps the bare "error"
// string and a promote() caller needs the link too.
func TestAPISessionStableRefusal(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]string{
			"error":       "stable needs a passkey — finish in the console",
			"console_url": "http://x/a/b",
		})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.promote(context.Background(), "acct", "app", "1.2.3", "canary")
	if err == nil {
		t.Fatal("promote against a stable refusal must error")
	}
	if !strings.Contains(err.Error(), "http://x/a/b") {
		t.Fatalf("promote error %q does not contain the console_url", err)
	}
	if !strings.Contains(err.Error(), "passkey") {
		t.Fatalf("promote error %q does not contain the console's refusal text", err)
	}
}

func TestAPISessionRollbackStableRefusal(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]string{
			"error":       "stable needs a passkey — finish in the console",
			"console_url": "http://x/a/b",
		})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	err := s.rollback(context.Background(), "acct", "app", "stable")
	if err == nil || !strings.Contains(err.Error(), "http://x/a/b") {
		t.Fatalf("rollback error = %v, want it to contain the console_url", err)
	}
}

func TestAPISessionPromoteSuccess(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cli-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct{ Version, Channel string }
		json.NewDecoder(r.Body).Decode(&req)
		if req.Version != "1.2.3" || req.Channel != "canary/a" {
			t.Errorf("promote body = %+v", req)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"result": "promoted", "from": "", "to": "canary"})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	res, err := s.promote(context.Background(), "acct", "app", "1.2.3", "canary/a")
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if res.NoOp {
		t.Fatal(`promote result = NoOp true, want false for a "promoted" result`)
	}
}

// TestAPISessionPromoteNoOp pins the noop-parity fix: PromoteOnLadder
// already found this version on this channel, and handleAPIPromote answers
// {"result": "noop"} (still 200) — promote() must report that as NoOp true
// rather than folding it into an ordinary success indistinguishable from an
// actual promotion.
func TestAPISessionPromoteNoOp(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"result": "noop"})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	res, err := s.promote(context.Background(), "acct", "app", "1.2.3", "canary/a")
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if !res.NoOp {
		t.Fatalf(`promote result = %+v, want NoOp true for a "noop" result`, res)
	}
}

// TestAPISessionPromoteUnshippedVersionSurfacesServerText pins the
// IMPORTANT fix: a 404 with a real JSON diagnosis (an unshipped version,
// handleAPIPromote's release.GetManifest check) must reach the caller
// verbatim, not be swallowed into the generic membership message that only
// belongs to apiAccountApp's gate.
func TestAPISessionPromoteUnshippedVersionSurfacesServerText(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{
			"error": "Version 9.9.9 is not a shipped release of app.",
		})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.promote(context.Background(), "acct", "app", "9.9.9", "canary/a")
	if err == nil || !strings.Contains(err.Error(), "not a shipped release") {
		t.Fatalf("promote 404 with a JSON diagnosis = %v, want the server's own text", err)
	}
	if strings.Contains(err.Error(), "check -account and -app") {
		t.Fatalf("promote 404 with a real diagnosis must not be replaced by the membership message: %v", err)
	}
}

// TestAPISessionPromoteAccountGateNotFound is the companion case: the SAME
// 404 status, but apiAccountApp's gate (an unknown account/app or one the
// caller doesn't belong to) — a text/plain http.NotFound body with no
// "error" field at all — must still get the generic membership message.
func TestAPISessionPromoteAccountGateNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.promote(context.Background(), "nope", "app", "1.2.3", "canary/a")
	if err == nil || !strings.Contains(err.Error(), "not found") || !strings.Contains(err.Error(), "-account") {
		t.Fatalf("promote against the account/app gate 404 = %v, want the membership message", err)
	}
}

// TestAPISessionChannelsNotFound pins the 404 case the parent task called
// out specifically: apiAccountApp's gate answers http.NotFound, a
// text/plain body, not JSON — the client must not choke on that and must
// leave the caller with a sane, actionable message instead of the raw
// "404 page not found" body.
func TestAPISessionChannelsNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.channels(context.Background(), "nope", "app")
	if err == nil {
		t.Fatal("channels against a 404 must error")
	}
	if !strings.Contains(err.Error(), "not found") || !strings.Contains(err.Error(), "-account") {
		t.Fatalf("channels 404 error = %q, want a message naming -account/-app", err)
	}
}

func TestAPISessionChannels(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"channels": []map[string]any{
				{"channel": "canary/a", "version": "1.2.3", "promoted_at": "2026-08-03T00:00:00Z", "rung": "canary"},
				{"channel": "broken", "error": "signature mismatch"},
			},
		})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	chans, err := s.channels(context.Background(), "acct", "app")
	if err != nil {
		t.Fatalf("channels: %v", err)
	}
	if len(chans) != 2 {
		t.Fatalf("channels = %+v, want 2 rows", chans)
	}
	if chans[0].Channel != "canary/a" || chans[0].Version != "1.2.3" || chans[0].Rung != "canary" {
		t.Fatalf("row 0 = %+v", chans[0])
	}
	if chans[1].Channel != "broken" || chans[1].Err != "signature mismatch" {
		t.Fatalf("row 1 = %+v", chans[1])
	}
}

// ---- Task 5: the four verbs wired to resolveMode --------------------------

// loginTo saves one live credential for origin/address and returns it, so a
// verb-level test can log in without going through `carlos auth login`.
func loginTo(t *testing.T, origin, address string) {
	t.Helper()
	f, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	f.put(credential{Console: origin, Address: address, Token: "cli-token", ExpiresAt: time.Now().Add(time.Hour)})
	if err := f.save(); err != nil {
		t.Fatal(err)
	}
}

// apiTestAccount is the -account value every API-mode verb test below uses.
// Deliberately NOT sqid-shaped and not "ops": every prior round of these
// tests happened to pass an -account value ("acct") that resolveAccount
// would have resolved WITHOUT error had it wrongly been called (release.
// ValidAccount("acct") happens to be true, so a stray resolveAccount call
// would have silently "worked" and gone unnoticed). "vickys-team" fails
// that same check, so a regression that starts calling acctOf()/
// resolveAccount in API mode again is loud (log.Fatal, or at minimum the
// registry.db file requireNoRegistryTouch below watches for) rather than
// silently passing.
const apiTestAccount = "vickys-team"

// requireNoRegistryTouch points CARLOS_DATA_DIR at a fresh, empty temp
// directory and returns a func the caller runs AFTER the verb under test:
// it fails the test if registry.db appeared there. accountFlags' resolver
// (resolveAccount) is the only thing in this file that ever opens the
// registry, and registry.Open creates the file on first open even if
// resolution goes on to fail — so its presence is direct, mechanical proof
// that API mode reached into the local registry, which it must never do
// (there is no registry on a developer laptop to reach into).
func requireNoRegistryTouch(t *testing.T) func() {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CARLOS_DATA_DIR", dir)
	return func() {
		t.Helper()
		path := filepath.Join(dir, "registry.db")
		if _, err := os.Stat(path); err == nil {
			t.Fatalf("%s was created — API mode must never open the local registry", path)
		} else if !os.IsNotExist(err) {
			t.Fatalf("stat %s: %v", path, err)
		}
	}
}

// newShipFlagSet builds the -account/-registry flags runShipAPI's callers
// register in production (accountFlags), parses account plus the given
// positional file/dir args exactly as fs.Parse(os.Args) would, and returns
// the FlagSet and the raw -account pointer runShipAPI expects — letting a
// test drive runShipAPI directly (bypassing runShip's own flag set and,
// crucially, its log.Fatal on error) so a refusal can be asserted as a
// returned error instead of a process exit.
func newShipFlagSet(t *testing.T, account string, args ...string) (*flag.FlagSet, *string) {
	t.Helper()
	fs := flag.NewFlagSet("ship", flag.ContinueOnError)
	acctRaw, _ := accountFlags(fs)
	full := append([]string{"-account", account}, args...)
	if err := fs.Parse(full); err != nil {
		t.Fatalf("parse: %v", err)
	}
	return fs, acctRaw
}

// TestShipVerbAPIMode pins runShip's API-mode wiring end to end: with a live
// credential and neither store env set, it must ship through the console
// (not openStore/release.Ship) and print the first-use "using <origin> as
// <address>" line ahead of the ordinary "shipped" line — no artifact count,
// per the noop-parity amendment, since the API-mode message is deliberately
// its own shape.
func TestShipVerbAPIMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	var reqCount int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/titogo/releases", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reqCount, 1)
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("not multipart: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		for {
			_, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("part: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"result": "shipped", "version": "abc1234", "artifacts": map[string]any{},
		})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	loginTo(t, ts.URL, "vicky@keymail.dev")

	dir := t.TempDir()
	bin := filepath.Join(dir, "carlos")
	if err := os.WriteFile(bin, []byte("binary bytes"), 0o755); err != nil {
		t.Fatal(err)
	}

	buf := captureStdout(t)
	runShip([]string{"-app", "titogo", "-account", apiTestAccount, "-version", "abc1234", "-target", "linux-arm64", bin})

	out := buf.String()
	if want := "using " + ts.URL + " as vicky@keymail.dev"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want it to contain %q", out, want)
	}
	if !strings.Contains(out, "shipped titogo abc1234") {
		t.Fatalf("stdout = %q, want the shipped line", out)
	}
	if got := atomic.LoadInt32(&reqCount); got != 1 {
		t.Fatalf("server got %d requests, want 1", got)
	}
	checkNoRegistry()
}

// TestShipVerbAPIModeNoOp pins the ship side of the noop-parity amendment: a
// 200 (rather than 201) response is a re-ship of identical content, and the
// verb must print the specified "already shipped ... nothing to do" line, not
// the ordinary "shipped" line.
func TestShipVerbAPIModeNoOp(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Fatalf("not multipart: %v", err)
		}
		for {
			if _, err := mr.NextPart(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("part: %v", err)
			}
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"result": "shipped", "version": "abc1234", "artifacts": map[string]any{},
		})
	}))
	defer ts.Close()

	loginTo(t, ts.URL, "vicky@keymail.dev")

	dir := t.TempDir()
	bin := filepath.Join(dir, "carlos")
	if err := os.WriteFile(bin, []byte("binary bytes"), 0o755); err != nil {
		t.Fatal(err)
	}

	buf := captureStdout(t)
	runShip([]string{"-app", "titogo", "-account", apiTestAccount, "-version", "abc1234", "-target", "linux-arm64", bin})

	out := buf.String()
	if want := "already shipped titogo abc1234 — identical content, nothing to do"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
	if strings.Contains(out, "shipped titogo abc1234\n") {
		t.Fatalf("stdout = %q, must not ALSO print the ordinary shipped line", out)
	}
	checkNoRegistry()
}

// TestPromoteVerbAPIMode pins runPromote's API-mode wiring: it must promote
// through the console and print the SAME "promoted" line the direct path
// prints (cli.go's runPromote default case) — the verb, not the transport,
// owns that wording.
func TestPromoteVerbAPIMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	var reqCount int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reqCount, 1)
		if r.URL.Path != "/api/cli/apps/"+apiTestAccount+"/titogo/promote" {
			t.Errorf("path = %s", r.URL.Path)
		}
		var req struct{ Version, Channel string }
		json.NewDecoder(r.Body).Decode(&req)
		if req.Version != "abc1234" || req.Channel != "canary/x" {
			t.Errorf("promote body = %+v", req)
		}
		json.NewEncoder(w).Encode(map[string]any{"result": "promoted", "from": "", "to": ""})
	}))
	defer ts.Close()

	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runPromote([]string{"-app", "titogo", "-account", apiTestAccount, "abc1234", "canary/x"})

	out := buf.String()
	if want := "using " + ts.URL + " as vicky@keymail.dev"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want it to contain %q", out, want)
	}
	if want := "promoted titogo abc1234 -> canary/x"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
	if got := atomic.LoadInt32(&reqCount); got != 1 {
		t.Fatalf("server got %d requests, want 1", got)
	}
	checkNoRegistry()
}

// TestPromoteVerbAPIModeNoOp pins the noop-parity amendment itself: API-mode
// promote must print the byte-identical "already on X — nothing to do" shape
// direct mode prints (runPromote's res.NoOp branch), not a differently-worded
// API-mode-only message.
func TestPromoteVerbAPIModeNoOp(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"result": "noop"})
	}))
	defer ts.Close()

	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runPromote([]string{"-app", "titogo", "-account", apiTestAccount, "abc1234", "canary/x"})

	out := buf.String()
	if want := "titogo abc1234 is already on canary/x — nothing to do"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
	checkNoRegistry()
}

// TestChannelsVerbAPIMode pins runChannels' API-mode wiring: it must read the
// ladder through the console and print the same tabwriter table direct mode
// prints, ERROR rows included (apiChannel.Err mirrors runChannels' per-row
// ERROR behaviour, per apimode.go's doc comment).
func TestChannelsVerbAPIMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/apps/"+apiTestAccount+"/titogo/channels" {
			t.Errorf("path = %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"channels": []map[string]any{
				{"channel": "canary/a", "version": "1.2.3", "promoted_at": "2026-08-03T00:00:00Z", "rung": "canary"},
				{"channel": "broken", "error": "signature mismatch"},
			},
		})
	}))
	defer ts.Close()

	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runChannels([]string{"-app", "titogo", "-account", apiTestAccount})

	out := buf.String()
	if want := "using " + ts.URL + " as vicky@keymail.dev"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want it to contain %q", out, want)
	}
	if !strings.Contains(out, "CHANNEL") || !strings.Contains(out, "VERSION") || !strings.Contains(out, "PROMOTED") {
		t.Fatalf("stdout = %q, want the tabwriter header", out)
	}
	if !strings.Contains(out, "canary/a") || !strings.Contains(out, "1.2.3") {
		t.Fatalf("stdout = %q, want the canary/a row", out)
	}
	if !strings.Contains(out, "broken") || !strings.Contains(out, "ERROR: signature mismatch") {
		t.Fatalf("stdout = %q, want the broken row's ERROR text", out)
	}
	checkNoRegistry()
}

// TestRollbackVerbAPIMode pins runRollback's API-mode wiring.
func TestRollbackVerbAPIMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	var reqCount int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reqCount, 1)
		if r.URL.Path != "/api/cli/apps/"+apiTestAccount+"/titogo/rollback" {
			t.Errorf("path = %s", r.URL.Path)
		}
		var req struct{ Channel string }
		json.NewDecoder(r.Body).Decode(&req)
		if req.Channel != "canary/x" {
			t.Errorf("rollback body = %+v", req)
		}
		json.NewEncoder(w).Encode(map[string]string{"result": "rolled back"})
	}))
	defer ts.Close()

	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runRollback([]string{"-app", "titogo", "-account", apiTestAccount, "canary/x"})

	out := buf.String()
	if want := "using " + ts.URL + " as vicky@keymail.dev"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want it to contain %q", out, want)
	}
	if want := "rolled back titogo canary/x"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
	if got := atomic.LoadInt32(&reqCount); got != 1 {
		t.Fatalf("server got %d requests, want 1", got)
	}
	checkNoRegistry()
}

// TestPromoteVerbDirectUnchanged pins the other half of resolveMode's
// contract: with CARLOS_DEPLOYMENT_DIR set, runPromote must take the existing
// direct-bucket path unchanged and never dial a console at all — even one it
// holds a live (and, if it mistakenly used it, perfectly usable) credential
// for. The httptest server's request counter is the proof: it must stay 0.
func TestPromoteVerbDirectUnchanged(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	var reqCount int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reqCount, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()
	// A live credential pointed AT the counting server: direct mode must win
	// regardless (CARLOS_DEPLOYMENT_DIR set below), so this must never be
	// dialed — if it ever were, reqCount would catch it.
	loginTo(t, ts.URL, "vicky@keymail.dev")

	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)

	seed, pub, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_RELEASE_KEY", seed)
	t.Setenv("CARLOS_RELEASE_PUBKEY", pub)

	bin := filepath.Join(t.TempDir(), "carlos")
	if err := os.WriteFile(bin, []byte("binary bytes"), 0o755); err != nil {
		t.Fatal(err)
	}

	buf := captureStdout(t)
	runShip([]string{"-app", "demoapp", "-version", "abc1234", "-target", "linux-arm64", bin})
	runPromote([]string{"-app", "demoapp", "abc1234", "canary/x"})

	out := buf.String()
	// Pins ship's direct-mode print format exactly (review round, MINOR 8):
	// unlike API mode's deliberately different "shipped <app> <version>"
	// (no count), direct mode still names the artifact count — this must
	// stay byte-identical to what it printed before Task 5 touched this verb.
	if want := "shipped demoapp abc1234 (1 artifacts)"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want the direct-mode shipped line", out)
	}
	if want := "promoted demoapp abc1234 -> canary/x"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want the direct-mode promoted line", out)
	}
	if got := atomic.LoadInt32(&reqCount); got != 0 {
		t.Fatalf("server got %d requests, want 0 — direct mode must never dial the console", got)
	}
}

// ---- Task 5 review round: runShipAPI's static/multi-file/pre-flight paths -

// TestShipAPIStaticNamesSiteTarGz pins runShipAPI's static branch end to end
// (review round, IMPORTANT 2 — previously zero coverage): the packed tarball
// must reach the server in a part named EXACTLY "site.tar.gz", carrying the
// same bytes edge.PackDir itself produces for the same directory — proof the
// scratch-temp-file plumbing (PackDir -> temp file -> multipart part) does
// not mangle anything in between.
func TestShipAPIStaticNamesSiteTarGz(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	siteDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(siteDir, "index.html"), []byte("<h1>hi</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantBytes, err := edge.PackDir(siteDir)
	if err != nil {
		t.Fatal(err)
	}

	var gotName string
	var gotBytes []byte
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Fatalf("not multipart: %v", err)
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("part: %v", err)
			}
			b, err := io.ReadAll(part)
			if err != nil {
				t.Fatalf("read part: %v", err)
			}
			if part.FormName() != "meta" {
				gotName = part.FormName()
				gotBytes = b
			}
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"result": "shipped", "version": "abc1234", "artifacts": map[string]any{}})
	}))
	defer ts.Close()

	sess := newTestSession(ts.URL)
	fs, acctRaw := newShipFlagSet(t, apiTestAccount, siteDir)
	if err := runShipAPI(sess, acctRaw, fs, "titesite", "abc1234", "static", ""); err != nil {
		t.Fatalf("runShipAPI: %v", err)
	}

	if gotName != "site.tar.gz" {
		t.Fatalf("server received artifact part named %q, want %q", gotName, "site.tar.gz")
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("server received %d bytes, want the %d bytes edge.PackDir produced for the same directory", len(gotBytes), len(wantBytes))
	}
	checkNoRegistry()
}

// TestShipAPIStaticCleansUpTempFileOnServerError pins the temp-file-leak fix
// (review round, MINOR 4): runShipAPI used to call log.Fatal on a failing
// sess.ship, which calls os.Exit and skips every deferred function —
// including the static kind's scratch temp file cleanup, up to 256MiB per
// invocation. Returning an error instead (the caller log.Fatals) lets that
// defer actually run.
func TestShipAPIStaticCleansUpTempFileOnServerError(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	siteDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(siteDir, "index.html"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	tmpParent := os.TempDir()
	before, err := os.ReadDir(tmpParent)
	if err != nil {
		t.Fatal(err)
	}
	beforeNames := map[string]bool{}
	for _, e := range before {
		beforeNames[e.Name()] = true
	}

	sess := newTestSession(ts.URL)
	fs, acctRaw := newShipFlagSet(t, apiTestAccount, siteDir)
	if err := runShipAPI(sess, acctRaw, fs, "titesite", "abc1234", "static", ""); err == nil {
		t.Fatal("runShipAPI against a failing server must error")
	}

	after, err := os.ReadDir(tmpParent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range after {
		if beforeNames[e.Name()] {
			continue
		}
		if strings.HasPrefix(e.Name(), "carlos-ship-") {
			t.Fatalf("temp file %s leaked after a failed ship", e.Name())
		}
	}
	checkNoRegistry()
}

// TestShipAPIMultiFileGoodBasenames pins the multi-file binary ship path
// (review round, IMPORTANT 2 + MINOR 7's good case): every basename shaped
// like a GOOS-GOARCH target ships as its own part, named exactly its
// basename.
func TestShipAPIMultiFileGoodBasenames(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	dir := t.TempDir()
	fileArm := filepath.Join(dir, "linux-arm64")
	fileAmd := filepath.Join(dir, "linux-amd64")
	if err := os.WriteFile(fileArm, []byte("arm bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileAmd, []byte("amd bytes"), 0o755); err != nil {
		t.Fatal(err)
	}

	var reqCount int32
	gotParts := map[string]bool{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reqCount, 1)
		mr, err := r.MultipartReader()
		if err != nil {
			t.Fatalf("not multipart: %v", err)
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("part: %v", err)
			}
			io.Copy(io.Discard, part)
			if part.FormName() != "meta" {
				gotParts[part.FormName()] = true
			}
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"result": "shipped", "version": "abc1234", "artifacts": map[string]any{}})
	}))
	defer ts.Close()

	sess := newTestSession(ts.URL)
	fs, acctRaw := newShipFlagSet(t, apiTestAccount, fileArm, fileAmd)
	if err := runShipAPI(sess, acctRaw, fs, "titogo", "abc1234", "binary", "linux-arm64"); err != nil {
		t.Fatalf("runShipAPI: %v", err)
	}

	if !gotParts["linux-arm64"] || !gotParts["linux-amd64"] || len(gotParts) != 2 {
		t.Fatalf("server received parts %v, want exactly linux-arm64 and linux-amd64", gotParts)
	}
	if got := atomic.LoadInt32(&reqCount); got != 1 {
		t.Fatalf("server got %d requests, want 1", got)
	}
	checkNoRegistry()
}

// TestShipAPIMultiFileBadBasenameRefused pins the client-side name check
// (review round, MINOR 7's bad case): a multi-file binary ship whose
// basename doesn't fit the server's own GOOS-GOARCH shape (targetRe,
// internal/console/apicli.go) must be refused before ever dialing the
// console, naming the offending file.
func TestShipAPIMultiFileBadBasenameRefused(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	dir := t.TempDir()
	fileGood := filepath.Join(dir, "linux-arm64")
	fileBad := filepath.Join(dir, "output.bin")
	if err := os.WriteFile(fileGood, []byte("arm bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileBad, []byte("bad bytes"), 0o755); err != nil {
		t.Fatal(err)
	}

	var reqCount int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reqCount, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	sess := newTestSession(ts.URL)
	fs, acctRaw := newShipFlagSet(t, apiTestAccount, fileGood, fileBad)
	err := runShipAPI(sess, acctRaw, fs, "titogo", "abc1234", "binary", "linux-arm64")
	if err == nil {
		t.Fatal("runShipAPI with a bad basename must error")
	}
	if !strings.Contains(err.Error(), "output.bin") {
		t.Fatalf("error %q does not name the offending file", err)
	}
	if !strings.Contains(err.Error(), "invalid artifact name") {
		t.Fatalf("error %q does not explain the refusal", err)
	}
	if got := atomic.LoadInt32(&reqCount); got != 0 {
		t.Fatalf("server got %d requests, want 0 — a bad basename must be refused before dialing the console", got)
	}
	checkNoRegistry()
}

// TestShipAPIMissingArtifactRefusedBeforeDialing pins the pre-flight stat
// (review round, MINOR 6): a typo'd artifact path must fail clean before the
// console is ever dialed, not after.
func TestShipAPIMissingArtifactRefusedBeforeDialing(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	missing := filepath.Join(t.TempDir(), "linux-arm64") // never created

	var reqCount int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reqCount, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	sess := newTestSession(ts.URL)
	fs, acctRaw := newShipFlagSet(t, apiTestAccount, missing)
	err := runShipAPI(sess, acctRaw, fs, "titogo", "abc1234", "binary", "linux-arm64")
	if err == nil {
		t.Fatal("runShipAPI with a missing artifact path must error")
	}
	if got := atomic.LoadInt32(&reqCount); got != 0 {
		t.Fatalf("server got %d requests, want 0 — a missing path must be refused before dialing the console", got)
	}
	checkNoRegistry()
}

// ---- Task 6: carlos ledger — apiSession methods and the CLI verbs --------

// TestAPISessionLedgerAppend pins the wire shape handleAPILedgerAppend
// (internal/console/apiledger.go) requires: bearer auth, POST to
// .../ledgers/<name>/append, body {"payload": <verbatim>}.
func TestAPISessionLedgerAppend(t *testing.T) {
	var gotAuth, gotPath, gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		json.NewEncoder(w).Encode(ledger.Appended{Key: "ledgers/acct/app/carbon/entries/x.json", SHA256: strings.Repeat("a", 64), Count: 3})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	a, err := s.ledgerAppend(context.Background(), "acct", "app", "carbon", json.RawMessage(`{"n":1}`))
	if err != nil {
		t.Fatalf("ledgerAppend: %v", err)
	}
	if gotAuth != "Bearer cli-token" {
		t.Fatalf("Authorization = %q, want Bearer cli-token", gotAuth)
	}
	if gotPath != "/api/cli/apps/acct/app/ledgers/carbon/append" {
		t.Fatalf("path = %q", gotPath)
	}
	if !strings.Contains(gotBody, `"payload":{"n":1}`) {
		t.Fatalf("request body = %q, want the payload carried verbatim", gotBody)
	}
	if a.Count != 3 {
		t.Fatalf("Count = %d, want 3", a.Count)
	}
}

// TestAPISessionLedgerAppendBusy pins ledgerStoreError's contention status:
// a 503 with a JSON "error" body must surface that text, not a generic
// status-only message — it is what tells a caller "retry", not "stop".
func TestAPISessionLedgerAppendBusy(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]string{"error": "the ledger is busy right now — try again in a moment"})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.ledgerAppend(context.Background(), "acct", "app", "carbon", json.RawMessage(`{"n":1}`))
	if err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("ledgerAppend 503 error = %v, want it to surface the busy message", err)
	}
}

// TestAPISessionLedgerHeadNotFound pins ledgerHead's DEDICATED 404 message —
// deliberately not apiErrorFromBody's generic "-account/-app" text, since an
// unknown LEDGER under an app the caller does belong to is a different, far
// more common case ("nothing appended yet").
func TestAPISessionLedgerHeadNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.ledgerHead(context.Background(), "acct", "app", "carbon")
	if err == nil {
		t.Fatal("ledgerHead against a 404 must error")
	}
	if !strings.Contains(err.Error(), `"carbon"`) {
		t.Fatalf("error = %q, want it to name the ledger", err)
	}
	if strings.Contains(err.Error(), "-account") {
		t.Fatalf("error = %q, must NOT fall back to the generic membership message", err)
	}
}

func TestAPISessionLedgerHead(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(ledger.Head{Schema: 1, UpdatedAt: "2026-08-03T00:00:00Z", HeadKey: "k", HeadSHA256: strings.Repeat("b", 64), Count: 5})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	h, err := s.ledgerHead(context.Background(), "acct", "app", "carbon")
	if err != nil {
		t.Fatalf("ledgerHead: %v", err)
	}
	if h.Count != 5 || h.HeadKey != "k" {
		t.Fatalf("head = %+v", h)
	}
}

// TestAPISessionLedgerList pins ledgerList's raw-body contract: the caller
// (runLedgerList) decodes {"manifest","ledgers"} itself, so a null manifest
// survives round-trip as nil rather than a caller-side zero value that would
// erase the "never published" distinction.
func TestAPISessionLedgerList(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"manifest": nil, "ledgers": []string{"carbon"}})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	body, err := s.ledgerList(context.Background(), "acct", "app")
	if err != nil {
		t.Fatalf("ledgerList: %v", err)
	}
	var res struct {
		Manifest *ledger.Manifest `json:"manifest"`
		Ledgers  []string         `json:"ledgers"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if res.Manifest != nil {
		t.Fatalf("manifest = %+v, want nil", res.Manifest)
	}
	if len(res.Ledgers) != 1 || res.Ledgers[0] != "carbon" {
		t.Fatalf("ledgers = %v, want [carbon]", res.Ledgers)
	}
}

// TestAPISessionLedgerPublish: publish is read-modify-write server-side, so
// the answer is the RESULTING manifest — the set that is public now, which
// may name ledgers this request never mentioned. A method that discarded the
// body would leave the CLI with nothing honest to print.
func TestAPISessionLedgerPublish(t *testing.T) {
	var gotPath, gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		json.NewEncoder(w).Encode(ledger.Manifest{
			Schema: 1, Public: true, Ledgers: []string{"prompts", "carbon"}, Title: "T"})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	m, err := s.ledgerPublish(context.Background(), "acct", "app",
		ledger.Manifest{Public: true, Ledgers: []string{"carbon"}, Title: "T"})
	if err != nil {
		t.Fatalf("ledgerPublish: %v", err)
	}
	if !m.Public || len(m.Ledgers) != 2 || m.Ledgers[1] != "carbon" {
		t.Fatalf("ledgerPublish = %+v, want the server's RESULTING manifest, not the request", m)
	}
	if gotPath != "/api/cli/apps/acct/app/ledgers/publish" {
		t.Fatalf("path = %q", gotPath)
	}
	if !strings.Contains(gotBody, `"public":true`) || !strings.Contains(gotBody, `"carbon"`) {
		t.Fatalf("body = %q", gotBody)
	}
}

// TestAPISessionLedgerBlob pins ledgerBlob's request plumbing — the one
// method that hand-builds its request rather than going through
// getJSON/postJSON, because the wire body is raw bytes, not JSON. Same base
// URL and bearer header as getJSON, POST instead of GET, a bytes.Reader body
// instead of nil.
func TestAPISessionLedgerBlob(t *testing.T) {
	var gotAuth, gotPath string
	var gotBody []byte
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		json.NewEncoder(w).Encode(map[string]string{"sha256": ledger.SHA256Hex(gotBody)})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	sha, err := s.ledgerBlob(context.Background(), "acct", "app", "carbon", []byte("corpus"))
	if err != nil {
		t.Fatalf("ledgerBlob: %v", err)
	}
	if gotAuth != "Bearer cli-token" {
		t.Fatalf("Authorization = %q, want Bearer cli-token", gotAuth)
	}
	if gotPath != "/api/cli/apps/acct/app/ledgers/carbon/blobs" {
		t.Fatalf("path = %q", gotPath)
	}
	if string(gotBody) != "corpus" {
		t.Fatalf("request body = %q, want the raw bytes verbatim", gotBody)
	}
	if want := ledger.SHA256Hex([]byte("corpus")); sha != want {
		t.Fatalf("sha256 = %q, want %q", sha, want)
	}
}

// TestAPISessionLedgerBlobError pins ledgerBlob's error path — a non-200
// status decodes through apiErrorFromBody exactly like every other method
// here, even though the request itself was raw bytes, not JSON.
func TestAPISessionLedgerBlobError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		json.NewEncoder(w).Encode(map[string]string{"error": "blob exceeds the 4 MiB cap"})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.ledgerBlob(context.Background(), "acct", "app", "carbon", []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "4 MiB cap") {
		t.Fatalf("ledgerBlob error = %v, want the server's 413 message surfaced", err)
	}
}

// TestLedgerVerbsOfferNoRegistryFlag: -registry names the local database
// that resolves an account in DIRECT-bucket mode, and ledgerAPISession
// refuses direct mode outright (spec §2.3). A ledger verb that advertised
// -registry would be offering a mode it will then refuse — and the flag
// would be dead besides, since nothing on this path opens a registry (the
// requireNoRegistryTouch assertions elsewhere in this file are the other
// half of that proof).
func TestLedgerVerbsOfferNoRegistryFlag(t *testing.T) {
	fs := flag.NewFlagSet("ledger", flag.ContinueOnError)
	ledgerAccountFlag(fs)
	if fs.Lookup("account") == nil {
		t.Fatal("ledger verbs must still take -account")
	}
	if f := fs.Lookup("registry"); f != nil {
		t.Fatalf("ledger verbs register -registry (%q) — direct-bucket mode is refused, not configured", f.Usage)
	}
}

// ---- Task 6: the ledger verbs wired to resolveMode / public HTTPS --------

// TestLedgerAppendVerbAPIMode pins runLedgerAppend's console wiring: it
// reads the entry from a file argument, validates it client-side (already
// smoke-tested via `go run . ledger append` — invalid JSON never reaches
// this server, see the task report), and posts through the console.
func TestLedgerAppendVerbAPIMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	var reqCount int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reqCount, 1)
		if r.URL.Path != "/api/cli/apps/"+apiTestAccount+"/titogo/ledgers/carbon/append" {
			t.Errorf("path = %s", r.URL.Path)
		}
		var in struct {
			Payload json.RawMessage `json:"payload"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		if string(in.Payload) != `{"n":1}` {
			t.Errorf("payload = %s, want {\"n\":1}", in.Payload)
		}
		json.NewEncoder(w).Encode(ledger.Appended{Key: "k", SHA256: strings.Repeat("c", 64), Count: 7})
	}))
	defer ts.Close()

	loginTo(t, ts.URL, "vicky@keymail.dev")

	dir := t.TempDir()
	entryPath := filepath.Join(dir, "entry.json")
	if err := os.WriteFile(entryPath, []byte(`{"n":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	buf := captureStdout(t)
	runLedgerAppend([]string{"-app", "titogo", "-account", apiTestAccount, "carbon", entryPath})

	out := buf.String()
	if want := "using " + ts.URL + " as vicky@keymail.dev"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want it to contain %q", out, want)
	}
	if !strings.Contains(out, "appended to carbon") || !strings.Contains(out, "#7") {
		t.Fatalf("stdout = %q, want the appended line naming the ledger and count 7", out)
	}
	if !strings.Contains(out, strings.Repeat("c", 12)) {
		t.Fatalf("stdout = %q, want the sha's first 12 hex chars", out)
	}
	if got := atomic.LoadInt32(&reqCount); got != 1 {
		t.Fatalf("server got %d requests, want 1", got)
	}
	checkNoRegistry()
}

// TestLedgerAppendVerbReadsStdin pins the "-" convention: the entry argument
// "-" reads the payload from stdin rather than treating "-" as a filename.
func TestLedgerAppendVerbReadsStdin(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	var gotPayload string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Payload json.RawMessage `json:"payload"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		gotPayload = string(in.Payload)
		json.NewEncoder(w).Encode(ledger.Appended{Key: "k", SHA256: strings.Repeat("d", 64), Count: 1})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(`{"n":2}`); err != nil {
		t.Fatal(err)
	}
	w.Close()
	origStdin := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = origStdin })

	buf := captureStdout(t)
	runLedgerAppend([]string{"-app", "titogo", "-account", apiTestAccount, "carbon", "-"})

	if gotPayload != `{"n":2}` {
		t.Fatalf("payload the server received = %q, want the stdin content", gotPayload)
	}
	if !strings.Contains(buf.String(), "appended to carbon") {
		t.Fatalf("stdout = %q", buf.String())
	}
}

// TestLedgerHeadVerbAPIMode pins the one deliberately-different output shape
// in this file: head prints ONLY the HEAD JSON (no "using ... as ..."
// banner line) so a script can pipe it straight into `jq`.
func TestLedgerHeadVerbAPIMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/apps/"+apiTestAccount+"/titogo/ledgers/carbon/head" {
			t.Errorf("path = %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(ledger.Head{
			Schema: 1, UpdatedAt: "2026-08-03T00:00:00Z",
			HeadKey: "ledgers/x/HEAD.json", HeadSHA256: strings.Repeat("e", 64), Count: 9,
		})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerHead([]string{"-app", "titogo", "-account", apiTestAccount, "carbon"})

	out := buf.String()
	if strings.Contains(out, "using ") {
		t.Fatalf("stdout = %q, head must print ONLY the HEAD JSON, no banner line", out)
	}
	var h ledger.Head
	if err := json.Unmarshal([]byte(out), &h); err != nil {
		t.Fatalf("head output is not valid JSON: %v (%q)", err, out)
	}
	if h.Count != 9 {
		t.Fatalf("head.Count = %d, want 9", h.Count)
	}
}

// Note: runLedgerHead's 404 path ends in log.Fatal(err), which exits the
// process — untestable in-process, matching this file's existing convention
// (captureStdout's own doc comment above: "log.Fatal paths are untouched by
// this seam on purpose"). The error text itself, which is what a human
// actually reads, is pinned at the apiSession layer instead, by
// TestAPISessionLedgerHeadNotFound above.

func TestLedgerListVerbAPIMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/apps/"+apiTestAccount+"/titogo/ledgers" {
			t.Errorf("path = %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"manifest": map[string]any{"schema": 1, "public": true, "ledgers": []string{"carbon"}, "title": "Titogo"},
			"ledgers":  []string{"carbon", "prompts"},
		})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerList([]string{"-app", "titogo", "-account", apiTestAccount})

	out := buf.String()
	if !strings.Contains(out, `published "Titogo"`) || !strings.Contains(out, "carbon") {
		t.Fatalf("stdout = %q, want the published-manifest line naming the title and ledgers", out)
	}
	if !strings.Contains(out, "prompts") {
		t.Fatalf("stdout = %q, want the prompts ledger listed even though it isn't in the manifest", out)
	}
}

// TestLedgerListVerbUnpublished pins the null-manifest case: "never
// published" must read as its own message, not an empty/zero-value table.
func TestLedgerListVerbUnpublished(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"manifest": nil, "ledgers": []string{"carbon"}})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerList([]string{"-app", "titogo", "-account", apiTestAccount})

	out := buf.String()
	if !strings.Contains(out, "not published") {
		t.Fatalf("stdout = %q, want a not-published message for a null manifest", out)
	}
	if !strings.Contains(out, "carbon") {
		t.Fatalf("stdout = %q, want the carbon ledger still listed", out)
	}
}

func TestLedgerPublishVerbAPIMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	var gotPath, gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		// The server's answer names a ledger this call never mentioned:
		// publish is additive, so the resulting set is bigger than the ask.
		json.NewEncoder(w).Encode(ledger.Manifest{
			Schema: 1, Public: true, Ledgers: []string{"prompts", "carbon"}, Title: "Titogo"})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerPublish([]string{"-app", "titogo", "-account", apiTestAccount, "-title", "Titogo", "carbon"})

	if gotPath != "/api/cli/apps/"+apiTestAccount+"/titogo/ledgers/publish" {
		t.Fatalf("path = %q", gotPath)
	}
	if !strings.Contains(gotBody, `"public":true`) || !strings.Contains(gotBody, `"carbon"`) || !strings.Contains(gotBody, `"Titogo"`) {
		t.Fatalf("publish body = %q", gotBody)
	}
	// The line reports the RESULTING public set, not the request's argument
	// — printing "carbon now public" while prompts is also public is how a
	// caller ends up believing they unpublished something they didn't.
	if !strings.Contains(buf.String(), "published titogo: public ledgers now [prompts carbon]") {
		t.Fatalf("stdout = %q, want the resulting public set", buf.String())
	}
}

// TestLedgerPublishVerbUnpublish pins -public=false's own message (an
// unpublish is not the same act as a publish, and must not read like one),
// and that it too reports what is left public rather than what was removed.
func TestLedgerPublishVerbUnpublish(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	var gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		json.NewEncoder(w).Encode(ledger.Manifest{
			Schema: 1, Public: true, Ledgers: []string{"prompts"}, Title: "Titogo"})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerPublish([]string{"-app", "titogo", "-account", apiTestAccount, "-public=false", "carbon"})

	if !strings.Contains(gotBody, `"public":false`) {
		t.Fatalf("publish body = %q, want public:false", gotBody)
	}
	if !strings.Contains(buf.String(), "unpublished titogo: public ledgers now [prompts]") {
		t.Fatalf("stdout = %q, want what is still public", buf.String())
	}
}

// TestLedgerPublishVerbUnpublishLast: when the last ledger goes, the line
// says so plainly rather than printing an empty bracket.
func TestLedgerPublishVerbUnpublishLast(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(ledger.Manifest{Schema: 1, Public: false, Title: "Titogo"})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerPublish([]string{"-app", "titogo", "-account", apiTestAccount, "-public=false", "carbon"})

	if !strings.Contains(buf.String(), "unpublished titogo: no public ledgers") {
		t.Fatalf("stdout = %q, want the emptied-set message", buf.String())
	}
}

func TestLedgerBlobVerbAPIMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/apps/"+apiTestAccount+"/titogo/ledgers/prompts/blobs" {
			t.Errorf("path = %s", r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		json.NewEncoder(w).Encode(map[string]string{"sha256": ledger.SHA256Hex(b)})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.txt")
	if err := os.WriteFile(path, []byte("corpus bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	buf := captureStdout(t)
	runLedgerBlob([]string{"-app", "titogo", "-account", apiTestAccount, "prompts", path})

	want := ledger.SHA256Hex([]byte("corpus bytes"))
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("stdout = %q, want it to contain the uploaded blob's sha256 %q", buf.String(), want)
	}
}

// TestLedgerBlobVerbMultipleFiles pins that "blob <ledger> <file>..." takes
// every trailing file argument, one upload per file.
func TestLedgerBlobVerbMultipleFiles(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	var reqCount int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reqCount, 1)
		b, _ := io.ReadAll(r.Body)
		json.NewEncoder(w).Encode(map[string]string{"sha256": ledger.SHA256Hex(b)})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	dir := t.TempDir()
	pathA := filepath.Join(dir, "a.txt")
	pathB := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(pathA, []byte("aaa"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pathB, []byte("bbb"), 0o600); err != nil {
		t.Fatal(err)
	}

	buf := captureStdout(t)
	runLedgerBlob([]string{"-app", "titogo", "-account", apiTestAccount, "prompts", pathA, pathB})

	out := buf.String()
	if !strings.Contains(out, ledger.SHA256Hex([]byte("aaa"))) || !strings.Contains(out, ledger.SHA256Hex([]byte("bbb"))) {
		t.Fatalf("stdout = %q, want both files' sha256", out)
	}
	if got := atomic.LoadInt32(&reqCount); got != 2 {
		t.Fatalf("server got %d requests, want 2 (one per file)", got)
	}
}

// TestLedgerVerifyVerb pins runLedgerVerify's own wiring: -url trimmed and
// handed to ledger.HTTPGetter, -account treated as a bare sqid (never
// resolved), and the printed message. Deliberately does NOT call
// useTempCredentials/clearDeploymentEnv/loginTo — the whole point of
// "verify -url" is that it needs no credential and no console session at
// all, and this test proves it by never configuring either.
func TestLedgerVerifyVerb(t *testing.T) {
	dir := t.TempDir()
	st := release.NewDirStore(dir)
	fixedNow := func(i int) func() time.Time {
		return func() time.Time { return time.Date(2026, 8, 3, 0, i, 0, 0, time.UTC) }
	}
	for i := range 2 {
		if _, err := ledger.Append(context.Background(), st, "bab", "platform", "carbon", "w",
			json.RawMessage(`{"i":1}`), fixedNow(i)); err != nil {
			t.Fatal(err)
		}
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _, err := st.Get(r.Context(), strings.TrimPrefix(r.URL.Path, "/"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	defer ts.Close()

	buf := captureStdout(t)
	// Trailing slash on -url, deliberately, to pin strings.TrimRight.
	runLedgerVerify([]string{"-app", "platform", "-account", "bab", "-url", ts.URL + "/", "carbon"})

	if !strings.Contains(buf.String(), "verified: 2 entries") {
		t.Fatalf("stdout = %q, want the verified line", buf.String())
	}
}

// ---- the chain read door, client side ------------------------------------

// ledgerStepFixture builds one plausible page entry — the sha is a real
// sha256 of the entry bytes so nothing here quietly depends on a fake one.
func ledgerStepFixture(t *testing.T, i int, prev ledger.Cursor) ledger.Step {
	t.Helper()
	e := ledger.Entry{
		Schema: ledger.Schema, Ledger: "carbon", Writer: "vicky@keymail.dev",
		TS:      time.Date(2026, 8, 3, 12, i, 0, 0, time.UTC).Format(time.RFC3339),
		Payload: json.RawMessage(fmt.Sprintf(`{"i":%d}`, i)),
		PrevKey: prev.Key, PrevSHA256: prev.SHA256,
	}
	eb, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	sha := ledger.SHA256Hex(eb)
	return ledger.Step{Key: ledger.EntryKey("bab", "titogo", "carbon", e.TS, sha), SHA256: sha, Entry: e}
}

// TestLedgerEntriesDecodesPage: the page comes back decoded — steps with
// their key and sha, the resume cursor as a POINTER so genesis (null) is
// distinguishable from a zero cursor — and the request carries the cursor
// and limit as query parameters the console's read door understands.
func TestLedgerEntriesDecodesPage(t *testing.T) {
	step := ledgerStepFixture(t, 2, ledger.Cursor{Key: "ledgers/bab/titogo/carbon/entries/older.json", SHA256: strings.Repeat("b", 64)})

	var gotPath, gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.Query().Encode()
		json.NewEncoder(w).Encode(map[string]any{
			"entries": []ledger.Step{step},
			"next":    ledger.Cursor{Key: step.Entry.PrevKey, SHA256: step.Entry.PrevSHA256},
			"count":   1,
		})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	from := ledger.Cursor{Key: "ledgers/bab/titogo/carbon/entries/newer.json", SHA256: strings.Repeat("a", 64)}
	page, err := s.ledgerEntries(context.Background(), "bab", "titogo", "carbon", from, 25)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/cli/apps/bab/titogo/ledgers/carbon/entries" {
		t.Fatalf("path = %s", gotPath)
	}
	want := url.Values{"from": {from.Key}, "from_sha256": {from.SHA256}, "limit": {"25"}}.Encode()
	if gotQuery != want {
		t.Fatalf("query = %s, want %s", gotQuery, want)
	}
	if page.Count != 1 || len(page.Entries) != 1 {
		t.Fatalf("page = %+v, want one entry", page)
	}
	if page.Entries[0].Key != step.Key || page.Entries[0].SHA256 != step.SHA256 {
		t.Fatalf("entry = %+v, want the server's key and sha", page.Entries[0])
	}
	if string(page.Entries[0].Entry.Payload) != `{"i":2}` {
		t.Fatalf("payload = %s", page.Entries[0].Entry.Payload)
	}
	if page.Next == nil || page.Next.Key != step.Entry.PrevKey {
		t.Fatalf("next = %+v, want the resume cursor the server sent", page.Next)
	}

	// A page at genesis carries null, and that must decode to a nil pointer —
	// a paging caller stops on exactly this.
	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"entries":[],"next":null,"count":0}`)
	}))
	defer ts2.Close()
	last, err := newTestSession(ts2.URL).ledgerEntries(context.Background(), "bab", "titogo", "carbon", ledger.Cursor{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if last.Next != nil {
		t.Fatalf("next = %+v at genesis, want nil", last.Next)
	}
}

// TestLedgerEntriesSurfacesAPIError: the read door's own diagnoses (a limit
// out of range, a half cursor) are the caller's to see verbatim, and its
// bare 404 becomes the ledger-shaped message head already gives rather than
// the generic membership one — an absent chain is by far the likelier case.
func TestLedgerEntriesSurfacesAPIError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "limit must be a whole number from 1 to 200"})
	}))
	defer ts.Close()
	if _, err := newTestSession(ts.URL).ledgerEntries(context.Background(), "bab", "titogo", "carbon",
		ledger.Cursor{}, 9999); err == nil || !strings.Contains(err.Error(), "limit must be") {
		t.Fatalf("ledgerEntries error = %v, want the server's 400 message surfaced", err)
	}

	missing := httptest.NewServer(http.HandlerFunc(http.NotFound))
	defer missing.Close()
	_, err := newTestSession(missing.URL).ledgerEntries(context.Background(), "bab", "titogo", "carbon", ledger.Cursor{}, 0)
	if err == nil || !strings.Contains(err.Error(), `no "carbon" ledger yet`) {
		t.Fatalf("ledgerEntries 404 = %v, want the same absent-chain message head gives", err)
	}
}

// TestLedgerEntriesFuncWalksPages pins the milestones.EntriesFunc adapter:
// it returns exactly the entries and next cursor ledgerEntries decoded, so
// milestones.SeenIDs walking through it sees the same pages a direct
// ledgerEntries caller would.
func TestLedgerEntriesFuncWalksPages(t *testing.T) {
	newer := ledgerStepFixture(t, 1, ledger.Cursor{Key: "ledgers/bab/titogo/milestones/entries/older.json", SHA256: strings.Repeat("b", 64)})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"entries": []ledger.Step{newer},
			"next":    ledger.Cursor{Key: newer.Entry.PrevKey, SHA256: newer.Entry.PrevSHA256},
			"count":   1,
		})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	fn := s.ledgerEntriesFunc("bab", "titogo", "milestones")
	steps, next, err := fn(context.Background(), ledger.Cursor{}, 25)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 || steps[0].Key != newer.Key {
		t.Fatalf("steps = %+v, want the one entry the server sent", steps)
	}
	if next == nil || next.Key != newer.Entry.PrevKey {
		t.Fatalf("next = %+v, want the resume cursor", next)
	}
}

// TestLedgerEntriesFuncTreatsNoHeadAsEmptyChain pins the first-accrual case:
// a 404 (no HEAD yet) must come back as an empty page with no more pages,
// not an error — SeenIDs must be able to run against an app that has never
// published this ledger before.
func TestLedgerEntriesFuncTreatsNoHeadAsEmptyChain(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(http.NotFound))
	defer ts.Close()

	s := newTestSession(ts.URL)
	fn := s.ledgerEntriesFunc("bab", "titogo", "milestones")
	steps, next, err := fn(context.Background(), ledger.Cursor{}, 25)
	if err != nil {
		t.Fatalf("err = %v, want nil (no HEAD yet is not a failure)", err)
	}
	if len(steps) != 0 || next != nil {
		t.Fatalf("steps=%v next=%v, want an empty page with no more pages", steps, next)
	}
}

// TestLedgerEntriesFuncMidWalk404IsHardError pins the fix for a partial
// dedup scan: a 404 on any page OTHER than the first (from names a cursor a
// previous page handed back) must be a hard error, never silently
// downgraded to "the chain ends here". Converting it to an empty page would
// leave milestones.SeenIDs with a `seen` set that's short by everything
// older than the break — and accrue would then re-append all of it.
func TestLedgerEntriesFuncMidWalk404IsHardError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(http.NotFound))
	defer ts.Close()

	s := newTestSession(ts.URL)
	fn := s.ledgerEntriesFunc("bab", "titogo", "milestones")
	midWalkCursor := ledger.Cursor{Key: "ledgers/bab/titogo/milestones/entries/older.json", SHA256: strings.Repeat("b", 64)}
	steps, next, err := fn(context.Background(), midWalkCursor, 25)
	if err == nil {
		t.Fatalf("steps=%v next=%v err=nil, want a hard error for a mid-walk 404", steps, next)
	}
	if !strings.Contains(err.Error(), "mid-walk") {
		t.Fatalf("error = %v, want it to say this is a mid-walk failure, not an empty chain", err)
	}
}

// TestLedgerSeenIDsGenuinelyEmptyWhenNoHead: a HEAD 404 is the one and only
// case that short-circuits straight to an empty seen set — no walk is even
// attempted.
func TestLedgerSeenIDsGenuinelyEmptyWhenNoHead(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(http.NotFound))
	defer ts.Close()

	s := newTestSession(ts.URL)
	seen, err := s.ledgerSeenIDs(context.Background(), "bab", "titogo", "milestones", 10000)
	if err != nil {
		t.Fatalf("err = %v, want nil (no HEAD at all means genuinely empty)", err)
	}
	if len(seen) != 0 {
		t.Fatalf("seen = %v, want empty", seen)
	}
}

// TestLedgerSeenIDsRefusesHeadCountMismatch: HEAD claims more entries than
// the walk actually accounted for (a page broke partway and quietly handed
// back fewer steps than the chain has). ledgerSeenIDs must refuse rather
// than trust a short `seen` set.
func TestLedgerSeenIDsRefusesHeadCountMismatch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/bab/titogo/ledgers/milestones/head", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(ledger.Head{Schema: ledger.Schema, HeadKey: "k", HeadSHA256: strings.Repeat("a", 64), Count: 5})
	})
	mux.HandleFunc("GET /api/cli/apps/bab/titogo/ledgers/milestones/entries", func(w http.ResponseWriter, r *http.Request) {
		// The walk only ever reports 1 entry and claims genesis (next:
		// null) — short of HEAD's claimed count of 5. A real milestone
		// payload (with an id) so this fails on the count mismatch this
		// test is about, not on SeenIDs' separate empty-id check.
		step := ledger.Step{
			Key: "ledgers/bab/titogo/milestones/entries/only.json", SHA256: strings.Repeat("c", 64),
			Entry: ledger.Entry{
				Schema: ledger.Schema, Ledger: "milestones",
				Payload: json.RawMessage(`{"id":"tag:a/b:v1","date":"2026-08-01","repo":"a/b","title":"v1","ref":"https://x","kind":"tag"}`),
			},
		}
		json.NewEncoder(w).Encode(map[string]any{"entries": []ledger.Step{step}, "next": nil, "count": 1})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.ledgerSeenIDs(context.Background(), "bab", "titogo", "milestones", 10000)
	if err == nil {
		t.Fatal("want an error when the walked count doesn't match HEAD.Count, got nil")
	}
	if !strings.Contains(err.Error(), "walked 1") || !strings.Contains(err.Error(), "HEAD claims 5") {
		t.Fatalf("error = %v, want it to name both counts", err)
	}
}

// TestLedgerSeenIDsRefusesStaleConsoleHeadPresentEntries404 simulates
// adoption swapping a symlink without restarting a long-running console:
// the HEAD route (served by older code that already existed) answers fine
// and reports real entries, but the /entries route (added by Task 1, not
// yet live in the running process) 404s outright, even on the walk's very
// first page. The cursor check alone (TestLedgerEntriesFuncMidWalk404IsHardError)
// cannot catch this — the walk's first page is the one page whose 404 is
// tolerated, because at genesis it is the honest answer. Only the HEAD-count
// cross-check can tell the two apart, and must.
func TestLedgerSeenIDsRefusesStaleConsoleHeadPresentEntries404(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/bab/titogo/ledgers/milestones/head", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(ledger.Head{Schema: ledger.Schema, HeadKey: "k", HeadSHA256: strings.Repeat("a", 64), Count: 3})
	})
	mux.HandleFunc("GET /api/cli/apps/bab/titogo/ledgers/milestones/entries", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r) // the route simply doesn't exist on this box yet
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	s := newTestSession(ts.URL)
	seen, err := s.ledgerSeenIDs(context.Background(), "bab", "titogo", "milestones", 10000)
	if err == nil {
		t.Fatalf("seen = %v, err = nil — want a hard error for a stale console (HEAD present, entries route 404s), not an empty chain", seen)
	}
	if !strings.Contains(err.Error(), "walked 0") || !strings.Contains(err.Error(), "HEAD claims 3") {
		t.Fatalf("error = %v, want it to name both counts (0 walked vs HEAD's 3)", err)
	}
}

// TestLedgerLogVerbAPIMode pins runLedgerLog's wiring: newest-first lines
// carrying ts, writer, key and a ONE-LINE payload, and -n larger than a
// single page following the cursor rather than stopping at the first page.
func TestLedgerLogVerbAPIMode(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	newer := ledgerStepFixture(t, 1, ledger.Cursor{Key: "ledgers/bab/titogo/carbon/entries/older.json", SHA256: strings.Repeat("b", 64)})
	older := ledgerStepFixture(t, 0, ledger.Cursor{})
	// A payload with newlines in it: the log prints one line per entry, so
	// the payload has to be compacted, not echoed.
	newer.Entry.Payload = json.RawMessage("{\n  \"id\": \"m-1\"\n}")

	var queries []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query().Encode())
		if r.URL.Query().Get("from") == "" {
			json.NewEncoder(w).Encode(map[string]any{
				"entries": []ledger.Step{newer},
				"next":    ledger.Cursor{Key: older.Key, SHA256: older.SHA256},
				"count":   1,
			})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"entries": []ledger.Step{older}, "next": nil, "count": 1,
		})
	}))
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerLog([]string{"-app", "titogo", "-account", apiTestAccount, "-n", "2", "carbon"})
	out := buf.String()

	if !strings.Contains(out, "using "+ts.URL+" as vicky@keymail.dev") {
		t.Fatalf("stdout = %q, want the console banner", out)
	}
	if !strings.Contains(out, `{"id":"m-1"}`) {
		t.Fatalf("stdout = %q, want the payload compacted onto one line", out)
	}
	if !strings.Contains(out, newer.Entry.Writer) || !strings.Contains(out, newer.Key) {
		t.Fatalf("stdout = %q, want the writer and key on the line", out)
	}
	// Newest first: the second page's entry comes after the first page's.
	if i, j := strings.Index(out, newer.Key), strings.Index(out, older.Key); i < 0 || j < 0 || i > j {
		t.Fatalf("stdout = %q, want the newest entry printed first", out)
	}
	if len(queries) != 2 {
		t.Fatalf("server saw %d requests (%v), want 2 — -n 2 must follow the cursor past the first page", len(queries), queries)
	}
	if !strings.Contains(queries[1], "from=") || !strings.Contains(queries[1], "from_sha256=") {
		t.Fatalf("second request query = %q, want both halves of the cursor", queries[1])
	}

	// -json is the script surface: the console's own page object, verbatim,
	// with no human line in front of it to break a `jq` pipe.
	jsonBuf := captureStdout(t)
	runLedgerLog([]string{"-app", "titogo", "-account", apiTestAccount, "-n", "1", "-json", "carbon"})
	first := strings.SplitN(strings.TrimSpace(jsonBuf.String()), "\n", 2)[0]
	if strings.Contains(jsonBuf.String(), "using ") {
		t.Fatalf("-json stdout = %q, want no banner line", jsonBuf.String())
	}
	var page struct {
		Entries []ledger.Step  `json:"entries"`
		Next    *ledger.Cursor `json:"next"`
		Count   int            `json:"count"`
	}
	if err := json.Unmarshal([]byte(first), &page); err != nil {
		t.Fatalf("-json stdout %q is not a page object: %v", first, err)
	}
	if page.Count != 1 || page.Next == nil {
		t.Fatalf("-json page = %+v, want the console's own page object", page)
	}
}

// TestRunLedgerLogRequiresApp: -app names which app's chain this is, and
// there is no default. Without it the verb must refuse BEFORE it resolves a
// session or dials anything — asserted by running the verb in a subprocess
// (log.Fatal exits the process, which is exactly the behaviour under test)
// with no console configured at all.
func TestRunLedgerLogRequiresApp(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_LOG_NO_APP") == "1" {
		runLedgerLog([]string{"carbon"})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestRunLedgerLogRequiresApp", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_LOG_NO_APP=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("ledger log with no -app succeeded; output:\n%s", out)
	}
	if !strings.Contains(string(out), "usage: carlos ledger log -app") {
		t.Fatalf("output = %s, want the usage line naming -app", out)
	}
	// It refused before reaching a console: no credential lookup, no dial.
	if strings.Contains(string(out), "carlos auth login") {
		t.Fatalf("output = %s, want the -app refusal, not a session error", out)
	}
}

// TestLedgerUsageListsLog: the usage text is the only discovery surface a
// verb has, and a sub-verb missing from it is a sub-verb nobody finds.
func TestLedgerUsageListsLog(t *testing.T) {
	if !strings.Contains(ledgerUsage, "log     -app") {
		t.Fatalf("ledgerUsage does not list the log sub-verb:\n%s", ledgerUsage)
	}
}

// ---- Task 2: carlos ledger roadmap publish ----

// roadmapFixtureJSON is a small, valid roadmap.File — the input every
// roadmap-publish CLI test starts from.
const roadmapFixtureJSON = `{"schema":1,"updated":"2026-08-03","note":"n","items":[{"title":"A","state":"shipped"},{"title":"B","state":"planned"}]}`

// chdirTemp switches the process's working directory to a fresh temp dir for
// the test's duration, restoring the original on cleanup. runLedgerRoadmapPublish
// validates its -file argument as a repo-relative "source" path
// (roadmap.BuildPayload's absolute/escaping guard), so a test that exercises
// it against a real file on disk needs a relative name under a directory the
// test controls, rather than t.TempDir()'s absolute path.
func chdirTemp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(orig) })
	return dir
}

// roadmapEntriesResponse builds one entries-door page response carrying a
// single entry whose payload is p — the fixture the unchanged-sha and
// -force tests read back as "the chain's current head".
func roadmapEntriesResponse(t *testing.T, p roadmap.Payload) map[string]any {
	t.Helper()
	entryPayload, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"entries": []map[string]any{{
			"key":    "ledgers/" + apiTestAccount + "/platform/roadmap/entries/x.json",
			"sha256": strings.Repeat("a", 64),
			"entry": map[string]any{
				"schema": 1, "ledger": "roadmap", "writer": "vicky@keymail.dev",
				"ts": "2026-08-03T00:00:00Z", "payload": json.RawMessage(entryPayload),
				"prev_key": "", "prev_sha256": "",
			},
		}},
		"next": nil, "count": 1,
	}
}

// TestRunLedgerRoadmapDryRunWritesNothing: -dry-run must be fully offline —
// no console session resolved, no network call — and print a payload whose
// blob_sha256 is exactly the real seed file's sha256, matching the plan's
// own "Done when" command (`ledger roadmap publish -dry-run -app platform
// -file docs/ledgers/roadmap.json`).
func TestRunLedgerRoadmapDryRunWritesNothing(t *testing.T) {
	// Deliberately no useTempCredentials/loginTo/clearDeploymentEnv: if
	// -dry-run touched a console at all, this test would fail with a "not
	// logged in" fatal instead of asserting anything.
	raw, err := os.ReadFile("docs/ledgers/roadmap.json")
	if err != nil {
		t.Fatal(err)
	}

	buf := captureStdout(t)
	runLedgerRoadmapPublish([]string{"-app", "platform", "-file", "docs/ledgers/roadmap.json", "-dry-run"})
	out := buf.String()

	want := ledger.SHA256Hex(raw)
	if !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want the seed file's sha256 %q", out, want)
	}
	if strings.Contains(out, "using ") {
		t.Fatalf("stdout = %q, want no console banner in -dry-run", out)
	}
}

// TestLedgerRoadmapPublishVerbFirstPublish: an unwritten roadmap chain
// (entries 404s) is not an error — it means "first publish". The blob must
// go up BEFORE the entry is appended, never the reverse, so the chain can
// never commit to a blob that isn't stored yet.
func TestLedgerRoadmapPublishVerbFirstPublish(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	dir := chdirTemp(t)
	if err := os.WriteFile(filepath.Join(dir, "roadmap.json"), []byte(roadmapFixtureJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	var order []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/roadmap/entries", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/roadmap/blobs", func(w http.ResponseWriter, r *http.Request) {
		order = append(order, "blob")
		b, _ := io.ReadAll(r.Body)
		json.NewEncoder(w).Encode(map[string]string{"sha256": ledger.SHA256Hex(b)})
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/roadmap/append", func(w http.ResponseWriter, r *http.Request) {
		order = append(order, "append")
		json.NewEncoder(w).Encode(map[string]any{"count": 1, "sha256": strings.Repeat("a", 64)})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerRoadmapPublish([]string{"-app", "platform", "-account", apiTestAccount, "-file", "roadmap.json"})

	if len(order) != 2 || order[0] != "blob" || order[1] != "append" {
		t.Fatalf("call order = %v, want [blob append]", order)
	}
	if !strings.Contains(buf.String(), "published roadmap") {
		t.Fatalf("stdout = %q, want the published line", buf.String())
	}
}

// TestLedgerRoadmapPublishVerbUnchangedIsNoOp: when the chain's head payload
// already carries this file's sha, publish must touch neither the blobs
// door nor the append door — just print the friendly no-op line and exit 0.
func TestLedgerRoadmapPublishVerbUnchangedIsNoOp(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	dir := chdirTemp(t)
	raw := []byte(roadmapFixtureJSON)
	if err := os.WriteFile(filepath.Join(dir, "roadmap.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	payload, err := roadmap.BuildPayload(raw, "roadmap.json")
	if err != nil {
		t.Fatal(err)
	}

	var blobCalled, appendCalled bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/roadmap/entries", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(roadmapEntriesResponse(t, payload))
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/roadmap/blobs", func(w http.ResponseWriter, r *http.Request) {
		blobCalled = true
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/roadmap/append", func(w http.ResponseWriter, r *http.Request) {
		appendCalled = true
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerRoadmapPublish([]string{"-app", "platform", "-account", apiTestAccount, "-file", "roadmap.json"})

	if blobCalled || appendCalled {
		t.Fatalf("blobCalled=%v appendCalled=%v, want neither on an unchanged sha", blobCalled, appendCalled)
	}
	if !strings.Contains(buf.String(), "roadmap unchanged") {
		t.Fatalf("stdout = %q, want the no-op message", buf.String())
	}
}

// TestLedgerRoadmapPublishVerbForceOverridesUnchanged: -force skips the
// head-check entirely (the entries door is never called) and always
// publishes, even over an identical sha.
func TestLedgerRoadmapPublishVerbForceOverridesUnchanged(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	dir := chdirTemp(t)
	raw := []byte(roadmapFixtureJSON)
	if err := os.WriteFile(filepath.Join(dir, "roadmap.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	payload, err := roadmap.BuildPayload(raw, "roadmap.json")
	if err != nil {
		t.Fatal(err)
	}

	var blobCalled, appendCalled, entriesCalled bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/roadmap/entries", func(w http.ResponseWriter, r *http.Request) {
		entriesCalled = true
		json.NewEncoder(w).Encode(roadmapEntriesResponse(t, payload))
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/roadmap/blobs", func(w http.ResponseWriter, r *http.Request) {
		blobCalled = true
		b, _ := io.ReadAll(r.Body)
		json.NewEncoder(w).Encode(map[string]string{"sha256": ledger.SHA256Hex(b)})
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/roadmap/append", func(w http.ResponseWriter, r *http.Request) {
		appendCalled = true
		json.NewEncoder(w).Encode(map[string]any{"count": 2, "sha256": strings.Repeat("b", 64)})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerRoadmapPublish([]string{"-app", "platform", "-account", apiTestAccount, "-file", "roadmap.json", "-force"})

	if !blobCalled || !appendCalled {
		t.Fatalf("blobCalled=%v appendCalled=%v, want both when -force is set", blobCalled, appendCalled)
	}
	if entriesCalled {
		t.Fatal("entries door called even though -force was set — the head check must be skipped entirely under -force")
	}
	if !strings.Contains(buf.String(), "published roadmap") {
		t.Fatalf("stdout = %q, want the published line", buf.String())
	}
}

// TestLedgerUsageListsRoadmap: the usage text is the only discovery surface
// a verb has, and a sub-verb missing from it is a sub-verb nobody finds.
func TestLedgerUsageListsRoadmap(t *testing.T) {
	if !strings.Contains(ledgerUsage, "roadmap publish") {
		t.Fatalf("ledgerUsage does not list the roadmap sub-verb:\n%s", ledgerUsage)
	}
}

// ---- Task 3: carlos ledger milestones accrue ----

// fakeMilestonesRun answers the three gh command shapes GH issues with
// fixed, plausible output — a self-contained fake (not sharing the
// milestones package's own unexported testdata helpers, which this package
// cannot reach) exercising the CLI wiring end to end: one new tag,
// v1.0.0, and no merged PRs.
func fakeMilestonesRun(t *testing.T) func(ctx context.Context, args ...string) ([]byte, error) {
	t.Helper()
	return func(ctx context.Context, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "/commits/"):
			return []byte("2026-08-01T00:00:00Z\n"), nil
		case strings.Contains(joined, "/tags"):
			return []byte("v1.0.0\tdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
		case strings.Contains(joined, "/pulls"):
			return []byte(""), nil
		}
		return nil, fmt.Errorf("fakeMilestonesRun: unexpected args %v", args)
	}
}

// stubMilestonesGH swaps the newMilestonesGH seam for one built on
// fakeMilestonesRun, so runLedgerMilestonesAccrue never shells out to a real
// `gh` binary during a test — this sandbox (and most CI) has none installed
// or authenticated.
func stubMilestonesGH(t *testing.T) {
	t.Helper()
	orig := newMilestonesGH
	newMilestonesGH = func() *milestones.GH {
		return &milestones.GH{Run: fakeMilestonesRun(t), MaxPerRepo: milestones.DefaultMax}
	}
	t.Cleanup(func() { newMilestonesGH = orig })
}

// TestRunLedgerMilestonesAccrueDryRunWritesNothing: -dry-run still reads the
// chain (Idempotency: "-dry-run reads (HEAD + entries) and writes
// nothing") — unlike roadmap publish's fully-offline -dry-run, this one
// needs a console session because it needs to know what's already
// appended. The append door must never be called.
func TestRunLedgerMilestonesAccrueDryRunWritesNothing(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	stubMilestonesGH(t)

	var appendCalled bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/entries", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r) // no HEAD yet: first accrual
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/append", func(w http.ResponseWriter, r *http.Request) {
		appendCalled = true
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerMilestonesAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-repos", "acme/demo", "-overlay", "", "-dry-run",
	})
	out := buf.String()

	if appendCalled {
		t.Fatal("append door called under -dry-run")
	}
	if !strings.Contains(out, "would be appended") {
		t.Fatalf("stdout = %q, want the dry-run summary line", out)
	}
	if !strings.Contains(out, "v1.0.0") {
		t.Fatalf("stdout = %q, want the pending table to list the new tag v1.0.0", out)
	}
}

// TestRunLedgerMilestonesAccrueAppendsInOrderWithYes: -yes skips the
// interactive confirmation and appends the pending milestone.
func TestRunLedgerMilestonesAccrueAppendsInOrderWithYes(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	stubMilestonesGH(t)

	var appended []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/entries", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/append", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Payload json.RawMessage `json:"payload"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		appended = append(appended, string(body.Payload))
		json.NewEncoder(w).Encode(map[string]any{"count": len(appended), "sha256": strings.Repeat("a", 64)})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerMilestonesAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-repos", "acme/demo", "-overlay", "", "-yes",
	})
	out := buf.String()

	if len(appended) != 1 {
		t.Fatalf("appended %d entries, want 1: %v", len(appended), appended)
	}
	if !strings.Contains(appended[0], `"id":"tag:acme/demo:v1.0.0"`) {
		t.Fatalf("appended payload = %s, want the tag milestone", appended[0])
	}
	if !strings.Contains(out, "appended 1 milestone") {
		t.Fatalf("stdout = %q, want the appended summary line", out)
	}
}

// swapStdin replaces os.Stdin with a pipe carrying content, restoring the
// original on cleanup — the same pattern TestLedgerAppendVerbReadsStdin
// uses for runLedgerAppend's own "-" stdin argument.
func swapStdin(t *testing.T, content string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(content); err != nil {
		t.Fatal(err)
	}
	w.Close()
	orig := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = orig })
}

// TestRunLedgerMilestonesAccrueConfirmNoAppendsNothing: without -yes, the
// verb asks for confirmation (Idempotency #6) — answering "n" must append
// nothing.
func TestRunLedgerMilestonesAccrueConfirmNoAppendsNothing(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	stubMilestonesGH(t)

	var appendCalled bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/head", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/entries", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/append", func(w http.ResponseWriter, r *http.Request) {
		appendCalled = true
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	swapStdin(t, "n\n")

	buf := captureStdout(t)
	runLedgerMilestonesAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-repos", "acme/demo", "-overlay", "",
	})
	out := buf.String()

	if appendCalled {
		t.Fatal("append door called after answering \"n\" to the confirmation prompt")
	}
	if !strings.Contains(out, "aborted") {
		t.Fatalf("stdout = %q, want the aborted message", out)
	}
}

// TestRunLedgerMilestonesAccrueConfirmYesAppends: without -yes, answering
// "y" at the interactive prompt appends the pending milestone.
func TestRunLedgerMilestonesAccrueConfirmYesAppends(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	stubMilestonesGH(t)

	var appendCalled bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/head", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/entries", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/append", func(w http.ResponseWriter, r *http.Request) {
		appendCalled = true
		json.NewEncoder(w).Encode(map[string]any{"count": 1, "sha256": strings.Repeat("a", 64)})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	swapStdin(t, "y\n")

	buf := captureStdout(t)
	runLedgerMilestonesAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-repos", "acme/demo", "-overlay", "",
	})
	out := buf.String()

	if !appendCalled {
		t.Fatal("append door never called after answering \"y\" to the confirmation prompt")
	}
	if !strings.Contains(out, "appended 1 milestone") {
		t.Fatalf("stdout = %q, want the appended summary line", out)
	}
}

// TestRunLedgerMilestonesAccrueRequiresApp: -app names which app's chain
// this is, and there is no default. Without it the verb must refuse BEFORE
// resolving a session or dialing anything — asserted in a subprocess for
// log.Fatal's own reason (TestRunLedgerLogRequiresApp).
func TestRunLedgerMilestonesAccrueRequiresApp(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_MILESTONES_NO_APP") == "1" {
		runLedgerMilestonesAccrue([]string{"-overlay", ""})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestRunLedgerMilestonesAccrueRequiresApp", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_MILESTONES_NO_APP=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("milestones accrue with no -app succeeded; output:\n%s", out)
	}
	if !strings.Contains(string(out), "usage: carlos ledger milestones accrue -app") {
		t.Fatalf("output = %s, want the usage line naming -app", out)
	}
	if strings.Contains(string(out), "carlos auth login") {
		t.Fatalf("output = %s, want the -app refusal, not a session error", out)
	}
}

// TestRunLedgerMilestonesAccrueRefusesInvalidPendingBeforeAppending pins
// the fix for landing a partial write: a locally-detectable invalid
// milestone (here, a malformed commit date from a misbehaving `gh`) must
// refuse the WHOLE run before the first ledgerAppend — never some pending
// items appended followed by a fatal error on a later one. Asserted in a
// subprocess because the refusal is a log.Fatal (matches every other
// -app-less/invalid-input refusal in this file).
func TestRunLedgerMilestonesAccrueRefusesInvalidPendingBeforeAppending(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_MILESTONES_INVALID_PENDING") == "1" {
		useTempCredentials(t)
		clearDeploymentEnv(t)

		orig := newMilestonesGH
		newMilestonesGH = func() *milestones.GH {
			return &milestones.GH{
				Run: func(ctx context.Context, args ...string) ([]byte, error) {
					joined := strings.Join(args, " ")
					switch {
					case strings.Contains(joined, "/commits/"):
						// Malformed committer date: GH.Tags takes the first
						// 10 bytes verbatim, so this becomes an invalid
						// (non-YYYY-MM-DD) Milestone.Date — Valid() must
						// catch it before anything is appended.
						return []byte("not-a-real-date\n"), nil
					case strings.Contains(joined, "/tags"):
						return []byte("v1.0.0\tdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
					case strings.Contains(joined, "/pulls"):
						return []byte(""), nil
					}
					return nil, fmt.Errorf("unexpected args %v", args)
				},
				MaxPerRepo: milestones.DefaultMax,
			}
		}
		defer func() { newMilestonesGH = orig }()

		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/head", func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
		mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/entries", func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
		mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/append", func(w http.ResponseWriter, r *http.Request) {
			fmt.Println("APPEND CALLED — this must never happen")
		})
		ts := httptest.NewServer(mux)
		defer ts.Close()
		loginTo(t, ts.URL, "vicky@keymail.dev")

		runLedgerMilestonesAccrue([]string{
			"-app", "platform", "-account", apiTestAccount,
			"-repos", "acme/demo", "-overlay", "", "-yes",
		})
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestRunLedgerMilestonesAccrueRefusesInvalidPendingBeforeAppending", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_MILESTONES_INVALID_PENDING=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("accrue with an invalid pending milestone succeeded; output:\n%s", out)
	}
	if strings.Contains(string(out), "APPEND CALLED") {
		t.Fatalf("append door was called before validation refused the run:\n%s", out)
	}
	if !strings.Contains(string(out), "is invalid, refusing the whole run") {
		t.Fatalf("output = %s, want the validation-refusal message naming the invalid item", out)
	}
}

// TestLedgerUsageListsMilestones: the usage text is the only discovery
// surface a verb has, and a sub-verb missing from it is a sub-verb nobody
// finds.
func TestLedgerUsageListsMilestones(t *testing.T) {
	if !strings.Contains(ledgerUsage, "milestones accrue") {
		t.Fatalf("ledgerUsage does not list the milestones sub-verb:\n%s", ledgerUsage)
	}
}

// fakeMilestonesLedger is a minimal, STATEFUL in-memory chain for the
// milestones ledger: it really appends and really answers the entries door
// from what it holds, so a test can run runLedgerMilestonesAccrue twice in
// a row and see the second run read what the first run wrote — end-to-end
// evidence for the plan's own "Done when" bar ("a second accrue over the
// same fixtures yields zero pending milestones").
type fakeMilestonesLedger struct {
	mu      sync.Mutex
	entries []ledger.Step // append order; last is HEAD
}

func (f *fakeMilestonesLedger) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/head", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.entries) == 0 {
			http.NotFound(w, r)
			return
		}
		last := f.entries[len(f.entries)-1]
		json.NewEncoder(w).Encode(ledger.Head{
			Schema: ledger.Schema, HeadKey: last.Key, HeadSHA256: last.SHA256, Count: len(f.entries),
		})
	})
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/entries", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.entries) == 0 {
			http.NotFound(w, r)
			return
		}
		steps := make([]ledger.Step, 0, len(f.entries))
		for i := len(f.entries) - 1; i >= 0; i-- {
			steps = append(steps, f.entries[i])
		}
		json.NewEncoder(w).Encode(map[string]any{"entries": steps, "next": nil, "count": len(steps)})
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/milestones/append", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body struct {
			Payload json.RawMessage `json:"payload"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		var prevKey, prevSHA string
		if len(f.entries) > 0 {
			last := f.entries[len(f.entries)-1]
			prevKey, prevSHA = last.Key, last.SHA256
		}
		e := ledger.Entry{
			Schema: ledger.Schema, Ledger: milestonesLedgerName, Writer: "vicky@keymail.dev",
			TS: time.Now().UTC().Format(time.RFC3339), Payload: body.Payload,
			PrevKey: prevKey, PrevSHA256: prevSHA,
		}
		eb, _ := json.Marshal(e)
		sha := ledger.SHA256Hex(eb)
		key := ledger.EntryKey(apiTestAccount, "platform", milestonesLedgerName, e.TS, sha)
		f.entries = append(f.entries, ledger.Step{Key: key, SHA256: sha, Entry: e})
		json.NewEncoder(w).Encode(map[string]any{"count": len(f.entries), "sha256": sha})
	})
	return mux
}

// TestRunLedgerMilestonesAccrueSecondRunIsEmpty is the CLI-level version of
// the plan's "Done when" bar: with the SAME fake gh fixtures, a second
// accrue run over a chain the first run actually wrote to finds nothing
// pending — proof that SeenIDs re-walking the chain (not any local state)
// is what makes accrue idempotent.
func TestRunLedgerMilestonesAccrueSecondRunIsEmpty(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	stubMilestonesGH(t)

	fake := &fakeMilestonesLedger{}
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	args := []string{"-app", "platform", "-account", apiTestAccount, "-repos", "acme/demo", "-overlay", "", "-yes"}

	buf1 := captureStdout(t)
	runLedgerMilestonesAccrue(args)
	if !strings.Contains(buf1.String(), "appended 1 milestone") {
		t.Fatalf("first run stdout = %q, want it to append 1 milestone", buf1.String())
	}

	buf2 := captureStdout(t)
	runLedgerMilestonesAccrue(args)
	if !strings.Contains(buf2.String(), "nothing pending") {
		t.Fatalf("second run stdout = %q, want \"nothing pending\" (idempotent re-run against what run 1 actually wrote)", buf2.String())
	}
}

// TestLedgerScanSeedsFromHeadCursor pins the fix for the HEAD-then-zero-
// cursor race. The scan reads HEAD, then walks FROM HEAD'S OWN CURSOR — not
// from the zero cursor, which would make the read door start at whatever
// HEAD says NOW. A chain that grows between the two reads would otherwise be
// walked from a newer head, the walk would account for more entries than the
// HEAD it is checked against claimed, and the refusal would say "the chain
// read is incomplete" about a read that was, if anything, too complete.
func TestLedgerScanSeedsFromHeadCursor(t *testing.T) {
	headKey := "ledgers/bab/titogo/milestones/entries/head.json"
	headSHA := strings.Repeat("a", 64)

	var gotFrom, gotFromSHA string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/bab/titogo/ledgers/milestones/head", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(ledger.Head{Schema: ledger.Schema, HeadKey: headKey, HeadSHA256: headSHA, Count: 1})
	})
	mux.HandleFunc("GET /api/cli/apps/bab/titogo/ledgers/milestones/entries", func(w http.ResponseWriter, r *http.Request) {
		gotFrom, gotFromSHA = r.URL.Query().Get("from"), r.URL.Query().Get("from_sha256")
		step := ledger.Step{Key: headKey, SHA256: headSHA, Entry: ledger.Entry{
			Schema: ledger.Schema, Ledger: "milestones", Payload: json.RawMessage(`{"id":"tag:a/b:v1"}`)}}
		json.NewEncoder(w).Encode(map[string]any{"entries": []ledger.Step{step}, "next": nil, "count": 1})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	s := newTestSession(ts.URL)
	var visited []string
	if err := s.ledgerScan(context.Background(), "bab", "titogo", "milestones", 10000,
		func(st ledger.Step) error { visited = append(visited, st.Key); return nil }); err != nil {
		t.Fatal(err)
	}
	if gotFrom != headKey || gotFromSHA != headSHA {
		t.Fatalf("first page requested from=%q/%q, want HEAD's own cursor %q/%q", gotFrom, gotFromSHA, headKey, headSHA)
	}
	if len(visited) != 1 || visited[0] != headKey {
		t.Fatalf("visited = %v, want the one entry the door served", visited)
	}
}

// TestLedgerScanRefusesShortWalk: the generalised helper keeps the check
// every accrual tool depends on — a walk that accounted for fewer entries
// than HEAD claims is a hard error naming both counts, never a partial scan
// a caller might dedup against.
func TestLedgerScanRefusesShortWalk(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/bab/titogo/ledgers/carbon/head", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(ledger.Head{Schema: ledger.Schema,
			HeadKey: "ledgers/bab/titogo/carbon/entries/head.json", HeadSHA256: strings.Repeat("a", 64), Count: 4})
	})
	mux.HandleFunc("GET /api/cli/apps/bab/titogo/ledgers/carbon/entries", func(w http.ResponseWriter, r *http.Request) {
		step := ledger.Step{Key: "ledgers/bab/titogo/carbon/entries/head.json", SHA256: strings.Repeat("a", 64),
			Entry: ledger.Entry{Schema: ledger.Schema, Ledger: "carbon", Payload: json.RawMessage(`{"period_start":"2026-08-01"}`)}}
		json.NewEncoder(w).Encode(map[string]any{"entries": []ledger.Step{step}, "next": nil, "count": 1})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	visited := 0
	err := newTestSession(ts.URL).ledgerScan(context.Background(), "bab", "titogo", "carbon", 10000,
		func(ledger.Step) error { visited++; return nil })
	if err == nil {
		t.Fatal("want a hard error when the walk comes up short of HEAD's count, got nil")
	}
	if !strings.Contains(err.Error(), "walked 1") || !strings.Contains(err.Error(), "HEAD claims 4") {
		t.Fatalf("error = %v, want it to name both counts", err)
	}
}

// TestLedgerEntriesMaxFollowsTheByteBudget: the client's response ceiling is
// derived from the SAME budget the server pages by. Two numbers that must
// agree and are written twice drift; this is the one that would silently
// turn a legitimate page into an "unreadable response".
func TestLedgerEntriesMaxFollowsTheByteBudget(t *testing.T) {
	if ledgerEntriesMax <= ledger.MaxWalkBytes {
		t.Fatalf("ledgerEntriesMax = %d, must exceed the %d page budget plus envelope room",
			ledgerEntriesMax, ledger.MaxWalkBytes)
	}
	if ledgerEntriesMax != ledger.MaxWalkBytes+1<<20 {
		t.Fatalf("ledgerEntriesMax = %d, want the byte budget plus 1 MiB of envelope", ledgerEntriesMax)
	}
}

// ---- Task 3: carlos ledger carbon accrue ----

const testCarbonSource = "ada-stargazing"

// setCarbonSourceEnv pins the source label to a fixed, known value so a test
// can seed a fake chain with "this source's" own periods — carbon.SourceLabel
// reads $CARLOS_LEDGER_SOURCE before ever touching a salt file.
func setCarbonSourceEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CARLOS_LEDGER_SOURCE_FILE", filepath.Join(t.TempDir(), "ledger-source"))
	t.Setenv("CARLOS_LEDGER_SOURCE", testCarbonSource)
}

// noPromptsStoreEnv points $CARLOS_PROMPTS_DIR at an empty, never-initialised
// temp directory — store.Exists() false, check's "n/a" gate (design decision
// 10) — so a runLedgerCheck test that only cares about the carbon/
// contributors lines gets a deterministic prompts row regardless of what
// this machine's own real ~/.carlos/prompts happens to hold.
func noPromptsStoreEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CARLOS_PROMPTS_DIR", filepath.Join(t.TempDir(), "prompts"))
}

// writeCarbonTranscriptLine writes one minimal assistant-message JSONL line
// at path, creating parent directories, and stamps the file's mtime to
// day+10:00 UTC.
func writeCarbonTranscriptLine(t *testing.T, path, day, sessionID, msgID string, outputTokens int64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"sessionId":%q,"message":{"id":%q,"usage":{"input_tokens":5,"output_tokens":%d,"cache_creation_input_tokens":2,"cache_read_input_tokens":3}}}`+"\n",
		day+"T10:00:00Z", sessionID, msgID, outputTokens)
	if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	when, err := time.Parse("2006-01-02", day)
	if err != nil {
		t.Fatal(err)
	}
	when = when.Add(10 * time.Hour)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

// mustCarbonPayload builds and marshals a valid carbon payload for seeding a
// fake chain in tests, failing the test on any BuildPayload error.
func mustCarbonPayload(t *testing.T, start, end, source string, outputTokens int64) json.RawMessage {
	t.Helper()
	p, err := carbon.BuildPayload(
		carbon.Usage{Sessions: 1, OutputTokens: outputTokens, FreshInputTokens: 10, CacheReadTokens: 10},
		carbon.Period{Start: start, End: end}, source, carbon.BasisMeasured, "")
	if err != nil {
		t.Fatalf("mustCarbonPayload(%s..%s, %s): %v", start, end, source, err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeCarbonLedger is a minimal, stateful in-memory carbon chain — the same
// shape as fakeMilestonesLedger, generalized to accept pre-seeded entries so
// watermark and overlap tests can set up "this source already published X"
// without a real accrue run.
type fakeCarbonLedger struct {
	mu       sync.Mutex
	entries  []ledger.Step
	appended []string // raw payload JSON, one per successful append through the handler
}

func newFakeCarbonLedger(t *testing.T, seedPayloads ...json.RawMessage) *fakeCarbonLedger {
	t.Helper()
	f := &fakeCarbonLedger{}
	for _, p := range seedPayloads {
		f.appendRaw(p)
	}
	return f
}

func (f *fakeCarbonLedger) appendRaw(payload json.RawMessage) ledger.Step {
	var prevKey, prevSHA string
	if len(f.entries) > 0 {
		last := f.entries[len(f.entries)-1]
		prevKey, prevSHA = last.Key, last.SHA256
	}
	e := ledger.Entry{
		Schema: ledger.Schema, Ledger: carbonLedgerName, Writer: "vicky@keymail.dev",
		TS: time.Now().UTC().Format(time.RFC3339), Payload: payload,
		PrevKey: prevKey, PrevSHA256: prevSHA,
	}
	eb, _ := json.Marshal(e)
	sha := ledger.SHA256Hex(eb)
	key := ledger.EntryKey(apiTestAccount, "platform", carbonLedgerName, e.TS, sha)
	step := ledger.Step{Key: key, SHA256: sha, Entry: e}
	f.entries = append(f.entries, step)
	return step
}

func (f *fakeCarbonLedger) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/carbon/head", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.entries) == 0 {
			http.NotFound(w, r)
			return
		}
		last := f.entries[len(f.entries)-1]
		json.NewEncoder(w).Encode(ledger.Head{
			Schema: ledger.Schema, HeadKey: last.Key, HeadSHA256: last.SHA256, Count: len(f.entries),
		})
	})
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/carbon/entries", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.entries) == 0 {
			http.NotFound(w, r)
			return
		}
		steps := make([]ledger.Step, 0, len(f.entries))
		for i := len(f.entries) - 1; i >= 0; i-- {
			steps = append(steps, f.entries[i])
		}
		json.NewEncoder(w).Encode(map[string]any{"entries": steps, "next": nil, "count": len(steps)})
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/carbon/append", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body struct {
			Payload json.RawMessage `json:"payload"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		f.appendRaw(body.Payload)
		f.appended = append(f.appended, string(body.Payload))
		json.NewEncoder(w).Encode(map[string]any{"count": len(f.entries), "sha256": f.entries[len(f.entries)-1].SHA256})
	})
	return mux
}

// TestRunLedgerCarbonAccrueRequiresApp: -app names which app's chain this
// is, and there is no default — refused BEFORE resolving a source label or
// a session, asserted in a subprocess for log.Fatal's own reason
// (TestRunLedgerMilestonesAccrueRequiresApp).
func TestRunLedgerCarbonAccrueRequiresApp(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CARBON_NO_APP") == "1" {
		runLedgerCarbonAccrue([]string{})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestRunLedgerCarbonAccrueRequiresApp", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CARBON_NO_APP=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("carbon accrue with no -app succeeded; output:\n%s", out)
	}
	if !strings.Contains(string(out), "usage: carlos ledger carbon accrue -app") {
		t.Fatalf("output = %s, want the usage line naming -app", out)
	}
	if strings.Contains(string(out), "carlos auth login") {
		t.Fatalf("output = %s, want the -app refusal, not a session error", out)
	}
}

// TestCarbonAccrueDryRunWritesNothing: -dry-run reads the chain and local
// transcripts and prints the row, but the append door must never be called.
func TestCarbonAccrueDryRunWritesNothing(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t)

	dir := t.TempDir()
	writeCarbonTranscriptLine(t, filepath.Join(dir, "proj", "s1.jsonl"), "2026-07-01", "sess-1", "msg-1", 1000)

	fake := newFakeCarbonLedger(t)
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerCarbonAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-transcripts", dir, "-from", "2026-07-01", "-to", "2026-07-01", "-dry-run",
	})
	out := buf.String()

	if len(fake.appended) != 0 {
		t.Fatalf("append door called under -dry-run: %v", fake.appended)
	}
	if !strings.Contains(out, "-dry-run:") {
		t.Fatalf("stdout = %q, want the dry-run summary line", out)
	}
	if !strings.Contains(out, "2026-07-01..2026-07-01") {
		t.Fatalf("stdout = %q, want the printed row to name the period", out)
	}
}

// TestCarbonAccrueContinuesFromThisSourcesWatermark: with no -from, the next
// period_start is the day after THIS source's newest already-published
// period_end (NextStart) — not the day the operator happens to run on.
func TestCarbonAccrueContinuesFromThisSourcesWatermark(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t)

	dir := t.TempDir()
	writeCarbonTranscriptLine(t, filepath.Join(dir, "proj", "s1.jsonl"), "2026-07-28", "sess-1", "msg-1", 500)

	fake := newFakeCarbonLedger(t, mustCarbonPayload(t, "2026-07-25", "2026-07-27", testCarbonSource, 42))
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerCarbonAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-transcripts", dir, "-to", "2026-07-28", "-yes",
	})
	out := buf.String()

	if len(fake.appended) != 1 {
		t.Fatalf("appended %d entries, want 1: %v", len(fake.appended), fake.appended)
	}
	var got carbon.Payload
	if err := json.Unmarshal([]byte(fake.appended[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got.PeriodStart != "2026-07-28" || got.PeriodEnd != "2026-07-28" {
		t.Fatalf("appended period = %s..%s, want 2026-07-28..2026-07-28 (the day after the watermark's 2026-07-27)", got.PeriodStart, got.PeriodEnd)
	}
	if !strings.Contains(out, "appended carbon 2026-07-28..2026-07-28") {
		t.Fatalf("stdout = %q, want the appended summary line", out)
	}
}

// TestCarbonAccrueIgnoresAnotherSourcesWatermark: a period published by a
// DIFFERENT source must never move THIS source's watermark, and must never
// trigger the overlap refusal either — ruling 5, and "Periods ignores other
// sources" from plan step 5. At genesis for this source, period_start falls
// back to the earliest local transcript day regardless of what another
// source already published, and the other source's period is seeded to
// OVERLAP that day, so a leak into either check would fail this test.
func TestCarbonAccrueIgnoresAnotherSourcesWatermark(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t)

	dir := t.TempDir()
	writeCarbonTranscriptLine(t, filepath.Join(dir, "proj", "s1.jsonl"), "2026-07-20", "sess-1", "msg-1", 700)

	// A different source's period, deliberately OVERLAPPING the window this
	// run is about to propose (2026-07-20..2026-07-20) — proving two things
	// at once: if it leaked into this source's watermark, period_start
	// would come out after 2026-07-20 and the run would find nothing to
	// accrue; if it leaked into the overlap refusal (step 5), the run would
	// log.Fatal instead of appending. Neither may happen — Periods() only
	// ever returns THIS source's own periods.
	fake := newFakeCarbonLedger(t, mustCarbonPayload(t, "2026-07-19", "2026-07-21", "bea-foraging", 99))
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerCarbonAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-transcripts", dir, "-to", "2026-07-20", "-yes",
	})
	out := buf.String()

	if len(fake.appended) != 1 {
		t.Fatalf("appended %d entries, want 1: %v", len(fake.appended), fake.appended)
	}
	var got carbon.Payload
	if err := json.Unmarshal([]byte(fake.appended[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got.PeriodStart != "2026-07-20" {
		t.Fatalf("appended period_start = %s, want 2026-07-20 (the earliest local transcript day, ignoring the other source's later watermark)", got.PeriodStart)
	}
	if !strings.Contains(out, "appended carbon 2026-07-20..2026-07-20") {
		t.Fatalf("stdout = %q, want the appended summary line", out)
	}
}

// TestCarbonAccrueRefusesOverlappingPeriod: a proposed period intersecting
// one this source already published is refused, naming both periods — and
// the refusal happens BEFORE any transcript scanning (an unreachable
// -transcripts path here must not matter).
func TestCarbonAccrueRefusesOverlappingPeriod(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CARBON_OVERLAP") == "1" {
		useTempCredentials(t)
		clearDeploymentEnv(t)
		setCarbonSourceEnv(t)

		fake := newFakeCarbonLedger(t, mustCarbonPayload(t, "2026-07-25", "2026-07-27", testCarbonSource, 42))
		ts := httptest.NewServer(fake.handler())
		defer ts.Close()
		loginTo(t, ts.URL, "vicky@keymail.dev")

		runLedgerCarbonAccrue([]string{
			"-app", "platform", "-account", apiTestAccount,
			"-transcripts", filepath.Join(t.TempDir(), "does-not-exist"),
			"-from", "2026-07-26", "-to", "2026-07-28", "-yes",
		})
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestCarbonAccrueRefusesOverlappingPeriod", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CARBON_OVERLAP=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("overlapping accrue succeeded; output:\n%s", out)
	}
	want := "refusing to append 2026-07-26..2026-07-28: it overlaps 2026-07-25..2026-07-27 already published by this source (ada-stargazing)"
	if !strings.Contains(string(out), want) {
		t.Fatalf("output = %s, want it to contain %q", out, want)
	}
}

// TestCarbonAccrueNothingToAccrueExitsClean: when the auto-computed
// period_start lands after period_end, the run says so and exits 0 —
// appending nothing and never touching local transcripts (an unreachable
// -transcripts path here must not matter either).
func TestCarbonAccrueNothingToAccrueExitsClean(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t)

	fake := newFakeCarbonLedger(t, mustCarbonPayload(t, "2026-07-01", "2026-07-05", testCarbonSource, 42))
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerCarbonAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-transcripts", filepath.Join(t.TempDir(), "does-not-exist"),
		"-to", "2026-07-05", "-yes",
	})
	out := buf.String()

	if len(fake.appended) != 0 {
		t.Fatalf("append door called when nothing was pending: %v", fake.appended)
	}
	if !strings.Contains(out, "nothing to accrue — this source's chain is current through 2026-07-05") {
		t.Fatalf("stdout = %q, want the nothing-to-accrue line naming 2026-07-05", out)
	}
}

// TestCarbonAccrueRefusesUnaccountableChainEntry: an entry that doesn't
// parse as a carbon row is a hard error naming the key — all-or-nothing
// chain accounting, and it fires at the chain-scan step, before -from/-to
// or transcripts are even considered.
func TestCarbonAccrueRefusesUnaccountableChainEntry(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CARBON_BADENTRY") == "1" {
		useTempCredentials(t)
		clearDeploymentEnv(t)
		setCarbonSourceEnv(t)

		fake := newFakeCarbonLedger(t, json.RawMessage(`{"not":"a carbon row"}`))
		ts := httptest.NewServer(fake.handler())
		defer ts.Close()
		loginTo(t, ts.URL, "vicky@keymail.dev")

		runLedgerCarbonAccrue([]string{
			"-app", "platform", "-account", apiTestAccount,
			"-transcripts", filepath.Join(t.TempDir(), "does-not-exist"), "-yes",
		})
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestCarbonAccrueRefusesUnaccountableChainEntry", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CARBON_BADENTRY=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("accrue over an unaccountable chain entry succeeded; output:\n%s", out)
	}
	if !strings.Contains(string(out), "is not a carbon row this tool can account for") {
		t.Fatalf("output = %s, want the unaccountable-entry refusal", out)
	}
}

// TestCarbonAccrueWarnsWhenTranscriptsWerePruned: when this source's
// watermark is older than the oldest transcript still on the machine, the
// gap between them is printed loudly — the days in between are gone and can
// only be published with -extrapolated.
func TestCarbonAccrueWarnsWhenTranscriptsWerePruned(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t)

	dir := t.TempDir()
	// Only a 2026-07-10 transcript survives; the watermark resumes at
	// 2026-07-06 (the day after the seeded period's 2026-07-05), so
	// 2026-07-06..2026-07-09 is a gap this machine can no longer see.
	writeCarbonTranscriptLine(t, filepath.Join(dir, "proj", "s1.jsonl"), "2026-07-10", "sess-1", "msg-1", 300)

	fake := newFakeCarbonLedger(t, mustCarbonPayload(t, "2026-07-01", "2026-07-05", testCarbonSource, 42))
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerCarbonAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-transcripts", dir, "-to", "2026-07-10", "-yes",
	})
	out := buf.String()

	want := "warning: this source's chain is current through 2026-07-05, but the oldest transcript still on this machine is 2026-07-10 — the days between are gone from here and can only be published with -extrapolated"
	if !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want it to contain %q", out, want)
	}
	if len(fake.appended) != 1 {
		t.Fatalf("appended %d entries, want 1 (the warning does not stop the run): %v", len(fake.appended), fake.appended)
	}
}

// TestCarbonAccrueExtrapolatedRequiresNote: an -extrapolated row with no
// note (or a blank one) is refused — an estimate with no stated method is a
// number pretending to be a measurement.
func TestCarbonAccrueExtrapolatedRequiresNote(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CARBON_EXTRAPOLATED_NOTE") == "1" {
		useTempCredentials(t)
		clearDeploymentEnv(t)
		setCarbonSourceEnv(t)

		row := filepath.Join(t.TempDir(), "row.json")
		if err := os.WriteFile(row, []byte(`{"period_start":"2026-07-01","period_end":"2026-07-02","sessions":1,"output_tokens":10,"fresh_input_tokens":1,"cache_read_tokens":1,"note":"   "}`), 0o644); err != nil {
			t.Fatal(err)
		}

		runLedgerCarbonAccrue([]string{
			"-app", "platform", "-account", apiTestAccount, "-extrapolated", row, "-yes",
		})
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestCarbonAccrueExtrapolatedRequiresNote", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CARBON_EXTRAPOLATED_NOTE=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("-extrapolated with a blank note succeeded; output:\n%s", out)
	}
	if !strings.Contains(string(out), "note is required and must be non-empty") {
		t.Fatalf("output = %s, want the required-note refusal", out)
	}
}

// TestCarbonAccrueExtrapolatedRejectsUnknownField: the -extrapolated row is
// a strict parse (DisallowUnknownFields) — a typo'd key is the operator's
// mistake to see, not a silently-ignored field.
func TestCarbonAccrueExtrapolatedRejectsUnknownField(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CARBON_EXTRAPOLATED_UNKNOWN") == "1" {
		useTempCredentials(t)
		clearDeploymentEnv(t)
		setCarbonSourceEnv(t)

		row := filepath.Join(t.TempDir(), "row.json")
		if err := os.WriteFile(row, []byte(`{"period_start":"2026-07-01","period_end":"2026-07-02","sessions":1,"output_tokens":10,"fresh_input_tokens":1,"cache_read_tokens":1,"note":"backfilled by hand","basis":"measured"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		runLedgerCarbonAccrue([]string{
			"-app", "platform", "-account", apiTestAccount, "-extrapolated", row, "-yes",
		})
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestCarbonAccrueExtrapolatedRejectsUnknownField", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CARBON_EXTRAPOLATED_UNKNOWN=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("-extrapolated with an unknown field succeeded; output:\n%s", out)
	}
	if !strings.Contains(string(out), "not a valid extrapolated row") {
		t.Fatalf("output = %s, want the strict-parse refusal", out)
	}
}

// TestCarbonAccrueGeneratesSourceLabelOnce: with no -source and no
// $CARLOS_LEDGER_SOURCE, the first run generates the salt file and the
// second run reuses it — the same label both times.
func TestCarbonAccrueGeneratesSourceLabelOnce(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	saltFile := filepath.Join(t.TempDir(), "ledger-source")
	t.Setenv("CARLOS_LEDGER_SOURCE_FILE", saltFile)
	t.Setenv("CARLOS_LEDGER_SOURCE", "")

	fake := newFakeCarbonLedger(t)
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	if _, err := os.Stat(saltFile); err == nil {
		t.Fatal("salt file already exists before the first run")
	}

	emptyTranscripts := t.TempDir()

	buf1 := captureStdout(t)
	runLedgerCarbonAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-transcripts", emptyTranscripts,
		"-from", "2026-07-01", "-to", "2026-07-01", "-dry-run",
	})
	out1 := buf1.String()

	first, err := os.ReadFile(saltFile)
	if err != nil {
		t.Fatalf("salt file was not created by the first run: %v", err)
	}

	buf2 := captureStdout(t)
	runLedgerCarbonAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-transcripts", emptyTranscripts,
		"-from", "2026-07-01", "-to", "2026-07-01", "-dry-run",
	})
	out2 := buf2.String()

	second, err := os.ReadFile(saltFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("salt file changed between runs: %q vs %q", first, second)
	}

	line1 := firstLine(out1, "source: ")
	line2 := firstLine(out2, "source: ")
	if line1 == "" || line1 != line2 {
		t.Fatalf("source label differs across runs: run 1 = %q, run 2 = %q", out1, out2)
	}
}

// firstLine returns the first line of s that starts with prefix, or "".
func firstLine(s, prefix string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

// TestRunLedgerCarbonAccrueRefusesInvalidSourceFlag: -source is checked
// against the same name-pair shape $CARLOS_LEDGER_SOURCE already gets
// (carbon.ValidSourceLabel) — a typo must be refused here, at step 1,
// rather than silently accepted as a brand-new source with no overlap
// protection of its own (it would otherwise only ever meet Payload's laxer
// wire-shape allowlist). Two malformed shapes: a character labelRe forbids,
// and a single word with no hyphen.
func TestRunLedgerCarbonAccrueRefusesInvalidSourceFlag(t *testing.T) {
	for _, tc := range []struct {
		name string
		bad  string
	}{
		{"badchar", "not_valid!"},
		{"nohyphen", "foo"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			envVar := "CARLOS_TEST_LEDGER_CARBON_BAD_SOURCE_" + tc.name
			if os.Getenv(envVar) == "1" {
				useTempCredentials(t)
				clearDeploymentEnv(t)
				t.Setenv("CARLOS_LEDGER_SOURCE_FILE", filepath.Join(t.TempDir(), "ledger-source"))
				t.Setenv("CARLOS_LEDGER_SOURCE", "")

				runLedgerCarbonAccrue([]string{"-app", "platform", "-source", tc.bad, "-dry-run"})
				return
			}

			cmd := exec.Command(os.Args[0], "-test.run=TestRunLedgerCarbonAccrueRefusesInvalidSourceFlag/"+tc.name, "-test.v")
			cmd.Env = append(os.Environ(), envVar+"=1")
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("-source %q succeeded; output:\n%s", tc.bad, out)
			}
			if !strings.Contains(string(out), "is not a name-pair label like ada-stargazing") {
				t.Fatalf("output = %s, want the invalid -source refusal", out)
			}
		})
	}
}

// TestCarbonAccrueScanStartsFromResolvedPeriodStart: a routine watermark-
// continuation run must scan from period_start's own day, not from the
// zero Time — otherwise every accrual re-reads the machine's whole local
// transcript archive, which is both wasted work and what makes
// MaxTranscriptFiles reachable by archive size rather than by anything the
// accrual actually needed.
//
// Proven behaviorally: "stale.jsonl" carries a message TIMESTAMPED inside
// the proposed period (2026-07-06) but its file MTIME is stamped a month
// earlier. ScanTranscripts skips a file by mtime BEFORE ever reading it, so
// if the scan's `from` really is period_start (not zero), this file's 9999
// tokens must never reach the sum — only "recent.jsonl"'s 500 should.
func TestCarbonAccrueScanStartsFromResolvedPeriodStart(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t)

	dir := t.TempDir()
	recent := filepath.Join(dir, "proj", "recent.jsonl")
	writeCarbonTranscriptLine(t, recent, "2026-07-06", "sess-recent", "msg-recent", 500)

	stale := filepath.Join(dir, "proj", "stale.jsonl")
	writeCarbonTranscriptLine(t, stale, "2026-07-06", "sess-stale", "msg-stale", 9999)
	oldMtime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(stale, oldMtime, oldMtime); err != nil {
		t.Fatal(err)
	}

	fake := newFakeCarbonLedger(t, mustCarbonPayload(t, "2026-07-01", "2026-07-05", testCarbonSource, 42))
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerCarbonAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-transcripts", dir, "-to", "2026-07-06", "-yes",
	})
	_ = buf.String()

	if len(fake.appended) != 1 {
		t.Fatalf("appended %d entries, want 1: %v", len(fake.appended), fake.appended)
	}
	var got carbon.Payload
	if err := json.Unmarshal([]byte(fake.appended[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got.OutputTokens != 500 {
		t.Fatalf("appended output_tokens = %d, want 500 — the stale-mtime file (9999 tokens) should have been skipped by the scan's from bound before it was ever read, not merely filtered after reading", got.OutputTokens)
	}
}

// TestCarbonAccrueRefusesMalformedFromBeforeNothingToAccrue pins the
// 596e209 self-review fix: "-from banana" sorts lexicographically AFTER a
// normal YYYY-MM-DD period_end ('b' > '2' in ASCII), so before that fix it
// would trip the periodStart > periodEnd comparison first and be silently
// misreported as "nothing to accrue" rather than refused as malformed.
func TestCarbonAccrueRefusesMalformedFromBeforeNothingToAccrue(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CARBON_BAD_FROM") == "1" {
		useTempCredentials(t)
		clearDeploymentEnv(t)
		setCarbonSourceEnv(t)

		fake := newFakeCarbonLedger(t)
		ts := httptest.NewServer(fake.handler())
		defer ts.Close()
		loginTo(t, ts.URL, "vicky@keymail.dev")

		runLedgerCarbonAccrue([]string{
			"-app", "platform", "-account", apiTestAccount,
			"-transcripts", filepath.Join(t.TempDir(), "does-not-exist"),
			"-from", "banana", "-to", "2026-07-05", "-yes",
		})
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestCarbonAccrueRefusesMalformedFromBeforeNothingToAccrue", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CARBON_BAD_FROM=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("-from banana succeeded; output:\n%s", out)
	}
	if strings.Contains(string(out), "nothing to accrue") {
		t.Fatalf("output = %s, want a format refusal, not the nothing-to-accrue message", out)
	}
	if !strings.Contains(string(out), "not a YYYY-MM-DD UTC day") {
		t.Fatalf("output = %s, want the malformed-date refusal", out)
	}
}

// ---- Task 5: carlos ledger contributors accrue ----

// loginFromArgs pulls the login a `gh api users/<login> --jq ...` call
// named, out of the args GH.User builds — the fake Run functions below use
// it so a users/ response echoes back the login it was asked about.
func loginFromArgs(args []string) string {
	for _, a := range args {
		if strings.HasPrefix(a, "users/") {
			return strings.TrimPrefix(a, "users/")
		}
	}
	return ""
}

// fakeContributorsRun answers contributors' two gh call shapes — a commits
// page and a user profile — from a small, fixed fixture: one login
// (paulca) with two commits, one plain and one carrying a Claude Fable 5
// AI trailer. This is the SAME shape contributorsFixtureRows() below
// documents as what Aggregate produces from it, so a test can seed a fake
// chain's head with exactly what a fresh collect against this fixture will
// produce.
func fakeContributorsRun(t *testing.T) func(ctx context.Context, args ...string) ([]byte, error) {
	t.Helper()
	return func(ctx context.Context, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "/commits?"):
			return []byte(
				`{"sha":"c1","login":"paulca","bot":false,"trailers":[]}` + "\n" +
					`{"sha":"c2","login":"paulca","bot":false,"trailers":["Co-Authored-By: Claude Fable 5 <noreply@anthropic.com>"]}` + "\n",
			), nil
		case strings.Contains(joined, "users/"):
			login := loginFromArgs(args)
			return []byte(fmt.Sprintf(
				`{"login":%q,"name":"Paul Campbell","bio":"builds things","html_url":"https://github.com/paulca","avatar_url":"https://avatars.githubusercontent.com/u/1"}`,
				login)), nil
		}
		return nil, fmt.Errorf("fakeContributorsRun: unexpected args %v", args)
	}
}

// contributorsFixtureRows is exactly what Aggregate produces from
// fakeContributorsRun's fixture over -repos acme/demo: gh:paulca counted
// once per commit (2), ai:claude-fable-5 counted once (the trailer appears
// on one of the two commits) — sorted commits desc, matching Aggregate's
// own published order.
func contributorsFixtureRows() []contributors.Contributor {
	return []contributors.Contributor{
		{ID: "gh:paulca", Kind: "human", Name: "Paul Campbell", Bio: "builds things", Commits: 2,
			URL: "https://github.com/paulca", Avatar: "https://avatars.githubusercontent.com/u/1"},
		{ID: "ai:claude-fable-5", Kind: "ai", Name: "Claude Fable 5", Commits: 1, URL: contributors.DefaultAIURL},
	}
}

// fakeContributorsOversizeRun answers the same two call shapes with 60
// distinct human logins, each carrying a profile at every field's literal
// structural cap — the SAME worst case
// internal/ledger/contributors/contributors_test.go's own
// TestBuildPayloadRefusesOversizePayload proves crosses ledger.MaxPayload
// at 55 rows (Task 4's fix), not a second invented worst-case shape: this
// fixture just drives that same shape through the real collector path
// (gh Run -> Aggregate -> BuildPayload) instead of constructing a Payload
// by hand.
func fakeContributorsOversizeRun(t *testing.T) func(ctx context.Context, args ...string) ([]byte, error) {
	t.Helper()
	const n = 60
	name := strings.Repeat("N", contributors.MaxName)
	bio := strings.Repeat("B", contributors.MaxBio)
	url := "https://" + strings.Repeat("u", contributors.MaxURL-len("https://"))
	avatar := "https://" + strings.Repeat("a", contributors.MaxURL-len("https://"))
	return func(ctx context.Context, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "/commits?"):
			lines := make([]string, 0, n)
			for i := 0; i < n; i++ {
				lines = append(lines, fmt.Sprintf(`{"sha":"c%03d","login":"contrib%03d","bot":false,"trailers":[]}`, i, i))
			}
			return []byte(strings.Join(lines, "\n") + "\n"), nil
		case strings.Contains(joined, "users/"):
			login := loginFromArgs(args)
			return []byte(fmt.Sprintf(`{"login":%q,"name":%q,"bio":%q,"html_url":%q,"avatar_url":%q}`,
				login, name, bio, url, avatar)), nil
		}
		return nil, fmt.Errorf("fakeContributorsOversizeRun: unexpected args %v", args)
	}
}

// stubContributorsGH swaps the newContributorsGH seam for one built on run,
// so runLedgerContributorsAccrue never shells out to a real `gh` binary
// during a test — newMilestonesGH's own reason.
func stubContributorsGH(t *testing.T, run func(ctx context.Context, args ...string) ([]byte, error)) {
	t.Helper()
	orig := newContributorsGH
	newContributorsGH = func() *contributors.GH {
		return &contributors.GH{Run: run, MaxPerRepo: contributors.MaxCommitsPerRepo}
	}
	t.Cleanup(func() { newContributorsGH = orig })
}

// mustContributorsPayload builds and marshals a valid contributors payload
// for seeding a fake chain's head in tests, failing the test on any
// BuildPayload error — mustCarbonPayload's own shape.
func mustContributorsPayload(t *testing.T, rows []contributors.Contributor, repos []string, since, now time.Time) json.RawMessage {
	t.Helper()
	p, err := contributors.BuildPayload(rows, repos, since, now)
	if err != nil {
		t.Fatalf("mustContributorsPayload: %v", err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeContributorsLedger is a minimal, stateful in-memory contributors
// chain — fakeCarbonLedger's own shape, but serving only the /entries door:
// runLedgerContributorsAccrue never walks the whole chain (Architecture:
// this feed dedups on "is this snapshot different from the head one"), so
// it never calls /head either.
type fakeContributorsLedger struct {
	mu       sync.Mutex
	entries  []ledger.Step
	appended []string // raw payload JSON, one per successful append through the handler
}

func newFakeContributorsLedger(t *testing.T, seedPayloads ...json.RawMessage) *fakeContributorsLedger {
	t.Helper()
	f := &fakeContributorsLedger{}
	for _, p := range seedPayloads {
		f.appendRaw(p)
	}
	return f
}

func (f *fakeContributorsLedger) appendRaw(payload json.RawMessage) ledger.Step {
	var prevKey, prevSHA string
	if len(f.entries) > 0 {
		last := f.entries[len(f.entries)-1]
		prevKey, prevSHA = last.Key, last.SHA256
	}
	e := ledger.Entry{
		Schema: ledger.Schema, Ledger: contributorsLedgerName, Writer: "vicky@keymail.dev",
		TS: time.Now().UTC().Format(time.RFC3339), Payload: payload,
		PrevKey: prevKey, PrevSHA256: prevSHA,
	}
	eb, _ := json.Marshal(e)
	sha := ledger.SHA256Hex(eb)
	key := ledger.EntryKey(apiTestAccount, "platform", contributorsLedgerName, e.TS, sha)
	step := ledger.Step{Key: key, SHA256: sha, Entry: e}
	f.entries = append(f.entries, step)
	return step
}

func (f *fakeContributorsLedger) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/contributors/entries", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.entries) == 0 {
			http.NotFound(w, r)
			return
		}
		limit := 1
		if l := r.URL.Query().Get("limit"); l != "" {
			if n, err := strconv.Atoi(l); err == nil && n > 0 {
				limit = n
			}
		}
		steps := make([]ledger.Step, 0, limit)
		for i := len(f.entries) - 1; i >= 0 && len(steps) < limit; i-- {
			steps = append(steps, f.entries[i])
		}
		json.NewEncoder(w).Encode(map[string]any{"entries": steps, "next": nil, "count": len(steps)})
	})
	mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/contributors/append", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body struct {
			Payload json.RawMessage `json:"payload"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		f.appendRaw(body.Payload)
		f.appended = append(f.appended, string(body.Payload))
		json.NewEncoder(w).Encode(map[string]any{"count": len(f.entries), "sha256": f.entries[len(f.entries)-1].SHA256})
	})
	return mux
}

// TestRunLedgerContributorsAccrueRequiresApp: -app names which app's chain
// this is, and there is no default — refused BEFORE resolving a session,
// asserted in a subprocess for log.Fatal's own reason
// (TestRunLedgerMilestonesAccrueRequiresApp).
func TestRunLedgerContributorsAccrueRequiresApp(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CONTRIBUTORS_NO_APP") == "1" {
		runLedgerContributorsAccrue([]string{"-overlay", ""})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestRunLedgerContributorsAccrueRequiresApp", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CONTRIBUTORS_NO_APP=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("contributors accrue with no -app succeeded; output:\n%s", out)
	}
	if !strings.Contains(string(out), "usage: carlos ledger contributors accrue -app") {
		t.Fatalf("output = %s, want the usage line naming -app", out)
	}
	if strings.Contains(string(out), "carlos auth login") {
		t.Fatalf("output = %s, want the -app refusal, not a session error", out)
	}
}

// TestContributorsAccrueDryRunWritesNothing: -dry-run reads the head entry
// and collects, but the append door must never be called.
func TestContributorsAccrueDryRunWritesNothing(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	stubContributorsGH(t, fakeContributorsRun(t))

	fake := newFakeContributorsLedger(t) // genesis: no head yet
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerContributorsAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-repos", "acme/demo", "-overlay", "", "-dry-run",
	})
	out := buf.String()

	if len(fake.appended) != 0 {
		t.Fatalf("append door called under -dry-run: %v", fake.appended)
	}
	if !strings.Contains(out, "would be appended") {
		t.Fatalf("stdout = %q, want the dry-run summary line", out)
	}
	if !strings.Contains(out, "gh:paulca") {
		t.Fatalf("stdout = %q, want the printed table to list gh:paulca", out)
	}
}

// TestContributorsAccrueUnchangedSnapshotAppendsNothing: a head entry
// carrying EXACTLY what a fresh collect would produce (ignoring
// updated_at) must append nothing, and say so.
func TestContributorsAccrueUnchangedSnapshotAppendsNothing(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	stubContributorsGH(t, fakeContributorsRun(t))

	seed := mustContributorsPayload(t, contributorsFixtureRows(), []string{"acme/demo"}, time.Time{}, time.Now().Add(-time.Hour))
	fake := newFakeContributorsLedger(t, seed)
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerContributorsAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-repos", "acme/demo", "-overlay", "", "-yes",
	})
	out := buf.String()

	if len(fake.appended) != 0 {
		t.Fatalf("append door called for an unchanged snapshot: %v", fake.appended)
	}
	if !strings.Contains(out, "contributors unchanged (2 contributors) — nothing appended") {
		t.Fatalf("stdout = %q, want the unchanged message naming 2 contributors", out)
	}
}

// TestContributorsAccrueForceAppendsUnchangedSnapshot: -force appends even
// when the collected snapshot is unchanged from the head entry.
func TestContributorsAccrueForceAppendsUnchangedSnapshot(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	stubContributorsGH(t, fakeContributorsRun(t))

	seed := mustContributorsPayload(t, contributorsFixtureRows(), []string{"acme/demo"}, time.Time{}, time.Now().Add(-time.Hour))
	fake := newFakeContributorsLedger(t, seed)
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerContributorsAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-repos", "acme/demo", "-overlay", "", "-yes", "-force",
	})
	out := buf.String()

	if len(fake.appended) != 1 {
		t.Fatalf("appended %d entries under -force, want 1: %v", len(fake.appended), fake.appended)
	}
	if strings.Contains(out, "unchanged") {
		t.Fatalf("stdout = %q, want no unchanged message under -force", out)
	}
	if !strings.Contains(out, "appended 2 contributor") {
		t.Fatalf("stdout = %q, want the appended summary line", out)
	}
}

// TestContributorsAccrueAppendsOnCountChange: a head entry describing a
// DIFFERENT snapshot must append the freshly collected one.
func TestContributorsAccrueAppendsOnCountChange(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	stubContributorsGH(t, fakeContributorsRun(t))

	oldRows := []contributors.Contributor{
		{ID: "gh:someoneelse", Kind: "human", Name: "Someone Else", Commits: 5, URL: "https://github.com/someoneelse"},
	}
	seed := mustContributorsPayload(t, oldRows, []string{"acme/demo"}, time.Time{}, time.Now().Add(-time.Hour))
	fake := newFakeContributorsLedger(t, seed)
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerContributorsAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-repos", "acme/demo", "-overlay", "", "-yes",
	})
	out := buf.String()

	if len(fake.appended) != 1 {
		t.Fatalf("appended %d entries, want 1: %v", len(fake.appended), fake.appended)
	}
	var got contributors.Payload
	if err := json.Unmarshal([]byte(fake.appended[0]), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Contributors) != 2 {
		t.Fatalf("appended Contributors = %d, want 2 (the fresh collect, not the old 1-row snapshot)", len(got.Contributors))
	}
	if !strings.Contains(out, "appended 2 contributor") {
		t.Fatalf("stdout = %q, want the appended summary line", out)
	}
}

// TestContributorsAccrueRefusesOversizePayloadLocally: a collected snapshot
// whose marshalled bytes are at or over ledger.MaxPayload must be refused
// LOCALLY, before any append reaches the console — asserted in a
// subprocess so the process's own non-zero exit and refusal text are what
// the test checks, matching TestRunLedgerMilestonesAccrueRefusesInvalidPendingBeforeAppending's
// own pattern for a before-append refusal.
func TestContributorsAccrueRefusesOversizePayloadLocally(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CONTRIBUTORS_OVERSIZE") == "1" {
		useTempCredentials(t)
		clearDeploymentEnv(t)
		stubContributorsGH(t, fakeContributorsOversizeRun(t))

		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/contributors/entries", func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r) // genesis
		})
		mux.HandleFunc("POST /api/cli/apps/"+apiTestAccount+"/platform/ledgers/contributors/append", func(w http.ResponseWriter, r *http.Request) {
			fmt.Println("APPEND CALLED — this must never happen")
		})
		ts := httptest.NewServer(mux)
		defer ts.Close()
		loginTo(t, ts.URL, "vicky@keymail.dev")

		runLedgerContributorsAccrue([]string{
			"-app", "platform", "-account", apiTestAccount,
			"-repos", "acme/demo", "-overlay", "", "-yes",
		})
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestContributorsAccrueRefusesOversizePayloadLocally", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CONTRIBUTORS_OVERSIZE=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("accrue with an oversize collected snapshot succeeded; output:\n%s", out)
	}
	if strings.Contains(string(out), "APPEND CALLED") {
		t.Fatalf("append door was called before the oversize refusal:\n%s", out)
	}
	// Pinned to the ledger cap itself (65536), not the bare substring
	// "bytes" — several of BuildPayload's per-field errors also contain
	// "bytes" (e.g. "name exceeds N bytes"), so a loose match could pass
	// against the wrong refusal entirely. This is the exact phrase
	// contributors.BuildPayload's own oversize error uses.
	wantCap := fmt.Sprintf("%d byte ledger cap", ledger.MaxPayload)
	if !strings.Contains(string(out), wantCap) {
		t.Fatalf("output = %s, want BuildPayload's refusal to name the ledger cap (%q)", out, wantCap)
	}
	if !strings.Contains(string(out), "-since") || !strings.Contains(string(out), "hidden") {
		t.Fatalf("output = %s, want the wrapped refusal to name the operator's levers (-since, hidden)", out)
	}
}

// TestContributorsAccrueGenesisAppends: no head entry at all appends the
// freshly collected snapshot.
func TestContributorsAccrueGenesisAppends(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	stubContributorsGH(t, fakeContributorsRun(t))

	fake := newFakeContributorsLedger(t) // genesis: no head yet
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerContributorsAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-repos", "acme/demo", "-overlay", "", "-yes",
	})
	out := buf.String()

	if len(fake.appended) != 1 {
		t.Fatalf("appended %d entries at genesis, want 1: %v", len(fake.appended), fake.appended)
	}
	var got contributors.Payload
	if err := json.Unmarshal([]byte(fake.appended[0]), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Contributors) != 2 {
		t.Fatalf("appended Contributors = %d, want 2 (gh:paulca, ai:claude-fable-5)", len(got.Contributors))
	}
	if !strings.Contains(out, "appended 2 contributor") {
		t.Fatalf("stdout = %q, want the appended summary line", out)
	}
}

// contributorsForeignHeadPayload is a head entry that does NOT parse as
// this package's own Payload shape — the same situation a foreign payload
// appended to the "contributors" ledger name via generic
// `carlos ledger append`, or a future binary's stricter-shaped payload,
// would produce. Unmarshalling it leaves every field at its zero value, so
// Payload.Valid() refuses it on "empty repo" — a real, named failure, not
// malformed JSON.
var contributorsForeignHeadPayload = json.RawMessage(`{"totally":"different","shape":true}`)

// TestContributorsAccrueRefusesUnparseableHeadEntry: WITHOUT -force, a head
// entry that fails contributors.ParsePayload must hard-fail naming the
// problem — never silently treated as genesis, which would republish over
// whatever the foreign entry actually was.
func TestContributorsAccrueRefusesUnparseableHeadEntry(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CONTRIBUTORS_BAD_HEAD") == "1" {
		useTempCredentials(t)
		clearDeploymentEnv(t)
		stubContributorsGH(t, fakeContributorsRun(t))

		fake := newFakeContributorsLedger(t, contributorsForeignHeadPayload)
		ts := httptest.NewServer(fake.handler())
		defer ts.Close()
		loginTo(t, ts.URL, "vicky@keymail.dev")

		runLedgerContributorsAccrue([]string{
			"-app", "platform", "-account", apiTestAccount,
			"-repos", "acme/demo", "-overlay", "", "-yes",
		})
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestContributorsAccrueRefusesUnparseableHeadEntry", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CONTRIBUTORS_BAD_HEAD=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("accrue against an unparseable head entry succeeded without -force; output:\n%s", out)
	}
	if !strings.Contains(string(out), "head entry:") {
		t.Fatalf("output = %s, want the refusal to name it as a head-entry problem", out)
	}
}

// TestContributorsAccrueForceRescuesUnparseableHeadEntry: the review fix —
// -force must rescue an accrual whose head entry doesn't parse, by
// skipping the peek entirely (not just ignoring its result), since without
// this the same head entry that -force is meant to work around would have
// already Fatal'd before -force's own check was ever reached.
func TestContributorsAccrueForceRescuesUnparseableHeadEntry(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	stubContributorsGH(t, fakeContributorsRun(t))

	fake := newFakeContributorsLedger(t, contributorsForeignHeadPayload)
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerContributorsAccrue([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-repos", "acme/demo", "-overlay", "", "-yes", "-force",
	})
	out := buf.String()

	if len(fake.appended) != 1 {
		t.Fatalf("appended %d entries under -force against an unparseable head, want 1: %v", len(fake.appended), fake.appended)
	}
	if !strings.Contains(out, "appended 2 contributor") {
		t.Fatalf("stdout = %q, want the appended summary line", out)
	}
}

// TestLedgerUsageListsContributors: the usage text is the only discovery
// surface a verb has, and a sub-verb missing from it is a sub-verb nobody
// finds.
func TestLedgerUsageListsContributors(t *testing.T) {
	if !strings.Contains(ledgerUsage, "contributors accrue") {
		t.Fatalf("ledgerUsage does not list the contributors sub-verb:\n%s", ledgerUsage)
	}
}

// ---- carlos ledger check ---------------------------------------------

// TestRunLedgerCheckExitsNonZeroWhenOwed: a local transcript day with usage
// that no chain entry covers is real owed work — check must exit non-zero,
// with the carbon line in the printed table.
func TestRunLedgerCheckExitsNonZeroWhenOwed(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CHECK_OWED") == "1" {
		useTempCredentials(t)
		clearDeploymentEnv(t)
		setCarbonSourceEnv(t)
		noPromptsStoreEnv(t)

		dir := t.TempDir()
		yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
		writeCarbonTranscriptLine(t, filepath.Join(dir, "proj", "s1.jsonl"), yesterday, "sess-1", "msg-1", 1000)

		// An empty mux: both ledgers 404 on every request, which is genesis
		// for both — carbon has no published periods at all, so yesterday's
		// local usage is unaccrued, and contributors has no head to compare
		// against (n/a, never owed on its own).
		ts := httptest.NewServer(http.NewServeMux())
		defer ts.Close()
		loginTo(t, ts.URL, "vicky@keymail.dev")

		runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-transcripts", dir})
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestRunLedgerCheckExitsNonZeroWhenOwed", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CHECK_OWED=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("check with an unaccrued transcript day exited 0; output:\n%s", out)
	}
	if !strings.Contains(string(out), "carbon") {
		t.Fatalf("output = %s, want the carbon line", out)
	}
	if !strings.Contains(string(out), "unaccrued") {
		t.Fatalf("output = %s, want it to name the unaccrued day(s)", out)
	}
}

// TestRunLedgerCheckCleanExitsZero: no local transcript usage at all means
// nothing is owed regardless of what either chain holds — clean, exit 0.
func TestRunLedgerCheckCleanExitsZero(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CHECK_CLEAN") == "1" {
		useTempCredentials(t)
		clearDeploymentEnv(t)
		setCarbonSourceEnv(t)
		noPromptsStoreEnv(t)

		dir := t.TempDir() // exists, empty — no local transcript usage at all

		ts := httptest.NewServer(http.NewServeMux())
		defer ts.Close()
		loginTo(t, ts.URL, "vicky@keymail.dev")

		runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-transcripts", dir})
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestRunLedgerCheckCleanExitsZero", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CHECK_CLEAN=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("clean check exited non-zero (%v); output:\n%s", err, out)
	}
	if !strings.Contains(string(out), "carbon") {
		t.Fatalf("output = %s, want the carbon line", out)
	}
}

// TestRunLedgerCheckUnknownChainExitsZero: neither a chain that failed
// verification, an unreachable console, nor a missing console session may
// ever set the exit code — ruling 21, "unknown is never owed" — but each
// must render its line unknown, with a reason distinguishing corruption from
// an unreachable console (the carried review note from Task 1).
func TestRunLedgerCheckUnknownChainExitsZero(t *testing.T) {
	if kase := os.Getenv("CARLOS_TEST_LEDGER_CHECK_UNKNOWN"); kase != "" {
		clearDeploymentEnv(t)
		noPromptsStoreEnv(t)
		switch kase {
		case "corruption":
			useTempCredentials(t)
			setCarbonSourceEnv(t)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/carbon/head", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				json.NewEncoder(w).Encode(map[string]string{"error": chainVerificationFailedMsg})
			})
			ts := httptest.NewServer(mux)
			defer ts.Close()
			loginTo(t, ts.URL, "vicky@keymail.dev")
			runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-json"})
		case "network":
			useTempCredentials(t)
			setCarbonSourceEnv(t)
			ts := httptest.NewServer(http.NewServeMux())
			loginTo(t, ts.URL, "vicky@keymail.dev")
			ts.Close() // credential now names an address nothing is listening on
			runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-json"})
		case "nosession":
			// clearDeploymentEnv above plus a fresh, empty credentials file:
			// no console session at all.
			useTempCredentials(t)
			runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-json"})
		case "nosourcelabel":
			// MINOR 2 (review): pin check's purity at the wiring, not just in
			// carbon's own package tests — CARLOS_LEDGER_SOURCE unset and a
			// salt path that does not exist yet must still not exist after
			// runLedgerCheck returns. t.Fatal here fails INSIDE this
			// subprocess, which the parent below observes as a non-zero
			// exit — exactly the same signal an unmet exit-0 expectation
			// would give, so no separate marker plumbing is needed.
			useTempCredentials(t)
			saltPath := filepath.Join(t.TempDir(), "ledger-source")
			t.Setenv("CARLOS_LEDGER_SOURCE_FILE", saltPath)
			t.Setenv("CARLOS_LEDGER_SOURCE", "")
			ts := httptest.NewServer(http.NewServeMux())
			defer ts.Close()
			loginTo(t, ts.URL, "vicky@keymail.dev")
			runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-json"})
			if _, err := os.Stat(saltPath); !os.IsNotExist(err) {
				t.Fatalf("runLedgerCheck created a salt file at %s — check must only ever read, never mutate", saltPath)
			}
		default:
			t.Fatalf("unknown case %q", kase)
		}
		return
	}

	wantDetail := map[string]string{
		"corruption":    "chain failed verification",
		"network":       "console unreachable",
		"nosession":     "no deployment target configured",
		"nosourcelabel": "no source label yet",
	}
	for _, kase := range []string{"corruption", "network", "nosession", "nosourcelabel"} {
		t.Run(kase, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=TestRunLedgerCheckUnknownChainExitsZero", "-test.v")
			cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CHECK_UNKNOWN="+kase)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("check case %s exited non-zero (%v); output:\n%s", kase, err, out)
			}
			if !strings.Contains(string(out), `"state":"unknown"`) {
				t.Fatalf("output = %s, want an unknown line", out)
			}
			if !strings.Contains(string(out), wantDetail[kase]) {
				t.Fatalf("output = %s, want the detail to mention %q", out, wantDetail[kase])
			}
			// Review fix: a substring match on "chain failed verification"
			// alone cannot tell the ErrChain branch from the fallback one —
			// "console unreachable: <the console's own body>" embeds that
			// same phrase too, since the console body IS that sentence. The
			// corruption case must show the ONE tail only checkUnknownDetail's
			// ErrChain branch produces, and must NOT show the fallback's own
			// distinguishing tail; the reverse holds for every other case.
			switch kase {
			case "corruption":
				if !strings.Contains(string(out), "see console logs") {
					t.Fatalf("output = %s, want the ErrChain-specific tail \"see console logs\"", out)
				}
				if strings.Contains(string(out), "console unreachable") {
					t.Fatalf("output = %s, a chain-corruption line must not read as an unreachable console", out)
				}
			default:
				if strings.Contains(string(out), "see console logs") {
					t.Fatalf("output = %s, want the ErrChain-specific tail NOT present outside the corruption case", out)
				}
			}
		})
	}
}

// TestRunLedgerCheckJSONShapeHasThreeLines: -json emits {"lines":[{"ledger",
// "state","detail"}, ...]} — the wire shape a script (or the SessionStart
// hook the spec's /end-session skill installs) reads — and Task 10 grows the
// report to three lines: carbon, contributors, and now prompts, silent (n/a)
// on this test's store-less machine. The exit-worthy report underneath it is
// exactly what an owed carbon day plus an untouched contributors chain
// should still produce — prompts' own n/a must never affect the exit code.
func TestRunLedgerCheckJSONShapeHasThreeLines(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t)
	noPromptsStoreEnv(t)

	dir := t.TempDir()
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	writeCarbonTranscriptLine(t, filepath.Join(dir, "proj", "s1.jsonl"), yesterday, "sess-1", "msg-1", 1000)

	ts := httptest.NewServer(http.NewServeMux())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	var exitCalled bool
	var exitCode int
	origExit := ledgerCheckExit
	ledgerCheckExit = func(code int) { exitCalled = true; exitCode = code }
	defer func() { ledgerCheckExit = origExit }()

	buf := captureStdout(t)
	runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-transcripts", dir, "-json"})

	var report struct {
		Lines []struct {
			Ledger string `json:"ledger"`
			State  string `json:"state"`
			Detail string `json:"detail"`
		} `json:"lines"`
	}
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("output = %s, not valid JSON: %v", buf.String(), err)
	}
	if len(report.Lines) != 3 {
		t.Fatalf("lines = %+v, want exactly 3 (carbon, contributors, prompts)", report.Lines)
	}
	byLedger := map[string]string{}
	for _, l := range report.Lines {
		byLedger[l.Ledger] = l.State
	}
	if byLedger["carbon"] != "owed" {
		t.Fatalf("carbon state = %q, want owed", byLedger["carbon"])
	}
	if byLedger["contributors"] != "n/a" {
		t.Fatalf("contributors state = %q, want n/a (genesis)", byLedger["contributors"])
	}
	if byLedger["prompts"] != "n/a" {
		t.Fatalf("prompts state = %q, want n/a (no registry state on this machine)", byLedger["prompts"])
	}
	if !exitCalled || exitCode != 1 {
		t.Fatalf("ledgerCheckExit called=%v code=%d, want called with 1 (carbon is owed)", exitCalled, exitCode)
	}
}

// TestRunLedgerCheckRequiresAppExitsTwo (review MINOR 1): exit 1 means
// exactly "owed work" — a missing -app is an operator mistake, not owed
// work, and must exit with a DIFFERENT code (2, matching flag.ExitOnError's
// own bad-invocation convention) so a script that greps the exit code alone
// can never read "forgot -app" as "carbon is owed".
func TestRunLedgerCheckRequiresAppExitsTwo(t *testing.T) {
	if os.Getenv("CARLOS_TEST_LEDGER_CHECK_NO_APP") == "1" {
		runLedgerCheck([]string{})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestRunLedgerCheckRequiresAppExitsTwo", "-test.v")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_LEDGER_CHECK_NO_APP=1")
	out, err := cmd.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("check with no -app did not exit non-zero via a normal exit; err=%v, output:\n%s", err, out)
	}
	if code := exitErr.ExitCode(); code != 2 {
		t.Fatalf("exit code = %d, want 2 (not 1 — 1 means owed work, this is a usage mistake); output:\n%s", code, out)
	}
	if !strings.Contains(string(out), "usage: carlos ledger check -app") {
		t.Fatalf("output = %s, want the usage line naming -app", out)
	}
}

// TestRunLedgerCheckWriteFailureExitsTwo (review MINOR 1): a failure writing
// the report itself (a broken pipe, a full disk) is a tool failure, not
// owed work — it must not exit 1 either, even though the write happens
// after both Line producers already ran and even if the report they built
// would otherwise have been Owed().
func TestRunLedgerCheckWriteFailureExitsTwo(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t)
	noPromptsStoreEnv(t)

	ts := httptest.NewServer(http.NewServeMux())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	origStdout := stdout
	stdout = failingWriter{}
	defer func() { stdout = origStdout }()

	var exitCalled bool
	var exitCode int
	origExit := ledgerCheckExit
	ledgerCheckExit = func(code int) { exitCalled = true; exitCode = code }
	defer func() { ledgerCheckExit = origExit }()

	runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-transcripts", t.TempDir()})

	if !exitCalled || exitCode != 2 {
		t.Fatalf("ledgerCheckExit called=%v code=%d, want called with 2 (a write failure, not owed work)", exitCalled, exitCode)
	}
}

// failingWriter is TestRunLedgerCheckWriteFailureExitsTwo's stdout stand-in:
// every Write fails, the way a broken pipe or a full disk would.
type failingWriter struct{}

func (failingWriter) Write(p []byte) (int, error) {
	return 0, fmt.Errorf("failingWriter: simulated write failure")
}

// ---- carlos ledger check: the prompts line (Plan 4, Task 10) --------------

// checkReportLine is the JSON shape one row of `carlos ledger check -json`
// decodes into — used by every prompts-line test below that needs to pick
// one ledger's row out of the report rather than assume it is the only one.
type checkReportLine struct {
	Ledger string `json:"ledger"`
	State  string `json:"state"`
	Detail string `json:"detail"`
}

func decodeCheckReport(t *testing.T, raw []byte) []checkReportLine {
	t.Helper()
	var r struct {
		Lines []checkReportLine `json:"lines"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("output = %s, not valid JSON: %v", raw, err)
	}
	return r.Lines
}

func checkReportLineFor(t *testing.T, lines []checkReportLine, ledger string) checkReportLine {
	t.Helper()
	for _, l := range lines {
		if l.Ledger == ledger {
			return l
		}
	}
	t.Fatalf("report has no %q line: %+v", ledger, lines)
	return checkReportLine{}
}

// mustPromptsPayload builds and marshals a valid prompts.Payload for seeding
// a fake head entry — every field Payload.Valid() checks, filled with
// otherwise-arbitrary but self-consistent values so only the two counts a
// test cares about (sessions, summarised) vary.
func mustPromptsPayload(t *testing.T, slug, source string, sessions, summarised int) json.RawMessage {
	t.Helper()
	redacted := make(map[string]int, len(redact.Categories()))
	for _, c := range redact.Categories() {
		redacted[string(c)] = 0
	}
	p := prompts.Payload{
		Kind:           prompts.LedgerName,
		Slug:           slug,
		Contributor:    promptsAuthor,
		Source:         source,
		ManifestSHA256: strings.Repeat("a", 64),
		Files:          1,
		Bytes:          128,
		Sessions:       sessions,
		Prompts:        sessions,
		Summarised:     summarised,
		Redacted:       redacted,
		GeneratedAt:    time.Now().UTC().Format(time.RFC3339),
	}
	if err := p.Valid(); err != nil {
		t.Fatalf("mustPromptsPayload: %v", err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakePromptsLedger is a minimal, stateful in-memory prompts chain serving
// both /head and /entries — the same shape fakeCarbonLedger already gives
// the carbon ledger — because checkPromptsHeadForSlug walks via ledgerScan,
// which reads HEAD first to seed the walk's cursor and cross-checks the
// walked count against it. Entries append in call order (oldest first);
// both routes answer newest-first, matching the console's own contract.
type fakePromptsLedger struct {
	mu      sync.Mutex
	entries []ledger.Step
}

func newFakePromptsLedger(t *testing.T, seedPayloads ...json.RawMessage) *fakePromptsLedger {
	t.Helper()
	f := &fakePromptsLedger{}
	for _, p := range seedPayloads {
		f.appendRaw(p)
	}
	return f
}

func (f *fakePromptsLedger) appendRaw(payload json.RawMessage) ledger.Step {
	var prevKey, prevSHA string
	if len(f.entries) > 0 {
		last := f.entries[len(f.entries)-1]
		prevKey, prevSHA = last.Key, last.SHA256
	}
	e := ledger.Entry{
		Schema: ledger.Schema, Ledger: prompts.LedgerName, Writer: "vicky@keymail.dev",
		TS: time.Now().UTC().Format(time.RFC3339), Payload: payload,
		PrevKey: prevKey, PrevSHA256: prevSHA,
	}
	eb, _ := json.Marshal(e)
	sha := ledger.SHA256Hex(eb)
	key := ledger.EntryKey(apiTestAccount, "platform", prompts.LedgerName, e.TS, sha)
	step := ledger.Step{Key: key, SHA256: sha, Entry: e}
	f.entries = append(f.entries, step)
	return step
}

func (f *fakePromptsLedger) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/"+prompts.LedgerName+"/head", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.entries) == 0 {
			http.NotFound(w, r)
			return
		}
		last := f.entries[len(f.entries)-1]
		json.NewEncoder(w).Encode(ledger.Head{
			Schema: ledger.Schema, HeadKey: last.Key, HeadSHA256: last.SHA256, Count: len(f.entries),
		})
	})
	mux.HandleFunc("GET /api/cli/apps/"+apiTestAccount+"/platform/ledgers/"+prompts.LedgerName+"/entries", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.entries) == 0 {
			http.NotFound(w, r)
			return
		}
		steps := make([]ledger.Step, 0, len(f.entries))
		for i := len(f.entries) - 1; i >= 0; i-- {
			steps = append(steps, f.entries[i])
		}
		json.NewEncoder(w).Encode(map[string]any{"entries": steps, "next": nil, "count": len(steps)})
	})
	return mux
}

// writePromptsManualBuild hand-writes a promoted corpus holding only
// index.json — checkPromptsReadIndex's whole input — behind the same
// symlink-named-"build" store.Build() reads, without running a real corpus
// build (which needs a full transcript, a crown-jewel list and a redaction
// pass this test has no reason to pay for).
func writePromptsManualBuild(t *testing.T, storeDir, slug string, idx prompts.Index) {
	t.Helper()
	target := filepath.Join(storeDir, slug, "manual-build")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, prompts.IndexFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(storeDir, slug, "build")
	_ = os.Remove(link)
	if err := os.Symlink("manual-build", link); err != nil {
		t.Fatal(err)
	}
}

// TestRunLedgerCheckIncludesPromptsLine: a registry machine (state.json
// exists) with nothing local yet gets a third, clean report line — the
// simplest proof the producer is wired into runLedgerCheck's composition at
// all, alongside carbon and contributors.
func TestRunLedgerCheckIncludesPromptsLine(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t)

	storeDir := filepath.Join(t.TempDir(), "prompts")
	t.Setenv("CARLOS_PROMPTS_DIR", storeDir)
	if _, err := store.Open(storeDir, promptsAuthor); err != nil {
		t.Fatal(err)
	}
	transcriptsDir := t.TempDir() // exists, empty — nothing local to discover

	ts := httptest.NewServer(http.NewServeMux()) // genesis: every ledger 404s
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	buf := captureStdout(t)
	runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-transcripts", transcriptsDir, "-json"})

	lines := decodeCheckReport(t, buf.Bytes())
	if len(lines) != 3 {
		t.Fatalf("lines = %+v, want exactly 3 (carbon, contributors, prompts)", lines)
	}
	got := checkReportLineFor(t, lines, "prompts")
	if got.State != "ok" {
		t.Fatalf("prompts state = %q, want ok (a registry machine with nothing local yet)", got.State)
	}
	if want := "no local sessions to publish"; got.Detail != want {
		t.Fatalf("prompts detail = %q, want %q", got.Detail, want)
	}
}

// TestRunLedgerCheckPromptsUnknownExitsZero: a registry machine — WITH a
// promoted local build, so checkPromptsLine actually has a reason to reach
// the console (a machine with nothing built locally short-circuits before
// ever dialing, see checkPromptsLine's own doc) — whose console has gone
// unreachable renders the prompts line unknown, like carbon and
// contributors do in the same situation; ruling 21 (unknown is never owed)
// means ledgerCheckExit must not be called at all when every line is
// unknown.
func TestRunLedgerCheckPromptsUnknownExitsZero(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t)

	storeDir := filepath.Join(t.TempDir(), "prompts")
	t.Setenv("CARLOS_PROMPTS_DIR", storeDir)
	if _, err := store.Open(storeDir, promptsAuthor); err != nil {
		t.Fatal(err)
	}
	writePromptsManualBuild(t, storeDir, promptsSlug, prompts.Index{
		Schema: prompts.Schema, Source: testCarbonSource, Contributor: promptsAuthor, Slug: promptsSlug,
		Note: prompts.Note, Why: map[string]string{},
		Totals:   prompts.Totals{Sessions: 1, Prompts: 1, Summarised: 1},
		Sessions: []prompts.SessionRow{{ID: promptsSessionA, Prompts: 1, Summary: "s"}},
	})

	ts := httptest.NewServer(http.NewServeMux())
	loginTo(t, ts.URL, "vicky@keymail.dev")
	ts.Close() // credential now names an address nothing is listening on

	var exitCalled bool
	origExit := ledgerCheckExit
	ledgerCheckExit = func(code int) { exitCalled = true }
	defer func() { ledgerCheckExit = origExit }()

	buf := captureStdout(t)
	runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-transcripts", t.TempDir(), "-json"})

	lines := decodeCheckReport(t, buf.Bytes())
	got := checkReportLineFor(t, lines, "prompts")
	if got.State != "unknown" {
		t.Fatalf("prompts state = %q, want unknown (console unreachable)", got.State)
	}
	if !strings.Contains(got.Detail, "console unreachable") {
		t.Fatalf("prompts detail = %q, want it to say the console is unreachable", got.Detail)
	}
	if exitCalled {
		t.Fatal("ledgerCheckExit was called even though every line is unknown — unknown must never be owed")
	}
}

// TestCheckPromptsLineExcludesActiveSession (review IMPORTANT 3): the very
// session `carlos ledger check` is run from is on disk and, by
// construction, cannot have been captured by any finished build yet — it
// must not read as owed the instant it starts. A session whose transcript
// file was last modified a while ago is real, uncounted work and must
// still be named — the filter has to be selective, not blanket.
func TestCheckPromptsLineExcludesActiveSession(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	storeDir := filepath.Join(t.TempDir(), "prompts")
	root := t.TempDir()
	t.Setenv("CARLOS_PROMPTS_DIR", storeDir)
	if _, err := store.Open(storeDir, promptsAuthor); err != nil {
		t.Fatal(err)
	}

	activePath := writePromptsSession(t, root, promptsSessionA, promptsUserLine("2026-08-04T09:00:00Z", "still typing"))
	now := time.Now()
	if err := os.Chtimes(activePath, now, now); err != nil {
		t.Fatal(err)
	}
	oldPath := writePromptsSession(t, root, promptsSessionB, promptsUserLine("2026-08-01T09:00:00Z", "finished a while ago"))
	old := now.Add(-2 * time.Hour)
	if err := os.Chtimes(oldPath, old, old); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(http.NewServeMux()) // genesis prompts ledger — never reached (no local build)
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	sess, sessErr := ledgerCheckSession("")
	if sessErr != nil {
		t.Fatal(sessErr)
	}
	line := checkPromptsLine(context.Background(), sess, nil, apiTestAccount, "platform", root, "")

	if line.State != check.StateOwed {
		t.Fatalf("state = %q, want owed (the old session is real unpublished work): %+v", line.State, line)
	}
	want := "1 local session(s) not in the published corpus"
	if line.Detail != want {
		t.Fatalf("detail = %q, want %q (the active session excluded, the old one counted)", line.Detail, want)
	}
}

// TestCheckPromptsLineExcludesOmittedSessions (review IMPORTANT 2): a
// session the operator has explicitly and permanently disposed of with
// `omit <id>` in the sessions file is never retained and never gets an
// index row — corpus.go's builder treats ModeOmit as "not read, not
// retained", counted only in the aggregate omitted total — so without this
// exclusion the raw transcript alone would read as owed forever, with a
// remedy ("publish") that can never satisfy it. An omitted session must not
// count; an ordinary session with no disposition at all, sitting right
// beside it, still must.
func TestCheckPromptsLineExcludesOmittedSessions(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	storeDir := filepath.Join(t.TempDir(), "prompts")
	root := t.TempDir()
	t.Setenv("CARLOS_PROMPTS_DIR", storeDir)
	if _, err := store.Open(storeDir, promptsAuthor); err != nil {
		t.Fatal(err)
	}

	old := time.Now().Add(-2 * time.Hour) // well outside checkPromptsActiveWindow
	omittedPath := writePromptsSession(t, root, promptsSessionA, promptsUserLine("2026-08-01T09:00:00Z", "a crown-jewel-flagged session"))
	if err := os.Chtimes(omittedPath, old, old); err != nil {
		t.Fatal(err)
	}
	keptPath := writePromptsSession(t, root, promptsSessionB, promptsUserLine("2026-08-01T09:05:00Z", "an ordinary session"))
	if err := os.Chtimes(keptPath, old, old); err != nil {
		t.Fatal(err)
	}
	sessionsFile := writePromptsSessionsFile(t, "omit "+promptsSessionA)

	ts := httptest.NewServer(http.NewServeMux())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	sess, sessErr := ledgerCheckSession("")
	if sessErr != nil {
		t.Fatal(sessErr)
	}
	line := checkPromptsLine(context.Background(), sess, nil, apiTestAccount, "platform", root, sessionsFile)

	if line.State != check.StateOwed {
		t.Fatalf("state = %q, want owed (the non-omitted session is real unpublished work): %+v", line.State, line)
	}
	want := "1 local session(s) not in the published corpus"
	if line.Detail != want {
		t.Fatalf("detail = %q, want %q (the omitted session excluded, the ordinary one counted)", line.Detail, want)
	}
}

// TestCheckPromptsLineNeverCreatesTheSaltFile (review MINOR 4): store.Open's
// Slugify(contributor) fallback — reached only when Slugify returns "" —
// calls carbon.SourceLabel(), which GENERATES a fresh salt file on a
// machine that has never run carbon accrue. checkPromptsLine must never
// reach that path: it reads the slug state.json already recorded
// (store.Peek) rather than re-deriving it from the contributor name, so a
// contributor whose current name no longer slugifies to anything (renamed
// to something with no Latin letters or digits, here) still resolves
// through the RECORDED slug and touches no salt file at all.
func TestCheckPromptsLineNeverCreatesTheSaltFile(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	storeDir := filepath.Join(t.TempDir(), "prompts")
	root := t.TempDir()
	t.Setenv("CARLOS_PROMPTS_DIR", storeDir)
	if _, err := store.Open(storeDir, promptsAuthor); err != nil {
		t.Fatal(err)
	}
	// Mutate state.json's contributor to something Slugify reduces to "" —
	// no Latin letters or digits — while leaving the RECORDED slug alone.
	// Slugify(contributor) would trigger Open's SourceLabel fallback; Peek
	// must never re-derive at all.
	statePath := filepath.Join(storeDir, "state.json")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var sf map[string]any
	if err := json.Unmarshal(raw, &sf); err != nil {
		t.Fatal(err)
	}
	sf["contributor"] = "???" // Slugify("???") == ""
	mutated, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, mutated, 0o600); err != nil {
		t.Fatal(err)
	}

	saltPath := filepath.Join(t.TempDir(), "ledger-source")
	t.Setenv("CARLOS_LEDGER_SOURCE_FILE", saltPath)
	t.Setenv("CARLOS_LEDGER_SOURCE", "")

	ts := httptest.NewServer(http.NewServeMux())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	sess, sessErr := ledgerCheckSession("")
	if sessErr != nil {
		t.Fatal(sessErr)
	}
	_ = checkPromptsLine(context.Background(), sess, nil, apiTestAccount, "platform", root, "")

	if _, err := os.Stat(saltPath); !os.IsNotExist(err) {
		t.Fatalf("checkPromptsLine created a salt file at %s — check must only ever read, never mutate", saltPath)
	}
}

// TestCheckPromptsScanHasItsOwnBudgetSeparateFromConsoleTimeout (review
// MINOR 6): checkPromptsLocalIDs' own disk walk has a budget separate from
// -timeout's console clock, mirroring carbonLocalScanTimeout exactly.
// Shrinking promptsLocalScanTimeout to effectively nothing must produce the
// local-scan's own actionable wording, never the console-unreachable one —
// this test's console never even gets dialed (no local build to trigger
// checkPromptsHeadForSlug), so a wrong wording here could only come from
// misattributing the local walk's own timeout.
func TestCheckPromptsScanHasItsOwnBudgetSeparateFromConsoleTimeout(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	storeDir := filepath.Join(t.TempDir(), "prompts")
	root := t.TempDir()
	t.Setenv("CARLOS_PROMPTS_DIR", storeDir)
	if _, err := store.Open(storeDir, promptsAuthor); err != nil {
		t.Fatal(err)
	}
	promptsDefaultSession(t, root, promptsSessionA)

	ts := httptest.NewServer(http.NewServeMux())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	origTimeout := promptsLocalScanTimeout
	promptsLocalScanTimeout = 1 // 1ns: expired before the walk can finish
	defer func() { promptsLocalScanTimeout = origTimeout }()

	sess, sessErr := ledgerCheckSession("")
	if sessErr != nil {
		t.Fatal(sessErr)
	}
	line := checkPromptsLine(context.Background(), sess, nil, apiTestAccount, "platform", root, "")

	if line.State != check.StateUnknown {
		t.Fatalf("state = %q, want unknown (the local scan timed out): %+v", line.State, line)
	}
	if !strings.Contains(line.Detail, "did not finish within") {
		t.Fatalf("detail = %q, want the local-scan timeout's own actionable wording", line.Detail)
	}
	if strings.Contains(line.Detail, "console unreachable") {
		t.Fatalf("detail = %q, a local scan timeout must not read as a console problem", line.Detail)
	}
}

// TestRunLedgerCheckSourceFlagOverridesLabel: the Plan-3 -source carry
// (design decision 11 / ruling 16). Without it, this machine's own salt
// label has no published carbon periods (they were published under a
// DIFFERENT label), so a local transcript day reads as unaccrued — a
// spurious owed for a machine that carried its label somewhere new. With
// -source naming the label it actually published under, the same local day
// reads as already covered.
func TestRunLedgerCheckSourceFlagOverridesLabel(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t) // this machine's own label: testCarbonSource
	noPromptsStoreEnv(t)

	const otherSource = "wilbur-nightowl"

	dir := t.TempDir()
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	writeCarbonTranscriptLine(t, filepath.Join(dir, "proj", "s1.jsonl"), yesterday, "sess-1", "msg-1", 1000)

	// Published under a source OTHER than this machine's own label.
	fake := newFakeCarbonLedger(t, mustCarbonPayload(t, yesterday, yesterday, otherSource, 1000))
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	// The first call is expected to be owed (real work), which would
	// otherwise call the real os.Exit(1) and kill this whole test binary.
	origExit := ledgerCheckExit
	ledgerCheckExit = func(int) {}
	defer func() { ledgerCheckExit = origExit }()

	buf := captureStdout(t)
	runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-transcripts", dir, "-json"})
	without := checkReportLineFor(t, decodeCheckReport(t, buf.Bytes()), "carbon")
	if without.State != "owed" {
		t.Fatalf("without -source, carbon state = %q, want owed (this machine's own label has no published periods)", without.State)
	}

	buf.Reset()
	runLedgerCheck([]string{"-app", "platform", "-account", apiTestAccount, "-transcripts", dir, "-source", otherSource, "-json"})
	with := checkReportLineFor(t, decodeCheckReport(t, buf.Bytes()), "carbon")
	if with.State != "ok" {
		t.Fatalf("with -source %s, carbon state = %q, want ok (truthful against the label it actually published under)", otherSource, with.State)
	}
	if !strings.Contains(with.Detail, otherSource) {
		t.Fatalf("with -source, carbon detail = %q, want it to name %s", with.Detail, otherSource)
	}
}

// TestPromptsLineReportsHeadIndexDrift: this contributor's own newest entry
// on the shared ledger disagrees with the promoted build's local index.json
// (design decision 10's own text: "A head that disagrees with the local
// index renders owed naming the drift"). The local index says 2 sessions/1
// summarised and this contributor's own published entry says 6/5 — DISTINCT
// numbers on both sides of the comparison, so the assertion below cannot
// pass by accident on a duplicate. A corpus published from a different
// machine's build under the same slug is exactly the situation
// check.Prompts' own six wordings cannot express (it only ever sees id
// sets, never a foreign build's counts), so this must be caught before
// check.Prompts is even called, naming both sets of numbers.
func TestPromptsLineReportsHeadIndexDrift(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	storeDir := filepath.Join(t.TempDir(), "prompts")
	root := t.TempDir() // exists, empty — the local walk itself is not what's under test
	t.Setenv("CARLOS_PROMPTS_DIR", storeDir)

	if _, err := store.Open(storeDir, promptsAuthor); err != nil {
		t.Fatal(err)
	}
	writePromptsManualBuild(t, storeDir, promptsSlug, prompts.Index{
		Schema: prompts.Schema, Source: testCarbonSource, Contributor: promptsAuthor, Slug: promptsSlug,
		Note: prompts.Note, Why: map[string]string{},
		Totals:   prompts.Totals{Sessions: 2, Prompts: 2, Summarised: 1},
		Sessions: []prompts.SessionRow{{ID: promptsSessionA, Prompts: 1, Summary: "s"}, {ID: promptsSessionB, Prompts: 1}},
	})

	fake := newFakePromptsLedger(t, mustPromptsPayload(t, promptsSlug, testCarbonSource, 6, 5))
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	sess, sessErr := ledgerCheckSession("")
	if sessErr != nil {
		t.Fatal(sessErr)
	}
	line := checkPromptsLine(context.Background(), sess, nil, apiTestAccount, "platform", root, "")

	if line.State != check.StateOwed {
		t.Fatalf("state = %q, want owed (head/index drift): %+v", line.State, line)
	}
	for _, want := range []string{"6", "5", "2", "1"} {
		if !strings.Contains(line.Detail, want) {
			t.Fatalf("detail = %q, want it to name both the head's (6/5) and the local index's (2/1) counts", line.Detail)
		}
	}
}

// TestCheckPromptsLineSkipsForeignContributorDrift (review IMPORTANT 1): the
// prompts ledger is multi-contributor — any contributor's `prompts publish`
// appends to the SAME chain — so its raw HEAD can belong to someone else
// entirely. A foreign head with wildly different counts (9 sessions/9
// summarised, against this contributor's own local index of 2/1) must NOT
// be compared against this machine's index: this contributor has never
// published to this ledger at all, as far as the console can say, so the
// correct line is "owed: unpublished" naming this contributor's own local
// sessions — never the drift wording, and never a permanent false owed
// against numbers that were never this contributor's to begin with.
func TestCheckPromptsLineSkipsForeignContributorDrift(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	storeDir := filepath.Join(t.TempDir(), "prompts")
	root := t.TempDir()
	t.Setenv("CARLOS_PROMPTS_DIR", storeDir)

	if _, err := store.Open(storeDir, promptsAuthor); err != nil {
		t.Fatal(err)
	}
	writePromptsManualBuild(t, storeDir, promptsSlug, prompts.Index{
		Schema: prompts.Schema, Source: testCarbonSource, Contributor: promptsAuthor, Slug: promptsSlug,
		Note: prompts.Note, Why: map[string]string{},
		Totals:   prompts.Totals{Sessions: 2, Prompts: 2, Summarised: 1},
		Sessions: []prompts.SessionRow{{ID: promptsSessionA, Prompts: 1, Summary: "s"}, {ID: promptsSessionB, Prompts: 1}},
	})
	// Two LOCAL sessions the manual build above never actually retained (it
	// only hand-writes index.json) — old mtimes, well outside
	// checkPromptsActiveWindow, so both genuinely count as local.
	old := time.Now().Add(-2 * time.Hour)
	for _, id := range []string{promptsSessionA, promptsSessionB} {
		p := writePromptsSession(t, root, id, promptsUserLine("2026-08-01T09:00:00Z", "content"))
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	const foreignSlug = "grace-hopper"
	fake := newFakePromptsLedger(t, mustPromptsPayload(t, foreignSlug, "grace-compiling", 9, 9))
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	sess, sessErr := ledgerCheckSession("")
	if sessErr != nil {
		t.Fatal(sessErr)
	}
	line := checkPromptsLine(context.Background(), sess, nil, apiTestAccount, "platform", root, "")

	if line.State != check.StateOwed {
		t.Fatalf("state = %q, want owed (this contributor's own sessions are genuinely unpublished): %+v", line.State, line)
	}
	if strings.Contains(line.Detail, "9") {
		t.Fatalf("detail = %q, leaked the foreign contributor's counts — a foreign head must never enter this comparison at all", line.Detail)
	}
	want := "2 local session(s) not in the published corpus"
	if line.Detail != want {
		t.Fatalf("detail = %q, want the plain unpublished wording %q, not a drift message compared against a stranger's head", line.Detail, want)
	}
}

// TestChainVerificationMessageHasOneDefinition (review IMPORTANT 1a, carried
// into Plan 4 Task 1): the sentence the console sends and the CLI matches
// exists as ONE string literal, in internal/ledger, and everything else
// references that constant.
//
// It lives in internal/ledger rather than internal/console because Plan 4
// adds a third console-API-reading consumer, and the CLI→console import edge
// existed for nothing but this one string: a command-line binary importing
// the whole web console to learn a sentence is an import edge that will
// eventually carry something heavier. ledger is the package both sides
// already depend on for ErrChain, which is the very error this sentence
// describes.
//
// The check is over the source itself, not over two constants compared at
// runtime, because the failure mode being prevented is a SECOND literal
// appearing — a copy that compiles fine, passes an equality test that never
// mentions it, and drifts by one character the day someone rewords the
// console's copy.
func TestChainVerificationMessageHasOneDefinition(t *testing.T) {
	if chainVerificationFailedMsg != ledger.ChainVerificationFailedMsg {
		t.Fatalf("chainVerificationFailedMsg = %q, want ledger.ChainVerificationFailedMsg = %q",
			chainVerificationFailedMsg, ledger.ChainVerificationFailedMsg)
	}

	const wantHome = "internal/ledger/ledger.go"
	var found []string
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			// .claude holds worktrees/ — the main checkout carries ~25 full
			// copies of this repository under it, so a walk that descended
			// would find this file's own sentence in every branch that has
			// merged or is about to, and report a "second definition" that is
			// the same one seen twice. Skipped for the same reason .git is:
			// it is not this checkout's source.
			case ".git", ".claude", "node_modules", "vendor":
				return fs.SkipDir
			}
			return nil
		}
		// _test.go files are exempt: this one has to contain the sentence to
		// look for it, and a test that pins published wording is the place a
		// reword is argued, not a second definition.
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), ledger.ChainVerificationFailedMsg) {
			found = append(found, filepath.ToSlash(p))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0] != wantHome {
		t.Fatalf("the chain-verification sentence is written out in %v, want exactly [%s] — every other user must reference ledger.ChainVerificationFailedMsg",
			found, wantHome)
	}
}

// TestCarbonCheckScanFromBoundsToWatermark (review IMPORTANT 3, half one):
// the local transcript scan's lower bound is this source's watermark — the
// day after its newest published period's end — never the zero Time once
// anything has been published. Pinned directly, without needing an archive
// large enough to trip carbon.MaxTranscriptFiles, which is the actual
// failure mode an unbounded scan produces on a machine that has been
// accruing for a while (every file's mtime is "at or after the zero Time",
// so nothing is ever skipped and the whole archive counts against the cap).
func TestCarbonCheckScanFromBoundsToWatermark(t *testing.T) {
	from, err := carbonCheckScanFrom(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !from.IsZero() {
		t.Fatalf("genesis scanFrom = %v, want the zero Time (accrue's own genesis case scans everything too)", from)
	}

	from, err = carbonCheckScanFrom([]carbon.Period{
		{Start: "2026-06-01", End: "2026-06-10"},
		{Start: "2026-07-01", End: "2026-07-27"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want, perr := time.Parse("2006-01-02", "2026-07-28")
	if perr != nil {
		t.Fatal(perr)
	}
	if !from.Equal(want) {
		t.Fatalf("scanFrom = %v, want %v (the day after the NEWEST covered period's end, not the first one)", from, want)
	}
}

// TestCheckCarbonScanHasItsOwnBudgetSeparateFromConsoleTimeout (review
// IMPORTANT 3, half two): the local disk walk's deadline is not the same
// clock -timeout paces the console round trip with. Shrinking
// carbonLocalScanTimeout to effectively nothing, with a generous -timeout
// and a genesis (near-instant) console, must still produce the local-scan's
// own actionable wording — never a bare "context deadline exceeded" and
// never the console-unreachable wording, because the console was never the
// problem here.
func TestCheckCarbonScanHasItsOwnBudgetSeparateFromConsoleTimeout(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	setCarbonSourceEnv(t)
	noPromptsStoreEnv(t)

	dir := t.TempDir()
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	writeCarbonTranscriptLine(t, filepath.Join(dir, "proj", "s1.jsonl"), yesterday, "sess-1", "msg-1", 100)

	ts := httptest.NewServer(http.NewServeMux()) // genesis: no routes, but fast
	defer ts.Close()
	loginTo(t, ts.URL, "vicky@keymail.dev")

	origTimeout := carbonLocalScanTimeout
	carbonLocalScanTimeout = 1 // 1ns: expired before the first file is read
	defer func() { carbonLocalScanTimeout = origTimeout }()

	buf := captureStdout(t)
	runLedgerCheck([]string{
		"-app", "platform", "-account", apiTestAccount,
		"-transcripts", dir, "-timeout", "10s", "-json",
	})
	out := buf.String()

	if !strings.Contains(out, "did not finish within") {
		t.Fatalf("output = %s, want the local-scan timeout's own actionable wording", out)
	}
	if strings.Contains(out, "console unreachable") {
		t.Fatalf("output = %s, a local scan timeout must not read as a console problem — the console (genesis, no routes) answered instantly", out)
	}
	if strings.Contains(out, "context deadline exceeded") {
		t.Fatalf("output = %s, want the actionable wording, not the bare context error", out)
	}
}

// ---- carlos ledger prompts sweep | build (Plan 4, Task 8) ----

const (
	promptsSessionA = "aaaaaaaa-0000-0000-0000-00000000000a"
	promptsSessionB = "aaaaaaaa-0000-0000-0000-00000000000b"
	promptsAuthor   = "Ada Lovelace"
	promptsSlug     = "ada-lovelace"

	// promptsBlindSpotToken is a 30-character mixed-class token this repo's
	// REDACTOR provably misses (its high-entropy class test only runs at 36
	// characters and above) and leakscan provably catches (Shannon entropy over
	// a 24-character window). It is lifted verbatim from
	// leakscan/blindspot_test.go so the fail-closed CLI tests below exercise a
	// confirmed gap rather than an invented one.
	promptsBlindSpotToken = "Ab3xK9qW7zLm2PvRt5Ns8Yc1Ue6Ih4"
)

// promptsEnv points every resolver the prompts verbs read at temp directories:
// the registry state root ($CARLOS_PROMPTS_DIR), the transcript root
// ($CLAUDE_PROJECTS_DIR) and the carbon source label. ANTHROPIC_API_KEY is
// explicitly cleared, so the default summariser seam resolves to the no-key
// path unless a test replaces it.
func promptsEnv(t *testing.T) (storeDir, root string) {
	t.Helper()
	storeDir = filepath.Join(t.TempDir(), "prompts")
	root = t.TempDir()
	t.Setenv("CARLOS_PROMPTS_DIR", storeDir)
	t.Setenv("CLAUDE_PROJECTS_DIR", root)
	t.Setenv("ANTHROPIC_API_KEY", "")
	setCarbonSourceEnv(t)
	return storeDir, root
}

func promptsUserLine(ts, text string) string {
	b, err := json.Marshal(map[string]any{
		"type":         "user",
		"timestamp":    ts,
		"promptSource": "typed",
		"message":      map[string]any{"role": "user", "content": text},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func promptsAssistantLine(ts, text string, tools ...string) string {
	blocks := []any{map[string]any{"type": "text", "text": text}}
	for _, tl := range tools {
		blocks = append(blocks, map[string]any{"type": "tool_use", "name": tl, "input": map[string]any{"command": "ls"}})
	}
	b, err := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": ts,
		"message":   map[string]any{"role": "assistant", "model": "claude-opus-4-5", "content": blocks},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func writePromptsSession(t *testing.T, root, id string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(root, "-home-ada-project")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// promptsReply is 440 characters, comfortably over transcript.MinReplyChars, so
// the session has a gist-eligible assistant turn.
func promptsReply() string { return strings.Repeat("worked on the ledger. ", 20) }

func promptsDefaultSession(t *testing.T, root, id string) {
	t.Helper()
	writePromptsSession(t, root, id,
		promptsUserLine("2026-08-03T09:14:02Z", "add a ledger for prompts"),
		promptsAssistantLine("2026-08-03T09:14:31Z", promptsReply(), "Bash", "Read"),
		promptsUserLine("2026-08-03T09:15:02Z", "now write the tests"),
	)
}

// writePromptsTerms writes a crown-jewel term list. Every build needs one:
// §6.3's sweep is mandatory in code and an empty list is a refusal.
func writePromptsTerms(t *testing.T, terms ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "crownjewels.txt")
	if err := os.WriteFile(path, []byte(strings.Join(terms, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writePromptsSessionsFile(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "prompts-sessions.txt")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// promptsCleanTerms are three terms that appear in no fixture here, so an
// ordinary build neither flags a session nor trips the scanner's literal set.
func promptsCleanTerms(t *testing.T) string {
	t.Helper()
	return writePromptsTerms(t, "ZZCROWNAZZ", "ZZCROWNBZZ", "ZZCROWNCZZ")
}

func readPromptsIndex(t *testing.T, storeDir string) prompts.Index {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(storeDir, promptsSlug, "build", prompts.IndexFile))
	if err != nil {
		t.Fatalf("reading the promoted index: %v", err)
	}
	var idx prompts.Index
	if err := json.Unmarshal(raw, &idx); err != nil {
		t.Fatalf("decoding the promoted index: %v", err)
	}
	return idx
}

func promptsManifestSHA(t *testing.T, storeDir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(storeDir, promptsSlug, "build", prompts.ManifestFile))
	if err != nil {
		t.Fatalf("reading the promoted manifest: %v", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func promptsBuildPromoted(storeDir string) bool {
	_, err := os.Lstat(filepath.Join(storeDir, promptsSlug, "build"))
	return err == nil
}

// countingSummariser is the §8 seam with no network behind it, counting every
// call that actually reached it — which is how the -max-calls and cache tests
// prove what was and was not paid for.
type countingSummariser struct {
	sessions int
	gists    int
}

func (c *countingSummariser) Session(_ context.Context, p []string) (string, error) {
	c.sessions++
	return fmt.Sprintf("summary of %d prompts", len(p)), nil
}

func (c *countingSummariser) Gists(_ context.Context, replies []string) ([]string, error) {
	c.gists++
	out := make([]string, len(replies))
	for i := range replies {
		out[i] = fmt.Sprintf("gist %d", i)
	}
	return out, nil
}

func (c *countingSummariser) calls() int { return c.sessions + c.gists }

// usePromptsSummariser replaces the summariser seam for one test.
func usePromptsSummariser(t *testing.T, s prompts.Summariser) {
	t.Helper()
	orig := newPromptsSummariser
	newPromptsSummariser = func() prompts.Summariser { return s }
	t.Cleanup(func() { newPromptsSummariser = orig })
}

// usePromptsClock pins the build clock. Two builds over identical inputs must
// produce a byte-identical manifest, and generated_at is the one field that
// would otherwise move on its own.
func usePromptsClock(t *testing.T) {
	t.Helper()
	orig := promptsNow
	at := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	promptsNow = func() time.Time { return at }
	t.Cleanup(func() { promptsNow = orig })
}

// TestRunLedgerPromptsBuildRequiresContributorOnFirstRun: the contributor names
// who is publishing and fixes the slug the corpus lives under, so a first build
// has no safe default. Asserted in a subprocess for log.Fatal's own reason
// (TestRunLedgerCarbonAccrueRequiresApp).
func TestRunLedgerPromptsBuildRequiresContributorOnFirstRun(t *testing.T) {
	if os.Getenv("CARLOS_TEST_PROMPTS_NO_CONTRIBUTOR") == "1" {
		runLedgerPromptsBuild([]string{"-terms", os.Getenv("CARLOS_TEST_PROMPTS_TERMS")})
		return
	}
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)

	cmd := exec.Command(os.Args[0], "-test.run=TestRunLedgerPromptsBuildRequiresContributorOnFirstRun", "-test.v")
	cmd.Env = append(os.Environ(),
		"CARLOS_TEST_PROMPTS_NO_CONTRIBUTOR=1",
		"CARLOS_TEST_PROMPTS_TERMS="+terms,
		"CARLOS_PROMPTS_DIR="+storeDir,
		"CLAUDE_PROJECTS_DIR="+root,
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("a first build with no -contributor succeeded; output:\n%s", out)
	}
	if !strings.Contains(string(out), "-contributor") {
		t.Fatalf("output = %s, want the refusal to name -contributor", out)
	}
}

// TestPromptsBuildRemembersContributor: -contributor is required on a first
// build and remembered in state.json after, so the routine invocation is the
// short one and the slug can never drift silently.
func TestPromptsBuildRemembersContributor(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	captureStdout(t)

	if err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms}); err != nil {
		t.Fatalf("first build: %v", err)
	}
	if err := ledgerPromptsBuild([]string{"-terms", terms}); err != nil {
		t.Fatalf("second build with no -contributor: %v", err)
	}

	got, err := store.Contributor(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != promptsAuthor {
		t.Fatalf("state.json records contributor %q, want %q", got, promptsAuthor)
	}
	if idx := readPromptsIndex(t, storeDir); idx.Contributor != promptsAuthor || idx.Slug != promptsSlug {
		t.Fatalf("index contributor/slug = %q/%q, want %q/%q", idx.Contributor, idx.Slug, promptsAuthor, promptsSlug)
	}
}

// TestPromptsSweepPrintsSessionsFileSyntax: the sweep's whole output is
// appendable — `carlos ledger prompts sweep >> ~/.carlos/prompts-sessions.txt`
// is the operator's own act, and a header or a comment the strict parser
// rejects would make that act produce an unbuildable file.
func TestPromptsSweepPrintsSessionsFileSyntax(t *testing.T) {
	_, root := promptsEnv(t)
	writePromptsSession(t, root, promptsSessionA,
		promptsUserLine("2026-08-03T09:14:02Z",
			"we ran ship-app.sh and promote-app.sh with CARLOS_RELEASE_KEY set"),
	)
	terms := writePromptsTerms(t, "ship-app.sh", "promote-app.sh", "CARLOS_RELEASE_KEY")

	buf := captureStdout(t)
	if err := ledgerPromptsSweep([]string{"-terms", terms}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	out := buf.String()

	if !strings.Contains(out, "withhold "+promptsSessionA+" security") {
		t.Fatalf("stdout = %q, want a proposed withhold line for the flagged session", out)
	}
	for _, verb := range []string{"withhold", "omit", "reviewed"} {
		if !strings.Contains(out, verb) {
			t.Fatalf("stdout = %q, want the header to explain the %q disposition", out, verb)
		}
	}
	for _, term := range []string{"ship-app.sh", "promote-app.sh", "CARLOS_RELEASE_KEY"} {
		if !strings.Contains(out, term) {
			t.Fatalf("stdout = %q, want the distinct terms named as a comment", out)
		}
	}
	ctl, err := control.ParseSessions(strings.NewReader(out))
	if err != nil {
		t.Fatalf("the sweep's own output does not parse as a sessions file (%v):\n%s", err, out)
	}
	c, ok := ctl[promptsSessionA]
	if !ok || c.Mode != control.ModeWithhold || c.Reason != control.Security {
		t.Fatalf("parsed disposition = %+v (present %v), want a withhold/security line", c, ok)
	}
}

// TestPromptsSweepIsSilentWhenAllFlagsAreDisposed: with -sessions the sweep
// prints only flags that have no disposition yet, so a second sweep after
// review appends nothing at all through `>>`.
func TestPromptsSweepIsSilentWhenAllFlagsAreDisposed(t *testing.T) {
	_, root := promptsEnv(t)
	writePromptsSession(t, root, promptsSessionA,
		promptsUserLine("2026-08-03T09:14:02Z",
			"we ran ship-app.sh and promote-app.sh with CARLOS_RELEASE_KEY set"),
	)
	terms := writePromptsTerms(t, "ship-app.sh", "promote-app.sh", "CARLOS_RELEASE_KEY")
	sessions := writePromptsSessionsFile(t, "reviewed "+promptsSessionA+" checked by hand, nothing published names a secret")

	buf := captureStdout(t)
	if err := ledgerPromptsSweep([]string{"-terms", terms, "-sessions", sessions}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if out := buf.String(); out != "" {
		t.Fatalf("stdout = %q, want complete silence once every flag is disposed", out)
	}
}

// TestPromptsBuildRefusesUndisposedFlagBeforeReadingContent: §6.3's disposition
// requirement, and the refusal lands BEFORE a transcript's content is read into
// a corpus — nothing is retained, nothing is staged, nothing is promoted.
func TestPromptsBuildRefusesUndisposedFlagBeforeReadingContent(t *testing.T) {
	storeDir, root := promptsEnv(t)
	writePromptsSession(t, root, promptsSessionA,
		promptsUserLine("2026-08-03T09:14:02Z",
			"we ran ship-app.sh and promote-app.sh with CARLOS_RELEASE_KEY set"),
	)
	terms := writePromptsTerms(t, "ship-app.sh", "promote-app.sh", "CARLOS_RELEASE_KEY")
	captureStdout(t)

	err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms})
	if err == nil {
		t.Fatal("a build over an undisposed crown-jewel flag succeeded")
	}
	msg := err.Error()
	if !strings.Contains(msg, promptsSessionA) {
		t.Fatalf("the refusal does not name the flagged session:\n%s", msg)
	}
	for _, verb := range []string{"withhold", "omit", "reviewed"} {
		if !strings.Contains(msg, verb) {
			t.Fatalf("the refusal does not offer the %q disposition:\n%s", verb, msg)
		}
	}
	if _, err := os.Stat(filepath.Join(storeDir, promptsSlug, "sessions")); !os.IsNotExist(err) {
		t.Fatalf("a retained sessions directory exists (%v) — content was read into a corpus before the sweep refused", err)
	}
	if _, err := os.Stat(filepath.Join(storeDir, promptsSlug, "staging")); !os.IsNotExist(err) {
		t.Fatalf("a staging directory exists (%v) — the refusal came after staging", err)
	}
	if promptsBuildPromoted(storeDir) {
		t.Fatal("a corpus was promoted despite an undisposed crown-jewel flag")
	}
}

// TestPromptsBuildRefusesMalformedSessionsFileBeforeReadingTranscripts: Plan 2's
// before-dialing convention applied to before-reading. The transcript root here
// does not exist at all, so a build that touched transcripts first would fail
// with a filesystem error instead of the parse error the operator needs.
func TestPromptsBuildRefusesMalformedSessionsFileBeforeReadingTranscripts(t *testing.T) {
	_, root := promptsEnv(t)
	terms := promptsCleanTerms(t)
	sessions := writePromptsSessionsFile(t, "withold "+promptsSessionA+" security")
	missing := filepath.Join(root, "does-not-exist")
	captureStdout(t)

	err := ledgerPromptsBuild([]string{
		"-contributor", promptsAuthor, "-terms", terms,
		"-sessions", sessions, "-transcripts", missing,
	})
	if err == nil {
		t.Fatal("a build with a malformed sessions file succeeded")
	}
	msg := err.Error()
	if !strings.Contains(msg, "withold") {
		t.Fatalf("the refusal does not name the unrecognised verb:\n%s", msg)
	}
	if strings.Contains(msg, missing) {
		t.Fatalf("the build reached the transcript root before parsing its control files:\n%s", msg)
	}
}

// TestPromptsBuildFailsClosedOnLeakscanHit: §6.5. The planted token is a
// confirmed redactor blind spot, so it reaches the staged corpus and the
// independently-written scanner is the thing that stops it.
func TestPromptsBuildFailsClosedOnLeakscanHit(t *testing.T) {
	storeDir, root := promptsEnv(t)
	writePromptsSession(t, root, promptsSessionA,
		promptsUserLine("2026-08-03T09:14:02Z", "try "+promptsBlindSpotToken+" next"),
	)
	terms := promptsCleanTerms(t)
	captureStdout(t)

	err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms})
	if err == nil {
		t.Fatal("a corpus carrying a high-entropy token was promoted")
	}
	msg := err.Error()
	if !strings.Contains(msg, "entropy") {
		t.Fatalf("the refusal does not name the rule that tripped:\n%s", msg)
	}
	if !strings.Contains(msg, promptsSessionA+".jsonl") {
		t.Fatalf("the refusal does not name the file:\n%s", msg)
	}
	if promptsBuildPromoted(storeDir) {
		t.Fatal("a corpus was promoted despite a leakscan hit")
	}
}

// TestPromptsBuildLeavesStagingOnFailure: a refused corpus is the thing an
// operator most needs to read, so staging survives and the refusal says where
// it is.
func TestPromptsBuildLeavesStagingOnFailure(t *testing.T) {
	storeDir, root := promptsEnv(t)
	writePromptsSession(t, root, promptsSessionA,
		promptsUserLine("2026-08-03T09:14:02Z", "try "+promptsBlindSpotToken+" next"),
	)
	terms := promptsCleanTerms(t)
	captureStdout(t)

	err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms})
	if err == nil {
		t.Fatal("the build succeeded")
	}
	staging := filepath.Join(storeDir, promptsSlug, "staging")
	entries, rerr := os.ReadDir(staging)
	if rerr != nil {
		t.Fatalf("staging was not left in place for inspection: %v", rerr)
	}
	if len(entries) == 0 {
		t.Fatal("staging is empty — there is nothing for an operator to inspect")
	}
	if !strings.Contains(err.Error(), staging) {
		t.Fatalf("the refusal does not say where staging is:\n%s", err)
	}
}

// TestPromptsBuildNeverPrintsASecret: a verifier that echoes the credential
// into a terminal is its own leak. Rule, file and path are printed; the
// excerpt is masked.
func TestPromptsBuildNeverPrintsASecret(t *testing.T) {
	_, root := promptsEnv(t)
	writePromptsSession(t, root, promptsSessionA,
		promptsUserLine("2026-08-03T09:14:02Z", "try "+promptsBlindSpotToken+" next"),
	)
	terms := promptsCleanTerms(t)

	buf := captureStdout(t)
	err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms})
	if err == nil {
		t.Fatal("the build succeeded")
	}
	printed := buf.String() + "\n" + err.Error()
	for _, secret := range []string{promptsBlindSpotToken, promptsBlindSpotToken[:12], promptsBlindSpotToken[10:22]} {
		if strings.Contains(printed, secret) {
			t.Fatalf("the refusal printed the secret (%q):\n%s", secret, printed)
		}
	}
	if !strings.Contains(printed, "entropy") {
		t.Fatalf("the refusal names no rule at all — masking must not cost the operator the finding:\n%s", printed)
	}
}

// TestPromptsBuildDryRunPromotesNothing: -dry-run stages, scans and prints the
// table, and leaves the live corpus exactly as it was (here: absent).
func TestPromptsBuildDryRunPromotesNothing(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)

	buf := captureStdout(t)
	if err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms, "-dry-run"}); err != nil {
		t.Fatalf("dry-run build: %v", err)
	}
	out := buf.String()

	if promptsBuildPromoted(storeDir) {
		t.Fatal("-dry-run promoted a corpus")
	}
	if !strings.Contains(out, "-dry-run") {
		t.Fatalf("stdout = %q, want the dry-run line", out)
	}
	if strings.Contains(out, "built corpus") {
		t.Fatalf("stdout = %q, -dry-run must not claim a corpus was built into place", out)
	}
	for _, want := range []string{"sessions", "prompts", "summarised", "redactions", "withheld", "omitted", "security-reviewed"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout = %q, want the table to carry the %q row", out, want)
		}
	}
	if _, err := os.Stat(filepath.Join(storeDir, promptsSlug, "sessions")); !os.IsNotExist(err) {
		t.Fatalf("-dry-run wrote retained sessions (%v) — it must write nothing outside staging", err)
	}

	// And the same invocation without -dry-run does promote.
	if err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms}); err != nil {
		t.Fatalf("build: %v", err)
	}
	if !promptsBuildPromoted(storeDir) {
		t.Fatal("the real build promoted nothing")
	}
}

// TestPromptsBuildWithoutKeyStillBuilds: a nil Summariser IS the no-key path.
// `carlos` must build and run on a box with no key, forever.
func TestPromptsBuildWithoutKeyStillBuilds(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)

	buf := captureStdout(t)
	if err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms}); err != nil {
		t.Fatalf("keyless build: %v", err)
	}
	out := buf.String()

	idx := readPromptsIndex(t, storeDir)
	if idx.Totals.Sessions != 1 {
		t.Fatalf("index totals sessions = %d, want 1", idx.Totals.Sessions)
	}
	if idx.Totals.Summarised != 0 {
		t.Fatalf("index totals summarised = %d, want 0 with no key", idx.Totals.Summarised)
	}
	if !strings.Contains(out, "built corpus "+promptsSlug) {
		t.Fatalf("stdout = %q, want the built-corpus summary line", out)
	}
	if !strings.Contains(out, "carlos ledger prompts build") {
		t.Fatalf("stdout = %q, want the exact re-run line that would fill the summaries in", out)
	}
}

// TestPromptsBuildWithoutKeyCarriesCachedSummariesForward: §5.2 — a keyless run
// still carries every cached summary and gist forward, through TODAY's rules.
func TestPromptsBuildWithoutKeyCarriesCachedSummariesForward(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	captureStdout(t)

	fake := &countingSummariser{}
	usePromptsSummariser(t, fake)
	if err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms}); err != nil {
		t.Fatalf("first build: %v", err)
	}
	if idx := readPromptsIndex(t, storeDir); idx.Totals.Summarised != 1 {
		t.Fatalf("first build summarised = %d, want 1", idx.Totals.Summarised)
	}
	before := fake.calls()

	// Now the key is gone: the seam resolves to nil, exactly as it does on a
	// box with no ANTHROPIC_API_KEY.
	usePromptsSummariser(t, nil)
	if err := ledgerPromptsBuild([]string{"-terms", terms}); err != nil {
		t.Fatalf("keyless rebuild: %v", err)
	}
	idx := readPromptsIndex(t, storeDir)
	if idx.Totals.Summarised != 1 {
		t.Fatalf("keyless rebuild summarised = %d, want the cached summary carried forward", idx.Totals.Summarised)
	}
	if len(idx.Sessions) != 1 || !strings.Contains(idx.Sessions[0].Summary, "summary of") {
		t.Fatalf("the cached summary did not survive the keyless rebuild: %+v", idx.Sessions)
	}
	if fake.calls() != before {
		t.Fatalf("the keyless rebuild made %d further calls, want 0", fake.calls()-before)
	}
}

// TestPromptsBuildRespectsMaxCalls: -max-calls is the cost lever, and it caps
// API calls without failing the build — an unsummarised row is a row, and the
// operator is told how many were skipped.
func TestPromptsBuildRespectsMaxCalls(t *testing.T) {
	_, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	promptsDefaultSession(t, root, promptsSessionB)
	terms := promptsCleanTerms(t)

	fake := &countingSummariser{}
	usePromptsSummariser(t, fake)
	buf := captureStdout(t)
	if err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms, "-max-calls", "1"}); err != nil {
		t.Fatalf("build: %v", err)
	}
	if got := fake.calls(); got != 1 {
		t.Fatalf("the summariser was called %d times under -max-calls 1", got)
	}
	if out := buf.String(); !strings.Contains(out, "-max-calls") {
		t.Fatalf("stdout = %q, want the skipped-call count named", out)
	}
}

// TestPromptsBuildSecondRunAddsOnlyNewSessions: the build is cumulative and
// idempotent. A second run over an unchanged tree promotes a byte-identical
// manifest and pays for nothing; a new session moves the manifest and is the
// only thing summarised.
func TestPromptsBuildSecondRunAddsOnlyNewSessions(t *testing.T) {
	storeDir, root := promptsEnv(t)
	usePromptsClock(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)

	fake := &countingSummariser{}
	usePromptsSummariser(t, fake)
	captureStdout(t)

	args := []string{"-contributor", promptsAuthor, "-terms", terms}
	if err := ledgerPromptsBuild(args); err != nil {
		t.Fatalf("first build: %v", err)
	}
	first := promptsManifestSHA(t, storeDir)
	afterFirst := fake.calls()
	if afterFirst == 0 {
		t.Fatal("the first build made no summariser calls at all — the fixture is not exercising the seam")
	}

	if err := ledgerPromptsBuild(args); err != nil {
		t.Fatalf("second build: %v", err)
	}
	if got := promptsManifestSHA(t, storeDir); got != first {
		t.Fatalf("a second build over an unchanged tree moved the manifest: %s then %s", first, got)
	}
	if fake.calls() != afterFirst {
		t.Fatalf("the second build made %d further summariser calls, want 0", fake.calls()-afterFirst)
	}

	promptsDefaultSession(t, root, promptsSessionB)
	if err := ledgerPromptsBuild(args); err != nil {
		t.Fatalf("third build: %v", err)
	}
	if got := promptsManifestSHA(t, storeDir); got == first {
		t.Fatalf("a new session did not move the manifest (%s)", got)
	}
	idx := readPromptsIndex(t, storeDir)
	if idx.Totals.Sessions != 2 {
		t.Fatalf("index totals sessions = %d, want 2", idx.Totals.Sessions)
	}
	if fake.calls() != 2*afterFirst {
		t.Fatalf("the third build made %d calls in total, want %d — only the new session should have been paid for", fake.calls(), 2*afterFirst)
	}
}

// TestPromptsBuildDryRunStillScans: §6.5 is not a promotion-time check, it is a
// build-time one, and -dry-run is a build. The staged bytes an operator is
// about to read by hand — and the ones a later real build would promote — must
// have passed the scanner before the table claims anything about them.
//
// This exists because the property was true only by STRUCTURE: the scan sits
// before the promote inside BuildCorpus, so a refactor that moved verify into
// the !DryRun branch would be a silent hole with every other test still green.
func TestPromptsBuildDryRunStillScans(t *testing.T) {
	storeDir, root := promptsEnv(t)
	writePromptsSession(t, root, promptsSessionA,
		promptsUserLine("2026-08-03T09:14:02Z", "try "+promptsBlindSpotToken+" next"),
	)
	terms := promptsCleanTerms(t)

	buf := captureStdout(t)
	err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms, "-dry-run"})
	if err == nil {
		t.Fatal("-dry-run reported a corpus the scanner had never seen")
	}
	if !strings.Contains(err.Error(), "entropy") {
		t.Fatalf("the dry run's refusal does not name the rule that tripped:\n%s", err)
	}
	if promptsBuildPromoted(storeDir) {
		t.Fatal("-dry-run promoted a corpus")
	}
	// A refused dry run prints no table: the numbers would describe a corpus
	// that is not allowed to exist.
	if out := buf.String(); strings.Contains(out, "-dry-run:") {
		t.Fatalf("stdout = %q, want no dry-run summary for a corpus that failed the scan", out)
	}
}

// TestPromptsBuildDryRunKeepsWhatItPaidFor: the runbook says dry-run first,
// then build. If the dry run discarded its summary cache, that sequence would
// buy every summary twice and -max-calls would be measuring the wrong number.
// The rule the exception follows: a dry run skips the writes that change WHAT
// is built, and keeps the write that only changes what it COSTS.
func TestPromptsBuildDryRunKeepsWhatItPaidFor(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	captureStdout(t)

	fake := &countingSummariser{}
	usePromptsSummariser(t, fake)

	args := []string{"-contributor", promptsAuthor, "-terms", terms}
	if err := ledgerPromptsBuild(append(append([]string{}, args...), "-dry-run")); err != nil {
		t.Fatalf("dry-run build: %v", err)
	}
	spent := fake.calls()
	if spent == 0 {
		t.Fatal("the dry run made no summariser calls — the fixture is not exercising the seam")
	}

	if err := ledgerPromptsBuild(args); err != nil {
		t.Fatalf("build: %v", err)
	}
	if fake.calls() != spent {
		t.Fatalf("the build after a dry run made %d further call(s) — the dry run's spend must carry", fake.calls()-spent)
	}
	if idx := readPromptsIndex(t, storeDir); idx.Totals.Summarised != 1 {
		t.Fatalf("summarised = %d, want the dry run's cached line in the promoted corpus", idx.Totals.Summarised)
	}
}

// TestPromptsSweepRefusesAMissingTranscriptRoot: sweep is the FIRST prompts
// command a new contributor runs, so it is the one that most needs the
// actionable wording. The guard lives in the shared resolver rather than beside
// build's caller precisely so this verb cannot be the one that misses it.
func TestPromptsSweepRefusesAMissingTranscriptRoot(t *testing.T) {
	_, root := promptsEnv(t)
	terms := promptsCleanTerms(t)
	missing := filepath.Join(root, "not-a-transcript-root")
	captureStdout(t)

	err := ledgerPromptsSweep([]string{"-terms", terms, "-transcripts", missing})
	if err == nil {
		t.Fatal("the sweep accepted a transcript root that does not exist")
	}
	for _, want := range []string{missing, "-transcripts", "CLAUDE_PROJECTS_DIR"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not mention %q — a raw walk error names a path the operator never typed and no way to fix it:\n%s", want, err)
		}
	}
}

// TestPromptsBuildRefusesANegativeMaxCalls: 0 means no cap, so a negative
// budget would read as one and silently make every summary call.
func TestPromptsBuildRefusesANegativeMaxCalls(t *testing.T) {
	_, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	captureStdout(t)

	err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms, "-max-calls", "-1"})
	if err == nil || !strings.Contains(err.Error(), "-max-calls") {
		t.Fatalf("a negative -max-calls was accepted (err = %v)", err)
	}
}

// TestPromptsMissingTermsFileNamesTheRemedy: the default -terms path is
// repo-relative, so the usual cause of this failure is a working directory
// outside a platform checkout. Naming the file back to the operator, which is
// what an earlier draft did, is the one thing that cannot help.
func TestPromptsMissingTermsFileNamesTheRemedy(t *testing.T) {
	_, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	// t.Chdir, not os.Chdir with a cleanup: it restores the directory itself and
	// refuses outright in a parallel test, which is the failure mode a
	// hand-rolled chdir hides until some unrelated test starts failing.
	t.Chdir(t.TempDir())
	captureStdout(t)

	err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor})
	if err == nil {
		t.Fatal("a build with no reachable crown-jewel list succeeded — §6.3's sweep is mandatory")
	}
	for _, want := range []string{"platform checkout", "-terms", "mandatory"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not carry %q:\n%s", want, err)
		}
	}
}

// ---- carlos ledger prompts publish (Plan 4, Task 9) ----

// promptsConsole is a stateful fake of the three ledger doors a prompts
// publish touches, for as many apps as a test names. It stores every blob it
// is posted, serves the entries door out of what it has actually been
// appended, and records the ORDER of every write — which is the only way
// "blobs first, every one, then the manifest blob, then the append" can be
// asserted rather than assumed.
//
// It counts EVERY request, including the ones it does not route, so a test can
// assert that a refusal happened before anything was dialed at all.
type promptsConsole struct {
	t          *testing.T
	url        string
	requests   int
	order      []string // "blob:<sha256>" / "append", in the order the doors saw them
	blobs      map[string][]byte
	appends    map[string][]json.RawMessage // per APP: a blob namespace and a chain belong to one app
	blobStatus int                          // non-zero: answer every blob POST with this status
	blobBody   string                       // ... and this body
}

// appended is one app's chain, in append order.
func (c *promptsConsole) appended(app string) []json.RawMessage { return c.appends[app] }

// promptsEntriesResponse is one entries-door page carrying a single entry
// whose payload is raw — the head a second publish reads back to decide
// whether anything changed.
func promptsEntriesResponse(raw json.RawMessage) map[string]any {
	return map[string]any{
		"entries": []map[string]any{{
			"key":    "ledgers/" + apiTestAccount + "/platform/prompts/entries/x.json",
			"sha256": strings.Repeat("a", 64),
			"entry": map[string]any{
				"schema": 1, "ledger": prompts.LedgerName, "writer": "vicky@keymail.dev",
				"ts": "2026-08-04T00:00:00Z", "payload": raw,
				"prev_key": "", "prev_sha256": "",
			},
		}},
		"next": nil, "count": 1,
	}
}

func newPromptsConsole(t *testing.T, apps ...string) *promptsConsole {
	t.Helper()
	if len(apps) == 0 {
		apps = []string{"platform"}
	}
	c := &promptsConsole{t: t, blobs: map[string][]byte{}, appends: map[string][]json.RawMessage{}}
	mux := http.NewServeMux()
	for _, app := range apps {
		app := app
		base := "/api/cli/apps/" + apiTestAccount + "/" + app + "/ledgers/" + prompts.LedgerName
		mux.HandleFunc("GET "+base+"/entries", func(w http.ResponseWriter, r *http.Request) {
			chain := c.appends[app]
			if len(chain) == 0 {
				// An unwritten chain is genesis, not a failure.
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(promptsEntriesResponse(chain[len(chain)-1]))
		})
		mux.HandleFunc("POST "+base+"/blobs", func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			sha := ledger.SHA256Hex(body)
			c.order = append(c.order, "blob:"+sha)
			if c.blobStatus != 0 {
				w.WriteHeader(c.blobStatus)
				io.WriteString(w, c.blobBody)
				return
			}
			c.blobs[sha] = body
			json.NewEncoder(w).Encode(map[string]string{"sha256": sha})
		})
		mux.HandleFunc("POST "+base+"/append", func(w http.ResponseWriter, r *http.Request) {
			c.order = append(c.order, "append")
			var in struct {
				Payload json.RawMessage `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
				return
			}
			c.appends[app] = append(c.appends[app], in.Payload)
			json.NewEncoder(w).Encode(map[string]any{"count": len(c.appends[app]), "sha256": strings.Repeat("c", 64)})
		})
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.requests++
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	c.url = ts.URL

	useTempCredentials(t)
	clearDeploymentEnv(t)
	loginTo(t, ts.URL, "vicky@keymail.dev")
	return c
}

// writes reports the door-order slice since index from — how every ordering
// assertion below reads one publish's writes out of a whole test's history.
func (c *promptsConsole) writes(from int) []string { return c.order[from:] }

// readPromptsManifest reads the promoted corpus's manifest — the name → sha
// map a publish's upload set is diffed against.
func readPromptsManifest(t *testing.T, storeDir string) prompts.Manifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(storeDir, promptsSlug, "build", prompts.ManifestFile))
	if err != nil {
		t.Fatalf("reading the promoted manifest: %v", err)
	}
	var m prompts.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decoding the promoted manifest: %v", err)
	}
	return m
}

// promptsBuilt runs one build over root's transcripts and fails the test if it
// refuses — every publish test starts from a corpus, and a build that broke is
// not a publish result worth reading.
func promptsBuilt(t *testing.T, terms string) {
	t.Helper()
	if err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms}); err != nil {
		t.Fatalf("build: %v", err)
	}
}

func promptsPublishArgs(extra ...string) []string {
	return append([]string{"-app", "platform", "-account", apiTestAccount, "-yes"}, extra...)
}

// TestPromptsPublishRequiresApp: -app names the chain this corpus goes on and
// has no safe default. The refusal must come before anything else — there are
// deliberately no credentials in this test, so a publish that resolved a
// console session would log.Fatal the whole test binary rather than fail here.
func TestPromptsPublishRequiresApp(t *testing.T) {
	promptsEnv(t)
	captureStdout(t)

	err := ledgerPromptsPublish([]string{"-account", apiTestAccount, "-yes"})
	if err == nil || !strings.Contains(err.Error(), "-app") {
		t.Fatalf("publish with no -app returned %v, want a usage refusal naming -app", err)
	}
}

// TestPromptsPublishRefusesWithoutABuild: the publish never builds (ruling
// 11). A machine with no promoted corpus is not an error — it is a machine
// that has not run the offline verb yet — so this exits 0 naming the verb that
// would fix it, and dials nothing.
func TestPromptsPublishRefusesWithoutABuild(t *testing.T) {
	_, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	buf := captureStdout(t)

	const want = "nothing to publish — run carlos ledger prompts build first"
	if err := ledgerPromptsPublish(promptsPublishArgs()); err != nil {
		t.Fatalf("publish on a machine with no registry state: %v — that is a normal state, not a fault", err)
	}
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("stdout = %q, want %q", buf.String(), want)
	}

	// A -dry-run build writes state.json and the caches but promotes nothing,
	// so this is the other half of "no built corpus": state exists, a live
	// build does not.
	buf.Reset()
	if err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms, "-dry-run"}); err != nil {
		t.Fatalf("dry-run build: %v", err)
	}
	buf.Reset()
	if err := ledgerPromptsPublish(promptsPublishArgs()); err != nil {
		t.Fatalf("publish after a dry-run build: %v", err)
	}
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("stdout = %q, want %q", buf.String(), want)
	}
	if c.requests != 0 {
		t.Fatalf("the console saw %d request(s); a publish with nothing to publish must dial nothing", c.requests)
	}
}

// TestPromptsPublishReVerifiesBeforeDialing: the gate is on the bytes going
// up, not on bytes that passed an hour ago (ruling 11). A corpus hand-edited
// after a clean build must refuse — before a console session is resolved, and
// without echoing the planted secret into the terminal.
func TestPromptsPublishReVerifiesBeforeDialing(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	captureStdout(t)
	promptsBuilt(t, terms)

	c := newPromptsConsole(t)

	// The live corpus, edited by hand after the build passed its own scan.
	live := filepath.Join(storeDir, promptsSlug, "build", promptsSessionA+".jsonl")
	raw, err := os.ReadFile(live)
	if err != nil {
		t.Fatal(err)
	}
	planted := fmt.Sprintf("{\"n\":99,\"role\":\"user\",\"ts\":\"2026-08-03T10:00:00Z\",\"text\":%q}\n", "token "+promptsBlindSpotToken)
	if err := os.WriteFile(live, append(raw, []byte(planted)...), 0o600); err != nil {
		t.Fatal(err)
	}

	err = ledgerPromptsPublish(promptsPublishArgs())
	if err == nil {
		t.Fatal("publish accepted a corpus with a planted secret — the second leakscan pass is the one that catches a hand-edited corpus")
	}
	if c.requests != 0 {
		t.Fatalf("the console saw %d request(s); the re-scan must refuse BEFORE anything is dialed", c.requests)
	}
	if strings.Contains(err.Error(), promptsBlindSpotToken) {
		t.Fatalf("the refusal echoed the planted secret into the terminal:\n%s", err)
	}
	if !strings.Contains(err.Error(), "entropy") {
		t.Fatalf("the refusal does not name the rule that fired:\n%s", err)
	}
}

// TestPromptsPublishUnchangedManifestAppendsNothing: the operator's real
// sequence is build → publish → BUILD AGAIN → publish, and the second publish
// must append nothing. The rebuild is the point: Task 8 took the wall clock
// out of the manifest so that a rebuild over an unchanged tree produces an
// identical sha, and a test that re-published one build's frozen output would
// pass even if it had not. The clock is deliberately NOT pinned here.
func TestPromptsPublishUnchangedManifestAppendsNothing(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	buf := captureStdout(t)

	promptsBuilt(t, terms)
	first := promptsManifestSHA(t, storeDir)
	if err := ledgerPromptsPublish(promptsPublishArgs()); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	if len(c.appended("platform")) != 1 {
		t.Fatalf("the first publish appended %d entries, want 1", len(c.appended("platform")))
	}
	mark := len(c.order)

	promptsBuilt(t, terms)
	if second := promptsManifestSHA(t, storeDir); second != first {
		t.Fatalf("a rebuild over an unchanged tree moved the manifest sha (%s → %s) — the publish short-circuit is unreachable if it does", first[:12], second[:12])
	}

	buf.Reset()
	if err := ledgerPromptsPublish(promptsPublishArgs()); err != nil {
		t.Fatalf("second publish: %v", err)
	}
	if want := "prompts unchanged (manifest " + first[:12] + ") — nothing appended"; !strings.Contains(buf.String(), want) {
		t.Fatalf("stdout = %q, want %q", buf.String(), want)
	}
	if got := c.writes(mark); len(got) != 0 {
		t.Fatalf("the second publish wrote %v, want nothing — no blob, no append", got)
	}
}

// TestPromptsPublishSkipsAlreadyUploadedBlobs: a blob is content-addressed, so
// "already uploaded" is exactly "same sha". A second publish after a rebuild
// that added one session must upload the new material and not the old.
func TestPromptsPublishSkipsAlreadyUploadedBlobs(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	buf := captureStdout(t)

	promptsBuilt(t, terms)
	firstManifest := readPromptsManifest(t, storeDir)
	sessionASHA := firstManifest.Files[promptsSessionA+".jsonl"]
	if sessionASHA == "" {
		t.Fatalf("the first build's manifest has no row for session A: %v", firstManifest.Files)
	}
	if err := ledgerPromptsPublish(promptsPublishArgs()); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	mark := len(c.order)

	// Session B's own content: two sessions with identical bytes would produce
	// ONE blob (content addressing), and this test would be asserting nothing.
	writePromptsSession(t, root, promptsSessionB,
		promptsUserLine("2026-08-04T09:14:02Z", "add the publish verb"),
		promptsAssistantLine("2026-08-04T09:14:31Z", promptsReply(), "Edit"),
	)
	promptsBuilt(t, terms)
	second := readPromptsManifest(t, storeDir)
	if second.Files[promptsSessionA+".jsonl"] != sessionASHA {
		t.Fatal("session A's blob changed across the rebuild — this test can prove nothing about skipping")
	}

	buf.Reset()
	if err := ledgerPromptsPublish(promptsPublishArgs()); err != nil {
		t.Fatalf("second publish: %v", err)
	}
	for _, w := range c.writes(mark) {
		if w == "blob:"+sessionASHA {
			t.Fatal("the second publish re-uploaded session A's unchanged blob")
		}
	}
	if !strings.Contains(buf.String(), "blob:"+second.Files[promptsSessionB+".jsonl"]) &&
		!containsBlobWrite(c.writes(mark), second.Files[promptsSessionB+".jsonl"]) {
		t.Fatalf("the second publish did not upload session B's new blob; writes = %v", c.writes(mark))
	}
	// The line says what it is about to spend, and it must be honest about
	// both numbers: k of n, not n of n.
	if !strings.Contains(buf.String(), "uploading ") {
		t.Fatalf("stdout = %q, want the uploading line", buf.String())
	}
	k, n := promptsUploadCounts(t, buf.String())
	if k >= n {
		t.Fatalf("uploading %d of %d blobs — a rebuild that changed one session must skip the rest", k, n)
	}
}

func containsBlobWrite(writes []string, sha string) bool {
	for _, w := range writes {
		if w == "blob:"+sha {
			return true
		}
	}
	return false
}

// promptsUploadCounts reads "uploading <k> of <n> blobs" back off stdout.
func promptsUploadCounts(t *testing.T, out string) (int, int) {
	t.Helper()
	m := regexp.MustCompile(`uploading (\d+) of (\d+) blobs`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("stdout = %q, want an \"uploading <k> of <n> blobs\" line", out)
	}
	k, _ := strconv.Atoi(m[1])
	n, _ := strconv.Atoi(m[2])
	return k, n
}

// TestPromptsPublishUploadsManifestBeforeAppending: the manifest is the object
// the chain commits to, so it goes up LAST of the blobs and before the append
// — an entry naming a manifest that is not stored is the one failure the chain
// cannot survive.
func TestPromptsPublishUploadsManifestBeforeAppending(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	captureStdout(t)

	promptsBuilt(t, terms)
	manifestSHA := promptsManifestSHA(t, storeDir)
	if err := ledgerPromptsPublish(promptsPublishArgs()); err != nil {
		t.Fatalf("publish: %v", err)
	}

	writes := c.writes(0)
	if len(writes) < 2 || writes[len(writes)-1] != "append" {
		t.Fatalf("writes = %v, want the append last", writes)
	}
	if got := writes[len(writes)-2]; got != "blob:"+manifestSHA {
		t.Fatalf("the write before the append was %q, want the manifest blob %q", got, "blob:"+manifestSHA)
	}
	if _, ok := c.blobs[manifestSHA]; !ok {
		t.Fatal("the manifest blob never reached the door")
	}
}

// TestPromptsPublishAppendsAfterEveryBlob: every object the manifest names is
// stored before the chain commits to the manifest. A partial publish leaves
// orphan blobs — harmless, unreferenced and content-addressed — never an entry
// pointing at nothing.
func TestPromptsPublishAppendsAfterEveryBlob(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	promptsDefaultSession(t, root, promptsSessionB)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	captureStdout(t)

	promptsBuilt(t, terms)
	m := readPromptsManifest(t, storeDir)
	if len(m.Files) < 3 {
		t.Fatalf("the corpus has only %d files; this test needs several to mean anything", len(m.Files))
	}
	if err := ledgerPromptsPublish(promptsPublishArgs()); err != nil {
		t.Fatalf("publish: %v", err)
	}

	writes := c.writes(0)
	appendAt := -1
	for i, w := range writes {
		if w == "append" {
			appendAt = i
		}
	}
	if appendAt != len(writes)-1 {
		t.Fatalf("writes = %v, want exactly one append, last", writes)
	}
	for name, sha := range m.Files {
		if !containsBlobWrite(writes[:appendAt], sha) {
			t.Fatalf("%s (sha %s) was not uploaded before the append; writes = %v", name, sha[:12], writes)
		}
	}
}

// TestPromptsPublishDryRunSendsNothing: -dry-run reads the chain's head and
// prints exactly what a real run would spend, and writes nothing at all — no
// blob, no entry, no publish record.
func TestPromptsPublishDryRunSendsNothing(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	buf := captureStdout(t)

	promptsBuilt(t, terms)
	buf.Reset()
	if err := ledgerPromptsPublish([]string{"-app", "platform", "-account", apiTestAccount, "-dry-run"}); err != nil {
		t.Fatalf("dry-run publish: %v", err)
	}

	for _, w := range c.writes(0) {
		t.Fatalf("-dry-run wrote %q — it must send nothing", w)
	}
	if len(c.appended("platform")) != 0 {
		t.Fatalf("-dry-run appended %d entries", len(c.appended("platform")))
	}
	out := buf.String()
	if !strings.Contains(out, "uploading ") || !strings.Contains(out, "-dry-run") {
		t.Fatalf("stdout = %q, want the upload line and a -dry-run stop", out)
	}
	st, err := store.Open(storeDir, promptsAuthor)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := st.Published()
	if err != nil {
		t.Fatal(err)
	}
	if len(pub.Entries) != 0 {
		t.Fatalf("-dry-run recorded %d publish entries", len(pub.Entries))
	}
}

// TestPromptsPublishConfirmNoSendsNothing: without -yes the verb confirms
// interactively, and "n" must send nothing. Publication is not recoverable;
// the confirmation is the last place a contributor can still say no.
func TestPromptsPublishConfirmNoSendsNothing(t *testing.T) {
	_, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	captureStdout(t)
	promptsBuilt(t, terms)
	swapStdin(t, "n\n")

	if err := ledgerPromptsPublish([]string{"-app", "platform", "-account", apiTestAccount}); err != nil {
		t.Fatalf("answering no is not an error: %v", err)
	}
	for _, w := range c.writes(0) {
		t.Fatalf("answering no still wrote %q", w)
	}
}

// TestPromptsPublishRecordsWhatItPublished: published.json is what makes the
// next publish cheap, and it records the manifest the chain committed to plus
// the sha of every file this machine put up.
func TestPromptsPublishRecordsWhatItPublished(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	buf := captureStdout(t)

	promptsBuilt(t, terms)
	m := readPromptsManifest(t, storeDir)
	manifestSHA := promptsManifestSHA(t, storeDir)
	buf.Reset()
	if err := ledgerPromptsPublish(promptsPublishArgs()); err != nil {
		t.Fatalf("publish: %v", err)
	}

	st, err := store.Open(storeDir, promptsAuthor)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := st.Published()
	if err != nil {
		t.Fatal(err)
	}
	if len(pub.Entries) != 1 {
		t.Fatalf("published.json holds %d entries, want 1", len(pub.Entries))
	}
	e := pub.Entries[0]
	if e.ManifestSHA256 != manifestSHA {
		t.Fatalf("recorded manifest %q, want %q", e.ManifestSHA256, manifestSHA)
	}
	if e.TS == "" {
		t.Fatal("the record carries no timestamp")
	}
	for name, sha := range m.Files {
		if e.Files[name] != sha {
			t.Fatalf("recorded %s = %q, want %q", name, e.Files[name], sha)
		}
	}
	// The published payload is what a reader of the chain sees, and it must
	// carry this corpus's own manifest hash and counts.
	if len(c.appended("platform")) != 1 {
		t.Fatalf("the console saw %d appends, want 1", len(c.appended("platform")))
	}
	p, err := prompts.ParsePayload(c.appended("platform")[0])
	if err != nil {
		t.Fatalf("the appended payload does not validate: %v", err)
	}
	idx := readPromptsIndex(t, storeDir)
	if p.ManifestSHA256 != manifestSHA || p.Sessions != idx.Totals.Sessions || p.Prompts != idx.Totals.Prompts {
		t.Fatalf("payload = %+v, want manifest %s and the index's own totals %+v", p, manifestSHA[:12], idx.Totals)
	}
	want := fmt.Sprintf("published prompts: entry #1 (sha %s), manifest %s", strings.Repeat("c", 64)[:12], manifestSHA[:12])
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("stdout = %q, want %q", buf.String(), want)
	}
}

// TestPromptsPublishRecordIsScopedToItsTarget: blob storage is per-app, so
// "already uploaded" is a fact about ONE app's blob namespace. Publishing the
// same corpus to a second app must upload everything again — skipping there
// would append an entry naming objects that app has never stored.
func TestPromptsPublishRecordIsScopedToItsTarget(t *testing.T) {
	_, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	newPromptsConsole(t, "platform", "sidecar")
	buf := captureStdout(t)

	promptsBuilt(t, terms)
	if err := ledgerPromptsPublish(promptsPublishArgs()); err != nil {
		t.Fatalf("first publish: %v", err)
	}

	buf.Reset()
	if err := ledgerPromptsPublish([]string{"-app", "sidecar", "-account", apiTestAccount, "-yes"}); err != nil {
		t.Fatalf("publish to a second app: %v", err)
	}
	k, n := promptsUploadCounts(t, buf.String())
	if k != n {
		t.Fatalf("uploading %d of %d blobs to an app that has never seen this corpus — a skipped blob there is an entry pointing at nothing", k, n)
	}
}

// TestPromptsPublishSurfacesBlobCapRefusal: the write door's caps are the
// authority, and a refusal from it must reach the operator verbatim rather
// than as a bare status — and must never be followed by an append.
func TestPromptsPublishSurfacesBlobCapRefusal(t *testing.T) {
	_, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	captureStdout(t)

	promptsBuilt(t, terms)
	c.blobStatus = http.StatusRequestEntityTooLarge
	c.blobBody = `{"error":"blob is 5242881 bytes, over the 4194304 byte cap"}`

	err := ledgerPromptsPublish(promptsPublishArgs())
	if err == nil {
		t.Fatal("publish succeeded even though every blob upload was refused")
	}
	if !strings.Contains(err.Error(), "over the 4194304 byte cap") {
		t.Fatalf("the door's own refusal did not reach the operator:\n%s", err)
	}
	if len(c.appended("platform")) != 0 {
		t.Fatal("an entry was appended after a blob upload failed — the chain committed to an object that was never stored")
	}
}

// TestPromptsPublishRefusesWhenTheCrownJewelListHasChanged: the live case is
// ordinary workflow, not an adversary — a corpus built on Monday, a new
// crown-jewel term merged by PR on Wednesday, a publish on Friday. Scanning
// against TODAY's list is the strong direction, and the honest answer to drift
// is a rebuild rather than a publish nothing objected to.
func TestPromptsPublishRefusesWhenTheCrownJewelListHasChanged(t *testing.T) {
	_, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	captureStdout(t)
	promptsBuilt(t, terms)

	// Wednesday's PR.
	raw, err := os.ReadFile(terms)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(terms, append(raw, []byte("ZZCROWNDZZ\n")...), 0o600); err != nil {
		t.Fatal(err)
	}

	err = ledgerPromptsPublish(promptsPublishArgs())
	if err == nil {
		t.Fatal("publish accepted a corpus scanned against an older crown-jewel list")
	}
	for _, want := range []string{"changed since this corpus was built", terms, "carlos ledger prompts build"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not carry %q:\n%s", want, err)
		}
	}
	if c.requests != 0 {
		t.Fatalf("the console saw %d request(s); drift is caught before anything is dialed", c.requests)
	}
}

// TestPromptsPublishRescanUsesTheBuildsLiteralSet: the publish-time scan runs
// with the build's own configuration, so the three classes no pattern rule can
// stand in for — the personal budget, the sentinels, the crown-jewel terms —
// are live at the LAST gate too. The planted string is deliberately one no
// pattern rule can see, which the test asserts rather than assumes.
func TestPromptsPublishRescanUsesTheBuildsLiteralSet(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	personal := filepath.Join(t.TempDir(), "prompts-personal.txt")
	const secret = "the cottage on quarry lane"
	if err := os.WriteFile(personal, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newPromptsConsole(t)
	captureStdout(t)
	if err := ledgerPromptsBuild([]string{"-contributor", promptsAuthor, "-terms", terms, "-personal", personal}); err != nil {
		t.Fatalf("build: %v", err)
	}

	live := filepath.Join(storeDir, promptsSlug, "build", promptsSessionA+".jsonl")
	raw, err := os.ReadFile(live)
	if err != nil {
		t.Fatal(err)
	}
	planted := fmt.Sprintf("{\"n\":99,\"role\":\"user\",\"ts\":\"2026-08-03T10:00:00Z\",\"text\":%q}\n", "meet me at "+secret)
	body := append(raw, []byte(planted)...)
	if err := os.WriteFile(live, body, 0o600); err != nil {
		t.Fatal(err)
	}
	// The load-bearing half: with no literal set, this corpus passes. Only the
	// build's recorded personal budget catches it.
	if hits := leakscan.Scan(leakscan.Config{}, promptsSessionA+".jsonl", body); len(hits) != 0 {
		t.Fatalf("a pattern rule already catches the planted string (%v) — this test would pass without the literal set and prove nothing", hits)
	}

	err = ledgerPromptsPublish(promptsPublishArgs())
	if err == nil {
		t.Fatal("publish accepted a corpus carrying a personal-budget string")
	}
	if !strings.Contains(err.Error(), "literal") {
		t.Fatalf("the refusal does not name the literal rule — the publish scanned with an empty literal set:\n%s", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("the refusal echoed the contributor's own personal string:\n%s", err)
	}
	if c.requests != 0 {
		t.Fatalf("the console saw %d request(s)", c.requests)
	}
}

// TestPromptsPublishRefusesACorpusWithNoRecordedInputs: a corpus built before
// the record existed cannot be re-scanned with the rules it was built under,
// and the publish will not quietly scan with a weaker configuration instead.
func TestPromptsPublishRefusesACorpusWithNoRecordedInputs(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	captureStdout(t)
	promptsBuilt(t, terms)
	if err := os.Remove(filepath.Join(storeDir, promptsSlug, "build-inputs.json")); err != nil {
		t.Fatal(err)
	}

	err := ledgerPromptsPublish(promptsPublishArgs())
	if err == nil {
		t.Fatal("publish accepted a corpus with no recorded build inputs")
	}
	for _, want := range []string{"predates the recorded build inputs", "carlos ledger prompts build"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not carry %q:\n%s", want, err)
		}
	}
	if c.requests != 0 {
		t.Fatalf("the console saw %d request(s)", c.requests)
	}
}

// TestPromptsPublishNamesWhoseCorpusItIs: -dry-run and -yes both skip the
// confirmation line, so the review path the runbook sends an operator down
// must say which contributor, machine and slug are about to go public.
func TestPromptsPublishNamesWhoseCorpusItIs(t *testing.T) {
	_, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	newPromptsConsole(t)
	buf := captureStdout(t)
	promptsBuilt(t, terms)

	buf.Reset()
	if err := ledgerPromptsPublish([]string{"-app", "platform", "-account", apiTestAccount, "-dry-run"}); err != nil {
		t.Fatalf("dry-run publish: %v", err)
	}
	for _, want := range []string{"slug: " + promptsSlug, "contributor: " + promptsAuthor, "source: "} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("stdout = %q, want %q", buf.String(), want)
		}
	}
}

// TestPromptsPublishSurvivesACorruptPublishRecord: published.json is an
// optimisation and never a source of truth, so one this verb cannot read costs
// re-uploaded bandwidth and a warning — not a publish that will not run.
func TestPromptsPublishSurvivesACorruptPublishRecord(t *testing.T) {
	storeDir, root := promptsEnv(t)
	promptsDefaultSession(t, root, promptsSessionA)
	terms := promptsCleanTerms(t)
	c := newPromptsConsole(t)
	buf := captureStdout(t)
	promptsBuilt(t, terms)
	if err := os.WriteFile(filepath.Join(storeDir, promptsSlug, "published.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	buf.Reset()
	if err := ledgerPromptsPublish(promptsPublishArgs()); err != nil {
		t.Fatalf("a corrupt publish record blocked the publish: %v", err)
	}
	if !strings.Contains(buf.String(), "warning:") {
		t.Fatalf("stdout = %q, want the warning that the record was ignored", buf.String())
	}
	if len(c.appended("platform")) != 1 {
		t.Fatalf("the entry did not land: %d appends", len(c.appended("platform")))
	}
}

// TestLedgerUsageListsPromptsPublish: the usage text is a verb's only
// discovery surface, and the one networked prompts verb is the one an operator
// most needs to find deliberately.
func TestLedgerUsageListsPromptsPublish(t *testing.T) {
	if !strings.Contains(ledgerUsage, "prompts publish -app") {
		t.Fatalf("ledgerUsage does not list the prompts publish sub-verb:\n%s", ledgerUsage)
	}
	if !strings.Contains(promptsLedgerUsage, "publish -app") {
		t.Fatalf("promptsLedgerUsage does not list publish:\n%s", promptsLedgerUsage)
	}
}
