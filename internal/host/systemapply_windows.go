//go:build windows

package host

import "os"

// The platform self-update is a root oneshot on a Linux box; the Windows
// build exists only so the carlos CLI compiles for workstation use. Both
// primitives refuse rather than pretend: an apply that cannot lock, or that
// cannot open a path without following symlinks, must do nothing at all —
// and Run tells this refusal apart from a lock another apply is holding, so
// an unsupported platform is an error rather than a quiet no-op.

func openBeneath(root string, parts ...string) (*os.File, error) {
	return nil, errSystemUnsupported
}

func flockExclusive(f *os.File) error { return errSystemUnsupported }

func flockExclusiveNonblock(f *os.File) error { return errSystemUnsupported }
