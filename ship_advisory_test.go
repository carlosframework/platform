// The unstripped-binary advisory `carlos ship` prints client-side, in both
// its direct-bucket and API-mode bodies (unstripped-binary advisory spec,
// 2026-08-22): a note only, never a reason to fail a ship, and never
// emitted for a kind:static release or an artifact debug/elf can't parse.
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildShipFixture compiles a trivial main package in t.TempDir(), with or
// without -ldflags="-s -w", and returns the built binary's path.
func buildShipFixture(t *testing.T, stripped bool) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain on PATH")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write fixture source: %v", err)
	}
	out := filepath.Join(dir, "bin")
	args := []string{"build", "-o", out}
	if stripped {
		args = append(args, `-ldflags=-s -w`)
	}
	args = append(args, src)
	cmd := exec.Command(goBin, args...)
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build (stripped=%v): %v\n%s", stripped, err, b)
	}
	return out
}

func TestShipDirectModePrintsUnstrippedAdvisory(t *testing.T) {
	clearDeploymentEnv(t)
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)

	bin := buildShipFixture(t, false)
	buf := captureStdout(t)
	runShip([]string{"-app", "app1", "-version", "v1", "-target", "linux-arm64", bin})

	out := buf.String()
	if !strings.Contains(out, "note:") || !strings.Contains(out, "debug sections") || !strings.Contains(out, `-ldflags="-s -w"`) {
		t.Fatalf("ship output = %q, want an unstripped-binary advisory naming the flag", out)
	}
	if !strings.Contains(out, "linux-arm64") {
		t.Fatalf("ship output = %q, want the advisory to name the artifact (linux-arm64)", out)
	}
	if !strings.Contains(out, "shipped") {
		t.Fatalf("ship output = %q, want the normal shipped line still present", out)
	}
}

func TestShipDirectModeSilentWhenStripped(t *testing.T) {
	clearDeploymentEnv(t)
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)

	bin := buildShipFixture(t, true)
	buf := captureStdout(t)
	runShip([]string{"-app", "app2", "-version", "v1", "-target", "linux-arm64", bin})

	out := buf.String()
	if strings.Contains(out, "note:") {
		t.Fatalf("ship output = %q, want no advisory for an already-stripped binary", out)
	}
	if !strings.Contains(out, "shipped") {
		t.Fatalf("ship output = %q, want the normal shipped line still present", out)
	}
}

func TestShipDirectModeSilentOnStaticKind(t *testing.T) {
	clearDeploymentEnv(t)
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)

	site := t.TempDir()
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	buf := captureStdout(t)
	runShip([]string{"-app", "app3", "-version", "v1", "-kind", "static", site})

	if out := buf.String(); strings.Contains(out, "note:") {
		t.Fatalf("ship output = %q, want no advisory for kind:static", out)
	}
}

func TestShipDirectModeSilentOnNonELFBinary(t *testing.T) {
	clearDeploymentEnv(t)
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)

	bin := filepath.Join(t.TempDir(), "notelf")
	if err := os.WriteFile(bin, []byte("not an ELF binary at all"), 0o755); err != nil {
		t.Fatal(err)
	}
	buf := captureStdout(t)
	runShip([]string{"-app", "app4", "-version", "v1", "-target", "linux-arm64", bin})

	if out := buf.String(); strings.Contains(out, "note:") {
		t.Fatalf("ship output = %q, want no advisory for a non-ELF artifact", out)
	}
}

// TestShipAPIModePrintsUnstrippedAdvisory covers the OTHER ship body
// (runShipAPI), whose files map is name->PATH rather than name->bytes: the
// advisory must fire by reading the path directly (DebugSectionBytes),
// never by re-loading the whole artifact into memory a second time.
func TestShipAPIModePrintsUnstrippedAdvisory(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"result": "shipped", "version": "abc1234", "artifacts": map[string]any{}})
	}))
	defer ts.Close()

	sess := newTestSession(ts.URL)
	bin := buildShipFixture(t, false)
	fs, acctRaw, acctIDRaw := newShipFlagSet(t, apiTestAccount, bin)

	buf := captureStdout(t)
	if err := runShipAPI(sess, apiAccount(acctRaw, acctIDRaw), fs, "titogo", "abc1234", "binary", "linux-arm64", "", "", nil, true); err != nil {
		t.Fatalf("runShipAPI: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "note:") || !strings.Contains(out, "debug sections") || !strings.Contains(out, `-ldflags="-s -w"`) {
		t.Fatalf("ship output = %q, want an unstripped-binary advisory naming the flag", out)
	}
}

// TestShipAPIModeSilentWhenStripped mirrors the direct-mode silence case
// for the path-based (API) body.
func TestShipAPIModeSilentWhenStripped(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"result": "shipped", "version": "abc1234", "artifacts": map[string]any{}})
	}))
	defer ts.Close()

	sess := newTestSession(ts.URL)
	bin := buildShipFixture(t, true)
	fs, acctRaw, acctIDRaw := newShipFlagSet(t, apiTestAccount, bin)

	buf := captureStdout(t)
	if err := runShipAPI(sess, apiAccount(acctRaw, acctIDRaw), fs, "titogo", "abc1234", "binary", "linux-arm64", "", "", nil, true); err != nil {
		t.Fatalf("runShipAPI: %v", err)
	}

	if out := buf.String(); strings.Contains(out, "note:") {
		t.Fatalf("ship output = %q, want no advisory for an already-stripped binary", out)
	}
}
