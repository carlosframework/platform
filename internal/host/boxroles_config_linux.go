//go:build linux

package host

import (
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

func readRoleRegionConfig(path, placement string) (roleRegionConfig, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	if err != nil {
		return roleRegionConfig{}, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return roleRegionConfig{}, err
	}
	if st.Uid != 0 || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0022 != 0 || st.Nlink != 1 {
		return roleRegionConfig{}, errors.New("boxroles: region config must be a root-owned regular file without group or other write access")
	}
	body, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return roleRegionConfig{}, err
	}
	return parseRoleRegionConfig(body, placement)
}
