//go:build unix

package edge

import (
	"io/fs"
	"syscall"
)

// fileOwner is fi's owning uid, when the platform says.
func fileOwner(fi fs.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, false
	}
	return int(st.Uid), true
}
