//go:build linux

package execsandbox

import (
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// OpenRootFile validates every ancestor and the opened inode, without following links.
func OpenRootFile(path string) (*os.File, error) { return openCheckedFile(path, 0, false) }
func CheckRootDir(path string) error {
	f, err := openCheckedDir(path, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

func openCheckedDir(path string, owner uint32) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("unsafe directory: %s", path)
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "/")
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if part == "" {
			continue
		}
		next, err := unix.Openat(int(f.Fd()), part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		f = os.NewFile(uintptr(next), part)
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		stat := st.Sys().(*syscall.Stat_t)
		// Test fixtures can use their own uid, but root-owned ancestors remain required
		// to be immutable to other users. Production always passes owner=0.
		if stat.Uid != owner && stat.Uid != 0 || st.Mode().Perm()&0022 != 0 {
			f.Close()
			return nil, fmt.Errorf("unsafe directory: %s", path)
		}
	}
	return f, nil
}
func openCheckedFile(path string, owner uint32, executable bool) (*os.File, error) {
	if filepath.Clean(path) != path {
		return nil, fmt.Errorf("unsafe file: %s", path)
	}
	dir, err := openCheckedDir(filepath.Dir(path), owner)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), filepath.Base(path), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	st, err := f.Stat()
	if err == nil {
		err = checkFileMetadata(st, owner, executable)
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}
func checkFileMetadata(st os.FileInfo, owner uint32, executable bool) error {
	stat, ok := st.Sys().(*syscall.Stat_t)
	if !ok || !st.Mode().IsRegular() || stat.Uid != owner || stat.Nlink != 1 || st.Mode()&0022 != 0 || st.Size() > BinaryLimit || st.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || executable && st.Mode().Perm() != 0755 {
		return ErrRunsc
	}
	return nil
}
func fileIdentity(st os.FileInfo) identity {
	stat := st.Sys().(*syscall.Stat_t)
	return identity{dev: uint64(stat.Dev), ino: stat.Ino, size: st.Size(), mtime: st.ModTime().UnixNano(), ctime: stat.Ctim.Sec*1e9 + stat.Ctim.Nsec}
}

func checkRunscDir(path string) error {
	f, err := openCheckedDir(path, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Mode().Perm() != 0755 {
		return fmt.Errorf("%w: %s", ErrRunsc, path)
	}
	return nil
}
