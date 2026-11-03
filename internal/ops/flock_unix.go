//go:build !windows

package ops

import (
	"os"
	"syscall"
)

// lockDir takes an exclusive advisory lock on an open directory, and
// unlockDir drops it. syscall.Flock is on both linux and darwin, which
// covers every platform that runs an ops verb.
func lockDir(d *os.File) error { return syscall.Flock(int(d.Fd()), syscall.LOCK_EX) }

func unlockDir(d *os.File) { syscall.Flock(int(d.Fd()), syscall.LOCK_UN) } //nolint:errcheck
