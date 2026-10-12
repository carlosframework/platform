//go:build windows

package main

import "syscall"

// detachAttr is nil on Windows, which has no sessions to leave; moveprobe
// only runs on the platform's Linux boxes, and builds here so the tree does.
func detachAttr() *syscall.SysProcAttr { return nil }
