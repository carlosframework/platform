//go:build linux

package cgroup

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// intoCgroupSupported gates the clone3 CLONE_INTO_CGROUP attempt to
// platforms whose SysProcAttr has the fields — everywhere else Start goes
// straight to the PID-move fallback.
const intoCgroupSupported = true

// setInto arms cmd for clone3-into-cgroup without clobbering any
// SysProcAttr build() already configured (Setpgid, Pdeathsig, ...) — build()
// owns all Cmd configuration; Start only adds to it, never replaces it.
func setInto(cmd *exec.Cmd, fd int) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.UseCgroupFD = true
	cmd.SysProcAttr.CgroupFD = fd
}

// shouldLatch reports whether err proves clone3-into-cgroup is unavailable
// for the life of this process — EPERM (a seccomp filter predating clone3,
// or one that forbids it outright) and ENOSYS (a kernel predating clone3)
// mean the mechanism itself is gone; EINVAL means the kernel understood
// clone3 but rejected CLONE_INTO_CGROUP. Anything else (e.g. ENOENT or
// ENODEV from the cgroup dir disappearing between os.Open and start, raced
// by a concurrent CleanupHost) is spawn-specific and says nothing about the
// mechanism — latching on it would permanently downgrade the process over a
// fluke and log a lie ("refused").
func shouldLatch(err error) bool {
	return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EINVAL)
}

// placementFailed reports whether a failed clone3 CLONE_INTO_CGROUP start
// into dir failed on the placement or the box rather than on the command. A
// generation start is never retried by start-and-move, so this is the only
// evidence of which it was (Task 7). A placement or box failure:
//   - the mechanism refused (shouldLatch: EPERM, ENOSYS, EINVAL)
//   - the kernel would not place into the cgroup the fd names: EBADF (not
//     a cgroup), ENODEV (a cgroup the kernel has already marked dead),
//     EBUSY (a domain controller enabled in it), EOPNOTSUPP (a
//     domain-invalid cgroup)
//   - the box is out of room to fork: ENOMEM, or EAGAIN (a process or
//     pids.max limit)
//
// ENOENT and EACCES are ambiguous. Exec answers them for a missing or
// unexecutable binary. The placement answers ENOENT for a cgroup removed
// under the open fd, and EACCES when cgroup.procs is not writable. For
// those two, dir is probed (placementLive): a child that is still a live,
// writable cgroup puts the failure on the command; otherwise it is the
// placement's. Any other error (ENOEXEC, ...) is the command's own.
func placementFailed(err error, dir string) bool {
	switch {
	case shouldLatch(err), errors.Is(err, syscall.EBADF), errors.Is(err, syscall.ENODEV),
		errors.Is(err, syscall.EBUSY), errors.Is(err, syscall.EOPNOTSUPP),
		errors.Is(err, syscall.ENOMEM), errors.Is(err, syscall.EAGAIN):
		return true
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.EACCES):
		return placementLive(dir) != nil
	}
	return false
}

// placementLive probes the cgroup a failed clone3 start was placing into:
// dir must still be a live cgroup (its cgroup.events can be read) and its
// cgroup.procs must open for writing. It writes nothing: the open without
// O_TRUNC changes no file, and a cgroup.procs that is opened and closed
// moves no process. A nil answer means the placement was sound, so the
// start's failure was the command's.
func placementLive(dir string) error {
	if _, err := os.ReadFile(filepath.Join(dir, "cgroup.events")); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "cgroup.procs"), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

// clearInto undoes setInto: the start runs without the cgroup fd.
func clearInto(cmd *exec.Cmd) {
	if cmd.SysProcAttr != nil {
		cmd.SysProcAttr.UseCgroupFD = false
		cmd.SysProcAttr.CgroupFD = 0
	}
}
