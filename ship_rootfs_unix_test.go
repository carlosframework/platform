//go:build unix

package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A Ctrl-C while the image is being uploaded still removes the scratch: the
// test console takes the meta part and then holds the upload, the child is
// sent SIGINT there, and it must exit 130 (its handler, not the runtime's
// default, which leaves the scratch and reports a signal death) with no
// carlos-rootfs-* left in its TMPDIR.
func TestShipRootfsRemovesItsScratchOnInterrupt(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	bin := buildCarlos(t)
	dir, procs := rootfsRailsDir(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	metaSeen := make(chan struct{})
	hold := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/cli/apps/bab/shop/releases" {
			http.NotFound(w, r)
			return
		}
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("request was not multipart: %v", err)
			return
		}
		if part, err := mr.NextPart(); err != nil || part.FormName() != "meta" {
			t.Errorf("first part: %v", err)
			return
		}
		close(metaSeen)
		<-hold
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { close(hold) })

	env := carlosTestEnv(t)
	writeTestCredential(t, envSliceValue(env, "CARLOS_CREDENTIALS"), ts.URL)
	cmd := exec.Command(bin, "ship", "--account", "bab", "-app", "shop", "-version", "0.1.0-1",
		"--rootfs", dir, "--processes", procs)
	cmd.Env = env
	cmd.Dir = t.TempDir()
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	select {
	case <-metaSeen:
	case err := <-exited:
		t.Fatalf("the ship ended before its upload: %v", err)
	case <-time.After(60 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the upload never reached the console")
	}
	if left := rootfsScratchLeft(t, tmp); len(left) != 1 {
		t.Fatalf("mid-upload scratch %v, want the one directory", left)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	var err error
	select {
	case err = <-exited:
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the ship did not stop on SIGINT")
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 130 {
		t.Errorf("exit after SIGINT: %v, want status 130", err)
	}
	if left := rootfsScratchLeft(t, tmp); len(left) != 0 {
		t.Errorf("an interrupted ship left its scratch: %v", left)
	}
}

// A Ctrl-C while --check probes web still removes what the check made: the
// stub runtime holds the probe's exec, the child is sent SIGINT there, and
// it must remove its container, volumes and image, then its scratch, and
// exit 130.
func TestShipRootfsCheckCleansUpOnInterrupt(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	bin := buildCarlos(t)
	dir, procs := rootfsRailsDir(t)
	stubs, work, tmp := t.TempDir(), t.TempDir(), t.TempDir()
	stubRuntime(t, stubs, "docker", `echo "$@" >> "$FAKE_LOG"
case "$1" in
info) echo aarch64 ;;
import) cat > /dev/null ;;
wait) echo 0 ;;
exec) : > "$FAKE_READY"; exec sleep 60 ;;
esac
exit 0
`)
	probe := filepath.Join(work, "probe")
	if err := os.WriteFile(probe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	logPath, ready := filepath.Join(work, "log"), filepath.Join(work, "ready")
	cmd := exec.Command(bin, "ship", "--rootfs", dir, "--processes", procs, "--check")
	cmd.Env = carlosTestEnv(t, "PATH="+stubs, "CARLOS_CONTAINER_RUNTIME=", "CARLOS_CHECK_PROBE="+probe,
		"FAKE_LOG="+logPath, "FAKE_READY="+ready, "TMPDIR="+tmp)
	cmd.Dir = t.TempDir()
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case err := <-exited:
			t.Fatalf("the check ended before its probe: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			t.Fatal("the check never probed web")
		}
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	var err error
	select {
	case err = <-exited:
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the check did not stop on SIGINT")
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 130 {
		t.Errorf("exit after SIGINT: %v, want status 130", err)
	}
	log, _ := os.ReadFile(logPath)
	for _, want := range []string{"\nrm -f carlos-check-", "-web\n", "\nvolume rm carlos-check-", "-data\n", "-run\n", "\nrmi carlos-check-"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("the runtime never saw %q:\n%s", want, log)
		}
	}
	if left := rootfsScratchLeft(t, tmp); len(left) != 0 {
		t.Errorf("an interrupted check left its scratch: %v", left)
	}
}

// Final review finding 5: a Ctrl-C while the local runtime exports the
// image (docker save) must stop the runtime child and wait for it before
// the scratch it writes into is removed, then exit 130. The stub runtime's
// save records its pid and sleeps; after the exit it must be gone and no
// carlos-rootfs-* left.
func TestShipRootfsExportCleansUpOnInterrupt(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	bin := buildCarlos(t)
	_, procs := rootfsRailsDir(t)
	stubs, work, tmp := t.TempDir(), t.TempDir(), t.TempDir()
	stubRuntime(t, stubs, "docker", `echo "$@" >> "$FAKE_LOG"
case "$1" in
save) echo $$ > "$FAKE_PID"; : > "$FAKE_READY"; exec sleep 60 ;;
esac
exit 0
`)
	logPath, pidPath, ready := filepath.Join(work, "log"), filepath.Join(work, "pid"), filepath.Join(work, "ready")
	ts := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(ts.Close)
	env := carlosTestEnv(t, "PATH="+stubs, "CARLOS_CONTAINER_RUNTIME=",
		"FAKE_LOG="+logPath, "FAKE_PID="+pidPath, "FAKE_READY="+ready, "TMPDIR="+tmp)
	writeTestCredential(t, envSliceValue(env, "CARLOS_CREDENTIALS"), ts.URL)
	cmd := exec.Command(bin, "ship", "--account", "bab", "-app", "shop", "-version", "0.1.0-1",
		"--rootfs", "shop:latest", "--processes", procs)
	cmd.Env = env
	cmd.Dir = t.TempDir()
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case err := <-exited:
			t.Fatalf("the ship ended before its export: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			t.Fatal("the runtime was never asked to save")
		}
	}
	if left := rootfsScratchLeft(t, tmp); len(left) != 1 {
		t.Fatalf("mid-export scratch %v, want the one directory", left)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	var err error
	select {
	case err = <-exited:
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the ship did not stop on SIGINT")
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 130 {
		t.Errorf("exit after SIGINT: %v, want status 130", err)
	}
	if left := rootfsScratchLeft(t, tmp); len(left) != 0 {
		t.Errorf("an interrupted export left its scratch: %v", left)
	}
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	child, _ := os.FindProcess(pid)
	if err := child.Signal(syscall.Signal(0)); err == nil {
		child.Kill()
		t.Errorf("the runtime child (pid %d) outlived the ship", pid)
	}
}
