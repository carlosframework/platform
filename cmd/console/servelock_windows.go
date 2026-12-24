//go:build windows

package main

import (
	"errors"
	"os"
)

var errServeLockHeld = errors.New("held")

// takeServeLock has no implementation on Windows, where the console is not
// deployed: the console refuses to serve there, and the offline verbs
// refuse, as they do on any lock error.
func takeServeLock(db string) (*os.File, error) {
	return nil, errors.New("the serve lock is not supported on Windows")
}

// takeDirLock: restore, the one that takes it alone, never gets this far.
func takeDirLock(db string, alone bool) (*os.File, error) { return nil, nil }
