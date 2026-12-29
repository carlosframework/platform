package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SetFleetBoxIf stamps label as the fleet box CURRENTLY serving host, in one
// conditional statement (fleet public routes spec §4.5 step 2): the row
// changes only while it is placed on fleet ("fleet/<fleet>" in its Region
// column), is not a sidecar, carries no fleet label, and label is an ACTIVE
// box of that same fleet. It answers whether a row changed.
//
// A labelled row (Route.FleetLabel, managed fleets 1b rule 3) is never
// changed: its box is the record's, written by PutForward, and a binding,
// a box's own claim, cannot override it.
//
// A binding is a claim another machine wrote, so the check and the write
// cannot be two statements: a row validated for one fleet could move to
// another fleet between them, and the old fleet's box would then steer it.
// The fleets and fleet_boxes tables live in this same file, so SQLite judges
// placement, kind and membership in the same write.
//
// No row affected is not an error: an unknown host, a row placed elsewhere,
// a sidecar and a label that is not an active box of the fleet all mean the
// binding does not apply. This is the only door that writes fleet_box
// besides PutForward's copy of a label; no door clears a hand row's (Upsert
// keeps a non-empty value). It is distinct
// from SetPlacement, which writes the placement TARGET, not the box
// currently fulfilling it.
func (r *Registry) SetFleetBoxIf(host, fleet, label string) (bool, error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "SetFleetBoxIf", Host: host, Fleet: fleet, Label: label}, nil)
		return out.Changed, err
	}

	res, err := r.sql.Exec(`
UPDATE routes SET fleet_box = ?
 WHERE host = ?
   AND region = 'fleet/' || ?
   AND kind <> 'sidecar'
   AND fleet_label = '' AND fleet_boxes = '' AND copies = 0 AND replica_revision = 0 AND replica_incarnation = ''
   AND EXISTS (SELECT 1 FROM fleet_boxes
                WHERE fleet = ? AND label = ? AND status = 'active')`,
		label, host, fleet, fleet, label)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// KindForward is the kind of a forward row (fleet public routes spec §4.2):
// the hub's row for an app placed on a fleet, which the hub serves only by
// forwarding over the fleet's tunnel. It runs nothing on the hub, so every
// column that describes a process, an upstream or a lifecycle is zero
// (ForwardForbidden). A selector that names a kind positively skips it.
const KindForward = "forward"

// IsForward reports whether t is a forward row (Kind KindForward). A method,
// as IsSidecar is, so a typo cannot quietly admit or skip one.
func (t Route) IsForward() bool { return t.Kind == KindForward }

// ErrForwardRow is the answer of every routes writer other than the forward
// row's own (PutForward, DeleteForward, SetFleetBoxIf, SetDNSStatus,
// SetCertExpiresAt) when it is handed a forward row or reaches one (spec
// §4.2, the writer rule). One of remoteErrors.
var ErrForwardRow = errors.New("registry: the host is a forward row")

// ErrNotForward is PutForward's answer when the row it is handed is not a
// forward row it may write: another kind, no host, a Region that is neither
// a fleet placement nor a link placement, or a link-placed row carrying a
// fleet label. Nothing is read or written. One of remoteErrors.
var ErrNotForward = errors.New("registry: not a forward row")

// ErrHostHeld is PutForward's answer when a row that is not a forward row
// already holds the host, or a forward row of another placement class does
// (fleet against link, or another link's): that row is another writer's,
// and PutForward writes nothing. One of remoteErrors.
var ErrHostHeld = errors.New("registry: another row holds the host")

// forwardShape classes every persisted field of Route, the embedded
// ClaimOwnership's included, for a forward row (spec §4.2; the plan's Global
// Constraints table verbatim):
//
//   - declared: written only by PutForward, from its argument (Status and
//     Provisioned are fixed, "ready" and true; CreatedAt is kept from the
//     existing row, else now);
//   - binding: FleetBox. On a labelled row (FleetLabel set, managed fleets
//     1b rule 3) PutForward writes it equal to the label and SetFleetBoxIf
//     never changes it. On an unlabelled row it is written only by
//     SetFleetBoxIf; PutForward keeps it while Region is unchanged and
//     clears it when Region changes;
//   - observational: written by the domains health pass, kept by PutForward,
//     read by no dispatch, publication or eligibility decision;
//   - forbidden: zero on every forward row (ForwardForbidden, InertForward).
//
// WakeIncarnation and NoDatabase are not persisted and are not listed. A field added to Route
// fails TestForwardShapeClassesEveryField until it is classed here.
var forwardShape = map[string]string{
	"DemoID": "declared", "DemoHost": "declared", "DemoLifetime": "declared", "DemoExpiresAt": "declared",
	"Host": "declared", "Kind": "declared", "Slug": "declared", "App": "declared",
	"Account": "declared", "Region": "declared", "Channel": "declared",
	"RateLimit": "declared", "Status": "declared", "Provisioned": "declared",
	"CreatedAt": "declared", "FleetLabel": "declared", "Stateless": "declared",

	"FleetBox":   "binding",
	"FleetBoxes": "declared", "Copies": "declared", "ReplicaRevision": "declared", "ReplicaIncarnation": "declared",

	"DNSStatus": "observational", "DNSCheckedAt": "observational", "CertExpiresAt": "observational",

	"Socket": "forbidden", "Addr": "forbidden", "Addrs": "forbidden", "Health": "forbidden",
	"HoldOp": "forbidden", "Incarnation": "forbidden", "ServingSeq": "forbidden",
	"SeedSource": "forbidden", "ImportGate": "forbidden", "AssetsOff": "forbidden",
	"AssetGen": "forbidden", "PagesOff": "forbidden", "LastError": "forbidden", "DBPath": "forbidden",
	"Version": "forbidden", "PrevVersion": "forbidden", "GoodVersion": "forbidden",
	"GoodDigest": "forbidden", "GoodDemand": "forbidden", "ServingVersion": "forbidden",
	"Pool": "forbidden", "Environment": "forbidden", "Tunnel": "forbidden",
	"Caps": "forbidden", "Hibernate": "forbidden", "HA": "forbidden",
	"Runtime": "forbidden", "Gate": "forbidden", "SignIn": "forbidden", "Canary": "forbidden",
	"Replication": "forbidden", "NextDue": "forbidden", "StatusNamed": "forbidden",
	"Backing": "forbidden", "Unit": "forbidden", "Platform": "forbidden",
	"Seed": "forbidden", "Args": "forbidden", "IdleSeconds": "forbidden",
	"MaxRunSeconds": "forbidden", "Steering": "forbidden", "UpdateSettings": "forbidden",
	"EgressAllow": "forbidden", "Size": "forbidden", "PolicyExpiresAt": "forbidden", "ProcessSizes": "forbidden", "ImageKeys": "forbidden",
	"BuildState": "forbidden", "Replicas": "forbidden", "Replica": "forbidden",
	"ClaimIncarnation": "forbidden", "ClaimStamp": "forbidden", "ClaimOwner": "forbidden",
	"ClaimRowID": "forbidden", "Assigned": "forbidden", "Moved": "forbidden",
}

// ForwardColumn is one forbidden field of a forward row: the Route field, its
// routes column and that column's SQL type ("TEXT" or "INTEGER").
type ForwardColumn struct{ Field, Column, Type string }

// ForwardForbidden is the forbidden class of forwardShape with each field's
// column and type, written out rather than derived: Route carries no
// field-to-column tag, and the base columns (socket, version, db_path...) are
// in no list a derivation could read. TestForwardForbiddenMatchesTheTable
// checks every entry against PRAGMA table_info(routes) and checks that the
// entries and the kept columns cover the whole table. PutForward writes zero
// to exactly these columns; tests elsewhere corrupt a forward row through
// them ('x' for TEXT, 1 for INTEGER).
var ForwardForbidden = []ForwardColumn{
	{"Socket", "socket", "TEXT"},
	{"Addr", "addr", "TEXT"},
	{"Addrs", "addrs", "TEXT"},
	{"Health", "health", "TEXT"},
	{"HoldOp", "hold_op", "TEXT"},
	{"Incarnation", "incarnation", "INTEGER"},
	{"ServingSeq", "serving_seq", "INTEGER"},
	{"SeedSource", "seed_source", "TEXT"},
	{"ImportGate", "import_gate", "TEXT"},
	{"AssetsOff", "assets_off", "INTEGER"},
	{"AssetGen", "asset_gen", "TEXT"},
	{"PagesOff", "pages_off", "INTEGER"},
	{"LastError", "last_error", "TEXT"},
	{"DBPath", "db_path", "TEXT"},
	{"Version", "version", "TEXT"},
	{"PrevVersion", "prev_version", "TEXT"},
	{"GoodVersion", "good_version", "TEXT"},
	{"GoodDigest", "good_digest", "TEXT"},
	{"GoodDemand", "good_demand", "TEXT"},
	{"ServingVersion", "serving_version", "TEXT"},
	{"Pool", "pool", "TEXT"},
	{"Environment", "environment", "TEXT"},
	{"Tunnel", "tunnel", "TEXT"},
	{"Caps", "caps", "TEXT"},
	{"Hibernate", "hibernate", "INTEGER"},
	{"HA", "ha", "INTEGER"},
	{"Runtime", "runtime", "TEXT"},
	{"Gate", "gate", "TEXT"},
	{"SignIn", "signin", "TEXT"},
	{"Canary", "canary", "INTEGER"},
	{"Replication", "replication", "TEXT"},
	{"NextDue", "next_due", "INTEGER"},
	{"StatusNamed", "status_named", "INTEGER"},
	{"Backing", "backing", "TEXT"},
	{"Unit", "unit", "TEXT"},
	{"Platform", "platform", "INTEGER"},
	{"Seed", "seed", "TEXT"},
	{"Args", "args", "TEXT"},
	{"IdleSeconds", "idle_seconds", "INTEGER"},
	{"MaxRunSeconds", "max_run_seconds", "INTEGER"},
	{"Steering", "steering", "TEXT"},
	{"UpdateSettings", "update_settings", "TEXT"},
	{"EgressAllow", "egress_allow", "TEXT"},
	{"Size", "size", "TEXT"},
	{"PolicyExpiresAt", "policy_expires_at", "TEXT"},
	{"ProcessSizes", "process_sizes", "TEXT"},
	{"ImageKeys", "image_keys", "TEXT"},
	{"BuildState", "build_state", "TEXT"},
	{"Replicas", "replicas", "TEXT"},
	{"Replica", "replica", "INTEGER"},
	{"ClaimIncarnation", "claim_incarnation", "TEXT"},
	{"ClaimStamp", "claim_stamp", "INTEGER"},
	{"ClaimOwner", "claim_owner", "TEXT"},
	{"ClaimRowID", "claim_row_id", "TEXT"},
	{"Assigned", "fleet_assigned", "TEXT"},
	{"Moved", "fleet_moved", "INTEGER"},
}

// InertForward reports whether t is a forward row with every forbidden field
// zero, each compared one by one (spec §4.2). Every reader that admits a
// forward row admits only an inert one; one that is not inert is served by
// nobody and published by nobody.
func (t Route) InertForward() bool {
	return t.IsForward() && t.ValidReplicaProjection() &&
		t.Socket == "" &&
		t.Addr == "" &&
		t.Addrs == "" &&
		t.Health == "" &&
		t.HoldOp == "" &&
		t.Incarnation == 0 &&
		t.ServingSeq == 0 &&
		t.SeedSource == "" &&
		t.ImportGate == "" &&
		!t.AssetsOff &&
		t.AssetGen == "" &&
		t.ImageKeys == "" &&
		!t.PagesOff &&
		t.LastError == "" &&
		t.DBPath == "" &&
		t.Version == "" &&
		t.PrevVersion == "" &&
		t.GoodVersion == "" &&
		t.GoodDigest == "" &&
		t.GoodDemand == "" &&
		t.ServingVersion == "" &&
		t.Pool == "" &&
		t.Environment == "" &&
		t.Tunnel == "" &&
		t.Caps == "" &&
		!t.Hibernate &&
		!t.HA &&
		t.Runtime == "" &&
		t.Gate == "" &&
		t.SignIn == "" &&
		!t.Canary &&
		t.Replication == "" &&
		t.NextDue == 0 &&
		!t.StatusNamed &&
		t.Backing == "" &&
		t.Unit == "" &&
		!t.Platform &&
		t.Seed == "" &&
		t.Args == "" &&
		t.IdleSeconds == 0 &&
		t.MaxRunSeconds == 0 &&
		t.Steering == "" &&
		t.UpdateSettings == "" &&
		t.EgressAllow == "" &&
		t.Size == "" &&
		t.PolicyExpiresAt == "" &&
		t.ProcessSizes == "" &&
		t.BuildState == "" &&
		t.Replicas == "" &&
		!t.Replica &&
		t.ClaimIncarnation == "" &&
		t.ClaimStamp == 0 &&
		t.ClaimOwner == "" &&
		t.ClaimRowID == "" &&
		t.Assigned == "" &&
		!t.Moved
}

// fingerprintForwardInert is InertForward as a column of Fingerprint's
// SELECT: 1 for a row that is not a forward row or is an inert one, 0 for a
// forward row with any ForwardForbidden column set. It is built from
// ForwardForbidden, so a forbidden column added there is read here too.
var fingerprintForwardInert = func() string {
	zero := make([]string, 0, len(ForwardForbidden))
	for _, c := range ForwardForbidden {
		if c.Type == "INTEGER" {
			zero = append(zero, c.Column+" = 0")
		} else {
			zero = append(zero, c.Column+" = ''")
		}
	}
	return "CASE WHEN kind <> 'forward' OR (" + strings.Join(zero, " AND ") + ") THEN 1 ELSE 0 END"
}()

// forwardKeptColumn is one routes column of a forward row that is not
// ForwardForbidden: its Route field, its column, and the value PutForward's
// conflict arm writes to it (empty for host, the conflict target).
type forwardKeptColumn struct{ Field, Column, OnConflict string }

// forwardKept is every routes column that is not ForwardForbidden, with the
// value PutForward's conflict arm gives it when a forward row is already
// stored: declared columns from the call (excluded.*, FleetLabel included),
// CreatedAt and the observational ones kept (routes.*), FleetBox the call's
// label when it carries one (managed fleets 1b rule 3) and otherwise kept
// only while the region is unchanged. putForwardSQL is built from this list and ForwardForbidden, and
// TestForwardForbiddenMatchesTheTable checks the two together against
// PRAGMA table_info(routes), so a column a migration adds is either classed
// here or fails that test.
var forwardKept = []forwardKeptColumn{
	{"DemoID", "demo_id", "excluded.demo_id"},
	{"DemoHost", "demo_host", "excluded.demo_host"},
	{"DemoLifetime", "demo_lifetime", "excluded.demo_lifetime"},
	{"DemoExpiresAt", "demo_expires_at", "excluded.demo_expires_at"},
	{"Host", "host", ""},
	{"Kind", "kind", "excluded.kind"},
	{"Slug", "slug", "excluded.slug"},
	{"App", "app", "excluded.app"},
	{"Account", "account", "excluded.account"},
	{"Region", "region", "excluded.region"},
	{"Channel", "channel", "excluded.channel"},
	{"RateLimit", "rate_limit", "excluded.rate_limit"},
	{"Status", "status", "excluded.status"},
	{"Provisioned", "provisioned", "excluded.provisioned"},
	{"CreatedAt", "created_at", "routes.created_at"},
	{"FleetLabel", "fleet_label", "excluded.fleet_label"},
	{"Stateless", "stateless", "excluded.stateless"},
	{"FleetBoxes", "fleet_boxes", "excluded.fleet_boxes"},
	{"Copies", "copies", "excluded.copies"},
	{"ReplicaRevision", "replica_revision", "excluded.replica_revision"},
	{"ReplicaIncarnation", "replica_incarnation", "excluded.replica_incarnation"},
	{"FleetBox", "fleet_box", "CASE WHEN excluded.fleet_boxes <> '' THEN '' WHEN excluded.fleet_label <> '' THEN excluded.fleet_label" +
		" WHEN routes.region = excluded.region THEN routes.fleet_box ELSE '' END"},
	{"DNSStatus", "dns_status", "routes.dns_status"},
	{"DNSCheckedAt", "dns_checked_at", "routes.dns_checked_at"},
	{"CertExpiresAt", "cert_expires_at", "routes.cert_expires_at"},
}

// putForwardSQL is PutForward's one statement. The INSERT binds every column
// through routeArgs (the forbidden ones zero). The conflict arm assigns
// every column but host: each forwardKept column its OnConflict value (the
// label included; FleetBox the label when the call carries one), and
// every ForwardForbidden column zero, so a stray value on a stored forward
// row does not survive a put. Its WHERE matches only a forward row: a row of
// another kind is never overwritten, even if the transaction's own check
// were bypassed.
var putForwardSQL = func() string {
	set := make([]string, 0, len(forwardKept)+len(ForwardForbidden))
	for _, k := range forwardKept {
		if k.OnConflict != "" {
			set = append(set, k.Column+" = "+k.OnConflict)
		}
	}
	for _, c := range ForwardForbidden {
		zero := "''"
		if c.Type == "INTEGER" {
			zero = "0"
		}
		set = append(set, c.Column+" = "+zero)
	}
	return `INSERT INTO routes (` + routeCols + `)
VALUES (` + placeholders(routeColCount) + `)
ON CONFLICT(host) DO UPDATE SET
  ` + strings.Join(set, ",\n  ") + `
WHERE routes.kind = 'forward' AND ((routes.demo_id = '' AND routes.demo_host = '' AND routes.demo_lifetime = '' AND routes.demo_expires_at = 0) OR (routes.demo_id = excluded.demo_id AND routes.demo_host = excluded.demo_host AND routes.demo_lifetime = excluded.demo_lifetime AND routes.demo_expires_at = excluded.demo_expires_at AND routes.account = excluded.account AND routes.app = excluded.app))`
}()

// PutForward writes rt as a forward row (spec §4.2), in one transaction. It
// refuses, with ErrNotForward and before any read, an rt that is not a
// forward row, has no Host, or whose Region is neither a fleet placement
// (FleetPlacement) nor a link placement (LinkPlacement, linked deployments
// §6.2), and a link-placed rt that carries a FleetLabel. A row at the host
// that is not a forward row is another writer's: ErrHostHeld, nothing
// written. Placement classes are disjoint (forwardClass): a forward row of
// the fleet class never replaces a link's row, nor a link's row a fleet
// row or another link's, so those are ErrHostHeld too. A link-placed rt is
// written only while its link has an active channel owned by rt.Account,
// read in the same transaction, else ErrLinkInactive: a publication racing
// an unlink (RevokeLinkChannel) cannot leave a row behind. Otherwise
// it writes the declared columns from rt (Host, Kind, Slug, App, Account,
// Region, Channel, RateLimit, FleetLabel; Status "ready" and Provisioned
// true whatever rt says), keeps CreatedAt (now on a new row) and the
// observational columns (zero on a new row), and writes zero to every
// ForwardForbidden column whatever rt or the stored row carries. FleetBox is
// never rt's: with a label it is the label (managed fleets 1b, rule 3: the
// record's box is authoritative), without one it is kept only while Region
// is unchanged (empty on a new row). Never Upsert, which keeps non-empty
// stored values.
func (r *Registry) PutForward(rt Route) error {
	_, fleetPlaced := FleetPlacement(rt.Region)
	linkID, linkPlaced := LinkPlacement(rt.Region)
	switch {
	case !rt.IsForward():
		return fmt.Errorf("%w: PutForward(%q): kind %q is not %q", ErrNotForward, rt.Host, rt.Kind, KindForward)
	case rt.Host == "":
		return fmt.Errorf("%w: PutForward: no host", ErrNotForward)
	case !fleetPlaced && !linkPlaced:
		return fmt.Errorf("%w: PutForward(%q): region %q is not a fleet or link placement", ErrNotForward, rt.Host, rt.Region)
	case linkPlaced && rt.FleetLabel != "":
		return fmt.Errorf("%w: PutForward(%q): a link-placed row carries no fleet label", ErrNotForward, rt.Host)
	}
	if !rt.ValidReplicaProjection() {
		return ErrNotForward
	}
	if r.remote != nil {
		_, err := r.remote.call(context.Background(), remoteRequest{Method: "PutForward", TValue: rt}, nil)
		return err
	}

	w := Route{
		DemoID: rt.DemoID, DemoHost: rt.DemoHost, DemoLifetime: rt.DemoLifetime, DemoExpiresAt: rt.DemoExpiresAt,
		Host:        rt.Host,
		Kind:        KindForward,
		Slug:        rt.Slug,
		App:         rt.App,
		Account:     rt.Account,
		Region:      rt.Region,
		Channel:     rt.Channel,
		RateLimit:   rt.RateLimit,
		Status:      "ready",
		Provisioned: true,
		CreatedAt:   time.Now().Unix(),
		FleetLabel:  rt.FleetLabel,
		FleetBox:    rt.FleetLabel,
		Stateless:   rt.Stateless,
		FleetBoxes:  rt.FleetBoxes, Copies: rt.Copies, ReplicaRevision: rt.ReplicaRevision, ReplicaIncarnation: rt.ReplicaIncarnation,
	}
	if w.FleetBoxes != "" {
		w.FleetBox, w.FleetLabel = "", ""
	}
	return r.inImmediateTx(func(tx txer) error {
		var kind, region string
		err := tx.QueryRow(`SELECT kind, region FROM routes WHERE host = ?`, w.Host).Scan(&kind, &region)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		case kind != KindForward:
			return ErrHostHeld
		case forwardClass(region) != forwardClass(w.Region):
			return ErrHostHeld
		}
		if linkPlaced {
			if err := linkAdmits(tx, linkID, w.Account); err != nil {
				return err
			}
		}
		res, err := tx.Exec(putForwardSQL, routeArgs(w)...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrHostHeld
		}
		return nil
	})
}

// DeleteForward deletes host's row only while it is a forward row that is
// not link-placed, in the same statement, and reports whether it deleted
// one. Any other row at the host, a link's row included (only its link's
// own doors remove it: DeleteLinkForward, RevokeLinkChannel), or none, is
// false with no error.
func (r *Registry) DeleteForward(host string) (bool, error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "DeleteForward", Host: host}, nil)
		return out.Changed, err
	}

	res, err := r.sql.Exec(`DELETE FROM routes WHERE host = ? AND kind = 'forward' AND substr(region, 1, 5) <> 'link/'`, host)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// forwardAt is ErrForwardRow when host's row is a forward row, and nil when
// the row is of another kind or there is none (spec §4.2, the writer rule).
// A writer inside a transaction calls it on its own transaction before its
// first write, so the check and the write see one state. A setter whose
// guarded statement matched nothing calls it afterwards to tell a forward
// row from no row (noRoute); that read decides only the error, never a
// write.
func forwardAt(db queryer, host string) error {
	var kind string
	err := db.QueryRow(`SELECT kind FROM routes WHERE host = ?`, host).Scan(&kind)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	case kind == KindForward:
		return ErrForwardRow
	}
	return nil
}

// noRoute is a narrow setter's answer when its statement, guarded by
// kind <> 'forward', matched no row: ErrForwardRow when the host is a
// forward row, otherwise the setter's usual "no route for host" error.
func noRoute(db queryer, host string) error {
	if err := forwardAt(db, host); err != nil {
		return err
	}
	return fmt.Errorf("no route for host %q", host)
}
