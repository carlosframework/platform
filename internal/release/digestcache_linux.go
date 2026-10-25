package release

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

// fileIdentity is f's device, inode, size, mtime and ctime (nanoseconds),
// and the later of its mtime and ctime: when it last changed.
func fileIdentity(fi os.FileInfo) (string, time.Time, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.Mode().IsRegular() {
		return "", time.Time{}, false
	}
	m, c := time.Unix(st.Mtim.Sec, st.Mtim.Nsec), time.Unix(st.Ctim.Sec, st.Ctim.Nsec)
	if m.After(c) {
		c = m
	}
	return fmt.Sprintf("%d:%d:%d:%d.%d:%d.%d", st.Dev, st.Ino, st.Size, st.Mtim.Sec, st.Mtim.Nsec, st.Ctim.Sec, st.Ctim.Nsec), c, true
}
