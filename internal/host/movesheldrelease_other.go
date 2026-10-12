//go:build !linux

package host

// heldRenderJournalMax is the Linux reader's bound; off Linux nothing is
// read.
const heldRenderJournalMax = 1 << 20

// readHeldRenderHash refuses off Linux: root's held release runs on a Linux
// box only, and without safefile's anchored open there is no safe read of
// an agent-written journal. Fail closed, like openMovesDir.
func readHeldRenderHash(dataDir, host, op string) (string, error) {
	return "", errHeldReleaseUnavailable
}
