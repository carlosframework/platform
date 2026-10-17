//go:build linux

package host

import "golang.org/x/sys/unix"

func generationMajor(dev uint64) uint32 { return unix.Major(dev) }

func generationMinor(dev uint64) uint32 { return unix.Minor(dev) }
