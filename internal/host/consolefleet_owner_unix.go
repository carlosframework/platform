//go:build unix

package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// dirOwner is path's owner when it is a real directory (not a symlink) that
// only its owner can write; exists false when absent.
func dirOwner(path string) (uid int, exists bool, err error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o022 != 0 {
		return 0, true, fmt.Errorf("%s is not a directory only its owner can write (%v)", path, fi.Mode())
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, true, fmt.Errorf("%s has no owner to check", path)
	}
	return int(st.Uid), true, nil
}
