//go:build linux

package activator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// bindChildEnv marks the re-executed test binary that runs inside its own
// user and mount namespace, where it may bind-mount without privilege.
const bindChildEnv = "CARLOS_TEST_SETASIDE_BIND_CHILD"

// bindSkipPrefix is what the child prints when this kernel will not let
// it build the bind mount, so the parent skips rather than fails.
const bindSkipPrefix = "SKIP-BIND: "

// TestSetAsideCrossesTheNestedBindMount sets aside an unmarked copy on the
// nested layout as a box has it: <DataDir>/instances is a bind mount of
// <DataDir>/.instances, so rename(2) from an instance directory into
// <DataDir>/.superseded fails with EXDEV. v0.33.0 moved through the bind
// and refused every wake of shop and railsdemo on a dev fleet box. The
// test runs the real Restore in a user and mount namespace holding that
// bind, checks first that a plain rename across it does fail with EXDEV,
// and then that the copy is set aside whole and a replica restored.
func TestSetAsideCrossesTheNestedBindMount(t *testing.T) {
	if os.Getenv(bindChildEnv) == "1" {
		setAsideUnderBind(t)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The child dies with the parent's deadline, so a hang in it can never
	// outlive the test run on a CI worker.
	ctx := context.Background()
	if dl, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, dl)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestSetAsideCrossesTheNestedBindMount$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), bindChildEnv+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		Pdeathsig:   syscall.SIGKILL,
	}
	out, err := cmd.CombinedOutput()
	if i := strings.Index(string(out), bindSkipPrefix); i >= 0 {
		t.Skipf("no bind mount in an unprivileged namespace here: %s", strings.TrimSpace(string(out[i+len(bindSkipPrefix):])))
	}
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Skipf("no unprivileged user and mount namespace here: %v", err)
		}
		t.Fatalf("set-aside under the bind failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: TestSetAsideCrossesTheNestedBindMount") {
		t.Fatalf("the child did not run the test:\n%s", out)
	}
}

// setAsideUnderBind is the child's half: it builds the box's bind, then
// drives Restore on a labelled row whose copy has no marker.
func setAsideUnderBind(t *testing.T) {
	skip := func(format string, args ...any) {
		t.Logf(bindSkipPrefix+format, args...)
		t.SkipNow()
	}
	// A mount made here must not propagate anywhere.
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		skip("make / private: %v", err)
	}
	b := testExecBackend(t)
	// What the agent wires in production (layout.RawInstanceDir).
	b.RawInstanceDir = func(dataDir, host string) string {
		return filepath.Join(dataDir, ".instances", provision.InstanceID(host))
	}
	raw := filepath.Join(b.DataDir, ".instances")
	bind := filepath.Join(b.DataDir, "instances")
	for _, d := range []string{raw, bind} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mount(raw, bind, "", syscall.MS_BIND, ""); err != nil {
		skip("bind %s on %s: %v", raw, bind, err)
	}
	t.Cleanup(func() { _ = syscall.Unmount(bind, syscall.MNT_DETACH) })

	instDir := provision.InstanceDir(b.DataDir, ruleHost)
	if err := os.Mkdir(instDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The condition the box had: a rename out through the bind is EXDEV.
	probe := filepath.Join(instDir, "probe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(probe, filepath.Join(b.DataDir, "probe")); !errors.Is(err, syscall.EXDEV) {
		t.Fatalf("rename across the bind = %v; want EXDEV, or this test reproduces nothing", err)
	}
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}

	rt := registry.Route{Host: ruleHost, Kind: "instance", Hibernate: true,
		Socket: "/tmp/nope.sock", DBPath: filepath.Join(instDir, ruleHost+".db"),
		Assigned: assignA}
	want := localCopy(t, rt.DBPath, "")
	restores := replicaCalls(t, true)

	fresh, err := b.Restore(context.Background(), rt)
	if err != nil || fresh {
		t.Fatalf("fresh %v err %v; want the copy set aside and a replica restored", fresh, err)
	}
	if *restores != 1 {
		t.Fatalf("restores = %d; want 1", *restores)
	}
	assertSetAside(t, b, rt.Host, want)
	if got, ok := markerAt(t, rt.DBPath); !ok || got != assignA {
		t.Fatalf("marker = %q (present %v); want %q after the restore", got, ok, assignA)
	}
}
