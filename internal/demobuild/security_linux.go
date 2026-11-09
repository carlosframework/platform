//go:build linux

package demobuild

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/carlosframework/platform/internal/instancefs"
	"golang.org/x/sys/unix"
)

func immutableRootFile(st os.FileInfo) bool {
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok || s.Uid != 0 || st.Mode().Perm()&0022 != 0 || st.Mode()&(os.ModeSymlink|os.ModeSetuid|os.ModeSetgid) != 0 {
		return false
	}
	return st.IsDir() || st.Mode().IsRegular() && s.Nlink == 1 && st.Mode().Perm()&0222 == 0
}

func lockWorker(dir string) (*os.File, error) {
	f, err := instancefs.OpenBeneath(dir, "worker.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func verifyWorkMount(p string, max int64) error {
	var st unix.Statfs_t
	if err := unix.Statfs(p, &st); err != nil {
		return err
	}
	if st.Type != unix.TMPFS_MAGIC || st.Blocks*uint64(st.Bsize) > uint64(max) || !mountedAt(p) {
		return fmt.Errorf("%w: work mount %s type=%x bytes=%d max=%d", ErrBuild, p, st.Type, st.Blocks*uint64(st.Bsize), max)
	}
	return nil
}

func mountedAt(p string) bool {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return true
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		v := strings.Fields(s.Text())
		if len(v) < 5 {
			return true
		}
		if v[4] == p {
			return true
		}
	}
	return s.Err() != nil
}
