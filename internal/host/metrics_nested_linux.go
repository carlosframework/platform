//go:build linux

package host

import (
	"os"
	"syscall"
)

// cgroupID is dir's inode, which on cgroup v2 is the cgroup's id: never
// reused while the box is up, so a unit started again under the same name
// is a new id. ok is false when it cannot be read.
func cgroupID(dir string) (uint64, bool) {
	fi, err := os.Stat(dir)
	if err != nil {
		return 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Ino, true
}
