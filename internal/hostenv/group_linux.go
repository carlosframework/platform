//go:build linux

package hostenv

import (
	"golang.org/x/sys/unix"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ReadGroupFile holds each directory by descriptor and refuses writable
// parents, links and nonregular leaves. Agent callers require owner zero.
func ReadGroupFile(path string, owner int, mode os.FileMode) ([]byte, error) {
	return readGroupFileAt("/", path, owner, mode)
}

func ReadGroupFileAt(root, path string, owner int, mode os.FileMode) ([]byte, error) {
	return readGroupFileAt(root, path, owner, mode)
}

func readGroupFileAt(root, path string, owner int, mode os.FileMode) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrGroupConfig
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, root, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return nil, err
	}
	defer func() { unix.Close(fd) }()
	var anchor unix.Stat_t
	if unix.Fstat(fd, &anchor) != nil || (anchor.Uid != 0 && int(anchor.Uid) != owner) || anchor.Mode&0022 != 0 {
		return nil, ErrGroupConfig
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for _, part := range parts[:len(parts)-1] {
		next, e := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if e != nil {
			return nil, e
		}
		unix.Close(fd)
		fd = next
		var st unix.Stat_t
		if unix.Fstat(fd, &st) != nil || (st.Uid != 0 && int(st.Uid) != owner) || st.Mode&0022 != 0 {
			return nil, ErrGroupConfig
		}
	}
	leaf, err := unix.Openat(fd, parts[len(parts)-1], unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(leaf), path)
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(leaf, &st) != nil || int(st.Uid) != owner || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0777 != uint32(mode) || st.Nlink != 1 || st.Size > 65536 {
		return nil, ErrGroupConfig
	}
	return io.ReadAll(io.LimitReader(f, 65537))
}
