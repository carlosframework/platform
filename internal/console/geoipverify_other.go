//go:build !linux

package console

// limitVerifierMemory is Linux-only; the console runs on Linux boxes.
func limitVerifierMemory(uint64) error { return nil }
