//go:build linux

package host

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
)

// The caller has proved the protected ancestors with ReadGroupFile. A root
// sibling of /run/carlos is essential: that agent-owned directory is excluded.
func consumeGroupAction(path, name string, owner int) error {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || int(st.Uid) != owner || st.Mode&0022 != 0 || (filepath.Base(path) == "carlos-group-maintenance" && (st.Gid != 0 || st.Mode&0777 != 0700)) {
		return errGroupMaintenance
	}
	leaf, err := unix.Openat(fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(leaf), name)
	defer f.Close()
	if _, err = f.Write([]byte("consumed\n")); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return unix.Fsync(fd)
}

func checkGroupMaintenanceDirectory(path string, owner int) error {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || int(st.Uid) != owner || (owner == 0 && st.Gid != 0) || st.Mode&0777 != 0700 {
		return errGroupMaintenance
	}
	return nil
}
