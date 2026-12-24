//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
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

// A restore and the commands that open the database keep each other out, and
// those commands do not keep out one another.
func TestRestoreAndTheOtherVerbsKeepApart(t *testing.T) {
	bin, dir := buildConsole(t)
	db := filepath.Join(dir, "console.db")
	grant := func() string { return runConsole(t, bin, dir, db, "grant", "-operator", "kim@keymail.dev") }

	shared, err := takeDirLock(db, false)
	if err != nil {
		t.Fatal(err)
	}
	if out := grant(); strings.Contains(out, msgRestoreRunning) {
		t.Errorf("a grant beside another command: %s", out)
	}
	if _, err := os.Stat(db); err != nil {
		t.Fatalf("the grant made no database: %v", err)
	}
	cmd := exec.Command(bin, "restore")
	cmd.Env = []string{"CONSOLE_DB=" + db, "CARLOS_DEPLOYMENT_BUCKET=none", "AWS_REGION=eu-west-1", "HOME=" + dir}
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), msgDatabaseInUse) {
		t.Errorf("a restore beside another command = %v: %s", err, out)
	}
	shared.Close()

	os.Remove(db)
	alone, err := takeDirLock(db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer alone.Close()
	if out := grant(); !strings.Contains(out, msgRestoreRunning) {
		t.Errorf("a grant during a restore: %s", out)
	}
	if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a grant during a restore made a database: %v", err)
	}
}

// buildConsole builds this binary once per test, with any extra go build
// flags.
func buildConsole(t *testing.T, flags ...string) (bin, dir string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "console")
	args := append(append([]string{"build"}, flags...), "-o", bin, ".")
	if out, err := exec.Command("go", args...).CombinedOutput(); err != nil {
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
	bin, dir := buildConsole(t, releaseBuild(testCommit)...)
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
		if v[1] == "activate" {
			// The floor names the release and the commit the recipe stamped
			// (#442), though the build carries no vcs.revision.
			f, _, err := provision.ReadHostsFloor(context.Background(), release.NewDirStore(filepath.Join(dir, "bucket")))
			if err != nil || f == nil || *f != (provision.HostsFloor{Version: "v9.9.9", Commit: testCommit}) {
				t.Fatalf("floor = %+v %v, want v9.9.9 at %s", f, err, testCommit)
			}
		}
	}
}

// testCommit is the commit the release-shaped builds stamp.
const testCommit = "0123456789abcdef0123456789abcdef01234567"

// releaseBuild is the release recipe's console build (README, "Releasing
// the platform"): from a linked worktree, so with -buildvcs=false and no
// vcs.revision, and with the tag and the commit stamped by -ldflags. An
// empty commit is a build made before the recipe stamped one.
func releaseBuild(commit string) []string {
	ld := "-X github.com/carlosframework/platform/internal/version.Build=v9.9.9"
	if commit != "" {
		ld += " -X github.com/carlosframework/platform/internal/version.Commit=" + commit
	}
	return []string{"-buildvcs=false", "-ldflags", ld}
}

// TestHostsUsedActivateRefusesABuildWithNoCommit (#442): through the built
// binary, a release console that does not name its commit refuses to
// complete the history, and writes no floor and no mode, rather than
// writing a floor roll-console.sh would refuse on every later roll.
func TestHostsUsedActivateRefusesABuildWithNoCommit(t *testing.T) {
	bin, dir := buildConsole(t, releaseBuild("")...)
	db := filepath.Join(dir, "console.db")
	roster := filepath.Join(dir, "roster.json")
	listings := filepath.Join(dir, "scan.jsonl")
	if err := os.MkdirAll(filepath.Join(dir, "bucket"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(listings, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := runConsole(t, bin, dir, db, "hosts-used", "roster", "-o", roster); !strings.Contains(out, "roster written to ") {
		t.Fatalf("roster printed:\n%s", out)
	}
	if out := runConsole(t, bin, dir, db, "hosts-used", "activate", "-roster", roster, "-listings", listings); !strings.Contains(out, msgFloorNoCommit) {
		t.Fatalf("activate with no commit printed:\n%s", out)
	}
	store := release.NewDirStore(filepath.Join(dir, "bucket"))
	if f, _, err := provision.ReadHostsFloor(context.Background(), store); err != nil || f != nil {
		t.Fatalf("floor = %+v %v, want none", f, err)
	}
	if st, _, err := provision.ReadHostsState(context.Background(), store); err != nil || st.Mode == provision.HostsModeActive {
		t.Fatalf("mode = %+v %v, want not active", st, err)
	}
}

// msgFloorNoCommit is C13 as the binary prints it.
const msgFloorNoCommit = "This console doesn't name a full commit, so the history's floor can't name one. Build it with make build-console, then run this again."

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
	if out := runConsole(t, bin, dir, db, "serve"); !strings.Contains(out, "another console, or a hosts-used or restore command, holds "+db+".serve.lock") {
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
