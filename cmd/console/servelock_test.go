//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The serve lock is exclusive across processes: a second taker is refused
// while the first holds it, and gets it once the first has gone.
func TestServeLockIsExclusive(t *testing.T) {
	db := filepath.Join(t.TempDir(), "console.db")
	first, err := takeServeLock(db)
	if err != nil {
		t.Fatal(err)
	}
	// Another process (flock locks belong to the open file, so a second
	// open in this process is refused just the same).
	if _, err := takeServeLock(db); !errors.Is(err, errServeLockHeld) {
		t.Fatalf("a second take = %v, want held", err)
	}
	if out, err := exec.Command("flock", "-n", db+".serve.lock", "true").CombinedOutput(); err == nil {
		t.Fatalf("another process took the lock: %s", out)
	} else if strings.Contains(err.Error(), "executable file not found") {
		t.Log("no flock(1) here; the in-process check stands")
	}
	first.Close()
	again, err := takeServeLock(db)
	if err != nil {
		t.Fatalf("the lock after release = %v", err)
	}
	again.Close()
}

// buildConsole builds this binary once per test.
func buildConsole(t *testing.T) (bin, dir string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "console")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin, dir
}

// runConsole runs the built binary with a deployment directory, registry
// and database under dir, and answers what it printed.
func runConsole(t *testing.T, bin, dir, db string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = []string{"CONSOLE_DB=" + db, "CARLOS_DEPLOYMENT_DIR=" + filepath.Join(dir, "bucket"),
		"CARLOS_REGISTRY=" + filepath.Join(dir, "registry.db"), "HOME=" + dir}
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// TestHostsUsedVerbsNeedTheConsoleStopped: through the built binary, every
// hosts-used verb (roster, activate, invalidate) refuses while the serve
// lock is held (a running console), and with it free the three run in
// order: the roster is written, activation completes the history, and
// invalidate invalidates it.
func TestHostsUsedVerbsNeedTheConsoleStopped(t *testing.T) {
	bin, dir := buildConsole(t)
	db := filepath.Join(dir, "console.db")
	roster := filepath.Join(dir, "roster.json")
	listings := filepath.Join(dir, "scan.jsonl")
	if err := os.MkdirAll(filepath.Join(dir, "bucket"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(listings, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	verbs := [][]string{
		{"hosts-used", "roster", "-o", roster},
		{"hosts-used", "activate", "-roster", roster, "-listings", listings},
		{"hosts-used", "invalidate"},
	}
	lock, err := takeServeLock(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range verbs {
		if out := runConsole(t, bin, dir, db, v...); !strings.Contains(out, "the console is running. stop it, then run this again") {
			t.Fatalf("%v with the console running printed:\n%s", v, out)
		}
	}
	if _, err := os.Stat(roster); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("roster written while the console runs: %v", err)
	}
	lock.Close()
	want := []string{
		"roster written to " + roster + ": 0 targets to scan",
		"the hostname history is complete. 0 hostnames recorded",
		"the hostname history is invalidated. new instances are refused until a fresh inventory completes",
	}
	for i, v := range verbs {
		if out := runConsole(t, bin, dir, db, v...); !strings.Contains(out, want[i]) {
			t.Fatalf("%v with the console stopped printed:\n%s", v, out)
		}
	}
}

// TestServeRefusesWithoutTheLock: through the built binary, console serve
// takes the lock before anything else, making the database's directory on
// a fresh install; refuses while another process holds it; and refuses on
// any other lock error rather than serving without it.
func TestServeRefusesWithoutTheLock(t *testing.T) {
	bin, dir := buildConsole(t)
	// A fresh install: the directory does not exist. The lock is taken
	// (the run goes on to the next check, CONSOLE_ORIGIN) and its file
	// is there.
	db := filepath.Join(dir, "fresh", "console", "console.db")
	if out := runConsole(t, bin, dir, db, "serve"); !strings.Contains(out, "set CONSOLE_ORIGIN") {
		t.Fatalf("serve on a fresh install printed:\n%s", out)
	}
	if _, err := os.Stat(db + ".serve.lock"); err != nil {
		t.Fatalf("serve on a fresh install took no lock: %v", err)
	}
	// Held by another process: refused.
	lock, err := takeServeLock(db)
	if err != nil {
		t.Fatal(err)
	}
	if out := runConsole(t, bin, dir, db, "serve"); !strings.Contains(out, "another console, or a hosts-used command, holds "+db+".serve.lock") {
		t.Fatalf("serve with the lock held printed:\n%s", out)
	}
	lock.Close()
	// The lock cannot be taken at all (its directory is a file): refused,
	// not served without it.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out := runConsole(t, bin, dir, filepath.Join(blocker, "console.db"), "serve")
	if !strings.Contains(out, "take the serve lock") || strings.Contains(out, "set CONSOLE_ORIGIN") {
		t.Fatalf("serve with no lock possible printed:\n%s", out)
	}
}
