//go:build linux

package cgroup

import "syscall"

// intoCgroupSupported gates the clone3 CLONE_INTO_CGROUP attempt to
// platforms whose SysProcAttr has the fields — everywhere else Start goes
// straight to the PID-move fallback.
const intoCgroupSupported = true

func sysProcAttrInto(fd int) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
}
