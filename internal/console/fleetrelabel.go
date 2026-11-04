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
// fleet, under the fleet's lock and from one loadFleetView:
//
//   - When the fleet has labels and one of its boxes reports a release
//     below release.FleetBoxLabelFloor, the pass logs an ERROR naming the
//     fleet, the box and the release and does nothing else for the fleet
//     (rule 8: paused). `carlos fleets ls` shows LABELS PAUSED from the
//     same test, labelsPausedBy.
//   - Otherwise, when the view was read whole: a record labelled to a box
//     that is draining, lost (no heartbeat for fleetBoxLostAfter) or no
//     longer an active box of the fleet moves to chooseDestination(rootfs,
//     its box) (rules 4 and 5). Moving needs no open activation gate
//     (controller ruling 1).
//   - And when the activation gate is open (labelActive): an unlabelled
//     record is labelled to the box its binding
//     (fleets/<f>/bindings/<host>.json) names, when that binding was
//     written for this record and the box is a valid destination. A record
//     with no such binding stays unlabelled: the console never picks a box
//     for an existing record, since a box that never served it would start
//     it empty (rule 6, controller ruling 5).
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
// the registry (draining_since). A draining box stays active, so it keeps
// its fleet access and can see its records leave. The worker finishes any
// move the drain could not make at once. The detach doors refuse a box the
// console ever named on a record unless the request confirms its machine
// is terminated (rule 5, detachHeld).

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
		v, err := s.loadFleetViewAt(ctx, f.Name, now)
		if err != nil {
			log.Printf("console: fleet relabel %s: view: %v", f.Name, err)
			jobFailed(ctx, err)
			unlock()
			continue
		}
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

// relabel is one planned label write: rec to box to, and why.
type relabel struct {
	rec    provision.Record
	to     string
	reason string
}

// relabelFleet is one fleet's pass, from v (read under the fleet's lock by
// the caller), as of now. moved counts the records written. err is a read
// that was not whole, which writes nothing; a write that fails is logged
// and the others still run.
func (s *Server) relabelFleet(ctx context.Context, fleet string, v fleetView, now time.Time) (moved int, err error) {
	if box, rel := v.labelsPausedBy(); box != "" {
		log.Printf("console: ERROR fleet %s: box %s reports release %s, below the label floor %s: relabelling is paused until it is updated",
			fleet, box, releaseOrUnknown(rel), release.FleetBoxLabelFloor)
		return 0, nil
	}
	if !v.Active {
		return 0, nil
	}
	var plan []relabel
	if v.labelActive() {
		first, err := s.planFirstLabelling(ctx, fleet, v)
		if err != nil {
			return 0, err
		}
		for _, p := range first {
			v.Load[p.to]++
		}
		plan = append(plan, first...)
	}
	for _, rec := range v.Records {
		if rec.ReplicaAssignment != nil || !fleetLabelsRecord(rec) || rec.FleetBox == "" {
			continue
		}
		reason := v.boxGone(rec.FleetBox, now)
		if reason == "" {
			continue
		}
		if !movable(rec) {
			log.Printf("console: fleet relabel %s: %s on %s (%s) is not a record the platform can move; left", fleet, rec.Host, rec.FleetBox, reason)
			continue
		}
		to := v.chooseDestination(rec.Runtime == provision.RuntimeRootfsV1, rec.FleetBox)
		if to == "" {
			log.Printf("console: fleet relabel %s: %s on %s (%s) has no box to move to; left", fleet, rec.Host, rec.FleetBox, reason)
			continue
		}
		v.Load[to]++
		v.Load[rec.FleetBox]--
		plan = append(plan, relabel{rec: rec, to: to, reason: reason})
	}
	return s.writeRelabels(ctx, fleet, plan, now), nil
}

// planFirstLabelling is the first labelling's plan: each unlabelled record
// whose binding names a valid destination, labelled there. A binding that
// cannot be read is an error, and the pass writes nothing.
func (s *Server) planFirstLabelling(ctx context.Context, fleet string, v fleetView) ([]relabel, error) {
	var plan []relabel
	for _, rec := range v.Records {
		if rec.ReplicaAssignment != nil || !fleetLabelsRecord(rec) || rec.FleetBox != "" || !movable(rec) {
			continue
		}
		b, ok, err := s.readFleetBinding(ctx, fleet, rec.Host)
		if err != nil {
			return nil, fmt.Errorf("binding of %s: %w", rec.Host, err)
		}
		// The binding must be this record's: written by a box of this
		// fleet, for this host, after the record was created (a binding
		// left by an earlier record at the same host names a box that
		// served other data).
		if !ok || b.Fleet != fleet || b.Host != rec.Host || b.BoundAt < rec.CreatedAt.UnixMilli() {
			continue
		}
		if !v.validDestination(b.Box, rec.Runtime == provision.RuntimeRootfsV1) {
			continue
		}
		plan = append(plan, relabel{rec: rec, to: b.Box, reason: "binding"})
	}
	return plan, nil
}

// writeRelabels makes plan's writes, each marking its box labelled first,
// and answers how many records were written.
func (s *Server) writeRelabels(ctx context.Context, fleet string, plan []relabel, now time.Time) int {
	if len(plan) == 0 {
		return 0
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		log.Printf("console: fleet relabel %s: registry: %v", fleet, err)
		jobFailed(ctx, err)
		return 0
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
			log.Printf("console: fleet relabel %s: %s from %s to %s (%s)", fleet, p.rec.Host, boxOrNone(p.rec.FleetBox), p.to, p.reason)
		}
	}
	return moved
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
	if !v.labelled() {
		return "", ""
	}
	for _, b := range v.Boxes {
		if !b.LastSeen.IsZero() && !b.AtLabelFloor {
			return b.Label, b.Release
		}
	}
	return "", ""
}

// fleetBinding is the part of a box's binding object (internal/host's
// FleetBinding, written by the box that won the host's lease) the first
// labelling reads.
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
// runs it), when the platform cannot move it (movable), or when no other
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
	reg, err := s.openPassRegistry()
	if err != nil {
		return nil, err
	}
	var managedReady *managedBox
	f, e := reg.GetFleet(fleet)
	if e != nil {
		return nil, e
	}
	if f != nil && f.Managed {
		_, boxes, e := s.store.ManagedFleet(ctx, f.Account, fleet)
		if e != nil {
			return nil, e
		}
		ready := false
		for _, b := range boxes {
			if b.Label == label && b.State == "ready" {
				ready = true
				managedReady = &b
			}
		}
		if !ready {
			return nil, errManagedJoiningDrain
		}
	}

	box, err := findFleetBox(reg, fleet, label)
	if err != nil {
		return nil, err
	}
	if box == nil || box.Status != "active" {
		return nil, errFleetBoxNotActive
	}
	v, err := s.loadFleetView(ctx, fleet)
	if err != nil {
		return nil, err
	}
	if b, rel := v.labelsPausedBy(); b != "" {
		return nil, &fleetPausedError{fleet: fleet, box: b, rel: rel}
	}
	recs := v.Records
	if len(v.Boxes) < 2 {
		// A one-box fleet's view reads no inventory: read it here, so the
		// refusal can name what has nowhere to go.
		var complete bool
		recs, _, complete, err = s.fleetInventoryFor(ctx, fleet)
		if err != nil {
			return nil, err
		}
		if !complete {
			return nil, errFleetDrainIncomplete
		}
	} else if !v.Active {
		return nil, errFleetDrainIncomplete
	}
	strand := map[string]bool{}
	var plan []relabel
	for _, rec := range recs {
		if rec.ReplicaAssignment != nil {
			continue
		}
		if !fleetLabelsRecord(rec) || (rec.FleetBox != "" && rec.FleetBox != label) {
			continue
		}
		if rec.FleetBox == "" || !movable(rec) {
			strand[rec.App] = true
			continue
		}
		to := v.chooseDestination(rec.Runtime == provision.RuntimeRootfsV1, label)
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
		return stuck, nil
	}
	now := time.Now()
	if managedReady != nil {
		if err := s.finishManagedDrain(ctx, *managedReady, now); err != nil {
			return nil, err
		}
	}
	since, err := reg.SetFleetBoxDraining(fleet, label, now.UnixNano())
	if err != nil {
		return nil, err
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
	return nil, nil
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
