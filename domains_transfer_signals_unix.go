//go:build unix

package main

import (
	"os"
	"syscall"
)

// transferCodeSignals are the signals during the transfer code's no-echo
// read after which the terminal is restored (readTransferCodeTerminal): on
// Unix, a quit (Ctrl-\) and a hangup as well as an interrupt and a
// termination.
var transferCodeSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP}
