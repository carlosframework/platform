//go:build linux

package cgroup

import (
	"errors"
	"os/exec"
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
// clone3 but rejected CLONE_INTO_CGROUP. Anything else (e.g. ENODEV from the
// cgroup dir disappearing between os.Open and start, raced by a concurrent
// CleanupHost) is spawn-specific and says nothing about the mechanism —
// latching on it would permanently downgrade the process over a fluke and
// log a lie ("refused").
func shouldLatch(err error) bool {
	return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EINVAL)
}
