package instancectl

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// removePlainGenDropIn removes only the generation settings and an empty
// directory. It reports whether it removed anything and whether the
// directory is gone. It cannot take a JIT stamp, even if one arrives
// after clearBinaryJITDropIn. In that case AT_REMOVEDIR fails and the
// caller must still account for a possible JIT removal (#2009).
func removePlainGenDropIn(base, unit string) (removed, dirGone bool) {
	if _, _, ok := ParseGenUnitName(unit); !ok || !dropinComponent(unit) || !filepath.IsAbs(base) || filepath.Clean(base) != base || base == "/" {
		return false, false
	}
	how := unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS}
	// No RESOLVE_NO_XDEV here: base is a bind mount (ReadWritePaths), so it would fail with EXDEV.
	parent, err := unix.Openat2(unix.AT_FDCWD, base, &how)
	if err != nil {
		return false, false
	}
	defer unix.Close(parent)
	owner := uint32(os.Geteuid())
	if trustedFD(parent, owner, unix.S_IFDIR) != nil {
		return false, false
	}
	sub := unit + ".d"
	how.Resolve |= unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV
	fd, err := unix.Openat2(parent, sub, &how)
	if err == unix.ENOENT {
		return false, true
	}
	if err != nil {
		return false, false
	}
	defer unix.Close(fd)
	if trustedFD(fd, owner, unix.S_IFDIR) != nil {
		return false, false
	}
	err = unix.Unlinkat(fd, DropInName, 0)
	if err != nil && err != unix.ENOENT {
		return false, false
	}
	dirGone = unix.Unlinkat(parent, sub, unix.AT_REMOVEDIR) == nil
	return err == nil || dirGone, dirGone
}
