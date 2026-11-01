package main

import "golang.org/x/sys/unix"

// The termios requests on macOS.
const (
	ioctlGetTermios = unix.TIOCGETA
	ioctlSetTermios = unix.TIOCSETA
)
