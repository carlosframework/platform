//go:build linux

package cgroup

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

// Task 7, G: a generation start whose clone3 placement fails is never
// retried by start-and-move. A failure that is the placement's or the
// box's is ErrLimitNotApplied: the mechanism gone (EPERM, ENOSYS, EINVAL),
// a cgroup fd the kernel would not place into (EBADF, ENODEV, EBUSY,
// EOPNOTSUPP), or no room to fork (ENOMEM, EAGAIN). ENOENT and EACCES are
// the start's own error only while the child is still a live, writable
// cgroup (fix round 1: placementLive); a removed or unwritable child makes
// them the placement's. Nothing latches (no retry proved the cgroup was
// the cause), and nothing is moved by PID.
func TestAGenerationStartIsNeverRetriedByPIDMove(t *testing.T) {
	const host = "h.example.com"
	for name, tc := range map[string]struct {
		fail error
		live bool // the child is still a live, writable cgroup at the failure
		want error
	}{
		"clone3 refused":                  {syscall.EPERM, true, ErrLimitNotApplied},
		"clone3 not understood":           {syscall.EINVAL, true, ErrLimitNotApplied},
		"not a cgroup":                    {syscall.EBADF, true, ErrLimitNotApplied},
		"cgroup dead":                     {syscall.ENODEV, true, ErrLimitNotApplied},
		"out of memory":                   {syscall.ENOMEM, true, ErrLimitNotApplied},
		"out of processes":                {syscall.EAGAIN, true, ErrLimitNotApplied},
		"a missing binary":                {syscall.ENOENT, true, syscall.ENOENT},
		"a cgroup removed under the fd":   {syscall.ENOENT, false, ErrLimitNotApplied},
		"an unexecutable binary":          {syscall.EACCES, true, syscall.EACCES},
		"a cgroup that cannot be entered": {syscall.EACCES, false, ErrLimitNotApplied},
	} {
		t.Run(name, func(t *testing.T) {
			m, parent := genManager(t, host)
			g1 := filepath.Join(parent, "g1")
			calls := fakeStart(t, func(cmd *exec.Cmd) error {
				if tc.live {
					// What cgroupfs shows in a live child: the kernel's own
					// files, cgroup.procs empty and writable.
					writeFixture(t, filepath.Join(g1, "cgroup.events"), "populated 0\nfrozen 0\n")
					writeFixture(t, filepath.Join(g1, "cgroup.procs"), "")
				}
				if cmd.SysProcAttr != nil && cmd.SysProcAttr.UseCgroupFD {
					return &os.PathError{Op: "fork/exec", Path: cmd.Path, Err: tc.fail}
				}
				return nil
			})
			cmd, err := m.StartChild(host, GenChild(1), TierDefault, TierDefault, buildTrue)
			if !errors.Is(err, tc.want) || cmd != nil {
				t.Fatalf("StartChild = %v, %v: want %v and no command", cmd, err, tc.want)
			}
			if tc.want != ErrLimitNotApplied && errors.Is(err, ErrLimitNotApplied) {
				t.Errorf("a spawn failure read as a limit failure: %v", err)
			}
			if len(*calls) != 1 {
				t.Fatalf("started %d times, want the one clone3 attempt", len(*calls))
			}
			if m.fallback.Load() {
				t.Error("a generation start latched the PID-move fallback")
			}
			if got, err := os.ReadFile(filepath.Join(g1, "cgroup.procs")); err == nil && len(got) != 0 {
				t.Errorf("a PID was moved into g1: cgroup.procs %q", got)
			} else if err != nil && !tc.live && !os.IsNotExist(err) {
				t.Errorf("g1's cgroup.procs: %v", err)
			}
		})
	}
}

// Fix round 1, finding 1: a generation start reads the PID-move latch once.
// A flat start elsewhere in the agent may latch the fallback while this
// generation's child is made and its limits written; the generation still
// starts the one way it decided on, placed by clone3, never started in the
// agent's cgroup and moved by PID. The latch is set from applyLimit's
// summary log line, which comes after the old first read and before the
// old second one.
func TestAGenerationStartReadsTheLatchOnce(t *testing.T) {
	const host = "h.example.com"
	m, parent := genManager(t, host)
	latched := false
	m.logf = func(format string, args ...any) {
		t.Logf(format, args...)
		if !latched && strings.HasPrefix(format, "cgroup: %s: memory.max=") {
			latched = true
			m.fallback.Store(true) // a concurrent flat start's shouldLatch
		}
	}
	builds := 0
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	cmd, err := m.StartChild(host, GenChild(1), TierDefault, TierDefault, func() *exec.Cmd { builds++; return buildTrue() })
	if !latched {
		t.Fatal("the latch was never set during the start: applyLimit's summary line did not fire")
	}
	if err != nil || cmd == nil {
		t.Fatalf("StartChild = %v, %v: want the clone3 start it decided on", cmd, err)
	}
	if builds != 1 || len(*calls) != 1 {
		t.Fatalf("built %d, started %d times: want one of each", builds, len(*calls))
	}
	if attr := (*calls)[0].SysProcAttr; attr == nil || !attr.UseCgroupFD {
		t.Fatal("the generation was started without its cgroup fd, to be moved by PID")
	}
	if _, err := os.Stat(filepath.Join(parent, "g1", "cgroup.procs")); !os.IsNotExist(err) {
		t.Errorf("a PID was moved into g1: %v", err)
	}
}

// placementLive is the ENOENT/EACCES probe: a child that is still a live
// cgroup with a writable cgroup.procs puts a failed start on the command;
// one removed, one that is no cgroup, or one whose cgroup.procs cannot be
// written puts it on the placement. The probe writes nothing.
func TestPlacementLiveProbesTheChild(t *testing.T) {
	live := func(t *testing.T) string {
		dir := t.TempDir()
		writeFixture(t, filepath.Join(dir, "cgroup.events"), "populated 0\nfrozen 0\n")
		writeFixture(t, filepath.Join(dir, "cgroup.procs"), "")
		return dir
	}
	t.Run("live and writable", func(t *testing.T) {
		dir := live(t)
		if err := placementLive(dir); err != nil {
			t.Fatalf("placementLive = %v, want nil", err)
		}
		if got := readFixture(t, filepath.Join(dir, "cgroup.procs")); got != "" {
			t.Errorf("the probe wrote cgroup.procs: %q", got)
		}
		for _, e := range []error{syscall.ENOENT, syscall.EACCES} {
			if placementFailed(&os.PathError{Op: "fork/exec", Path: "/bin/x", Err: e}, dir) {
				t.Errorf("%v into a live child read as the placement's", e)
			}
		}
	})
	gone := map[string]func(t *testing.T) string{
		"removed": func(t *testing.T) string {
			dir := live(t)
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			return dir
		},
		"no cgroup.events": func(t *testing.T) string {
			dir := live(t)
			if err := os.Remove(filepath.Join(dir, "cgroup.events")); err != nil {
				t.Fatal(err)
			}
			return dir
		},
		"no cgroup.procs": func(t *testing.T) string {
			dir := live(t)
			if err := os.Remove(filepath.Join(dir, "cgroup.procs")); err != nil {
				t.Fatal(err)
			}
			return dir
		},
	}
	if os.Geteuid() != 0 { // root opens a read-only file for writing
		gone["cgroup.procs not writable"] = func(t *testing.T) string {
			dir := live(t)
			if err := os.Chmod(filepath.Join(dir, "cgroup.procs"), 0o444); err != nil {
				t.Fatal(err)
			}
			return dir
		}
	}
	for name, mk := range gone {
		t.Run(name, func(t *testing.T) {
			dir := mk(t)
			if err := placementLive(dir); err == nil {
				t.Fatal("placementLive = nil, want the probe to fail")
			}
			for _, e := range []error{syscall.ENOENT, syscall.EACCES} {
				if !placementFailed(&os.PathError{Op: "fork/exec", Path: "/bin/x", Err: e}, dir) {
					t.Errorf("%v into a gone child read as the command's", e)
				}
			}
			if placementFailed(&os.PathError{Op: "fork/exec", Path: "/bin/x", Err: syscall.ENOEXEC}, dir) {
				t.Error("ENOEXEC read as the placement's")
			}
		})
	}
}

// FakePlacementForTest lets another package's fixture (a temp directory,
// where clone3 CLONE_INTO_CGROUP answers EBADF) start a generation: the
// clone3 start runs without the cgroup fd, as if placed, and is restored at
// the test's cleanup.
func TestFakePlacementForTestStartsWithoutTheFdAndRestores(t *testing.T) {
	const host = "h.example.com"
	m, _ := genManager(t, host)
	t.Run("faked", func(t *testing.T) {
		var seen []bool
		orig := startCmd
		startCmd = func(cmd *exec.Cmd) error {
			seen = append(seen, cmd.SysProcAttr != nil && cmd.SysProcAttr.UseCgroupFD)
			return syscall.EBADF
		}
		t.Cleanup(func() { startCmd = orig })
		FakePlacementForTest(t)
		if _, err := m.StartChild(host, GenChild(1), TierDefault, TierDefault, buildTrue); !errors.Is(err, syscall.EBADF) {
			t.Fatalf("StartChild = %v, want the seam's own answer", err)
		}
		if len(seen) != 1 || seen[0] {
			t.Fatalf("starts with the cgroup fd = %v, want one start without it", seen)
		}
	})
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	if _, err := m.StartChild(host, GenChild(2), TierDefault, TierDefault, buildTrue); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || !(*calls)[0].SysProcAttr.UseCgroupFD {
		t.Fatal("the fake placement outlived its test")
	}
}
