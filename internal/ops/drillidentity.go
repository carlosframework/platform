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

// codeImportAborted is its code for an import that was aborted, or refused
// after its swap, on a row that was behind the import's gate when the run
// began: the rollback deletes the copy file by file, so what is left of it
// says nothing about a backup. The gate is what keeps the skip from hiding
// an instance that serves: only a commit opens it to visitors, a committed
// import can be neither aborted nor refused, and a rollback puts the
// original address route back in the row's place.
const codeImportAborted = "import-aborted"

// drillRecord is what the bracket reads from a host's record, whatever its
// family.
type drillRecord struct {
	account, app, host, region string
	created                    time.Time
	moving                     bool
	lastMove                   string // moveStamp of the record's LastMove
	// stamp is the record object's stamp from the same read (ETag, and
	// on the versioned deployment bucket its version id and time).
	stamp    release.ObjectStamp
	fixed    bool
	instance *provision.Record
}

// drillIdentity is what the bracket captures at its open and confirms at
// its close: the instance's identity, which the verdict publishes, and two
// things only the bracket sees. lastMove stamps the record's latest
// closed move: Move is set only from a move's prepare to its close, so a
// whole move that began and closed between the two reads (R1b) shows as a
// new outcome in LastMove. record is the record object's stamp, which
// changes on every write of it: a legacy move (MovesEnabled false) closes
// through MoveComplete and writes no LastMove, and a round trip there and
// back leaves the record's bytes, and so its ETag, as they were, but not
// its version (Astra's review of R1b).
type drillIdentity struct {
	dbreads.Identity
	lastMove string
	record   release.ObjectStamp
	fixed    bool
	instance *provision.Record
}

// moveStamp is the record's latest closed move, every field of it ("" when
// it has none): a different move, outcome or close time is a different
// stamp.
func moveStamp(m *provision.MoveOutcome) string {
	if m == nil {
		return ""
	}
	return fmt.Sprintf("%q %q %s %g", m.ID, m.Outcome, m.At.UTC().Format(time.RFC3339Nano), m.OfflineS)
}

// captureDrillIdentity is the opening half of the drill's bracket: the
// host's record read fresh (an instance's at instances/<host>.json, a
// sidecar's at sidecars/<name>.json) and its identity, or a code:
// codeNoRecord when there is no record of the family, it names another
// host, or it places the host outside region (on a fleet box, region is
// its placement); dbreads.CodeMoving, with the identity, when the instance
// is mid-move; codeImportAborted, with the identity, when its import was
// aborted or refused and its row is still behind the import's gate. detail
// says why for a code. err is a record that could not be read or whose
// identity cannot be computed.
func captureDrillIdentity(ctx context.Context, s release.Store, region string, rt HibernatingRoute) (id drillIdentity, code, detail string, err error) {
	rec, detail, err := readDrillRecord(ctx, s, rt)
	if err != nil || detail != "" {
		if detail != "" {
			return drillIdentity{}, codeNoRecord, detail, nil
		}
		return drillIdentity{}, "", "", err
	}
	if rec.region != region {
		return drillIdentity{}, codeNoRecord,
			fmt.Sprintf("its record places it in %q, not this box's %q", rec.region, region), nil
	}
	inc, err := provision.Incarnation(rec.account, rec.app, rec.host, rec.created)
	if err != nil {
		return drillIdentity{}, "", "", fmt.Errorf("the record's identity: %w", err)
	}
	id = drillIdentity{Identity: dbreads.Identity{Account: rec.account, App: rec.app, Host: rec.host, Region: region, Incarnation: inc},
		lastMove: rec.lastMove, record: rec.stamp, fixed: rec.fixed, instance: rec.instance}
	if rec.moving {
		return id, dbreads.CodeMoving, "", nil
	}
	if rt.Gated && rec.instance != nil && (rec.instance.Seed.Abandoned() || rec.instance.Seed.Refused()) {
		return id, codeImportAborted, "", nil
	}
	return id, "", "", nil
}

// confirmDrillIdentity is the closing half: captureDrillIdentity again for
// want's host, and dbreads.CodeRecordChanged unless it finds want's
// identity. A record that has gone (or left this region) since the
// bracket opened is CodeRecordChanged, never codeNoRecord, and a change
// outranks a move. The same identity mid-move, or with another latest
// closed move, is dbreads.CodeMoving: a move ran inside the test (R1b).
// Otherwise any write of the record object between the two reads is
// CodeRecordChanged, whatever it left in the bytes: the record a verdict
// is bound to must be the one the test began on.
func confirmDrillIdentity(ctx context.Context, s release.Store, rt HibernatingRoute, want drillIdentity) (code string, err error) {
	got, code, _, err := captureDrillIdentity(ctx, s, want.Region, rt)
	switch {
	case err != nil:
		return "", err
	case code == codeNoRecord, got.Identity != want.Identity:
		return dbreads.CodeRecordChanged, nil
	case code == dbreads.CodeMoving, got.lastMove != want.lastMove:
		return dbreads.CodeMoving, nil
	case got.fixed != want.fixed || !got.record.Same(want.record):
		return dbreads.CodeRecordChanged, nil
	}
	return "", nil
}

// readDrillRecord reads rt's record from its family. A host with none, or
// whose record names another host, is a detail saying so and no error.
func readDrillRecord(ctx context.Context, s release.Store, rt HibernatingRoute) (drillRecord, string, error) {
	if !rt.Sidecar {
		rec, st, err := provision.GetRecordStamped(ctx, s, rt.Account, rt.App, rt.Host)
		if errors.Is(err, os.ErrNotExist) {
			return drillRecord{}, "this box has the host, but there is no instance record for it", nil
		}
		if err != nil {
			return drillRecord{}, "", err
		}
		return drillRecord{instance: rec, account: rec.Account, app: rec.App, host: rec.Host, region: rec.Region,
			fixed: rec.Host == rt.Host && rec.Account == rt.Account && rec.App == rt.App && rec.DerivesPaths() && rec.HibernateOrDefault() &&
				!rec.HA && rec.Role == "" && rec.Pool == "" && rec.FleetBox == "" && !rec.FleetBoxMoved && rec.DemoClaim == nil &&
				rec.IncarnationMigrating == "" && rec.Incarnation == rt.image.incarnation && rec.MoveSeq == rt.image.move,
			created: rec.CreatedAt, moving: rec.Move != nil, lastMove: moveStamp(rec.LastMove), stamp: st}, "", nil
	}
	name, ok := sidecarName(rt.Host)
	if !ok {
		return drillRecord{}, "this box has a sidecar route whose host names no sidecar", nil
	}
	rec, st, err := provision.GetSidecarRecordStamped(ctx, s, rt.Account, rt.App, name)
	if errors.Is(err, os.ErrNotExist) {
		return drillRecord{}, "this box has the sidecar, but there is no sidecar record for it", nil
	}
	if err != nil {
		return drillRecord{}, "", err
	}
	if rec.Host != rt.Host {
		return drillRecord{}, fmt.Sprintf("the sidecar record %q names host %q, not this one", name, rec.Host), nil
	}
	return drillRecord{account: rec.Account, app: rec.App, host: rec.Host, region: rec.Region, created: rec.CreatedAt, stamp: st}, "", nil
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
