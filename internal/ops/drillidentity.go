package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/dbreads"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The drill's identity bracket (member backups slice 2a, final fix wave).
//
// dbreads.CaptureIdentity is the db door's rule: it refuses every class the
// platform does not offer member reads for (a record that does not sleep,
// a pooled or fleet-placed record, a non-instance kind). The drill must not
// share those refusals: it tests every database the activator replicates,
// which is every family HibernatingHosts selects (hibernating instances,
// resident rootfs instances, hibernating sidecars, on any pool or fleet).
// Refusing any of them would leave it undrilled and alerting forever. So
// the drill identifies a host by its own family's record, here, and keeps
// only the rules that make a verdict mean "this instance's copy": the
// record exists, names this host, places it in this box's region, and is
// not mid-move.

// codeNoRecord is captureDrillIdentity's code for a host with no record of
// its family in this box's region: there is no instance here to bind a
// test to. The drill records it unverified, no_record, which holds the
// streak and leaves coverage.
const codeNoRecord = "no-record"

// drillRecord is what the bracket reads from a host's record, whatever its
// family.
type drillRecord struct {
	account, app, host, region string
	created                    time.Time
	moving                     bool
}

// captureDrillIdentity is the opening half of the drill's bracket: the
// host's record read fresh (an instance's at instances/<host>.json, a
// sidecar's at sidecars/<name>.json) and its identity, or a code:
// codeNoRecord when there is no record of the family, it names another
// host, or it places the host outside region (on a fleet box, region is
// its placement); dbreads.CodeMoving, with the identity, when the instance
// is mid-move. detail says why for a code. err is a record that could not
// be read or whose identity cannot be computed.
func captureDrillIdentity(ctx context.Context, s release.Store, region string, rt HibernatingRoute) (id dbreads.Identity, code, detail string, err error) {
	rec, detail, err := readDrillRecord(ctx, s, rt)
	if err != nil || detail != "" {
		if detail != "" {
			return dbreads.Identity{}, codeNoRecord, detail, nil
		}
		return dbreads.Identity{}, "", "", err
	}
	if rec.region != region {
		return dbreads.Identity{}, codeNoRecord,
			fmt.Sprintf("its record places it in %q, not this box's %q", rec.region, region), nil
	}
	inc, err := provision.Incarnation(rec.account, rec.app, rec.host, rec.created)
	if err != nil {
		return dbreads.Identity{}, "", "", fmt.Errorf("the record's identity: %w", err)
	}
	id = dbreads.Identity{Account: rec.account, App: rec.app, Host: rec.host, Region: region, Incarnation: inc}
	if rec.moving {
		return id, dbreads.CodeMoving, "", nil
	}
	return id, "", "", nil
}

// confirmDrillIdentity is the closing half: captureDrillIdentity again for
// want's host, and dbreads.CodeRecordChanged unless it finds want. A record
// that has gone (or left this region) since the bracket opened is
// CodeRecordChanged, never codeNoRecord, and a change outranks a move.
func confirmDrillIdentity(ctx context.Context, s release.Store, rt HibernatingRoute, want dbreads.Identity) (code string, err error) {
	got, code, _, err := captureDrillIdentity(ctx, s, want.Region, rt)
	switch {
	case err != nil:
		return "", err
	case code == codeNoRecord, got != want:
		return dbreads.CodeRecordChanged, nil
	}
	return code, nil
}

// readDrillRecord reads rt's record from its family. A host with none, or
// whose record names another host, is a detail saying so and no error.
func readDrillRecord(ctx context.Context, s release.Store, rt HibernatingRoute) (drillRecord, string, error) {
	if !rt.Sidecar {
		rec, err := provision.GetRecord(ctx, s, rt.Account, rt.App, rt.Host)
		if errors.Is(err, os.ErrNotExist) {
			return drillRecord{}, "this box has the host, but there is no instance record for it", nil
		}
		if err != nil {
			return drillRecord{}, "", err
		}
		return drillRecord{account: rec.Account, app: rec.App, host: rec.Host, region: rec.Region,
			created: rec.CreatedAt, moving: rec.Move != nil}, "", nil
	}
	name, ok := sidecarName(rt.Host)
	if !ok {
		return drillRecord{}, "this box has a sidecar route whose host names no sidecar", nil
	}
	rec, err := provision.GetSidecarRecord(ctx, s, rt.Account, rt.App, name)
	if errors.Is(err, os.ErrNotExist) {
		return drillRecord{}, "this box has the sidecar, but there is no sidecar record for it", nil
	}
	if err != nil {
		return drillRecord{}, "", err
	}
	if rec.Host != rt.Host {
		return drillRecord{}, fmt.Sprintf("the sidecar record %q names host %q, not this one", name, rec.Host), nil
	}
	return drillRecord{account: rec.Account, app: rec.App, host: rec.Host, region: rec.Region, created: rec.CreatedAt}, "", nil
}

// sidecarName is the sidecar name a sidecar host carries, its first label
// (provision.SidecarHost: <name>.<app>.<sqid><SidecarSuffix>).
func sidecarName(host string) (string, bool) {
	rest, ok := strings.CutSuffix(host, provision.SidecarSuffix)
	if !ok {
		return "", false
	}
	name, _, ok := strings.Cut(rest, ".")
	if !ok || !provision.ValidSidecarName(name) {
		return "", false
	}
	return name, true
}
