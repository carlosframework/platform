//go:build windows

package team

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// tryStoreLock takes a non-blocking exclusive lock on byte 0 of f. It reports
// false with a nil error when another holder owns the lock.
func tryStoreLock(f *os.File) (bool, error) {
	ol := new(windows.Overlapped)
	err := windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, ol)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return false, err
}

// unlockStoreFile releases the byte-range lock; the caller closes the handle next.
func unlockStoreFile(f *os.File) {
	ol := new(windows.Overlapped)
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, ol)
}
