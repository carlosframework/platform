package host

import (
	"context"

	"github.com/carlosframework/platform/internal/release"
)

// migrateClaimJournals opens only what the import needs: the verified actor,
// root's journal and the retirement directory for the legacy stop proofs.
func migrateClaimJournals(ctx context.Context, store release.Store, r ClaimRuntimeResources, provider ClaimOwnerProvider) (resultErr error) {
	return migrateClaimJournalsWith(ctx, store, r, provider, false)
}
