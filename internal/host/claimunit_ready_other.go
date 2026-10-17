//go:build !linux

package host

import (
	"context"
	"github.com/carlosframework/platform/internal/instancectl"
	"os"
)

func claimBoundUnitReady(context.Context, instancectl.ClaimUnitStarted, claimUnitShape) error {
	return os.ErrPermission
}
