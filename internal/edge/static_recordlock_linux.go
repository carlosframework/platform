//go:build linux

package edge

import (
	"os"

	"golang.org/x/sys/unix"
)

// recordLock sets this open file's record lock on the lock file's first
// byte: shared or exclusive, waiting for it or not. An open-file-description
// lock, unlike flock(2), changes mode in one step: a refused change leaves
// the lock already held exactly as it was, so a running edge can ask
// whether it is alone without ever letting go (staticTrees.sweepCache).
func recordLock(f *os.File, shared, wait bool) error {
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Start: 0, Len: 1}
	if shared {
		lk.Type = unix.F_RDLCK
	}
	cmd := unix.F_OFD_SETLK
	if wait {
		cmd = unix.F_OFD_SETLKW
	}
	return unix.FcntlFlock(f.Fd(), cmd, &lk)
}
