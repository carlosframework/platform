package cgroup

import "errors"

var (
	ErrNoCgroup     = errors.New("cgroup: existing host cgroup absent")
	ErrNoDelegation = errors.New("cgroup: no delegated manager")
)
