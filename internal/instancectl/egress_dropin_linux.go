//go:build linux

package instancectl

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// readTrustedDropin reads <dir>/<sub>/<name> as a trusted root file: no
// component of the path is followed through a symlink (O_NOFOLLOW at each
// step from /), dir and sub are directories and name a regular file with
// one link, each owned by owner (root in production) and not group- or
// world-writable. A missing component is an error that matches
// fs.ErrNotExist.
func readTrustedDropin(dir, sub, name string, owner uint32) ([]byte, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" || !dropinComponent(sub) || !dropinComponent(name) {
		return nil, os.ErrPermission
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	parts := append(strings.Split(strings.TrimPrefix(dir, "/"), "/"), sub)
	for i, part := range parts {
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", part, err)
		}
		fd = next
		// The control directory and the slice's: root's own.
		if i >= len(parts)-2 {
			if err := trustedFD(fd, owner, unix.S_IFDIR); err != nil {
				unix.Close(fd)
				return nil, fmt.Errorf("%s: %w", part, err)
			}
		}
	}
	ffd, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	unix.Close(fd)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	f := os.NewFile(uintptr(ffd), name)
	defer f.Close()
	if err := trustedFD(ffd, owner, unix.S_IFREG); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxAllowDropin+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxAllowDropin {
		return nil, errors.New("the drop-in is too large")
	}
	return b, nil
}

// dropinComponent is one path component: not empty, not . or .., no /
// and no NUL.
func dropinComponent(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\x00")
}

// trustedFD: fd is of kind, owned by owner, not group- or world-writable,
// and, for a file, has one link.
func trustedFD(fd int, owner uint32, kind uint32) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Uid != owner || st.Mode&unix.S_IFMT != kind || st.Mode&0o022 != 0 || (kind == unix.S_IFREG && st.Nlink != 1) {
		return os.ErrPermission
	}
	return nil
}
