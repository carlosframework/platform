//go:build !linux

package safefile

// Reap has no work on platforms whose writer uses ordinary temporary files.
func Reap(dir string) error { return nil }
