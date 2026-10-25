//go:build linux

package instanceexec

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// realRootLaunchOwned is rootLaunchOwned in production. Inside the
// namespace path is /opt/carlos/launch.json, a read-only bind of the file
// root wrote, in the unit's read-only /opt/carlos tmpfs. The file must be
// a regular file (Lstat: a symlink is not the file) and its directory a
// directory, both owned by uid 0 and neither world-writable, so nothing
// but root could have put it there or swapped it.
func realRootLaunchOwned(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if err := rootOwnedNotWorldWritable(fi, false); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	dir := filepath.Dir(path)
	di, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if err := rootOwnedNotWorldWritable(di, true); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	return nil
}

// rootOwnedNotWorldWritable is the rule realRootLaunchOwned applies to the
// file (dir false: a regular file) and to its parent (dir true: a
// directory): uid 0 and no o+w.
func rootOwnedNotWorldWritable(fi os.FileInfo, dir bool) error {
	m := fi.Mode()
	switch {
	case dir && !m.IsDir():
		return errors.New("is not a directory")
	case !dir && !m.IsRegular():
		return errors.New("is not a regular file")
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("has no owner to check")
	}
	if st.Uid != 0 {
		return fmt.Errorf("is owned by uid %d, not root", st.Uid)
	}
	if m.Perm()&0o002 != 0 {
		return fmt.Errorf("is world-writable (%v)", m.Perm())
	}
	return nil
}
