//go:build !linux

package host

import (
	"context"
	"os"
)

func captureProductionClaimUnitSocket(context.Context, claimUnitShape, claimUnitPredecessor) (claimUnitSocketIdentity, error) {
	return claimUnitSocketIdentity{}, os.ErrPermission
}
func parkProductionClaimUnitSocket(claimUnitBinding, claimUnitSocketIdentity) error {
	return os.ErrPermission
}
