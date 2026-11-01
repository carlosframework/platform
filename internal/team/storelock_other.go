//go:build !unix && !windows

package team

import (
	"fmt"
	"os"
	"runtime"
)

// tryStoreLock refuses to run: no supported file locking on this platform.
func tryStoreLock(f *os.File) (bool, error) {
	return false, fmt.Errorf("team store locking is not supported on %s/%s", runtime.GOOS, runtime.GOARCH)
}

func unlockStoreFile(f *os.File) {}
