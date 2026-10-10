//go:build linux

package cgroup

import (
	"errors"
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
	if _, err := m.Start("h.example.com", Limit{}, buildTrue); err != nil {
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
	if _, err := m.Start("h.example.com", Limit{}, buildTrue); err != nil {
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

	if _, err := m.Start("h2.example.com", Limit{}, buildTrue); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 3 {
		t.Fatalf("latched spawn: %d total start calls, want 3 (no clone3 re-attempt)", len(*calls))
	}
	if (*calls)[2].SysProcAttr != nil {
		t.Fatal("latched spawn still set SysProcAttr")
	}
}

// TestStartMergesIntoBuilderSysProcAttr: build() owns all Cmd configuration
// — Start must ADD UseCgroupFD/CgroupFD to whatever SysProcAttr build()
// already set, never replace it. A builder setting Setpgid or Pdeathsig
// must keep that field on the clone3 attempt.
func TestStartMergesIntoBuilderSysProcAttr(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	build := func() *exec.Cmd {
		cmd := exec.Command("/bin/true")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		return cmd
	}
	if _, err := m.Start("h.example.com", Limit{}, build); err != nil {
		t.Fatal(err)
	}
	attr := (*calls)[0].SysProcAttr
	if attr == nil || !attr.Setpgid {
		t.Fatalf("SysProcAttr = %+v, want Setpgid preserved from build()", attr)
	}
	if !attr.UseCgroupFD {
		t.Fatalf("SysProcAttr = %+v, want UseCgroupFD added by Start", attr)
	}
}

// TestStartTransientClone3FailureDoesNotLatch: ENODEV (e.g. the cgroup dir
// disappearing between os.Open and start, raced by a concurrent
// CleanupHost) says nothing about whether clone3-into-cgroup works at all —
// the spawn falls back for THIS call only, and the NEXT Start still
// attempts clone3.
func TestStartTransientClone3FailureDoesNotLatch(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	calls := fakeStart(t, func(cmd *exec.Cmd) error {
		if cmd.SysProcAttr != nil {
			return syscall.ENODEV
		}
		return nil
	})
	if _, err := m.Start("h.example.com", Limit{}, buildTrue); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 {
		t.Fatalf("first spawn: %d start calls, want 2 (clone3 attempt + plain retry)", len(*calls))
	}
	if m.fallback.Load() {
		t.Fatal("a transient clone3 failure latched the fallback")
	}

	if _, err := m.Start("h2.example.com", Limit{}, buildTrue); err != nil {
		t.Fatal(err)
	}
	// The fake keeps refusing clone3 with ENODEV for h2 too, so the second
	// spawn again pays for a clone3 attempt (fails) plus a plain retry
	// (succeeds): two more calls. What matters is call index 2 — the second
	// spawn's FIRST attempt — still carries SysProcAttr: proof clone3 was
	// retried rather than skipped by a latched fallback.
	if len(*calls) != 4 {
		t.Fatalf("second spawn: %d total start calls, want 4 (clone3 attempted again + its own retry)", len(*calls))
	}
	if (*calls)[2].SysProcAttr == nil || !(*calls)[2].SysProcAttr.UseCgroupFD {
		t.Fatal("second spawn did not attempt clone3 again — fallback must not have latched")
	}
}

// TestStartJoinsBothErrorsOnTotalFailure: when the clone3 attempt AND the
// PID-move retry both fail, the operator needs to see that a clone3 attempt
// happened at all — the returned error must reference both, and the ghost
// host dir must not survive.
func TestStartJoinsBothErrorsOnTotalFailure(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	errClone3 := errors.New("clone3 boom")
	errRetry := errors.New("retry boom")
	first := true
	fakeStart(t, func(*exec.Cmd) error {
		if first {
			first = false
			return errClone3
		}
		return errRetry
	})
	_, err = m.Start("h.example.com", Limit{}, buildTrue)
	if err == nil {
		t.Fatal("Start with two failing spawns succeeded, want error")
	}
	if !errors.Is(err, errClone3) || !errors.Is(err, errRetry) {
		t.Fatalf("Start error = %v, want it to wrap both %v and %v", err, errClone3, errRetry)
	}
	if _, statErr := os.Stat(filepath.Join(root, ExecName("h.example.com"))); !os.IsNotExist(statErr) {
		t.Errorf("ghost host dir survived total spawn failure: %v", statErr)
	}
}

// Zero-downtime final review wave 2 (F1 completion): the before-start hook
// is asked again before the PID-move retry that follows a failed clone3
// start. A refusal there starts nothing more, comes back as the hook's own
// error (not joined with the clone3 failure), latches nothing, and drops
// the host dir as a failed spawn does.
func TestStartGatedAsksAgainBeforeTheRetry(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	calls := fakeStart(t, func(cmd *exec.Cmd) error {
		if cmd.SysProcAttr != nil && cmd.SysProcAttr.UseCgroupFD {
			return syscall.EPERM
		}
		return nil
	})
	refused := errors.New("the attempt was superseded")
	var asked int
	cmd, err := m.StartGated("h.example.com", Limit{}, buildTrue, func() error {
		if asked++; asked == 2 {
			return refused
		}
		return nil
	})
	if err != refused || cmd != nil {
		t.Fatalf("StartGated = %v, %v: want the hook's own error, unjoined, and no command", cmd, err)
	}
	if asked != 2 || len(*calls) != 1 {
		t.Fatalf("hook asked %d times, %d starts: want 2 asks and only the clone3 start", asked, len(*calls))
	}
	if m.fallback.Load() {
		t.Fatal("a refused retry latched the PID-move fallback")
	}
	if _, err := os.Stat(filepath.Join(root, ExecName("h.example.com"))); !os.IsNotExist(err) {
		t.Fatalf("host dir after a refused start: %v, want it removed", err)
	}
}

// A refusal before the clone3 start itself: nothing starts, no retry.
func TestStartGatedRefusedBeforeTheFirstStart(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	refused := errors.New("lease lost")
	if cmd, err := m.StartGated("h.example.com", Limit{}, buildTrue, func() error { return refused }); err != refused || cmd != nil {
		t.Fatalf("StartGated = %v, %v: want the hook's own error and no command", cmd, err)
	}
	if len(*calls) != 0 {
		t.Fatalf("started %d times after the hook refused, want none", len(*calls))
	}
	if _, err := os.Stat(filepath.Join(root, ExecName("h.example.com"))); !os.IsNotExist(err) {
		t.Fatalf("host dir after a refused start: %v, want it removed", err)
	}
}
