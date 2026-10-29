package provision

import (
	"context"
	"errors"
	"fmt"

	"github.com/carlosframework/platform/internal/release"
)

// RecordHostDeclared reports whether any instance record in the deployment
// sits at host, under any known account and app (#447, spec §6.2 step 5:
// the placements door's declared-ownership walk). A key at the host is
// ownership whatever its body says, provisioned or not, so no record body is
// read: it lists record keys as readAllRecords does (knownAccounts, then
// listAppSubtree(..., "instances/")) and matches each key's host with
// ParseRecordKey.
//
// Strict: a failed listing, an account manifest that does not read cleanly
// or a partial app listing is an error, never "not declared". Records under
// an account with no live manifest are invisible, as they are to the
// provisioning pass that would mint their routes (ListAllRecordsStrict's
// stated blind spot), so they never become a route.
func RecordHostDeclared(ctx context.Context, s release.Store, host string) (bool, error) {
	known, readFailed, err := knownAccounts(ctx, s)
	if err != nil {
		return false, err
	}
	if readFailed {
		return false, errors.New("provision: an account manifest could not be read cleanly, so the record walk is incomplete")
	}
	keys, partial, err := listAppSubtree(ctx, s, known, "instances/")
	if err != nil {
		return false, fmt.Errorf("provision: list apps: %w", err)
	}
	if partial {
		return false, errors.New("provision: an app's records could not be listed, so the record walk is incomplete")
	}
	for _, key := range keys {
		if _, _, h, ok := ParseRecordKey(key, known); ok && h == host {
			return true, nil
		}
	}
	return false, nil
}
