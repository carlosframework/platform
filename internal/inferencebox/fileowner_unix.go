//go:build unix

package inferencebox

import (
	"os"
	"syscall"
)

// fileOwner is the one place that reads a file's owner (spec §17).
func fileOwner(fi os.FileInfo) (uid, gid int, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}
