package cgroup

import "errors"

var (
	ErrNoCgroup     = errors.New("cgroup: existing host cgroup absent")
	ErrNoDelegation = errors.New("cgroup: no delegated manager")
	// ErrNoKill is a cleanup opened on a cgroup with no cgroup.kill, which
	// a kernel before 5.14 does not have.
	ErrNoKill = errors.New("cgroup: no cgroup.kill (a kernel before 5.14)")
)
