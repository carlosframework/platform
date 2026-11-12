//go:build linux

package boxself

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/safefile"
	"golang.org/x/sys/unix"
)

// readFile opens path through safefile, which walks every directory from
// / with O_NOFOLLOW and opens the last component only after an
// O_PATH|O_NOFOLLOW handle shows a regular file with one link (so a
// symlink, a FIFO, a socket, a device or a directory is never opened for
// reading), then reads at most max bytes.
func readFile(path string, max int) ([]byte, error) {
	f, err := safefile.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %s: %v", ErrUnsafe, path, err)
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(body) > max {
		return nil, fmt.Errorf("%w: %s is over %d bytes", ErrUnsafe, path, max)
	}
	return body, nil
}

// writeFile creates the directory without following a symlink, opens it
// the same way, refuses a target that exists and is not a regular file
// (fstatat with AT_SYMLINK_NOFOLLOW: a symlink there is refused, not
// followed), and hands the bytes to safefile.WriteAt: a fresh 0700
// staging directory under a random name in that directory, the file
// created in it with O_CREAT|O_EXCL|O_NOFOLLOW, written, chmod 0644,
// fsynced, renamed onto the target relative to the open directory, and
// the directory fsynced. A rename replaces a name and never follows it,
// so a symlink planted after the check is replaced, not written through.
func writeFile(path string, body []byte) error {
	dir, name := filepath.Dir(path), filepath.Base(path)
	if err := safefile.MkdirAll(dir, 0o755); err != nil {
		return unsafeOr(path, err)
	}
	// Best effort: a failed reap leaves the stale stage for the next write
	// and for the claim census, which accepts it; it never blocks this write.
	_ = reapStaging(dir)
	d, err := safefile.OpenDir(dir)
	if err != nil {
		return unsafeOr(path, err)
	}
	defer d.Close()
	var st unix.Stat_t
	switch err := unix.Fstatat(int(d.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case err == unix.ENOENT:
	case err != nil:
		return &os.PathError{Op: "stat", Path: path, Err: err}
	case st.Mode&unix.S_IFMT != unix.S_IFREG:
		return fmt.Errorf("%w: %s is not a regular file, so it is not replaced", ErrUnsafe, path)
	}
	return safefile.WriteAt(int(d.Fd()), name, body, 0o644)
}

// removeFile unlinks path's last component relative to its directory,
// opened without following a symlink. A symlink there is removed, never
// followed; a directory there is refused.
func removeFile(path string) error {
	return safefile.Remove(path)
}

// reapStaging removes this euid's abandoned staging directories directly in
// dir: safefile.ReapStages, the exact .carlos-write-<32 hex> name, mode 0700,
// at most the one regular data file, nothing followed or descended into,
// and older than staleStage so another process's write in progress is left
// alone.
func reapStaging(dir string) error {
	return safefile.ReapStages(dir, staleStage)
}

// unsafeOr marks a symlinked or non-directory component as ErrUnsafe and
// passes any other error through.
func unsafeOr(path string, err error) error {
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		return fmt.Errorf("%w: %s: %v", ErrUnsafe, path, err)
	}
	return err
}
