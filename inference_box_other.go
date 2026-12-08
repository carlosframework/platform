//go:build !unix

package main

import "errors"

// execInferenceReplicator: the inference replicator runs only on a Linux
// gateway box; elsewhere there is no exec to replace the process with
// (preflight F5: syscall.Exec does not exist on windows).
func execInferenceReplicator(string, []string, []string) error {
	return errors.New("the inference replicator runs only on a unix gateway box")
}
