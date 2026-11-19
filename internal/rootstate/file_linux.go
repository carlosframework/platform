package rootstate

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/safefile"
	"golang.org/x/sys/unix"
)

func OpenTrustedFile(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, os.ErrPermission
	}
	s, err := Open(filepath.Dir(path), false, true)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	d := s.(*directory)
	f, err := safefile.OpenFileAt(int(d.file.Fd()), filepath.Base(path), os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	if err := trusted(int(f.Fd()), 0, unix.S_IFREG); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// OpenTrustedDir is OpenTrustedFile's directory walk on its own: Open's
// public walk from / with every component root-owned, writable by neither
// group nor others, and r-x for both. The returned descriptor is path's,
// for OpenTrustedFileIn. A caller that must tell an untrusted chain
// (os.ErrPermission) from an untrusted file walks first with this.
func OpenTrustedDir(path string) (*os.File, error) {
	s, err := Open(path, false, true)
	if err != nil {
		return nil, err
	}
	return s.(*directory).file, nil
}

// OpenTrustedFileIn opens name in dir, a descriptor OpenTrustedDir or
// OpenTrustedDirFrom returned, with OpenTrustedFile's checks on the file:
// no symlink, a regular file with one link owned by dir's owner (root for
// OpenTrustedDir) and writable by neither group nor others.
func OpenTrustedFileIn(dir *os.File, name string) (*os.File, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &st); err != nil {
		return nil, err
	}
	f, err := safefile.OpenFileAt(int(dir.Fd()), name, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	if err := trusted(int(f.Fd()), st.Uid, unix.S_IFREG); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// OpenTrustedDirFrom is Open's walk from anchor to dir, trusting the
// ANCHOR's owner: every component below the anchor is opened by directory
// descriptor with O_NOFOLLOW, and each, the anchor included, must be a
// directory owned by that owner and writable by neither group nor others
// (trusted). Production anchors at "/" (owner root), which is exactly
// OpenTrustedFile's chain; a test anchors at a directory it owns. The
// returned descriptor is dir's.
func OpenTrustedDirFrom(anchor, dir string) (*os.File, error) {
	if !filepath.IsAbs(anchor) || filepath.Clean(anchor) != anchor || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, os.ErrPermission
	}
	rel, err := filepath.Rel(anchor, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return nil, os.ErrPermission
	}
	root, err := os.OpenFile(anchor, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(root.Fd()), &st); err != nil {
		return nil, err
	}
	var parts []string
	if rel != "." {
		parts = strings.Split(rel, "/")
	}
	s, err := descend(root, parts, false, true, st.Uid)
	if err != nil {
		return nil, err
	}
	return s.(*directory).file, nil
}

// OpenTrustedFileFrom is OpenTrustedFile anchored at anchor: the file's
// directory through OpenTrustedDirFrom, then the file itself opened by
// descriptor, a regular file with one link owned by the anchor's owner
// and writable by neither group nor others.
func OpenTrustedFileFrom(anchor, path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, os.ErrPermission
	}
	d, err := OpenTrustedDirFrom(anchor, filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer d.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(d.Fd()), &st); err != nil {
		return nil, err
	}
	f, err := safefile.OpenFileAt(int(d.Fd()), filepath.Base(path), os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	if err := trusted(int(f.Fd()), st.Uid, unix.S_IFREG); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func Identity(f *os.File) (FileIdentity, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return FileIdentity{}, err
	}
	return FileIdentity{Device: uint64(st.Dev), Inode: st.Ino}, nil
}

func CheckPublicConfig(f *os.File) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	if st.Uid != 0 || st.Gid != 0 || st.Mode&07777 != 0644 || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		return os.ErrPermission
	}
	return nil
}
