//go:build unix

package archive

import (
	"io/fs"
	"syscall"
)

// openNonblock keeps an open of a FIFO swapped in after the walk from
// waiting for a writer; a regular file ignores it.
const openNonblock = syscall.O_NONBLOCK

// openDirNoFollow opens a directory without following a link at its last
// component and without waiting on whatever else is there: a FIFO or a
// link is an error (ENOTDIR, ELOOP).
const openDirNoFollow = syscall.O_DIRECTORY | syscall.O_NOFOLLOW

// linkCount is a file's number of names (st_nlink).
func linkCount(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}
