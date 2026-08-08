//go:build !linux

package cgroup

import "syscall"

const intoCgroupSupported = false

func sysProcAttrInto(fd int) *syscall.SysProcAttr { return nil }
