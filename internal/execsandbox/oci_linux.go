//go:build linux

package execsandbox

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"syscall"

	"golang.org/x/sys/unix"
)

// The owner seam is private and used only by unprivileged filesystem tests.
// Every exported entry point fixes uid and gid to root.
type bundleStore struct {
	owner, group uint32
	openDir      func(string) (*os.File, error)
}

func (s bundleStore) openDirectory(path string) (*os.File, error) {
	if s.openDir != nil {
		return s.openDir(path)
	}
	return openCheckedDir(path, s.owner)
}

func writeBundleFile(dir string, raw []byte) error {
	s := bundleStore{}
	parent, err := s.directory(filepath.Dir(dir), 0700, true)
	if err != nil {
		return err
	}
	parent.Close()
	return s.writeBundle(dir, raw, nil)
}
func readBundleFile(dir string) ([]byte, error) { return (bundleStore{}).readBundle(dir) }
func ensureStateDirectory(id string) error      { return (bundleStore{}).ensureState(StateRoot, id) }

// ensureState makes root and root/id, each private to the store's owner,
// and refuses either when it exists in any other form.
func (s bundleStore) ensureState(root, id string) error {
	if !ValidID(id) {
		return ErrUnsupported
	}
	for _, dir := range []string{root, filepath.Join(root, id)} {
		f, err := s.directory(dir, 0700, true)
		if err != nil {
			return err
		}
		f.Close()
	}
	return nil
}
func writeRootfsDirectory(dir string, p MountLayout) error {
	return (bundleStore{}).writeRootfs(dir, p)
}
func verifyRootfsDirectory(dir string, p MountLayout) error {
	return (bundleStore{}).verifyRootfs(dir, p)
}

func (s bundleStore) metadata(f *os.File, mode os.FileMode) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || sys.Uid != s.owner || sys.Gid != s.group || st.Mode() != mode || mode.IsRegular() && sys.Nlink != 1 {
		return errors.New("unsafe sandbox file metadata")
	}
	return nil
}
func (s bundleStore) directory(dir string, mode os.FileMode, create bool) (*os.File, error) {
	parent, err := s.openDirectory(filepath.Dir(dir))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	created := false
	if create {
		err = unix.Mkdirat(int(parent.Fd()), filepath.Base(dir), uint32(mode.Perm()))
		if err != nil && !errors.Is(err, unix.EEXIST) {
			return nil, err
		}
		created = err == nil
	}
	fd, err := unix.Openat(int(parent.Fd()), filepath.Base(dir), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), dir)
	if created {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = s.metadata(f, os.ModeDir|mode)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
func (s bundleStore) config(dir *os.File) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), "config.json", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "config.json")
	if err = s.metadata(f, 0600); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
func (s bundleStore) readBundle(dir string) ([]byte, error) {
	d, err := s.directory(dir, 0700, false)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	f, err := s.config(d)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, BundleLimit+1))
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if len(b) == 0 || len(b) > BundleLimit || int64(len(b)) != before.Size() || fileIdentity(before) != fileIdentity(after) {
		return nil, errors.New("sandbox bundle changed during read")
	}
	return b, nil
}
func (s bundleStore) writeBundle(dir string, raw []byte, readback func(string) ([]byte, error)) error {
	if len(raw) == 0 || len(raw) > BundleLimit {
		return errors.New("invalid sandbox bundle size")
	}
	d, err := s.directory(dir, 0700, true)
	if err != nil {
		return err
	}
	defer d.Close()
	existing, err := s.config(d)
	if err == nil {
		existing.Close()
	} else if !errors.Is(err, unix.ENOENT) {
		return err
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	name := fmt.Sprintf(".config-%x", nonce)
	fd, err := unix.Openat(int(d.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	defer unix.Unlinkat(int(d.Fd()), name, 0)
	f := os.NewFile(uintptr(fd), name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = unix.Renameat(int(d.Fd()), name, int(d.Fd()), "config.json"); err != nil {
		return err
	}
	if err = d.Sync(); err != nil {
		return err
	}
	if readback == nil {
		readback = s.readBundle
	}
	got, err := readback(dir)
	if err != nil {
		return err
	}
	return CompareBundle(got, raw)
}

// A layout is accepted only if it is reproducible by the mount constructor.
// This also prevents a caller supplying paths outside the skeleton.
func checkedLayout(p MountLayout) error {
	if len(p.Mounts) < 5 {
		return errors.New("invalid sandbox skeleton")
	}
	files := map[string]bool{}
	for _, e := range p.Skeleton {
		files["/"+e.Path] = e.File
	}
	var binds []BindMount
	for _, m := range p.Mounts[5:] {
		ro := reflect.DeepEqual(m.Options, []string{"bind", "ro"})
		binds = append(binds, BindMount{Destination: m.Destination, Source: m.Source, File: files[m.Destination], ReadOnly: ro})
	}
	want, err := NewMountLayout(binds)
	if err != nil || !reflect.DeepEqual(want, p) {
		return errors.New("sandbox skeleton differs from mount list")
	}
	return nil
}
func (s bundleStore) writeRootfs(dir string, p MountLayout) error {
	if err := checkedLayout(p); err != nil {
		return err
	}
	// Reuse only an already exact skeleton. Never repair a mutated tree.
	if _, err := os.Lstat(dir); err == nil {
		return s.verifyRootfs(dir, p)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	root, err := s.directory(dir, 0755, true)
	if err != nil {
		return err
	}
	root.Close()
	for _, e := range p.Skeleton {
		if e.Path == "." {
			continue
		}
		target := filepath.Join(dir, e.Path)
		if !e.File {
			d, err := s.directory(target, 0755, true)
			if err != nil {
				return err
			}
			d.Close()
			continue
		}
		parent, err := s.openDirectory(filepath.Dir(target))
		if err != nil {
			return err
		}
		fd, err := unix.Openat(int(parent.Fd()), filepath.Base(target), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0444)
		parent.Close()
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(fd), target)
		err = f.Chmod(0444)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return s.verifyRootfs(dir, p)
}
func (s bundleStore) verifyRootfs(dir string, p MountLayout) error {
	if err := checkedLayout(p); err != nil {
		return err
	}
	root, err := s.directory(dir, 0755, false)
	if err != nil {
		return err
	}
	defer root.Close()
	want := map[string]bool{}
	for _, e := range p.Skeleton {
		want[e.Path] = e.File
	}
	var walk func(*os.File, string) error
	walk = func(f *os.File, rel string) error {
		file, ok := want[rel]
		if !ok {
			return errors.New("unexpected sandbox skeleton entry")
		}
		delete(want, rel)
		if file {
			if err := s.metadata(f, 0444); err != nil {
				return err
			}
			st, err := f.Stat()
			if err != nil {
				return err
			}
			if st.Size() != 0 {
				return errors.New("nonempty sandbox skeleton file")
			}
			return nil
		}
		if err := s.metadata(f, os.ModeDir|0755); err != nil {
			return err
		}
		entries, err := f.ReadDir(-1)
		if err != nil {
			return err
		}
		for _, e := range entries {
			child := filepath.Join(rel, e.Name())
			isFile, ok := want[child]
			if !ok {
				return errors.New("unexpected sandbox skeleton entry")
			}
			flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
			if !isFile {
				flags |= unix.O_DIRECTORY
			}
			fd, err := unix.Openat(int(f.Fd()), e.Name(), flags, 0)
			if err != nil {
				return err
			}
			next := os.NewFile(uintptr(fd), child)
			err = walk(next, child)
			next.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(root, "."); err != nil {
		return err
	}
	if len(want) != 0 {
		return errors.New("missing sandbox skeleton entry")
	}
	return nil
}
