//go:build !windows

package host

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// The apply's two kernel-level needs, on the platform it actually runs on:
// opening a path under a user-owned tree without following one symlink, and
// an advisory lock that fails rather than waits when another apply holds it.

// openBeneath opens root/parts... one component at a time with
// O_DIRECTORY|O_NOFOLLOW for every directory and O_NOFOLLOW for the leaf,
// so no component under a user-owned tree can be a symlink.
func openBeneath(root string, parts ...string) (*os.File, error) {
	fd, err := syscall.Open(root, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", root, err)
	}
	for i, part := range parts {
		flags := syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
		if i < len(parts)-1 {
			flags |= syscall.O_DIRECTORY
		}
		next, err := syscall.Openat(fd, part, flags, 0)
		syscall.Close(fd)
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", filepath.Join(append([]string{root}, parts[:i+1]...)...), err)
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), filepath.Join(append([]string{root}, parts...)...)), nil
}

// flockExclusive waits for the apply lock (the recovery run must not skip
// its work); flockExclusiveNonblock refuses when another apply holds it, so
// a path-unit-triggered run exits quietly instead of queueing.
func flockExclusive(f *os.File) error { return lockFileEx(f) }

func flockExclusiveNonblock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
