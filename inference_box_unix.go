//go:build unix

package main

import "syscall"

// execInferenceReplicator replaces the replicator process with litestream
// (inferencebox.Replicate's Exec), so systemd supervises litestream itself.
func execInferenceReplicator(argv0 string, argv, envv []string) error {
	return syscall.Exec(argv0, argv, envv)
}
