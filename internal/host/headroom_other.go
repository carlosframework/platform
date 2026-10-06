//go:build !linux

package host

// readHeadroom has no readings off Linux: only the awake count.
func readHeadroom(dataDir string, awake int) *edgeHeadroom { return &edgeHeadroom{Awake: awake} }
