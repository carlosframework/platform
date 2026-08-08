//go:build linux

package cgroup

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// TestStartUsesCgroupFDFirst: with delegation live and no latch, the child
// starts via clone3-into-cgroup — SysProcAttr set, host dir created, and NO
// cgroup.procs write (the kernel placed it, no PID move needed).
func TestStartUsesCgroupFDFirst(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	if _, err := m.Start("h.example.com", buildTrue); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("started %d times, want 1", len(*calls))
	}
	attr := (*calls)[0].SysProcAttr
	if attr == nil || !attr.UseCgroupFD {
		t.Fatalf("SysProcAttr = %+v, want UseCgroupFD", attr)
	}
	dir := filepath.Join(root, ExecName("h.example.com"))
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("host cgroup dir not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cgroup.procs")); !os.IsNotExist(err) {
		t.Errorf("clone3 path must not write cgroup.procs (the kernel places the child): %v", err)
	}
}

// TestStartFallsBackAndLatches pins the refusal path: clone3 refused
// (seccomp EPERM), the retry WITHOUT the cgroup fd succeeds — proving the
// cgroup was the problem — the child's PID is moved by file write, and the
// latch makes every later spawn skip clone3 entirely.
func TestStartFallsBackAndLatches(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	calls := fakeStart(t, func(cmd *exec.Cmd) error {
		if cmd.SysProcAttr != nil {
			return syscall.EPERM // the filter refusing clone3
		}
		return nil
	})
	if _, err := m.Start("h.example.com", buildTrue); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 {
		t.Fatalf("first spawn: %d start calls, want 2 (clone3 attempt + plain retry)", len(*calls))
	}
	procs := filepath.Join(root, ExecName("h.example.com"), "cgroup.procs")
	if _, err := os.Stat(procs); err != nil {
		t.Fatalf("fallback did not move the PID: %v", err)
	}
	if !m.fallback.Load() {
		t.Fatal("refusal did not latch the fallback")
	}

	if _, err := m.Start("h2.example.com", buildTrue); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 3 {
		t.Fatalf("latched spawn: %d total start calls, want 3 (no clone3 re-attempt)", len(*calls))
	}
	if (*calls)[2].SysProcAttr != nil {
		t.Fatal("latched spawn still set SysProcAttr")
	}
}
