package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Managed fleets 1b, Task 6 (spec "1b addendum", rules 2, 4, 5, 8, 11).
//
// The relabel worker, FleetRelabel, runs one pass every five minutes. Per
// fleet, under the fleet's lock and from one relabelView (loadFleetView,
// read whole also for a fleet left with one active box after a box named
// on a record was detached, #1008 T9 finding 2):
//
//   - When the fleet has labels and one of its boxes reports a release
//     below release.FleetBoxLabelFloor, the pass logs an ERROR naming the
//     fleet, the box and the release and does nothing else for the fleet
//     (rule 8: paused). `carlos fleets ls` shows LABELS PAUSED from the
//     same test, labelsPausedBy.
//   - Otherwise, when the view was read whole: a record labelled to a box
//     that is draining, lost (no heartbeat for fleetBoxLostAfter) or no
//     longer an active box of the fleet moves to chooseMoveDestination
//     (rootfs, stateless, its box) (rules 4 and 5); a stateless release
//     moves only to a box at the stateless runtime floor. Moving needs no
//     open activation gate (controller ruling 1).
//   - The worker never writes a first label (fleet record labels spec §6
//     D2): an unlabelled record stays unlabelled, whatever its binding
//     says. A first label is written at create, never by this worker,
//     which would label with no owner's say; a console without D2 is
//     below this slice's rollback floor.
//
// Every read comes first and any read that is not whole means no write for
// the fleet. Every write is SetRecordFleetBox, conditional on the region,
// label and creation time the pass read; a record that changed since
// (ErrFleetBoxMoved) or whose import has not committed
// (ErrFleetBoxImportInFlight) is left for a later pass. Before naming a box
// on a record, the pass marks the box as labelled in the registry, which
// is what makes the detach doors ask for the machine's termination.
//
// The drain (`carlos fleets drain`, drainBox) moves every record the box
// runs or refuses up front, naming the apps, and marks the box draining in
// the registry (draining_since). An unlabelled record of an app in the
// Trash whose routes the boxes have retired (trashRetired) does not hold
// the drain, when another box could carry it, and is left as it is. A
// draining box stays active, so it keeps its fleet access and can see its
// records leave. The worker finishes any move the drain could not make at
// once. The detach doors refuse a box the console ever named on a record
// unless the request confirms its machine is terminated (rule 5,
// detachHeld). A detach door then runs the fleet's relabel at once under
// the lock it holds (relabelAfterDetach), so the detached box's records
// move to a survivor without waiting for the worker.

// fleetRelabelInterval is the worker's period.
const fleetRelabelInterval = 5 * time.Minute

// fleetBoxLostAfter is how long a box may go without a heartbeat before
// its records move (rule 4): the lease's lifetime, past which a box that is
// only partitioned has lost its leases too, plus a margin.
const fleetBoxLostAfter = lease.LeaseTTL + 5*time.Minute

// StartFleetRelabel runs RunFleetRelabelPass every fleetRelabelInterval,
// as of the time of each pass. It is off on a host-claim console, where no
// claim operation gates the record writes it makes.
func (s *Server) StartFleetRelabel(ctx context.Context) {
	if s.cfg.HostClaim {
		log.Printf("console: fleet relabel: off on a host-claim console, where no claim operation gates a relabel")
		return
	}
	lifetimesWorker(ctx, fleetRelabelInterval, func(ctx context.Context) {
		_ = s.RunFleetRelabelPass(ctx, time.Now())
	})
}

// errFleetRelabelHostClaim is RunFleetRelabelPass's answer on a host-claim
// console.
var errFleetRelabelHostClaim = errors.New("fleet relabel is off on a host-claim console")

// RunFleetRelabelPass is one iteration of the relabel worker, judged as of
// now: whether a box is lost or fresh, and the assignment time each label
// it writes carries. The worker calls it with time.Now(); a test drives the
// clock with explicit times. Each pass is a unit of record work
// (lifetimes_cutover.go) and a run of the FleetRelabel job. The answer is
// the pass's own error (a failed fleet listing); a fleet that cannot be
// read or a write that fails is logged and fails the job, not the call.
func (s *Server) RunFleetRelabelPass(ctx context.Context, now time.Time) error {
	if s.cfg.HostClaim {
		return errFleetRelabelHostClaim
	}
	var err error
	s.lifetimesIteration(ctx, "fleet relabel", true, false, func(ctx context.Context) {
		err = s.jobs.Run(ctx, "FleetRelabel", func(ctx context.Context) error { return s.fleetRelabelPass(ctx, now) })
	})
	return err
}

// fleetRelabelPass is one pass over every fleet, as of now. A fleet whose
// view cannot be read is logged and skipped; the others still run. The
// deployment's heartbeat listing is read once for the whole pass.
func (s *Server) fleetRelabelPass(ctx context.Context, now time.Time) error {
	if s.cfg.Releases == nil || s.cfg.Registry == "" {
		return nil
	}
	_, fleets, err := s.systemFleets()
	if err != nil {
		return err
	}
	ctx = withWriteMemo(ctx)
	for _, f := range fleets {
		unlock := s.lockFleet(f.Name)
		v, err := s.relabelView(ctx, f.Name, now)
		if err != nil {
			log.Printf("console: fleet relabel %s: view: %v", f.Name, err)
			jobFailed(ctx, err)
			unlock()
			continue
		}
		if f.Managed {
			// A managed ready box silent past fleetBoxLostAfter is suspected
			// from the listing this view already read (managedlost.go).
			s.noteManagedLost(ctx, f.Name, v, now)
		}
		// A box in maintenance (#1900): finish a start's drain mark, carry
		// an ending on, drop the row of a detached box.
		s.continueFleetMaintenance(ctx, f.Name, &v, now)
		if err := s.reconcileReplicaFleet(ctx, f.Name, v, now); err != nil {
			jobFailed(ctx, err)
			log.Printf("console: replica placement %s: %v", f.Name, err)
		}
		if _, err := s.relabelFleet(ctx, f.Name, v, now); err != nil {
			log.Printf("console: fleet relabel %s: %v", f.Name, err)
			jobFailed(ctx, err)
		}
		unlock()
	}
	return nil
}

// goneLabelledBox reports whether a relabel pass must read a one-box fleet
// whole: exactly one of boxes is active, and some box that is not active
// (detached) was named on a record (LabelledAt != 0), so records may still
// name it (#1008 T9 finding 2). Lost and draining boxes stay active, so a
// fleet that still has two active boxes is read whole anyway.
func goneLabelledBox(boxes []registry.FleetBox) bool {
	active, gone := 0, false
	for _, b := range boxes {
		if b.Status == "active" {
			active++
		} else if b.LabelledAt != 0 {
			gone = true
		}
	}
	return active == 1 && gone
}

// relabelView is the view a relabel pass acts on, as of now:
// loadFleetViewRequiredAt, read whole also when goneLabelledBox holds.
func (s *Server) relabelView(ctx context.Context, fleet string, now time.Time) (fleetView, error) {
	reg, err := s.openPassRegistry()
	if err != nil {
		return fleetView{Load: map[string]int{}}, err
	}
	boxes, err := reg.ListFleetBoxes(fleet)
	if err != nil {
		return fleetView{Load: map[string]int{}}, err
	}
	return s.loadFleetViewRequiredAt(ctx, fleet, now, goneLabelledBox(boxes))
}

// fleetDetachRelabelTimeout bounds the relabel a detach door runs.
const fleetDetachRelabelTimeout = 20 * time.Second

// relabelAfterDetach runs fleet's relabel at once after a detach door
// detached a box, under the fleet lock the door holds, so the detached
// box's records move to a survivor now rather than at the next worker
// pass. Best effort: an error is logged and the worker repeats it within
// fleetRelabelInterval. Off on a host-claim console, as the worker is.
func (s *Server) relabelAfterDetach(ctx context.Context, fleet string) {
	if s.cfg.HostClaim || s.cfg.Releases == nil || s.cfg.Registry == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fleetDetachRelabelTimeout)
	defer cancel()
	now := time.Now()
	v, err := s.relabelView(ctx, fleet, now)
	if err != nil {
		log.Printf("console: fleet detach %s: relabel: view: %v; the relabel worker moves its records", fleet, err)
		return
	}
	moved, _ := s.relabelFleet(ctx, fleet, v, now)
	if moved > 0 {
		log.Printf("console: fleet detach %s: moved %d records off the detached box", fleet, moved)
	}
}

// relabel is one planned label write: rec to box to, and why.
type relabel struct {
	rec    provision.Record
	to     string
	reason string
}

// relabelFleet is one fleet's pass, from v (read under the fleet's lock by
// the caller), as of now. moved counts the records written. err is nil
// since the first labelling, whose binding reads could fail the pass, went
// (D2); a manifest that cannot be verified leaves its record, and a write
// that fails is logged and the others still run.
func (s *Server) relabelFleet(ctx context.Context, fleet string, v fleetView, now time.Time) (moved int, err error) {
	ctx = withAppPolicyMemo(ctx) // each app's policy read once a pass (#892 S2 P7)
	plan, _ := s.relabelPlan(ctx, fleet, v, now, "")
	return s.writeRelabels(ctx, fleet, plan, now), nil
}

// relabelPlan is relabelFleet's choice of writes from v as of now: every
// labelled non-replica record of a gone box that is movable and has a
// destination, or, with only set, those labelled to box only (a confirmed
// lost box's own records, managed fleets 2c-lite Task 7, planned with
// reason "lost"). Nothing when the fleet's labels are paused or v was not
// read whole. With only set, only's own (frozen) report never pauses the
// plan: its machine is gone and cannot be updated. unmovable counts the
// considered records the platform cannot move (movableVerified refused, or
// its manifest could not be verified); they are left where they are.
func (s *Server) relabelPlan(ctx context.Context, fleet string, v fleetView, now time.Time, only string) (plan []relabel, unmovable int) {
	if box, rel := v.labelsPausedByExcept(only); box != "" {
		log.Printf("console: ERROR fleet %s: box %s reports release %s, below the label floor %s: relabelling is paused until it is updated",
			fleet, box, releaseOrUnknown(rel), release.FleetBoxLabelFloor)
		return nil, 0
	}
	// Moving off a gone box needs the whole view and nothing more: on two
	// or more active boxes Complete is Active, and a one-box view is whole
	// only when relabelView or replica placement asked for it.
	// chooseMoveDestination still refuses a stale, draining or below-floor
	// survivor.
	if !v.Complete {
		return nil, 0
	}
	// No first labelling here (D2): only records that already carry a
	// label are moved.
	for _, rec := range v.Records {
		if rec.ReplicaAssignment != nil || !fleetLabelsRecord(rec) || rec.FleetBox == "" || only != "" && rec.FleetBox != only {
			continue
		}
		reason := v.boxGone(rec.FleetBox, now)
		if reason == "" {
			continue
		}
		if only != "" {
			reason = "lost"
		}
		ok, stateless, err := s.movableVerified(ctx, rec)
		if err != nil {
			log.Printf("console: fleet relabel %s: %s on %s (%s): its manifest cannot be verified: %v; left", fleet, rec.Host, rec.FleetBox, reason, err)
			jobFailed(ctx, err)
			unmovable++
			continue
		}
		if !ok {
			log.Printf("console: fleet relabel %s: %s on %s (%s) is not a record the platform can move; left", fleet, rec.Host, rec.FleetBox, reason)
			unmovable++
			continue
		}
		refused := s.recordDestinationsRefused(ctx, rec, fleet, v.Boxes)
		to := v.chooseMoveDestination(rec.Runtime == provision.RuntimeRootfsV1, stateless, rec.FleetBox, refused)
		if to == "" {
			log.Printf("console: fleet relabel %s: %s on %s (%s) has no box to move to; left", fleet, rec.Host, rec.FleetBox, reason)
			continue
		}
		v.Load[to]++
		v.Load[rec.FleetBox]--
		plan = append(plan, relabel{rec: rec, to: to, reason: reason})
	}
	return plan, unmovable
}

// writeRelabels makes plan's writes, each marking its box labelled first,
// announces them with one serial bump when any landed, and answers how
// many records were written.
func (s *Server) writeRelabels(ctx context.Context, fleet string, plan []relabel, now time.Time) int {
	return len(s.writeRelabelsLanded(ctx, fleet, plan, now))
}

// writeRelabelsLanded is writeRelabels answering the record key
// (replicaRecordKey) of each write that landed.
func (s *Server) writeRelabelsLanded(ctx context.Context, fleet string, plan []relabel, now time.Time) (landed []string) {
	if len(plan) == 0 {
		return nil
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		log.Printf("console: fleet relabel %s: registry: %v", fleet, err)
		jobFailed(ctx, err)
		return nil
	}
	moved := 0
	for _, p := range plan {
		if p.rec.Demo != nil {
			continue
		}
		if err := reg.MarkFleetBoxLabelled(fleet, p.to, now.UnixNano()); err != nil {
			log.Printf("console: fleet relabel %s: mark %s labelled: %v; %s left", fleet, p.to, err, p.rec.Host)
			jobFailed(ctx, err)
			continue
		}
		want := provision.FleetBoxExpect{Region: p.rec.Region, Label: p.rec.FleetBox, CreatedAt: p.rec.CreatedAt}
		err := provision.SetRecordFleetBox(ctx, s.cfg.Releases, p.rec.Account, p.rec.App, p.rec.Host, want, p.to, now)
		switch {
		// ErrFleetBoxImportInFlight wraps a *SeedMoveError, so it is told
		// apart first (controller ruling 4).
		case errors.Is(err, provision.ErrFleetBoxImportInFlight):
			log.Printf("console: fleet relabel %s: %s has an import in flight; left on %q for a later pass", fleet, p.rec.Host, p.rec.FleetBox)
		case errors.Is(err, provision.ErrFleetBoxMoved):
			log.Printf("console: fleet relabel %s: %s changed since it was read; left for a later pass", fleet, p.rec.Host)
		case err != nil:
			log.Printf("console: fleet relabel %s: %s: %v", fleet, p.rec.Host, err)
			jobFailed(ctx, err)
		default:
			moved++
			landed = append(landed, replicaRecordKey(p.rec))
			log.Printf("console: fleet relabel %s: %s from %s to %s (%s)", fleet, p.rec.Host, boxOrNone(p.rec.FleetBox), p.to, p.reason)
		}
	}
	if moved > 0 {
		// A box-consumed write, announced once for the pass as the label
		// door announces its own: a running box drops or takes the routes
		// now rather than at its next instance pass. bumpSerial is
		// detached from ctx, so moves that landed before a caller's
		// timeout (a detach door's) are still announced.
		s.bumpSerial(ctx)
	}
	return landed
}

func boxOrNone(label string) string {
	if label == "" {
		return "no box"
	}
	return label
}

func releaseOrUnknown(rel string) string {
	if rel == "" {
		return "unknown"
	}
	return rel
}

// boxGone is why a record labelled to label must move, or "": the box is
// draining, lost (its newest heartbeat is older than fleetBoxLostAfter, or
// it has none), or not an active box of the fleet at all.
func (v fleetView) boxGone(label string, now time.Time) string {
	for _, b := range v.Boxes {
		if b.Label != label {
			continue
		}
		switch {
		case b.Draining:
			return "draining"
		case b.LastSeen.IsZero() || now.Sub(b.LastSeen) > fleetBoxLostAfter:
			return "lost"
		}
		return ""
	}
	return "detached"
}

// validDestination reports whether label is an active box of the fleet
// that chooseDestination could choose for a record.
func (v fleetView) validDestination(label string, rootfs bool) bool {
	for _, b := range v.Boxes {
		if b.Label == label {
			return b.destinationFor(rootfs)
		}
	}
	return false
}

// labelled reports whether the fleet has labels: some record carries one,
// or the console has named some box on a record.
func (v fleetView) labelled() bool {
	for _, b := range v.Boxes {
		if b.Labelled {
			return true
		}
	}
	for _, rec := range v.Records {
		if rec.FleetBox != "" {
			return true
		}
	}
	return false
}

// labelsPausedBy is rule 8's pause: on a fleet with labels, the first
// active box (by label) whose newest heartbeat reports a release below the
// label floor, or names none, and that release. "" when nothing pauses the
// fleet. A box with no heartbeat at all reports nothing and does not pause
// it.
func (v fleetView) labelsPausedBy() (box, rel string) {
	return v.labelsPausedByExcept("")
}

// labelsPausedByExcept is labelsPausedBy with box except's own report left
// out ("" leaves none out).
func (v fleetView) labelsPausedByExcept(except string) (box, rel string) {
	if !v.labelled() {
		return "", ""
	}
	for _, b := range v.Boxes {
		if b.Label != except && !b.LastSeen.IsZero() && !b.AtLabelFloor {
			return b.Label, b.Release
		}
	}
	return "", ""
}

// fleetBinding is the part of a box's binding object (internal/host's
// FleetBinding, written by the box that won the host's lease) the console
// reads. The relabel worker no longer reads it (D2); it is kept for the
// labelling door of the next merge, which reads bindings through
// readFleetBinding.
type fleetBinding struct {
	Host    string `json:"host"`
	Fleet   string `json:"fleet"`
	Box     string `json:"box"`
	BoundAt int64  `json:"bound_at"` // unix milliseconds
}

// fleetBindingMaxBytes bounds a binding object's body.
const fleetBindingMaxBytes = 4 << 10

// readFleetBinding reads fleets/<fleet>/bindings/<host>.json. ok is false
// when there is none. A body that will not decode is an error, as is any
// failed read.
func (s *Server) readFleetBinding(ctx context.Context, fleet, h string) (fleetBinding, bool, error) {
	body, _, err := s.cfg.Releases.Get(ctx, "fleets/"+fleet+"/bindings/"+h+".json")
	if errors.Is(err, os.ErrNotExist) {
		return fleetBinding{}, false, nil
	}
	if err != nil {
		return fleetBinding{}, false, err
	}
	if len(body) > fleetBindingMaxBytes {
		return fleetBinding{}, false, fmt.Errorf("binding of %s is %d bytes", h, len(body))
	}
	var b fleetBinding
	if err := json.Unmarshal(body, &b); err != nil {
		return fleetBinding{}, false, err
	}
	return b, true, nil
}

// detachHeld is the detach doors' one check (rule 5, Paul 2026-10-31):
// whether box must stay attached. A box the console never named on a
// record holds nothing it placed and detaches at once, as on main. Any
// other active box detaches only when the request confirms its machine is
// terminated: the console cannot tell from the box's own reports that its
// last writes reached the bucket, so it asks the operator who ended the
// machine. The accepted cost is that writes a terminated box never
// uploaded are lost; a drain before the termination avoids that.
func detachHeld(box registry.FleetBox, terminated bool) bool {
	return box.Status == "active" && box.LabelledAt != 0 && !terminated
}

// errFleetDrainHostClaim is drainBox's refusal on a host-claim console.
var errFleetDrainHostClaim = errors.New("fleet drain is off on a host-claim console")

// errFleetDrainIncomplete is drainBox's answer when the fleet could not be
// read whole: nothing was written.
var errFleetDrainIncomplete = errors.New("the fleet could not be read whole")

// errFleetBoxNotActive is drainBox's answer for a box that is not an
// active box of the fleet.
var errFleetBoxNotActive = errors.New("no active box of that label")

// fleetPausedError is drainBox's refusal on a fleet whose relabelling is
// paused (rule 8).
type fleetPausedError struct{ fleet, box, rel string }

func (e *fleetPausedError) Error() string { return msgLabelsPaused(e.fleet, e.box, e.rel) }

// drainBox is `carlos fleets drain <fleet> <label>` (rule 5): under the
// fleet's lock, it moves every record the box runs to another box, or
// refuses, answering the apps whose records cannot move, sorted, with
// nothing written. A record cannot move when it is unlabelled (every box
// runs it), unless its app is in the Trash and the boxes have retired its
// routes (trashRetired) and another box of the fleet could carry it
// (chooseMoveDestination, excluding this one, with the stateless answer of
// movableVerified, whose error strands the drain): such a record is not
// served, every remaining box still carries it, and a restore mints it
// again from the record, so it does not hold the drain and is left
// unlabelled. On the fleet's last box it still holds the drain: a restore
// racing the drain would leave the instance with no box. A record also
// cannot move when the platform cannot move it (movable), or when no other
// box can take it. Otherwise the box is marked draining (it keeps its
// fleet access and gets no new assignment) and each record is relabelled
// to chooseDestination's choice. A record that changed since it was read,
// or whose import has not committed, is left for the worker, which moves
// every record of a draining box; so is one whose write failed, which is
// err.
func (s *Server) drainBox(ctx context.Context, fleet, label string) (stuck []string, err error) {
	if s.cfg.HostClaim {
		return nil, errFleetDrainHostClaim
	}
	if s.cfg.Releases == nil {
		return nil, errors.New("no release store configured")
	}
	unlock := s.lockFleet(fleet)
	defer unlock()
	// While a box of the fleet is in maintenance (#1900) no drain runs:
	// draining another box could take a record's last copy, and draining
	// the box itself would fight the maintenance's own drain mark.
	if m, err := s.store.fleetMaintenance(ctx, fleet); err != nil {
		return nil, err
	} else if m != nil {
		return nil, &maintenanceOtherError{fleet: fleet, label: m.Label}
	}
	stuck, _, err = s.drainBoxHeld(ctx, fleet, label, time.Now())
	return stuck, err
}

// drainBoxHeld is drainBox's body; the caller holds lockFleet. since is
// the box's drain start as SetFleetBoxDraining answers it: a box already
// draining keeps its first start, so a re-drain (a removal re-run after a
// restart, say) adopts it. It is 0 when nothing was written (stuck apps,
// or an error before the drain). A managed box with a removal keeps its
// drain: the enrolment drain's clear never runs for it (the removal owns
// the drain, managed fleets 2c-lite Task 4), so no door clears it.
func (s *Server) drainBoxHeld(ctx context.Context, fleet, label string, now time.Time) (stuck []string, since int64, err error) {
	return s.drainBoxHeldWith(ctx, fleet, label, now, nil)
}

// drainBoxHeldWith is drainBoxHeld with beforeDrain, which maintenance
// start (#1900) passes: it runs once the plan is known and nothing is
// stranded, before anything is written, and its error stops the drain
// with nothing written. The maintenance it answers is what replica
// placement reads from the store in this same call.
func (s *Server) drainBoxHeldWith(ctx context.Context, fleet, label string, now time.Time, beforeDrain func(plan []relabel) (*fleetMaintenance, error)) (stuck []string, since int64, err error) {
	ctx = withAppPolicyMemo(ctx) // each app's policy read once a drain (#892 S2 P7)
	if s.cfg.HostClaim {
		return nil, 0, errFleetDrainHostClaim
	}
	if s.cfg.Releases == nil {
		return nil, 0, errors.New("no release store configured")
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return nil, 0, err
	}
	var managedReady *managedBox
	f, e := reg.GetFleet(fleet)
	if e != nil {
		return nil, 0, e
	}
	if f != nil && f.Managed {
		_, boxes, e := s.store.ManagedFleet(ctx, f.Account, fleet)
		if e != nil {
			return nil, 0, e
		}
		ready := false
		for _, b := range boxes {
			if b.Label == label && b.State == "ready" {
				ready = true
				managedReady = &b
			}
		}
		if !ready {
			return nil, 0, errManagedJoiningDrain
		}
	}

	box, err := findFleetBox(reg, fleet, label)
	if err != nil {
		return nil, 0, err
	}
	if box == nil || box.Status != "active" {
		return nil, 0, errFleetBoxNotActive
	}
	v, err := s.loadFleetView(ctx, fleet)
	if err != nil {
		return nil, 0, err
	}
	if b, rel := v.labelsPausedBy(); b != "" {
		return nil, 0, &fleetPausedError{fleet: fleet, box: b, rel: rel}
	}
	recs := v.Records
	if len(v.Boxes) < 2 {
		// A one-box fleet's view reads no inventory: read it here, so the
		// refusal can name what has nowhere to go.
		var complete bool
		recs, _, complete, err = s.fleetInventoryFor(ctx, fleet)
		if err != nil {
			return nil, 0, err
		}
		if !complete {
			return nil, 0, errFleetDrainIncomplete
		}
	} else if !v.Active {
		return nil, 0, errFleetDrainIncomplete
	}
	strand := map[string]bool{}
	// retired memoises trashRetired per app: one marker read and at most
	// one flag read per app per drain, only for apps with an unlabelled
	// record here.
	retired := map[AppRef]bool{}
	excused := map[AppRef]bool{} // apps whose excuse was logged
	var plan []relabel
	for _, rec := range recs {
		if rec.ReplicaAssignment != nil {
			continue
		}
		if !fleetLabelsRecord(rec) || (rec.FleetBox != "" && rec.FleetBox != label) {
			continue
		}
		if rec.FleetBox == "" {
			// The excuse needs a box that stays: some other active box of
			// the fleet that could carry the record (chooseMoveDestination,
			// excluding this one). On the fleet's last box a restore racing
			// the drain would leave the instance with no box at all, so
			// there the record strands the drain as before. This first
			// test reads nothing; the stateless one below needs the
			// manifest and is asked only of a trashed app's record.
			rootfs := rec.Runtime == provision.RuntimeRootfsV1
			if v.chooseMoveDestination(rootfs, false, label, nil) == "" {
				strand[rec.App] = true
				continue
			}
			ref := AppRef{Sqid: rec.Account, App: rec.App}
			gone, seen := retired[ref]
			if !seen {
				var err error
				gone, err = s.trashRetired(ctx, rec.Account, rec.App)
				if err != nil {
					log.Printf("console: fleet drain %s/%s: %s/%s: trash state unreadable: %v; treated as served", fleet, label, rec.Account, rec.App, err)
					gone = false
				}
				retired[ref] = gone
			}
			if !gone {
				strand[rec.App] = true
				continue
			}
			// The survivor must also be able to run what a restore would
			// bring back, the same test the labelled path asks below. The
			// record must be movable (movableVerified's ok): one that never
			// is (a system unit, which belongs to this machine; an
			// unmanaged address) would come back unlabelled to a survivor
			// that lacks it, and no pass labels it. An always-on stateless
			// one needs a box at the stateless runtime floor. A manifest
			// that cannot be verified strands the drain.
			ok, stateless, err := s.movableVerified(ctx, rec)
			if err != nil {
				log.Printf("console: fleet drain %s/%s: %s: its manifest cannot be verified: %v; left", fleet, label, rec.Host, err)
				jobFailed(ctx, err)
				strand[rec.App] = true
				continue
			}
			if !ok || v.chooseMoveDestination(rootfs, stateless, label, s.recordDestinationsRefused(ctx, rec, fleet, v.Boxes)) == "" {
				strand[rec.App] = true
				continue
			}
			if !excused[ref] {
				excused[ref] = true
				log.Printf("console: fleet drain %s/%s: %s/%s is in the trash and its routes are retired; its unlabelled records stay as they are and do not hold the drain", fleet, label, rec.Account, rec.App)
			}
			continue
		}
		ok, stateless, err := s.movableVerified(ctx, rec)
		if err != nil {
			log.Printf("console: fleet drain %s/%s: %s: its manifest cannot be verified: %v; left", fleet, label, rec.Host, err)
			jobFailed(ctx, err)
		}
		if !ok {
			strand[rec.App] = true
			continue
		}
		to := v.chooseMoveDestination(rec.Runtime == provision.RuntimeRootfsV1, stateless, label, s.recordDestinationsRefused(ctx, rec, fleet, v.Boxes))
		if to == "" {
			strand[rec.App] = true
			continue
		}
		v.Load[to]++
		plan = append(plan, relabel{rec: rec, to: to, reason: "drain"})
	}
	if len(strand) > 0 {
		for app := range strand {
			stuck = append(stuck, app)
		}
		sort.Strings(stuck)
		return stuck, 0, nil
	}
	if beforeDrain != nil {
		if _, err := beforeDrain(plan); err != nil {
			return nil, 0, err
		}
	}
	if managedReady != nil && managedReady.Removal == nil {
		if err := s.finishManagedDrain(ctx, *managedReady, now); err != nil {
			return nil, 0, err
		}
	}
	since, err = reg.SetFleetBoxDraining(fleet, label, now.UnixNano())
	if err != nil {
		return nil, 0, err
	}
	log.Printf("console: fleet drain %s/%s: draining since %s, %d records to move", fleet, label, time.Unix(0, since).UTC().Format(time.RFC3339Nano), len(plan))
	for i := range v.Boxes {
		if v.Boxes[i].Label == label {
			v.Boxes[i].Draining = true
		}
	}
	if err := s.reconcileReplicaFleet(ctx, fleet, v, now); err != nil {
		jobFailed(ctx, err)
		log.Printf("console: replica placement %s: %v", fleet, err)
	}
	moved := s.writeRelabels(ctx, fleet, plan, now)
	if moved < len(plan) {
		log.Printf("console: fleet drain %s/%s: moved %d of %d records; the relabel worker moves the rest", fleet, label, moved, len(plan))
	}
	return nil, since, nil
}

// trashRetired reports whether the boxes have retired app's routes because
// it is in the Trash: release.TrashRetired, the one rule the departure scan
// shares (#1192), asked of the same bucket with s.cfg.ReleasePub. An
// unreadable marker or flag is an error, which the caller treats as "still
// served".
func (s *Server) trashRetired(ctx context.Context, sqid, app string) (bool, error) {
	return release.TrashRetired(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid, app)
}

// The values of `carlos fleets ls`'s labels_paused: absent when the fleet
// is not paused, fleetLabelsPaused when a box of a fleet with labels
// reports a release below the floor, fleetLabelsUnknown when some box's
// report could not be read and no readable one pauses the fleet.
const (
	fleetLabelsPaused  = "paused"
	fleetLabelsUnknown = "unknown"
)

// labelsPausedFor is `carlos fleets ls`'s LABELS PAUSED: labelsPausedBy of
// fleet's active boxes and their heartbeats. Only a fleet some box of which
// the console ever named on a record has labels, so only such a fleet's
// heartbeats are read. A listing that fails or is not whole, or an active
// box with no report in it (joinBeats' unheard: attached and never heard
// from, or silent past the listing's horizon), is never "not paused": it
// is fleetLabelsUnknown unless a report it did read pauses the fleet
// (branch review R1, P2-1). err is the reason, for the log.
func (s *Server) labelsPausedFor(ctx context.Context, fleet string, boxes []registry.FleetBox) (string, error) {
	var v fleetView
	for _, b := range boxes {
		if b.Status == "active" {
			v.Boxes = append(v.Boxes, fleetBoxViewOf(b))
		}
	}
	if !v.labelled() {
		return "", nil
	}
	if s.cfg.Releases == nil {
		return fleetLabelsUnknown, errors.New("no release store configured")
	}
	hbs, complete, err := s.loadBoxes(ctx, s.cfg.Releases, "fleets/"+fleet+"/")
	if err != nil {
		return fleetLabelsUnknown, err
	}
	unheard := joinBeats(v.Boxes, hbs, time.Now())
	if box, _ := v.labelsPausedBy(); box != "" {
		return fleetLabelsPaused, nil
	}
	if !complete {
		return fleetLabelsUnknown, errors.New("the heartbeat listing was not read whole")
	}
	if unheard {
		return fleetLabelsUnknown, errors.New("an active box has no report")
	}
	return "", nil
}

// msgDrainStrandsApps is the drain's refusal when some record of the box
// has nowhere to go: apps names their apps. Nothing was changed.
func msgDrainStrandsApps(fleet, label string, apps []string) string {
	return fmt.Sprintf("cannot drain %s/%s. no other box can take the instances of %s yet. nothing changed",
		fleet, label, strings.Join(apps, ", "))
}

// msgDetachNotDrained is both detach doors' refusal of a box that may
// still hold instances, leases or unsynced data.
func msgDetachNotDrained(fleet, label string) string {
	return fmt.Sprintf("%s/%s has run instances, so it is detached only once its machine is gone. drain it first with carlos fleets drain %s %s. once the machine is terminated, detach it with carlos fleets detach-box --terminated %s %s",
		fleet, label, fleet, label, fleet, label)
}

// msgDetachNotDrainedPage is msgDetachNotDrained for the fleet page, whose
// form confirms the termination with its checkbox.
func msgDetachNotDrainedPage(fleet, label string) string {
	return fmt.Sprintf("%s/%s has run instances, so it is detached only once its machine is gone. Drain it first with carlos fleets drain %s %s. Once the machine is terminated, tick Machine terminated and detach it.",
		fleet, label, fleet, label)
}

// msgLabelsPaused is the drain's refusal on a fleet whose box placement is
// paused because box runs an older release than the floor.
func msgLabelsPaused(fleet, box, rel string) string {
	return fmt.Sprintf("box placement on %s is paused. %s runs %s, older than %s. update it, then try again",
		fleet, box, releaseOrUnknown(rel), release.FleetBoxLabelFloor)
}

// msgDrainBoxNotActive is the drain's refusal of a detached box.
func msgDrainBoxNotActive(fleet, label string) string {
	return fmt.Sprintf("%s/%s is detached. there is nothing to drain", fleet, label)
}

// claimFleetDrainUnsupportedMsg is the drain door's answer on a host-claim
// console, where no claim operation gates the record writes a drain makes.
const claimFleetDrainUnsupportedMsg = "carlos fleets drain is not available on this console"
