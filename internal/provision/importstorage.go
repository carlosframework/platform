package provision

import (
	"context"
	"errors"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// ImportStorageClear checks current objects, including generations, escrow,
// unknown files and both forms of move staging. At swap the one expected
// upload must be the only object under seeds/<host>/. Two keys suffice to
// disprove that. Never log the listed keys.
func ImportStorageClear(ctx context.Context, data release.Store, prefix, host, id string) (bool, error) {
	pages, ok := data.(release.PageLister)
	if !ok || !ValidHostShape(host) || id != "" && !seeds.ValidID(id) {
		return false, errors.New("cannot establish import storage ownership")
	}
	for _, p := range []string{FleetSeedReplicaPrefix(prefix, host), FleetSeedStagingPrefix(host), "moves/@offline/" + host + "/"} {
		keys, err := pages.ListPage(ctx, p, "", 1)
		if err != nil || len(keys) > 0 {
			return false, err
		}
	}
	keys, err := pages.ListPage(ctx, seeds.HostPrefix(host), "", 2)
	if err != nil {
		return false, err
	}
	if id == "" {
		return len(keys) == 0, nil
	}
	return len(keys) == 1 && keys[0] == seeds.SnapshotKey(host, id), nil
}
