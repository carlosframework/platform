//go:build unix

package main

import (
	"os"
	"syscall"
)

// openDevboxEnvFile opens path without blocking: a FIFO with no writer
// would otherwise hold the open forever, before the regular-file check on
// the opened file could refuse it. O_NONBLOCK changes nothing for reading
// a regular file. A symlink is followed on purpose (no O_NOFOLLOW): an env
// file kept elsewhere and linked into place is legitimate, and every check
// is on the file the open reached, never on the path.
func openDevboxEnvFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// fileOwner is the uid that owns the file fi describes.
func fileOwner(fi os.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
