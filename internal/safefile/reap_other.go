//go:build !linux

package safefile

import "time"

// Reap has no work on platforms whose writer uses ordinary temporary files.
func Reap(dir string) error { return nil }

// ReapStages likewise has no work here.
func ReapStages(dir string, olderThan time.Duration) error { return nil }
