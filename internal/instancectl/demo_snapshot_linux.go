//go:build linux

package instancectl

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/instancefs"
	"golang.org/x/sys/unix"
)

func snapshotRootOwned(st os.FileInfo) bool {
	stat, ok := st.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}
func allocateSnapshotDisk(f *os.File) error {
	if err := unix.Fallocate(int(f.Fd()), 0, 0, democlaim.MaxScratchBytes); err != nil {
		return err
	}
	return f.Sync()
}
func verifySnapshotDisk(dir string) error {
	var st, parent unix.Stat_t
	var fs unix.Statfs_t
	if err := unix.Stat(dir, &st); err != nil {
		return err
	}
	if err := unix.Stat(filepath.Dir(dir), &parent); err != nil {
		return err
	}
	if err := unix.Statfs(dir, &fs); err != nil {
		return err
	}
	if st.Dev == parent.Dev || fs.Type != unix.EXT4_SUPER_MAGIC || fs.Blocks*uint64(fs.Bsize) > uint64(democlaim.MaxScratchBytes) || fs.Flags&unix.ST_NODEV == 0 || fs.Flags&unix.ST_NOSUID == 0 || fs.Flags&unix.ST_NOEXEC == 0 {
		return democlaim.ErrSnapshot
	}
	return nil
}
func snapshotDiskUnmounted(dir string) error {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) < 5 {
			return democlaim.ErrSnapshot
		}
		if fields[4] == dir || strings.HasPrefix(fields[4], dir+"/") {
			return democlaim.ErrSnapshot
		}
	}
	return scan.Err()
}
func (p *demoSnapshotSupervisor) emptyCgroup(id string) error {
	// Verify the hierarchy itself exists; an unknown tree is never proof.
	parent := filepath.Join(p.s.CgroupRoot, "system.slice")
	root, err := instancefs.OpenDirBeneath(parent, ".")
	if err != nil {
		return err
	}
	defer root.Close()
	path := filepath.Join(parent, snapshotUnit(id))
	f, absent, err := instancefs.OpenBeneathOrAbsent(path, "cgroup.events")
	if errors.Is(err, os.ErrNotExist) {
		if _, e := os.Lstat(path); os.IsNotExist(e) {
			return nil
		}
	}
	if err != nil || absent {
		return democlaim.ErrSnapshot
	}
	defer f.Close()
	var raw [4096]byte
	n, err := f.Read(raw[:])
	if err != nil {
		return err
	}
	if !strings.Contains("\n"+string(raw[:n])+"\n", "\npopulated 0\n") {
		return democlaim.ErrSnapshot
	}
	return nil
}
