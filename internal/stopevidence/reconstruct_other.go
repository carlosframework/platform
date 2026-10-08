//go:build !linux

package stopevidence

import (
	"context"

	"github.com/carlosframework/platform/internal/moves"
)

// Reconstruct needs cgroup v2 and /proc: on any other platform it observes
// nothing and returns ErrUnsupported, so no move can cut from such a box.
func Reconstruct(context.Context, ReconstructInputs) (moves.StoppedReport, error) {
	return moves.StoppedReport{}, ErrUnsupported
}
