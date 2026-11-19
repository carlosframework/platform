//go:build !linux

package main

// notDumpable has nothing to do where there is no /proc and no
// conversion runs (the engine image is Linux).
func notDumpable() error { return nil }
