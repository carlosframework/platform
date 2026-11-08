//go:build linux

package instanceexec

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// RunStop is `carlos instance-stop $MAINPID`, the root ExecStop (the "+"
// prefix) of the binary run, generation and sidecar templates and the
// claim-bound template (#528, Paul's option 2). Under PrivatePIDs= systemd
// sometimes takes the unit's main process for "not our child", and then a
// KillMode=mixed stop SIGKILLs it straight after its SIGTERM. This runs
// first: one SIGTERM to the main process (the trampoline, which forwards
// it to the app), a wait for its exit, and SIGKILL at StopBudget. When it
// has seen the exit, systemd's own SIGTERM phase finds no main process to
// signal, so the app gets exactly one SIGTERM whatever systemd thinks of
// its parent. When it has not (a process stuck in the kernel with its
// SIGKILL pending), systemd's phases run on as before and the activator's
// populated-cgroup check decides when the stop is complete.
//
// It runs as root in the host PID namespace (a "+" command gets no
// PrivatePIDs= of its own), so $MAINPID names the right process. It reads
// only that argument and two kernel-written cgroup files, and acts only
// through a pidfd. Its exit is 0 whenever its argument parses, and the
// template's "-" ignores any other.
func RunStop(args []string) { os.Exit(stopMain(args, StopBudget, procCgroup)) }

// procCgroup is /proc/<pid>/cgroup, or /proc/self/cgroup for pid 0.
func procCgroup(pid int) (string, error) {
	p := "/proc/self/cgroup"
	if pid != 0 {
		p = "/proc/" + strconv.Itoa(pid) + "/cgroup"
	}
	b, err := os.ReadFile(p)
	return strings.TrimSpace(string(b)), err
}

// stopMain is RunStop with its budget and cgroup reader as seams.
func stopMain(args []string, budget time.Duration, cgroupOf func(pid int) (string, error)) int {
	if len(args) > 1 {
		fmt.Fprintln(os.Stderr, "usage: carlos instance-stop <main-pid>")
		return 2
	}
	if len(args) == 0 || args[0] == "" {
		return 0 // no main process: nothing to stop
	}
	pid, err := strconv.Atoi(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "usage: carlos instance-stop <main-pid>")
		return 2
	}
	if pid <= 1 || pid == os.Getpid() {
		return 0
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		if !errors.Is(err, unix.ESRCH) {
			fmt.Fprintln(os.Stderr, "instance-stop: pidfd:", err)
		}
		return 0
	}
	defer unix.Close(fd)
	// The PID must be a process of this unit: the helper is the unit's
	// control process, so both sit in its cgroup. Read the cgroup, then
	// prove the pidfd's process is still alive: a pidfd holds its PID until
	// that process is reaped, so the read was of the same process and a PID
	// reused by a stranger is never signalled.
	own, err := cgroupOf(0)
	if err != nil {
		fmt.Fprintln(os.Stderr, "instance-stop: own cgroup:", err)
		return 0
	}
	theirs, err := cgroupOf(pid)
	if err != nil || theirs != own {
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(os.Stderr, "instance-stop: main cgroup:", err)
		}
		return 0
	}
	if err := unix.PidfdSendSignal(fd, 0, nil, 0); err != nil {
		return 0
	}
	if err := unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0); err != nil {
		return 0
	}
	// As systemd's own stop does: a main process someone stopped must run
	// to forward the SIGTERM and let the app drain.
	_ = unix.PidfdSendSignal(fd, unix.SIGCONT, nil, 0)
	if waitPidfd(fd, budget) {
		return 0
	}
	_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
	waitPidfd(fd, KillWait)
	return 0
}

// waitPidfd reports whether fd's process exited within d.
func waitPidfd(fd int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return false
		}
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(left.Milliseconds())+1)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return false
		}
		if n > 0 {
			return true
		}
	}
}
