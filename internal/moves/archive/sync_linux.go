//go:build linux

package archive

// defaultSyncWorkers: Extract's fsyncs run 16 at a time on Linux, where
// concurrent fsyncs on ext4 and xfs share journal commits (the fix-round-1
// timings are in the task 7 report).
const defaultSyncWorkers = 16
