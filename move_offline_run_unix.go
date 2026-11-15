//go:build linux || darwin

package main

import (
	"os/signal"
	"syscall"
)

// ignoreDetach keeps `carlos move offline run` going when its terminal
// goes away (an SSH session dropped): the move is under way, and stopping
// the watcher would strand it. SIGHUP is the terminal's hangup; SIGPIPE is
// what Go's runtime raises on a write to a standard output whose reader
// has gone (an SSH session with no terminal), which kills the process
// unless it is ignored. Ignored, such a write fails with EPIPE, and run
// ignores its output's errors (runOutput).
func ignoreDetach() { signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE) }
