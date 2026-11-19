//go:build linux

package medialocal

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	sigTerm = unix.SIGTERM
	sigKill = unix.SIGKILL
)

// startCodec starts cmd as the leader of a process group of its own, so
// the runner can signal everything the codec starts in it, with SIGKILL
// as its parent-death signal: the kernel kills the codec when the
// starting thread exits, which supervise holds until the reap, so only
// the runner's death ends it that way. The caller holds the thread.
func startCodec(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	return cmd.Start()
}

// signalCodec sends sig to the codec itself and to the process group it
// leads: a codec that moved to another group is still signalled, and
// what it left in its own group too. The codec is not reaped yet when
// this is called, so neither id can have been reused.
func signalCodec(pid int, sig unix.Signal) {
	_ = unix.Kill(-pid, sig)
	_ = unix.Kill(pid, sig)
}

// waitExited blocks until pid has exited, without reaping it: the
// caller signals its group, then reaps it with cmd.Wait.
func waitExited(pid int) {
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return
		}
	}
}

// exitCode is the codec's exit as ECS reports a container's: its exit
// status, or 128 plus the signal that killed it.
func exitCode(ps *os.ProcessState) int {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}
