package dbreads

import (
	"context"
	"errors"
	"os"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Identity is the instance a read (or a restore drill) is bound to: its
// name, the region it was found in, and the incarnation its record's
// CreatedAt gives it. Two identities are the same instance only when every
// field agrees; a host recreated under the same name has a new incarnation.
type Identity struct {
	Account, App, Host, Region, Incarnation string
}

// CaptureIdentity is the opening half of the identity bracket (spec §8.2):
// the record read fresh, and its identity, or a code. CodeRecordChanged
// when the record is missing or retired, names another instance than the
// one asked for, has a bad shape, is in another region, is pooled or placed
// on a fleet, or is a class the platform keeps no database copy for
// (ClassRefusal). CodeMoving when it is mid-move. The identity is zero
// whenever the code is CodeRecordChanged; the record is zero when there was
// none to read.
func CaptureIdentity(ctx context.Context, s release.Store, region, account, app, host string) (Identity, provision.Record, string, error) {
	rec, err := provision.GetRecord(ctx, s, account, app, host)
	if errors.Is(err, os.ErrNotExist) {
		return Identity{}, provision.Record{}, CodeRecordChanged, nil
	}
	if err != nil {
		return Identity{}, provision.Record{}, "", err
	}
	inc, ierr := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	_, fleet := registry.FleetPlacement(rec.Region)
	switch {
	case ierr != nil, rec.Account != account, rec.App != app, rec.Host != host,
		!provision.ValidHostShape(rec.Host), ClassRefusal(*rec) != "",
		rec.Pool != "", fleet, rec.Region != region:
		return Identity{}, *rec, CodeRecordChanged, nil
	}
	id := Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Region: region, Incarnation: inc}
	if rec.Move != nil {
		return id, *rec, CodeMoving, nil
	}
	return id, *rec, "", nil
}

// ConfirmIdentity is the closing half: CaptureIdentity again for want's
// instance, and CodeRecordChanged unless the identity it finds is want. A
// changed record outranks a move, so an instance recreated while moving is
// CodeRecordChanged, not CodeMoving.
func ConfirmIdentity(ctx context.Context, s release.Store, want Identity) (provision.Record, string, error) {
	got, rec, code, err := CaptureIdentity(ctx, s, want.Region, want.Account, want.App, want.Host)
	if err != nil || code == CodeRecordChanged {
		return rec, code, err
	}
	if got != want {
		return rec, CodeRecordChanged, nil
	}
	return rec, code, nil
}
