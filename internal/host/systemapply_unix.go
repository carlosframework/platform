//go:build linux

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
//
// linux, not unix: syscall.Openat is not in the stdlib syscall package on
// darwin, and internal/host is linked into the CLI that people run on Macs.
// The apply is a root oneshot on a Linux box and nothing else, so every
// other OS gets systemapply_other.go's refusals and merely has to build.

// openBeneath opens root/parts... one component at a time with
// O_DIRECTORY|O_NOFOLLOW for every directory and O_NOFOLLOW for the leaf,
// so no component under a user-owned tree can be a symlink. O_NONBLOCK is
// on every open: it is a no-op for regular files and directories, and it is
// what stops a FIFO planted at the leaf by the sandboxed user from parking
// root inside open(2) forever while it holds the apply lock. The callers'
// IsRegular() check then refuses the FIFO.
func openBeneath(root string, parts ...string) (*os.File, error) {
	fd, err := syscall.Open(root, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", root, err)
	}
	for i, part := range parts {
		flags := syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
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

// flockExclusiveNonblock refuses when another apply holds the lock, so a
// path-unit-triggered run exits quietly instead of queueing. It is the ONLY
// way this package takes the apply lock: --recover wants it too, and wants
// it enough to poll for half a minute, but never enough to block — see
// systemApplier.waitForLock for the deadlock that buys.
func flockExclusiveNonblock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
