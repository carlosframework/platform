// Invariant C of named-unit delivery (#114 spec §12, Paul's ruling of
// 2026-10-28): ONE reader does every root read of the base file, the
// named-units declaration and an existing drop-in, and one check vets a
// drop-in directory before any write into it. Both are
// rootstate.OpenTrustedFileFrom / OpenTrustedDirFrom, the release path's
// own descriptor walk (internal/rootstate/state_linux.go, descend): every
// component from the anchor down is opened by directory descriptor with
// O_NOFOLLOW and must be a directory owned by the anchor's owner and
// writable by neither group nor others; the file is a regular file with one
// link, the same owner, the same mode rule, read from its descriptor. The
// anchor is "/" in production (UnitOps.trustedRoot empty), so the chain is
// exactly OpenTrustedFile's; a test anchors at a directory it owns.
// Anything else is refused with the reason, and the caller blocks the unit.
package appconfig

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/carlosframework/platform/internal/rootstate"
)

// rootReadLimit caps what one read returns; every file this reader is for
// is small, and a cap keeps a bad file from being a memory cost.
const rootReadLimit = 1 << 20

// errNoFile is rootRead's answer for a path with nothing at it, the one
// refusal a caller may treat as "absent" rather than "blocked".
var errNoFile = errors.New("no such file")

func (ops *UnitOps) anchor() string {
	if ops.trustedRoot == "" {
		return "/"
	}
	return ops.trustedRoot
}

// trustedErr turns the opener's answer into the reason a log line gives.
func trustedErr(path string, err error) error {
	switch {
	case errors.Is(err, syscall.ELOOP):
		return fmt.Errorf("%s: a symlink on the path; refusing to read through it", path)
	case errors.Is(err, os.ErrPermission):
		return fmt.Errorf("%s: not root-owned, or writable by its group or others, or a directory on the path is", path)
	}
	return fmt.Errorf("%s: %w", path, err)
}

// rootRead reads path through the trusted opener.
func rootRead(ops *UnitOps, path string) ([]byte, error) {
	f, err := rootstate.OpenTrustedFileFrom(ops.anchor(), path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errNoFile
		}
		return nil, trustedErr(path, err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, rootReadLimit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(raw) > rootReadLimit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, rootReadLimit)
	}
	if raw == nil {
		raw = []byte{} // an empty file is a file, never "absent"
	}
	return raw, nil
}

// trustedDir vets a directory the pass is about to write into, through the
// same chain: every component from the anchor down, the directory included,
// root-owned and not group- or other-writable, no symlink anywhere.
func trustedDir(ops *UnitOps, dir string) error {
	d, err := rootstate.OpenTrustedDirFrom(ops.anchor(), dir)
	if err != nil {
		return trustedErr(dir, err)
	}
	return d.Close()
}
