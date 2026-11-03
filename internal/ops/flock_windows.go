//go:build windows

package ops

import (
	"errors"
	"os"
)

// lockDir refuses on Windows rather than pretending to lock. The ops verbs
// run on a Linux box; the Windows build exists only so the carlos CLI
// compiles for workstation use. Refusing is the safe failure: the caller
// writes nothing when the lock cannot be taken.
func lockDir(d *os.File) error {
	return errors.New("ops verbs lock box-side (linux) only")
}

func unlockDir(d *os.File) {}
