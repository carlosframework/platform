package lease

import (
	"os"
	"syscall"
)

func inodeOf(fi os.FileInfo) (fileStat, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fileStat{}, false
	}
	return fileStat{ino: st.Ino, size: st.Size, change: st.Ctim.Nano()}, true
}
