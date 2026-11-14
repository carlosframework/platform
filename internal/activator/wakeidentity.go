package activator

import (
	"context"
	"errors"
	"fmt"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// wakeRouteChanged is doWake's check of the row it refreshed against the
// row the wake began from (final review F4). The edge admits a wake on its
// cached row, which can be minutes behind the registry: an import's
// rollback restores the legacy route and lifts its fence before the edge
// reloads, and a verify request admitted on the cached import row would
// then take the host's lease and restore its replica while the rollback
// deletes that same prefix. A refreshed row that the activator no longer
// manages, or that is now a different route (account, app, seed, import
// gate or address), is not woken: the answer is an ordinary failed wake,
// before any lease or restore. nil means the wake goes on.
//
// The shape is judged by the entry's own role (re-review finding 9): an
// instance entry's row must still be ActivatorManaged, and a worker
// entry's (WakeWorker, a standalone sidecar, which binds no socket) must
// still be a sidecar. The identity checks hold for both.
//
// The activator also wakes instance rows that are not ActivatorManaged:
// the edge hands it every hibernating instance row, so a unit-backed one
// (SplitBackend's Unit half, which systemd runs) and a row with no socket
// column (the backend derives its paths) are woken too. A wake that began
// for such a row goes on while the refreshed row has the same shape
// (stillWoken); the identity checks hold for it as well. No seed or import
// is one of these rows: the swap refuses a row with a backing and installs
// an ActivatorManaged one, so a wake that began on an import's row is
// always held to ActivatorManaged, and the row a rollback puts back fails
// it.
func wakeRouteChanged(began, now registry.Route, worker bool) error {
	switch {
	case worker && !now.IsSidecar():
		return fmt.Errorf("%s: the route changed before the wake: it is no longer a sidecar", now.Host)
	case !worker && !stillWoken(began, now):
		return fmt.Errorf("%s: the route changed before the wake: the activator no longer manages it", now.Host)
	case began.Runtime != now.Runtime:
		// A binary and a rootfs row can both be ActivatorManaged, but the
		// process a wake starts for one is not the other's.
		return fmt.Errorf("%s: the route changed before the wake: its runtime is %q now, not %q", now.Host, now.Runtime, began.Runtime)
	case began.Account != now.Account || began.App != now.App:
		return fmt.Errorf("%s: the route changed before the wake: it belongs to %s/%s now, not %s/%s", now.Host, now.Account, now.App, began.Account, began.App)
	case began.Addr != now.Addr:
		return fmt.Errorf("%s: the route changed before the wake: its address is %q now, not %q", now.Host, now.Addr, began.Addr)
	case began.ImportGate != now.ImportGate:
		return fmt.Errorf("%s: the route changed before the wake: its import gate changed", now.Host)
	case rowSeedID(began.SeedSource) != rowSeedID(now.SeedSource):
		return fmt.Errorf("%s: the route changed before the wake: its seed is %q now, not %q", now.Host, rowSeedID(now.SeedSource), rowSeedID(began.SeedSource))
	}
	return nil
}

// stillWoken reports whether now is still a row an instance entry's wake,
// begun for began, may go on with. A wake that began on an ActivatorManaged
// row needs one still. Any other row the activator was handed must be an
// instance row and keep the shape it began with, in the fields
// ActivatorManaged reads: its hibernate flag, whether it has a socket, its
// backing and its tunnel. A sidecar's row is never an instance entry's.
func stillWoken(began, now registry.Route) bool {
	if ActivatorManaged(began) {
		return ActivatorManaged(now)
	}
	return now.Kind == "instance" && began.Kind == now.Kind && began.Hibernate == now.Hibernate &&
		(began.Socket != "") == (now.Socket != "") &&
		began.Backing == now.Backing && began.Tunnel == now.Tunnel
}

// rowSeedID is the seed a row's seed column names: its id, "" for none, and
// the column itself when it does not parse. A seed's state moves on while
// it is the same seed (ready, placed, committed), so only the id is the
// row's identity.
func rowSeedID(col string) string {
	rs, err := seeds.ParseRowSeed(col)
	switch {
	case err != nil:
		return col
	case rs == nil:
		return ""
	}
	return rs.ID
}

// errRouteChangedUnderLease is a wake refused because its row changed while
// it waited for the instance lease (leaseRouteChanged). Members read it as
// the fence: the next wake reads the current row.
var errRouteChangedUnderLease = errors.New("the route changed while the wake waited for its lease")

// leaseRouteChanged is doWake's check, under the lease, of the row as it is
// now against the row the wake began from (managed fleets 1b, branch review
// R1 P1-1). now nil is a row that is gone. Beyond wakeRouteChanged's
// identity, the fleet assignment (Assigned, Moved) and the placement
// (Region) must be the same: the start rule judges the local copy by them,
// and a change means the record was moved, so another box may have
// written since. nil means the wake goes on.
func leaseRouteChanged(began registry.Route, now *registry.Route, worker bool) error {
	if now == nil {
		return fmt.Errorf("%s: refusing to wake: %w: it is gone", began.Host, errRouteChangedUnderLease)
	}
	if err := wakeRouteChanged(began, *now, worker); err != nil {
		return fmt.Errorf("%w: %w", errRouteChangedUnderLease, err)
	}
	switch {
	case began.FleetBoxes != now.FleetBoxes || began.Copies != now.Copies || began.ReplicaRevision != now.ReplicaRevision || began.ReplicaIncarnation != now.ReplicaIncarnation:
		return errRouteChangedUnderLease
	case began.DemoID != now.DemoID || began.DemoHost != now.DemoHost || began.DemoLifetime != now.DemoLifetime || began.DemoExpiresAt != now.DemoExpiresAt:
		return fmt.Errorf("%s: refusing to wake: %w: its demo descriptor changed", began.Host, errRouteChangedUnderLease)
	case began.Assigned != now.Assigned || began.Moved != now.Moved:
		return fmt.Errorf("%s: refusing to wake: %w: its fleet assignment is %q (moved %v) now, not %q (moved %v)",
			began.Host, errRouteChangedUnderLease, now.Assigned, now.Moved, began.Assigned, began.Moved)
	case began.Region != now.Region:
		return fmt.Errorf("%s: refusing to wake: %w: its placement is %q now, not %q", began.Host, errRouteChangedUnderLease, now.Region, began.Region)
	}
	return nil
}

// errRecordUnreadUnderLease is a labelled wake refused because its
// instance record could not be read under the lease. Members read it as
// the fence, like errRouteChangedUnderLease.
var errRecordUnreadUnderLease = errors.New("the instance record could not be read under the lease")

// errFleetIdentityUnknown is a labelled wake refused on a box that is on a
// fleet but whose fleet identity is invalid (FleetWakeIdentityUnknown):
// without its own label the box cannot check the record. Members read it
// as the fence.
var errFleetIdentityUnknown = errors.New("this box is on a fleet but its fleet identity is invalid, so a labelled instance cannot be checked against its record")

// errUnlabelledRecordLabelled is an unlabelled fleet-placed wake refused
// because its record already names a box or carries copies (R1): the row
// has not converged, so the local copy may be older than the bucket's.
// It is wrapped with errRouteChangedUnderLease, which members read as the
// fence.
var errUnlabelledRecordLabelled = errors.New("the record is tied to a box, but this route has not caught up")

// FleetWakeMode is how a box treats a labelled wake under the lease.
type FleetWakeMode int

const (
	// FleetWakeNone: the box is not on a fleet. No record is read: no
	// labelled wake is refused for it, and an unlabelled fleet-placed wake
	// is not fenced (R1).
	FleetWakeNone FleetWakeMode = iota
	// FleetWakeCheck: the box is on a fleet and knows its label. A labelled
	// wake reads its record once, which must name the box at rt.Assigned.
	// An unlabelled fleet-placed wake reads its record once too, which
	// must still be unlabelled with no copies (the R1 fence,
	// unlabelledFleetFence).
	FleetWakeCheck
	// FleetWakeUnknown: the box is on a fleet (CARLOS_FLEET set, or its
	// region is a fleet placement) but its fleet identity is invalid. Every
	// labelled wake is refused, naming the identity error. An unlabelled
	// fleet-placed wake is fenced by its record as on FleetWakeCheck (R1,
	// failing closed): the fence needs no label of the box's own.
	FleetWakeUnknown
)

// FleetWake is Service.Fleet: the box's fleet state for the wake's check
// under the lease. The zero value is FleetWakeNone.
type FleetWake struct {
	Mode FleetWakeMode
	// Fleet is the fleet the box is on (FleetWakeCheck, FleetWakeUnknown).
	Fleet string
	// Label is the box's own label (FleetWakeCheck).
	Label string
	// Record reads a labelled route's instance record (FleetWakeCheck;
	// FleetRecordFrom), and an unlabelled fleet-placed route's for the R1
	// fence (FleetWakeCheck, FleetWakeUnknown). Nil refuses, as an
	// unreadable record does.
	Record func(ctx context.Context, rt registry.Route) (*provision.Record, error)
	// Err is why the identity is invalid (FleetWakeUnknown).
	Err error
}

// FleetWakeChecked is a fleet box that knows its label: its labelled wakes
// are checked against their records in store (FleetRecordFrom).
func FleetWakeChecked(label string, store release.Store) FleetWake {
	return FleetWake{Mode: FleetWakeCheck, Label: label, Record: FleetRecordFrom(store)}
}

// FleetWakeIdentityUnknown is a box on fleet whose identity did not
// resolve (err): its labelled wakes are refused. record reads an
// unlabelled fleet-placed row's record for the stale wake fence (R1),
// which needs no label of its own; nil refuses those wakes too.
func FleetWakeIdentityUnknown(fleet string, err error, record func(context.Context, registry.Route) (*provision.Record, error)) FleetWake {
	if err == nil {
		err = errors.New("no reason given")
	}
	return FleetWake{Mode: FleetWakeUnknown, Fleet: fleet, Record: record, Err: err}
}

// routeCurrentUnderLease is the one decision, under the instance lease, of
// whether rt is still this box's route and current (managed fleets 1b). It
// asks, cheapest first:
//
//   - the box's registry (a.Routes): the row as it is now must be the row
//     the wake began from (leaseRouteChanged);
//   - for an unlabelled row placed on a fleet, on a box on a fleet, one GET
//     of the instance record, which must still be unlabelled with no copies
//     (unlabelledFleetFence, R1);
//   - for a labelled row (rt.Assigned set), the box's fleet state
//     (a.Fleet): not on a fleet, nothing more; on a fleet with a known
//     label, one GET of the instance record, which must name the box at
//     rt.Assigned (the registry can lag a move the record already shows;
//     a record that cannot be read refuses); on a fleet whose identity is
//     invalid, a refusal naming the identity error (branch review R2,
//     Paul's ruling: refuse up front). Any other mode refuses too.
//
// nil means the wake goes on; the start rule then decides which copy may
// start.
func (a *Service) routeCurrentUnderLease(ctx context.Context, rt registry.Route, worker bool) error {
	_, _, err := a.currentWakeRoute(ctx, rt, worker)
	return err
}

// currentWakeRoute rechecks placement using the existing registry and record
// reads. It neither acquires nor relies on a serving lease. The caller decides
// whether additional attempt-local launch evidence must still match.
func (a *Service) currentWakeRoute(ctx context.Context, rt registry.Route, worker bool) (*registry.Route, *provision.Record, error) {
	if !rt.ValidReplicaProjection() {
		return nil, nil, errRouteChangedUnderLease
	}
	current := rt
	if a.Routes != nil {
		now, err := a.Routes.Get(rt.Host)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: route lookup under the lease: %w", rt.Host, err)
		}
		if err := leaseRouteChanged(rt, now, worker); err != nil {
			return nil, nil, err
		}
		current = *now
	}
	if rt.Assigned == "" && rt.FleetBoxes == "" {
		if err := a.unlabelledFleetFence(ctx, rt); err != nil {
			return nil, nil, err
		}
		return &current, nil, nil
	}
	f := a.Fleet
	switch f.Mode {
	case FleetWakeNone:
		if rt.FleetBoxes != "" {
			return nil, nil, errFleetIdentityUnknown
		}
		return &current, nil, nil
	case FleetWakeCheck:
	case FleetWakeUnknown:
		return nil, nil, fmt.Errorf("%s: refusing to wake: %w (fleet %q: %v). fix the box's fleet identity (CARLOS_FLEET_BOX, or CARLOS_TUNNEL_NAME=<fleet>/<label>) and restart the agent",
			rt.Host, errFleetIdentityUnknown, f.Fleet, f.Err)
	default:
		return nil, nil, fmt.Errorf("%s: refusing to wake: %w (unknown fleet state %d)", rt.Host, errFleetIdentityUnknown, f.Mode)
	}
	if f.Record == nil {
		return nil, nil, fmt.Errorf("%s: refusing to wake: %w: %v", rt.Host, errRecordUnreadUnderLease, errNoRecordStore)
	}
	rec, err := f.Record(ctx, rt)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: refusing to wake: %w: %v", rt.Host, errRecordUnreadUnderLease, err)
	}
	if rec == nil {
		return nil, nil, errRecordUnreadUnderLease
	}
	if (rt.IsDemo() || rec.Demo != nil) && !demoRecordMatches(rt, rec) {
		return nil, nil, errDemoData
	}
	if rt.FleetBoxes != "" || rec.ReplicaAssignment != nil {
		if rt.IsDemo() || rec.Demo != nil || worker || rt.Kind != "instance" || rec.Schema != 1 || provision.ValidateShape(*rec) != nil || !rt.ValidReplicaProjection() || !rt.ReplicaContains(f.Label) || rec.ReplicaAssignment == nil || !rec.ReplicaAssignment.Contains(f.Label) || rec.Retired || rec.Account != rt.Account || rec.App != rt.App || rec.Host != rt.Host || rec.Region != rt.Region || (f.Fleet != "" && rt.Region != registry.PlacementTarget(f.Fleet)) || rec.Channel != rt.Channel || rec.Runtime != rt.Runtime || rec.Environment != rt.Environment {
			return nil, nil, errRouteChangedUnderLease
		}
		inc, e := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		boxes, e2 := registry.ReplicaBoxes(*rec.ReplicaAssignment)
		if e != nil || e2 != nil || inc != rt.ReplicaIncarnation || boxes != rt.FleetBoxes || rec.ReplicaAssignment.Desired != rt.Copies || rec.ReplicaAssignment.Revision != rt.ReplicaRevision || rec.KindOrDefault() != "instance" || !rec.DerivesPaths() || rec.HibernateOrDefault() || rec.HA || rec.Pool != "" || rec.Role != "" || len(rec.Replicas) != 0 || rec.Unit != "" || rec.Move != nil || rec.Seed != nil {
			return nil, nil, errRouteChangedUnderLease
		}
		return &current, rec, nil
	}
	if rec.FleetBox != f.Label || rec.FleetBoxAt != rt.Assigned {
		return nil, nil, fmt.Errorf("%s: refusing to wake: %w: its record names box %q assigned %q, not this box %q at %q",
			rt.Host, errRouteChangedUnderLease, rec.FleetBox, rec.FleetBoxAt, f.Label, rt.Assigned)
	}
	return &current, rec, nil
}

// unlabelledFleetRow reports whether rt is an unlabelled instance row
// placed on a fleet: kind instance, no box label, no copies, and a fleet
// placement. Such a row's wake is fenced by its record
// (unlabelledFleetFence).
//
// Only the instance kind: that is the row minted from an instance record
// (instances/<host>.json), the record the fence reads and the only one a
// label is written to. A sidecar row's record is sidecars/<name>.json, so
// the instance read would always miss and refuse every sidecar wake (M1
// review Fable P1-1). Provisioned is deliberately not required: an
// instance row on a fleet stays fenced however it was minted, failing
// closed.
func unlabelledFleetRow(rt registry.Route) bool {
	if rt.Kind != "instance" || rt.Assigned != "" || rt.FleetBoxes != "" {
		return false
	}
	_, ok := registry.FleetPlacement(rt.Region)
	return ok
}

// unlabelledFleetFence is R1 of the fleet record labels spec, the stale
// unlabelled wake fence. An unlabelled row can lag its record: the record
// is labelled to a box (or given copies) and this box's reconcile has not
// caught up, so its row still reads unlabelled and its local copy, kept as
// a warm cache, may be older than the bucket's. On a box on a fleet
// (FleetWakeCheck, or FleetWakeUnknown, failing closed), an unlabelled
// fleet-placed row's wake reads the record once and is refused when the
// record:
//
//   - names any FleetBox, even this box's: the row has not converged and
//     must wake on the labelled path once it has;
//   - carries a ReplicaAssignment;
//   - is retired, missing or unreadable (errRecordUnreadUnderLease).
//
// Every refusal wraps errRouteChangedUnderLease, the unreadable ones
// errRecordUnreadUnderLease as well (unlabelledFenceRefusal tells them
// from other refusals).
//
// A box not on a fleet (FleetWakeNone), or a row not placed on one, reads
// nothing. nil means the wake goes on as before.
func (a *Service) unlabelledFleetFence(ctx context.Context, rt registry.Route) error {
	if !unlabelledFleetRow(rt) || a.Fleet.Mode == FleetWakeNone {
		return nil
	}
	if a.Fleet.Record == nil {
		return fmt.Errorf("%s: refusing to wake: %w: %w: %v", rt.Host, errRouteChangedUnderLease, errRecordUnreadUnderLease, errNoRecordStore)
	}
	rec, err := a.Fleet.Record(ctx, rt)
	if err != nil {
		return fmt.Errorf("%s: refusing to wake: %w: %w: %v", rt.Host, errRouteChangedUnderLease, errRecordUnreadUnderLease, err)
	}
	if rec == nil || rec.Retired {
		return fmt.Errorf("%s: refusing to wake: %w: %w: it is gone or retired", rt.Host, errRouteChangedUnderLease, errRecordUnreadUnderLease)
	}
	switch {
	case rec.FleetBox != "":
		return fmt.Errorf("%s: refusing to wake: %w: %w: it names box %q assigned %q",
			rt.Host, errRouteChangedUnderLease, errUnlabelledRecordLabelled, rec.FleetBox, rec.FleetBoxAt)
	case rec.ReplicaAssignment != nil:
		return fmt.Errorf("%s: refusing to wake: %w: %w: it has a copy assignment",
			rt.Host, errRouteChangedUnderLease, errUnlabelledRecordLabelled)
	}
	return nil
}

// unlabelledFenceRefusal reports whether err, from currentWakeRoute on an
// unlabelled fleet-placed row, is the R1 fence's refusal (record labelled,
// given copies, or unreadable) rather than a registry change. A worker
// refused by it backs off like a crash, without one (runWorkerStart).
func unlabelledFenceRefusal(err error) bool {
	return errors.Is(err, errUnlabelledRecordLabelled) || errors.Is(err, errRecordUnreadUnderLease)
}

// errNoRecordStore is FleetRecordFrom's answer when the box has no
// deployment store: a labelled wake cannot be checked, so it is refused.
var errNoRecordStore = errors.New("no deployment store to read the instance record from")

// FleetRecordFrom is Service.FleetRecord over the deployment store s: one
// GET of rt's instance record (provision.GetRecord, which refuses a record
// that disagrees with its path or is retired). A nil s answers an error for
// every route, so a fleet box whose store did not open refuses its labelled
// wakes rather than starting them unchecked.
func FleetRecordFrom(s release.Store) func(ctx context.Context, rt registry.Route) (*provision.Record, error) {
	return func(ctx context.Context, rt registry.Route) (*provision.Record, error) {
		if s == nil {
			return nil, errNoRecordStore
		}
		return provision.GetRecord(ctx, s, rt.Account, rt.App, rt.Host)
	}
}

// CheckReplicaAssignment is the command pickup recheck. Legacy rows read nothing.
func (a *Service) CheckReplicaAssignment(ctx context.Context, rt registry.Route) error {
	if rt.FleetBoxes == "" {
		return nil
	}
	return a.routeCurrentUnderLease(ctx, rt, false)
}
