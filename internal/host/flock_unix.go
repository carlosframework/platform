//go:build !windows

package host

import (
	"fmt"
	"os"
	"syscall"
)

// lockFileEx takes an exclusive advisory lock on f, and unlockFile drops it.
// syscall.Flock is available on both linux and darwin, which covers every
// platform that runs a restart pass.
func lockFileEx(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }

func unlockFile(f *os.File) { syscall.Flock(int(f.Fd()), syscall.LOCK_UN) } //nolint:errcheck

// tryLockFileEx takes an exclusive advisory lock on f without waiting; a
// lock another process holds is an error.
func tryLockFileEx(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// lockImageDir takes an exclusive lock on dir, opened as a directory and
// not through a link, without waiting: a run that finds another holding it
// fails, and Restart=on-failure runs it again once that one is done. Only
// image-ensure writes in dir, and only under this lock.
func lockImageDir(dir string) (func(), error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err := tryLockFileEx(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("another image-ensure holds it: %w", err)
	}
	return func() { unlockFile(f); f.Close() }, nil
}
