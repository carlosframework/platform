//go:build linux

package execsandbox

import (
	"errors"
	"os"
	"path/filepath"
)

// RemoveRunFiles removes only root's derived bundle, skeleton and runsc
// state directory. Callers must hold the host's start fence and prove both
// run families stopped first.
func RemoveRunFiles(id string) error {
	if !ValidID(id) {
		return ErrUnsupported
	}
	return errors.Join(removeSandboxDirectory(BundleDir(id)), removeSandboxDirectory(RootfsDir(id)), removeSandboxDirectory(StateDir(id)))
}

func removeSandboxDirectory(path string) error {
	return (bundleStore{}).removeDirectory(path)
}

func (s bundleStore) removeDirectory(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	parent, err := s.openDirectory(filepath.Dir(path))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer parent.Close()
	// OpenRoot's descriptor-relative removal cannot follow a planted child
	// symlink out of this directory. The parent was checked root-owned above.
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	before, err := parent.Stat()
	if err != nil {
		return err
	}
	opened, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(before, opened) {
		return errors.New("sandbox cleanup parent changed")
	}
	info, err := root.Lstat(filepath.Base(path))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("unsafe sandbox cleanup directory")
	}
	return root.RemoveAll(filepath.Base(path))
}
