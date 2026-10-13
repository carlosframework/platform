//go:build !linux

package cgroup

import "os/exec"

// intoCgroupSupported gates the clone3 CLONE_INTO_CGROUP attempt to
// platforms whose SysProcAttr has the fields — everywhere else Start goes
// straight to the PID-move fallback.
const intoCgroupSupported = false

func setInto(cmd *exec.Cmd, fd int) {}

func shouldLatch(error) bool { return false }

func placementFailed(error, string) bool { return false }

func clearInto(*exec.Cmd) {}
