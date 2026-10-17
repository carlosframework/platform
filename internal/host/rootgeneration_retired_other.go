//go:build !linux

package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/release"
)

func productionRetiredGenerationAbsence(ctx context.Context, r release.GenerationReservation, _ hostguard.FenceView) (string, error) {
	return productionGenerationAbsence(ctx, r)
}

func productionRetiredGenerationKernelCensus(ctx context.Context) (string, string, error) {
	return productionGenerationKernelCensus(ctx)
}
