//go:build unix

package rootfsimage

import (
	"io/fs"
	"syscall"
)

// dirSourceSupported is nil where OpenDir can read a directory: a Unix
// keeps the modes and the inodes a rootfs needs.
func dirSourceSupported() error { return nil }

// fileID is the device and inode of fi and its number of names, for finding
// the hardlinks of a directory. ok is false when fi does not say.
func fileID(fi fs.FileInfo) (dev, ino, links uint64, ok bool) {
	st, isStat := fi.Sys().(*syscall.Stat_t)
	if !isStat {
		return 0, 0, 0, false
	}
	// The field types differ by system, so each is converted.
	return uint64(st.Dev), uint64(st.Ino), uint64(st.Nlink), true
}
