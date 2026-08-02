package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// buildCarlos builds the real binary, the way TestStatusCLI does, so these
// tests exercise the actual command line an operator types rather than the
// functions underneath it.
func buildCarlos(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found; skipping CLI subprocess test")
	}
	bin := filepath.Join(t.TempDir(), "carlos")
	build := exec.Command(goBin, "build", "-o", bin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", err, out)
	}
	return bin
}

// TestAuthCLI drives `carlos auth` as a subprocess against a fake console:
// login stores a credential the file system can be checked for, whoami reads
// it back, and logout revokes it.
func TestAuthCLI(t *testing.T) {
	bin := buildCarlos(t)
	fc := newFakeConsole(t)
	home := t.TempDir()
	creds := filepath.Join(home, ".carlos", "credentials")
	env := append(os.Environ(), "CARLOS_CREDENTIALS="+creds)

	run := func(args ...string) (string, error) {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// A login with no console at all refuses, and names both ways out.
	out, err := run("auth", "login")
	if err == nil {
		t.Fatalf("carlos auth login with no -console exited 0:\n%s", out)
	}
	if !strings.Contains(out, "-console") || !strings.Contains(out, "-owner") {
		t.Fatalf("refusal does not name both options:\n%s", out)
	}

	fc.approved.Store(true)
	out, err = run("auth", "login", "-console", fc.ts.URL, "-label", "e2e@box")
	if err != nil {
		t.Fatalf("carlos auth login: %v\n%s", err, out)
	}
	if !strings.Contains(out, "WXYZ-4823") || !strings.Contains(out, "paul@keymail.dev") {
		t.Fatalf("login output:\n%s", out)
	}
	if strings.Contains(out, "cli-token") {
		t.Fatalf("login printed the bearer token:\n%s", out)
	}
	fi, err := os.Stat(creds)
	if err != nil {
		t.Fatalf("credentials file: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("credentials mode = %v, want 0600", fi.Mode().Perm())
	}

	// whoami with no -console picks the only credential there is.
	out, err = run("auth", "whoami")
	if err != nil {
		t.Fatalf("carlos auth whoami: %v\n%s", err, out)
	}
	if !strings.Contains(out, "paul@keymail.dev") {
		t.Fatalf("whoami output:\n%s", out)
	}

	out, err = run("auth", "logout")
	if err != nil {
		t.Fatalf("carlos auth logout: %v\n%s", err, out)
	}
	if !fc.revoked.Load() {
		t.Fatal("logout did not revoke at the console")
	}
	if out, err := run("auth", "whoami"); err == nil {
		t.Fatalf("whoami after logout exited 0:\n%s", out)
	}
}

// TestAccountsCreateNeedsAnOwner is the regression this whole feature exists
// for: an account with no owner is one nobody can open in the console, so the
// CLI refuses to mint one and names both ways to fix it.
func TestAccountsCreateNeedsAnOwner(t *testing.T) {
	bin := buildCarlos(t)
	tmp := t.TempDir()
	env := append(os.Environ(),
		"CARLOS_DEPLOYMENT_DIR="+filepath.Join(tmp, "store"),
		"CARLOS_CREDENTIALS="+filepath.Join(tmp, "credentials"),
		"CARLOS_DATA_DIR="+tmp,
	)
	cmd := exec.Command(bin, "accounts", "create", "-name", "Orphan")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("ownerless accounts create exited 0:\n%s", out)
	}
	for _, want := range []string{"carlos auth login", "-owner"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("refusal does not name %q:\n%s", want, out)
		}
	}
	// Nothing was minted: a refusal must not leave a half-made account behind.
	if keys, err := release.NewDirStore(filepath.Join(tmp, "store")).List(t.Context(), "accounts/"); err != nil || len(keys) != 0 {
		t.Fatalf("a refused create left %v behind (%v)", keys, err)
	}
}

// The headless path: -owner names the owner outright, no login, no browser,
// and the address lands in the manifest every box materializes identity from.
func TestAccountsCreateWithOwnerFlag(t *testing.T) {
	bin := buildCarlos(t)
	tmp := t.TempDir()
	storeDir := filepath.Join(tmp, "store")
	cmd := exec.Command(bin, "accounts", "create", "-name", "Kass", "-owner", "paul@keymail.dev")
	cmd.Env = append(os.Environ(),
		"CARLOS_DEPLOYMENT_DIR="+storeDir,
		"CARLOS_CREDENTIALS="+filepath.Join(tmp, "credentials"),
		"CARLOS_DATA_DIR="+tmp,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("carlos accounts create -owner: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "paul@keymail.dev") {
		t.Fatalf("create output does not name the owner:\n%s", out)
	}
	store := release.NewDirStore(storeDir)
	keys, err := store.List(t.Context(), "accounts/")
	if err != nil || len(keys) != 1 {
		t.Fatalf("account manifests = %v (%v), want exactly one", keys, err)
	}
	body, _, err := store.Get(t.Context(), keys[0])
	if err != nil {
		t.Fatal(err)
	}
	var m domains.AccountManifest
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	if m.Owner != "paul@keymail.dev" || m.Name != "Kass" {
		t.Fatalf("manifest = %+v, want Kass owned by paul", m)
	}
}

// Logged in, no -owner: the account is created THROUGH the console, so the
// person at the terminal is its owner from the first instant.
func TestAccountsCreateUsesTheLoggedInIdentity(t *testing.T) {
	bin := buildCarlos(t)
	fc := newFakeConsole(t)
	tmp := t.TempDir()
	creds := filepath.Join(tmp, "credentials")
	f := &credentialFile{Version: 1, Credentials: []credential{{
		Console: fc.ts.URL, Address: "paul@keymail.dev", Token: "cli-token",
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(24 * time.Hour).UTC(),
	}}}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(creds, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "accounts", "create", "-name", "Kass")
	cmd.Env = append(os.Environ(),
		"CARLOS_CREDENTIALS="+creds,
		"CARLOS_DATA_DIR="+tmp,
		// Deliberately no CARLOS_DEPLOYMENT_DIR: the console owns the bucket
		// write on this path, and a laptop has no deployment store configured.
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("carlos accounts create (logged in): %v\n%s", err, out)
	}
	for _, want := range []string{"bag", "paul@keymail.dev", "(you)"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("create output missing %q:\n%s", want, out)
		}
	}
}
