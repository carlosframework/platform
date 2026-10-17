//go:build !linux

package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/release"
)

func migrateRootClaimAuthority(context.Context, release.Store, ClaimRuntimeResources, ClaimOwnerBindings, hostbox.Actor, *hostbox.JournalService, *hostbox.LaunchJournal) error {
	return hostbox.ErrUnsupported
}
