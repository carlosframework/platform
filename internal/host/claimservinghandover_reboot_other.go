//go:build !linux

package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostguard"
)

func (h ClaimRootHTTP) verifyServingHandoverDirectory(context.Context, hostguard.FenceTarget, hostbox.StopInventoryEntry, hostbox.Artifact) error {
	return hostbox.ErrUnsupported
}
