//go:build linux

package instanceexec

import (
	"os"
	"unsafe"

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

// realIOUringSetup asks for a ring of zero entries: a kernel that receives
// the call refuses it (EINVAL or EFAULT) without making a ring, and the
// tenant syscall filter answers ENOSYS before it gets there. Should a
// kernel ever return a ring fd, it is closed at once.
func realIOUringSetup() error {
	var params [120]byte // struct io_uring_params
	fd, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, 0, uintptr(unsafe.Pointer(&params)), 0)
	if errno != 0 {
		return errno
	}
	_ = unix.Close(int(fd))
	return nil
}

// realKeyctl asks for this process's own keyring id without creating it
// (KEYCTL_GET_KEYRING_ID, KEY_SPEC_PROCESS_KEYRING, create 0): it reaches
// the kernel for any process, answering an id or ENOKEY, unless the
// tenant syscall filter refuses it with ENOSYS.
func realKeyctl() error {
	_, _, errno := unix.Syscall(unix.SYS_KEYCTL, unix.KEYCTL_GET_KEYRING_ID, uintptr(^uint(1)), 0) // -2
	if errno != 0 {
		return errno
	}
	return nil
}
