//go:build linux

package instanceexec

import (
	"os"

	"golang.org/x/sys/unix"
)

// realMmapWX maps one anonymous page readable, writable and executable,
// and unmaps it at once: the mdwe line's question (R11). Under
// MemoryDenyWriteExecute=yes the map is refused (EACCES from the kernel's
// PR_SET_MDWE, EPERM from systemd's seccomp fallback); anywhere else it
// succeeds and nil is returned.
func realMmapWX() error {
	b, err := unix.Mmap(-1, 0, os.Getpagesize(), unix.PROT_READ|unix.PROT_WRITE|unix.PROT_EXEC, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
	if err != nil {
		return unwrapErrno(err)
	}
	return unix.Munmap(b)
}
