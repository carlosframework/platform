//go:build linux

package activator

import (
	"os"
	"syscall"
)

// stampOf is an escrowed file's stamp from its fstat: size, mtime, ctime
// and inode, so a rewrite, a chmod or a replacement by rename each move it.
func stampOf(fi os.FileInfo) statStamp {
	s := statStamp{size: fi.Size(), mtime: fi.ModTime().UnixNano()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		s.ino, s.ctime = st.Ino, st.Ctim.Nano()
	}
	return s
}
