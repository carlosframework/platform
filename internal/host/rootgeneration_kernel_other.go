//go:build !linux

package host

import (
	"context"
	"os"

	"github.com/carlosframework/platform/internal/release"
)

func productionGenerationAbsence(context.Context, release.GenerationReservation) (string, error) {
	return "", os.ErrPermission
}
