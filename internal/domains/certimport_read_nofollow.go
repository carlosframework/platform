//go:build linux || darwin

package domains

import (
	"os"
	"syscall"
)

// openImportEntry opens path once: O_NOFOLLOW refuses a symlink at the
// last component, O_NONBLOCK keeps a FIFO from blocking the open, and the
// Fstat on that descriptor must show a regular file within the bound.
func openImportEntry(path string) (*os.File, bool) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, false
	}
	f := os.NewFile(uintptr(fd), path)
	fi, err := f.Stat()
	if err != nil || !importEntryOK(fi) {
		f.Close()
		return nil, false
	}
	return f, true
}
