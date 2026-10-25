package main

import "golang.org/x/sys/unix"

// realMmapWX asks for one anonymous page that is writable and executable
// at once, which MemoryDenyWriteExecute=yes refuses (EACCES from the
// kernel's PR_SET_MDWE, EPERM from systemd's seccomp fallback). nil means
// the mapping was granted.
func realMmapWX() error {
	b, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE|unix.PROT_EXEC, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		return err
	}
	return unix.Munmap(b)
}
