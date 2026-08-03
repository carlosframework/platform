// Tests for API mode resolution and the console API client the other CLI
// verbs (Task 5) build on: which mode the CLI is in (direct bucket access or
// through a console it holds a credential for), and the four calls a session
// in API mode can make.
package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clearDeploymentEnv ensures neither direct-mode env var leaks in from the
// process that's running the test binary — resolveMode must see a clean
// slate to make its own env check meaningful.
func clearDeploymentEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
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
			t.Fatalf("request was not multipart: %v", err)
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("reading part: %v", err)
			}
			b, err := io.ReadAll(part)
			if err != nil {
				t.Fatalf("reading part body: %v", err)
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
	err := s.ship(context.Background(), "acct", "app", "1.2.3", "binary", map[string]string{
		"zeta-amd64":  fileB,
		"alpha-amd64": fileA,
	})
	if err != nil {
		t.Fatalf("ship: %v", err)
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
	err := s.ship(context.Background(), "acct", "app", "1.2.3", "binary", map[string]string{"alpha-amd64": file})
	if err == nil || !strings.Contains(err.Error(), "already shipped with different content") {
		t.Fatalf("ship error = %v, want the server's conflict message", err)
	}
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
	err := s.promote(context.Background(), "acct", "app", "1.2.3", "canary")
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
			t.Fatalf("promote body = %+v", req)
		}
		json.NewEncoder(w).Encode(map[string]any{"result": "promoted", "from": "", "to": "canary"})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	if err := s.promote(context.Background(), "acct", "app", "1.2.3", "canary/a"); err != nil {
		t.Fatalf("promote: %v", err)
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
