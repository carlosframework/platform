package main

import "golang.org/x/sys/unix"

// The termios requests on linux.
const (
	ioctlGetTermios = unix.TCGETS
	ioctlSetTermios = unix.TCSETS
)
