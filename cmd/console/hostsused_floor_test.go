//go:build !windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// TestHostsUsedRaiseFloorThroughTheBinary (hosts-floor-names-a-release
// design): a release console, run with a platform checkout, gives a floor
// that names only a commit its own release when that release contains it,
// and refuses another release, writing nothing. buildConsole is
// servelock_test.go's, so this file shares its build constraint. It needs no console database and
// no serve lock: it writes only the floor, conditionally.
func TestHostsUsedRaiseFloorThroughTheBinary(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	repo := filepath.Join(t.TempDir(), "platform")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("git", "init", "-q", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	commit := func(msg string) string {
		git("commit", "-q", "--allow-empty", "-m", msg)
		return git("rev-parse", "HEAD")
	}
	commit("before")
	git("tag", "-a", "v9.9.7", "-m", "carlos v9.9.7")
	floor := commit("the floor")
	commit("released")
	git("tag", "-a", "v9.9.8", "-m", "carlos v9.9.8")
	built := commit("this console")
	git("tag", "-a", "v9.9.9", "-m", "carlos v9.9.9")

	ld := "-X github.com/carlosframework/platform/internal/version.Build=v9.9.9 -X github.com/carlosframework/platform/internal/version.Commit=" + built
	bin, dir := buildConsole(t, "-buildvcs=false", "-ldflags", ld)
	store := release.NewDirStore(filepath.Join(dir, "bucket"))
	if err := os.MkdirAll(filepath.Join(dir, "bucket"), 0o755); err != nil {
		t.Fatal(err)
	}
	bare := provision.HostsFloor{Version: floor[:8], Commit: floor}
	if _, err := provision.WriteHostsFloor(context.Background(), store, bare, ""); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "no-console.db")
	// runConsole's environment, with PATH so the binary finds git.
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		cmd.Env = []string{"CONSOLE_DB=" + db, "CARLOS_DEPLOYMENT_DIR=" + filepath.Join(dir, "bucket"),
			"CARLOS_REGISTRY=" + filepath.Join(dir, "registry.db"), "HOME=" + dir, "PATH=" + os.Getenv("PATH")}
		out, _ := cmd.CombinedOutput()
		return string(out)
	}

	out := run("hosts-used", "raise-floor", "-release", "v9.9.8", "-checkout", repo)
	if !strings.Contains(out, "This console is v9.9.9, not v9.9.8.") {
		t.Fatalf("raise-floor to another release printed:\n%s", out)
	}
	if f, _, err := provision.ReadHostsFloor(context.Background(), store); err != nil || f == nil || *f != bare {
		t.Fatalf("floor after the refusal = %+v %v, want %+v", f, err, bare)
	}

	out = run("hosts-used", "raise-floor", "-release", "v9.9.9", "-checkout", repo)
	want := "The hostname history's floor is now v9.9.9 (" + built + "). It was " + floor[:8] + " (" + floor + ")."
	if !strings.Contains(out, want) {
		t.Fatalf("raise-floor printed:\n%s\nwant %q", out, want)
	}
	if f, _, err := provision.ReadHostsFloor(context.Background(), store); err != nil || f == nil || *f != (provision.HostsFloor{Version: "v9.9.9", Commit: built}) {
		t.Fatalf("floor = %+v %v, want v9.9.9 at %s", f, err, built)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("raise-floor opened a console database: %v", err)
	}
}
