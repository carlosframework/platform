//go:build linux

package mediahandler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/media"
)

// childMu makes runChild one at a time: its cleanup kills and reaps
// every child of the handler, so a second run alongside would be
// killed by the first's cleanup.
var childMu sync.Mutex

// runChild runs one ffmpeg or ffprobe (name, an absolute path) with
// args in dir, its stdout discarded, and answers the last
// stderrTailBytes of its stderr for the task's log. See runChildTo.
func runChild(ctx context.Context, cfg Config, name string, args []string, dir string) (stderrTail []byte, err error) {
	return runChildTo(ctx, cfg, name, args, dir, io.Discard)
}

// runChildTo is runChild with the child's stdout copied to stdout.
//
// The child, and everything it starts, is dead and reaped when this
// returns, so nothing reads /scratch/out while a descendant could still
// write there (spec §6):
//
//   - the handler is a child subreaper (PR_SET_CHILD_SUBREAPER), so a
//     descendant whose parent dies, even one that called setsid, is
//     re-parented to the handler and not to the container's init;
//   - the child has its own process group, gets SIGKILL if the thread
//     that started it ends (Pdeathsig; that thread is locked to this
//     goroutine from Start to the end of the wait, preflight F35), and
//     has an explicit, minimal environment (childEnv) and no stdin;
//   - when it exits or ctx ends: SIGKILL to its process group and to
//     the child itself (neither pid nor group can be reused while the
//     unreaped child holds them), the
//     direct child reaped by cmd.Wait first (F35), then, repeatedly,
//     SIGKILL to every remaining child of the handler (from
//     /proc/*/stat) and wait4(-1, WNOHANG), until ECHILD; all of it
//     within reapBudget, else engine_failed.
//
// It answers nil for exit 0; ctx's error when ctx ended first;
// unreadable for any other exit (a childSignalled, which is unreadable
// too, for a death by signal); engine_failed when the child cannot
// start or the cleanup fails. Errors carry no argument: the reasons
// for engine_failed go to cfg.Logf.
func runChildTo(ctx context.Context, cfg Config, name string, args []string, dir string, stdout io.Writer) (stderrTail []byte, err error) {
	childMu.Lock()
	defer childMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return nil, childFailed(cfg, "cannot become a subreaper", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, childFailed(cfg, "no pipe", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return nil, childFailed(cfg, "no pipe", err)
	}
	cmd := &exec.Cmd{
		Path:   name,
		Args:   append([]string{name}, args...),
		Dir:    dir,
		Env:    childEnv(cfg),
		Stdout: outW,
		Stderr: errW,
		SysProcAttr: &syscall.SysProcAttr{
			Setpgid:   true,
			Pdeathsig: syscall.SIGKILL,
		},
	}
	// Pdeathsig is the starting thread's: hold it until the child is
	// reaped.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	startErr := cmd.Start()
	outW.Close()
	errW.Close()
	if startErr != nil {
		outR.Close()
		errR.Close()
		return nil, childFailed(cfg, "cannot start "+name, startErr)
	}
	pid := cmd.Process.Pid
	exited := make(chan struct{})
	// Started before the drains: the last goroutine started tends to run
	// next on this thread, and one parked in waitid would hide a missing
	// LockOSThread from TestRunChildSurvivesThreadExits. With the lock,
	// the order does not matter.
	go func() {
		defer close(exited)
		waitExited(pid)
	}()
	tail := newTail(stderrTailBytes)
	outDone, errDone := drain(stdout, outR), drain(tail, errR)

	var ctxErr error
	select {
	case <-exited:
	case <-ctx.Done():
		ctxErr = ctx.Err()
	}
	budget := time.NewTimer(reapBudget)
	defer budget.Stop()
	// The group, and the child itself: a child that moved itself into
	// another process group (setpgid) is not in its own (Fable I1).
	_ = unix.Kill(-pid, unix.SIGKILL)
	_ = unix.Kill(pid, unix.SIGKILL)
	select {
	case <-exited:
	case <-budget.C:
		return tail.Bytes(), childFailed(cfg, "the child outlived SIGKILL", nil)
	}
	waitErr := cmd.Wait()
	if err := reapDescendants(budget.C); err != nil {
		return tail.Bytes(), childFailed(cfg, "descendants outlived the cleanup", err)
	}
	for _, done := range []<-chan struct{}{outDone, errDone} {
		select {
		case <-done:
		case <-budget.C:
			return tail.Bytes(), childFailed(cfg, "a pipe stayed open", nil)
		}
	}

	var exitErr *exec.ExitError
	switch {
	case ctxErr != nil:
		return tail.Bytes(), ctxErr
	case waitErr == nil:
		return tail.Bytes(), nil
	case errors.As(waitErr, &exitErr):
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return tail.Bytes(), childSignalled{ws.Signal()}
		}
		return tail.Bytes(), jobError{media.CodeUnreadable}
	}
	return tail.Bytes(), childFailed(cfg, "wait failed", waitErr)
}

// childrenDead makes sure the handler has no child left before it
// reads the output directory (spec §6: only after the child and every
// descendant are dead). runChild already reaps each run's whole tree,
// so this finds none; it is the check, not the cleanup: any process it
// finds is killed and reaped as runChild would, within reapBudget, else
// engine_failed.
func childrenDead(cfg Config) error {
	childMu.Lock()
	defer childMu.Unlock()
	budget := time.NewTimer(reapBudget)
	defer budget.Stop()
	if err := reapDescendants(budget.C); err != nil {
		return childFailed(cfg, "descendants outlived the cleanup", err)
	}
	return nil
}

// childFailed logs why a child could not be run or cleaned up and
// answers engine_failed.
func childFailed(cfg Config, why string, err error) error {
	// engine.child.failed (approved, Luna pass 5). why is fixed text or a
	// binary's path; err is the system's.
	if err != nil {
		cfg.Logf("codec: child process: %s: %v", why, err)
	} else {
		cfg.Logf("codec: child process: %s", why)
	}
	return jobError{media.CodeEngineFailed}
}

// waitExited returns when pid has exited, without reaping it: the
// zombie keeps its pid and process group from being reused until
// cmd.Wait.
func waitExited(pid int) {
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return
		}
	}
}

// reapPoll is how often reapDescendants looks again for children that
// have not yet died of their SIGKILL.
const reapPoll = 10 * time.Millisecond

// reapDescendants kills every child of the handler and reaps them until
// it has none (ECHILD). Killing a child re-parents its own children to
// the handler (a subreaper), so each round finds the next generation.
// It gives up when budget fires.
func reapDescendants(budget <-chan time.Time) error {
	tick := time.NewTicker(reapPoll)
	defer tick.Stop()
	self := os.Getpid()
	for {
		if err := killChildrenOf(self); err != nil {
			return err
		}
		for {
			var ws unix.WaitStatus
			wpid, err := unix.Wait4(-1, &ws, unix.WNOHANG, nil)
			switch {
			case errors.Is(err, unix.ECHILD):
				return nil
			case errors.Is(err, unix.EINTR):
				continue
			case err != nil:
				return err
			}
			if wpid == 0 {
				break // children left, none dead yet
			}
		}
		select {
		case <-tick.C:
		case <-budget:
			return errors.New("children remain")
		}
	}
}

// killChildrenOf sends SIGKILL to every process whose parent is ppid.
// A child of the handler stays in the process table until the handler
// reaps it, so its pid cannot be reused between the read and the kill.
func killChildrenOf(ppid int) error {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue // gone
		}
		if parentFromStat(b) == ppid {
			_ = unix.Kill(pid, unix.SIGKILL)
		}
	}
	return nil
}

// parentFromStat reads the parent pid from a /proc/<pid>/stat line:
// "pid (comm) state ppid ...". comm may hold anything, ")" included, so
// the fields are read after the last ")". -1 when it does not parse.
func parentFromStat(b []byte) int {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return -1
	}
	fields := bytes.Fields(b[i+1:])
	if len(fields) < 2 {
		return -1
	}
	ppid, err := strconv.Atoi(string(fields[1]))
	if err != nil {
		return -1
	}
	return ppid
}

// drain copies r to w until r ends, then closes r and closes the
// channel it answers. A write error stops the copying but not the
// reading, so the child never blocks on a full pipe.
func drain(w io.Writer, r *os.File) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer r.Close()
		_, err := io.Copy(w, r)
		if err != nil {
			_, _ = io.Copy(io.Discard, r)
		}
	}()
	return done
}
