//go:build !linux && !darwin

package main

// ignoreDetach does nothing here: there is no SIGHUP or SIGPIPE to ignore
// (unverified whether a closed console window stops the process on
// Windows).
func ignoreDetach() {}
