//go:build unix

package host

import (
	"testing"

	"github.com/carlosframework/platform/internal/hostbox"
)

// K25, N11: a relocation target whose stage is blocked leaves moves'
// held-stage request, keyed by its host, and root's pass leaves an ack
// beside it. Another host's empty installation still initialises on the
// box: the relay's two directories are census-opaque, and moves'
// held-stage lock directory a shared tree (fix round 1, I1).
func TestCensusInitializesWithAHeldStageRequest(t *testing.T) {
	t.Parallel()
	censusWithSharedFiles(t, "moves/held-stage", map[string]string{
		"moves/held-stage/other.example.json": `{"account":"acct","app":"app","host":"other.example","version":"v1","op":"op-1","box":"box"}`,
	})
	censusWithSharedFiles(t, "moves/held-staged", map[string]string{
		"moves/held-staged/other.example.json": `{"version":"v1","op":"op-1","at":"2026-10-07T00:00:00Z"}`,
	})
	// The held-stage lock either side took for the publication.
	censusWithSharedFiles(t, hostbox.CensusTree(".moves"), map[string]string{
		".moves/held-other.example.lock": "",
	})
}
