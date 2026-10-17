package hostguard

import (
	"context"

	"github.com/carlosframework/platform/internal/hostclaim"
)

func (g Guard) CommitRootInventory(ctx context.Context, in RootInstallation, intent []byte, check func(*hostclaim.Claim) error, validate func(RootInstallation) error, commit func(RootInstallation) error) error {
	return g.CommitRootInventoryArtifacts(ctx, in, intent, check, validate, commit, nil)
}
