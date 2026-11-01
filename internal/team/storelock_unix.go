//go:build unix

package team

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// tryStoreLock takes a non-blocking exclusive flock on f. It reports false
// with a nil error when another holder owns the lock.
func tryStoreLock(f *os.File) (bool, error) {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
		return false, nil
	}
	return false, err
}

// unlockStoreFile releases the flock; the caller closes the descriptor next.
func unlockStoreFile(f *os.File) {
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
}
