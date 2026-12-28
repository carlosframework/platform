//go:build !windows

package litestream

import "syscall"

// freeSpace is the space on dir's disk that this process may still use
// (carlos patch).
func freeSpace(dir string) (int64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return int64(uint64(st.Bavail) * uint64(st.Bsize)), true
}
