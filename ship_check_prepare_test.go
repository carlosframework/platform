//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// __rootfs-check-prepare makes one directory the given user's, mode 0700:
// that directory alone, never what is in it, and never through a symlink.
// The test chowns to its own user and group, which needs no privilege.
func TestPrepareCheckDir(t *testing.T) {
	uid, gid := os.Getuid(), os.Getgid()
	owner := func(t *testing.T, p string) (os.FileMode, int, int) {
		t.Helper()
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		return fi.Mode().Perm(), int(st.Uid), int(st.Gid)
	}

	dir := filepath.Join(t.TempDir(), "check")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(dir, "shop.db")
	if err := os.WriteFile(inside, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := prepareCheckDir(dir, uid, gid); err != nil {
		t.Fatalf("prepareCheckDir: %v", err)
	}
	if mode, u, g := owner(t, dir); mode != 0o700 || u != uid || g != gid {
		t.Errorf("dir is %v %d:%d, want 0700 %d:%d", mode, u, g, uid, gid)
	}
	if mode, _, _ := owner(t, inside); mode != 0o644 {
		t.Errorf("a file inside became %v: prepare recursed", mode)
	}

	// A symlink is refused, and its target is left as it was.
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "check")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := prepareCheckDir(link, uid, gid); err == nil {
		t.Error("prepareCheckDir followed a symlink")
	}
	if mode, _, _ := owner(t, target); mode != 0o755 {
		t.Errorf("the symlink's target became %v", mode)
	}

	// A file, and a path that is not there, are refused.
	if err := prepareCheckDir(inside, uid, gid); err == nil {
		t.Error("prepareCheckDir took a file")
	}
	if mode, _, _ := owner(t, inside); mode != 0o644 {
		t.Errorf("a refused file became %v", mode)
	}
	if err := prepareCheckDir(filepath.Join(dir, "missing"), uid, gid); err == nil {
		t.Error("prepareCheckDir took a missing path")
	}
}

// prepareCheckDir sets the mode, then the owner, with exactly the
// arguments the check needs. The order is the property: in the prepare
// container root holds CAP_CHOWN alone, so once the directory is 65534's it
// could no longer chmod it (that needs CAP_FOWNER). CI has no root to give
// a directory away, so this pins the calls through the checkChmod and
// checkLchown seams; the capabilities themselves are witnessed by the
// rootful Podman run on a dev box (rootfs Plan 4 Task 11, 2026-10-29).
func TestPrepareCheckDirSetsModeThenOwner(t *testing.T) {
	var calls []string
	oldChmod, oldLchown := checkChmod, checkLchown
	t.Cleanup(func() { checkChmod, checkLchown = oldChmod, oldLchown })
	checkChmod = func(name string, mode os.FileMode) error {
		calls = append(calls, fmt.Sprintf("chmod %s %#o", name, mode))
		return nil
	}
	checkLchown = func(name string, uid, gid int) error {
		calls = append(calls, fmt.Sprintf("lchown %s %d:%d", name, uid, gid))
		return nil
	}

	dir := filepath.Join(t.TempDir(), "check")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := prepareCheckDir(dir, 65534, 65534); err != nil {
		t.Fatalf("prepareCheckDir: %v", err)
	}
	want := []string{"chmod " + dir + " 0700", "lchown " + dir + " 65534:65534"}
	if !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}

	// The verb gives --uid as the group too.
	calls = nil
	if got := runRootfsCheckPrepare([]string{"--dir", dir, "--uid", "65534"}); got != 0 || !slices.Equal(calls, want) {
		t.Errorf("the verb: exit %d, calls %q, want 0 and %q", got, calls, want)
	}

	// A refused path is never changed; a chmod that fails stops the chown.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if err := prepareCheckDir(link, 65534, 65534); err == nil || len(calls) != 0 {
		t.Errorf("a symlink: %v, calls %q", err, calls)
	}
	checkChmod = func(string, os.FileMode) error { return errors.New("operation not permitted") }
	calls = nil
	if err := prepareCheckDir(dir, 65534, 65534); err == nil || len(calls) != 0 {
		t.Errorf("a failed chmod: %v, calls %q", err, calls)
	}
}

// The verb's exit statuses: 0 done, 1 refused, 2 a flag error.
func TestRunRootfsCheckPrepareExits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "check")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	// The verb gives --uid as both user and group, so run it with the group
	// it would set only when this user's group has the same number.
	if os.Getuid() == os.Getgid() {
		if got := runRootfsCheckPrepare([]string{"--dir", dir, "--uid", strconv.Itoa(os.Getuid())}); got != 0 {
			t.Errorf("a directory: exit %d, want 0", got)
		}
	}
	if got := runRootfsCheckPrepare([]string{"--dir", link, "--uid", strconv.Itoa(os.Getuid())}); got != 1 {
		t.Errorf("a symlink: exit %d, want 1", got)
	}
	for _, args := range [][]string{
		nil,
		{"--uid", "65534"},
		{"--dir", dir},
		{"--dir", dir, "--uid", "-1"},
		{"--dir", dir, "--uid", "x"},
		{"--dir", dir, "--uid", "65534", "extra"},
		{"--nope"},
	} {
		if got := runRootfsCheckPrepare(args); got != 2 {
			t.Errorf("%q: exit %d, want 2", args, got)
		}
	}
}

// The binary dispatches the verb before its command switch, as it does
// __rootfs-check-probe: the prepare container runs it by that name.
func TestRootfsCheckPrepareThroughTheBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	if os.Getuid() != os.Getgid() {
		t.Skip("the verb sets --uid as the group too, which this user may not")
	}
	bin := buildCarlos(t)
	dir := filepath.Join(t.TempDir(), "check")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string) {
		cmd := exec.Command(bin, append([]string{"__rootfs-check-prepare"}, args...)...)
		cmd.Env = carlosTestEnv(t)
		cmd.Dir = t.TempDir()
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0, string(out)
	}
	uid := strconv.Itoa(os.Getuid())
	if code, out := run("--dir", link, "--uid", uid); code != 1 || !strings.Contains(out, "is not a directory") {
		t.Errorf("a symlink: exit %d, %q; want 1 and the reason", code, out)
	}
	if code, out := run("--dir", dir, "--uid", uid); code != 0 {
		t.Fatalf("a directory: exit %d, %q", code, out)
	}
	if fi, err := os.Lstat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("after the verb the directory is %v (%v), want 0700", fi.Mode().Perm(), err)
	}
}
