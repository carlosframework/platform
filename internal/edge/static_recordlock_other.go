//go:build unix && !linux

package edge

import (
	"errors"
	"os"
)

// recordLock has no open-file-description locks to use here, so a running
// edge never sweeps (static_recordlock_linux.go); the startup sweep still
// runs.
func recordLock(*os.File, bool, bool) error { return errors.ErrUnsupported }
