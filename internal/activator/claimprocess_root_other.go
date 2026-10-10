//go:build !linux

package activator

import "os"

// watchRootProcess has no pidfd off Linux, where no root launch exists.
func watchRootProcess(_ *os.Process, done chan struct{}) { close(done) }
