package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// Lost-box confirmation (managed fleets 2c-lite Task 7, Paul's rule 18).
//
// A ready box that stops reporting is only suspected: the relabel pass
// stamps Lost when the fleet's heartbeat listing was read whole and the
// box's newest heartbeat is older than fleetBoxLostAfter (noteManagedLost),
// and the orphan sweep stamps it when it sees the box's machine terminated
// or missing (noteManagedLostFromSweep). A suspicion never revokes or
// terminates anything (C08). The worker then looks up the box's exact
// persisted cloud ID (stepManagedLost): only that machine observed
// terminated with the box's identity tags confirms the loss. NotFound is
// no proof here, since no terminate was ever attempted (rule 4): the box
// holds its quota until a system operator confirms it is gone after a
// fresh lookup (carlos system managed-fleets confirm-gone). A heartbeat
// newer than the stamp clears an unconfirmed suspicion.
//
// A confirmed box is drained in the registry and given a removal (lost, or
// the stopped removal it had, resumed) with TerminationConfirmed, so the
// existing cleanup revokes its token and detaches it with no Terminate.
// Before that it moves its own labelled records (stepManagedLostMove), so
// recovery works on a fleet with one survivor, where the relabel pass's
// two-box gate would read nothing: the view is read only while a
// confirmed box still exists.

// What the exact lookup of a suspected box last showed (managedLost.Evidence).
const (
	managedLostRunning          = "running"
	managedLostStopped          = "stopped"
	managedLostShuttingDown     = "shutting_down"
	managedLostTerminated       = "terminated"
	managedLostNotFound         = "not_found"
	managedLostLookupFailed     = "lookup_failed"
	managedLostIdentityMismatch = "identity_mismatch"
	managedLostOperator         = "operator"
)

// managedLostByConsole is ConfirmedBy for a loss the console confirmed on
// its own evidence; an operator's confirmation names the operator.
const managedLostByConsole = "console"

// Approved copy (2c-lite C34-C39, C55; C34 found-missing opening).
const (
	managedNoteLostChecking  = "not reporting since %s UTC. the console is checking its machine"
	managedNoteLostRunning   = "not reporting since %s UTC. its machine is still running. its instances move to the fleet's other boxes. the box is kept"
	managedNoteLostStopped   = "not reporting since %s UTC. its machine is stopped. its instances move to the fleet's other boxes. the box is kept"
	managedNoteLostConfirmed = "its machine was terminated outside the console. its instances move to the fleet's other boxes. add a box to restore capacity with carlos fleets boxes add --boxes 1 %s"
	managedNoteLostNotFound  = "not reporting since %s UTC and its machine cannot be found. it still counts toward your box limit until an operator confirms it is gone"
	managedNoteLostOperator  = "an operator confirmed its machine is gone. add a box to restore capacity with carlos fleets boxes add --boxes 1 %s"
	managedNoteLostNoBox     = "its machine is gone. its instances wait for another box. add one with carlos fleets boxes add --boxes 1 %s"
	// managedNoteLostFoundMissing replaces the opening managedNoteLostSince
	// of a note when the console has no heartbeat time for the box (the
	// orphan sweep, not a silent heartbeat, noticed it, or it never
	// reported), so the time shown is when the console noticed it.
	managedNoteLostFoundMissing = "found missing at %s UTC."
	managedNoteLostSince        = "not reporting since %s UTC."
)

// Approved copy (2c-lite C47, C47b, C48, C54).
const (
	msgManagedConfirmNotWaiting = "%s/%s is not waiting for an operator. nothing changed"
	msgManagedConfirmReporting  = "%s/%s is reporting again, so it is not waiting for an operator. it is no longer marked lost"
	msgManagedConfirmed         = "confirmed. %s/%s is being removed"
	msgManagedConfirmUnchecked  = "could not check the machine of %s/%s. nothing changed. try again"
)

// managedLostFailedSteps is the delay after the first, second and third
// failed lookup of a suspicion; later failures wait an hour.
var managedLostFailedSteps = []time.Duration{2 * time.Minute, 5 * time.Minute, 10 * time.Minute}

// managedLostDelay is the delay before the next exact lookup of a suspected
// box whose last lookup showed evidence, lookups being how many lookups the
// suspicion has made, that one included: a machine shutting down is looked
// at again in two minutes, a running or stopped one every half hour (each
// time with one heartbeat read that can clear a false suspicion), a failed
// lookup after 2, 5 and 10 minutes then hourly (counted from the
// suspicion's first lookup, so a failure after earlier answers waits the
// hour), and a machine whose tags differ hourly. not_found is never looked
// up again: it waits for an operator.
func managedLostDelay(evidence string, lookups int) time.Duration {
	switch evidence {
	case managedLostShuttingDown:
		return 2 * time.Minute
	case managedLostRunning, managedLostStopped:
		return 30 * time.Minute
	case managedLostLookupFailed:
		if lookups >= 1 && lookups <= len(managedLostFailedSteps) {
			return managedLostFailedSteps[lookups-1]
		}
	}
	return time.Hour
}

// managedWithLost is b with a copy of its loss stamp edited (next := b
// shares the pointer, and the store compares before with after).
func managedWithLost(b managedBox, edit func(*managedLost)) managedBox {
	l := *b.Lost
	edit(&l)
	b.Lost = &l
	return b
}

// managedSuspectable reports whether b may gain a loss stamp: a ready box
// with none, and no removal or only a stopped one (an active removal is
// already taking the box out, and reads its own heartbeats).
func managedSuspectable(b managedBox) bool {
	return b.State == "ready" && b.Lost == nil && (b.Removal == nil || b.Removal.Stopped != "")
}

// noteManagedLost is the relabel pass's suspicion of fleet's ready boxes
// from v, the view it read under the fleet's lock, as of now. Only a view
// whose heartbeat listing was read whole (HeartbeatsWhole) says anything:
// then a box whose newest heartbeat is older than fleetBoxLostAfter, or
// that has none, is stamped and the worker woken, and a box whose
// unconfirmed stamp is older than a fresh heartbeat is cleared. The age is
// read from the heartbeat itself, not boxGone, which answers "draining"
// first for a box whose removal stopped. It reads one SQL query and no
// store object; a one-box fleet's view lists no heartbeats, so it is never
// suspected here.
func (s *Server) noteManagedLost(ctx context.Context, fleet string, v fleetView, now time.Time) {
	if s.cfg.HostClaim || !v.HeartbeatsWhole {
		return
	}
	boxes, err := managedLoadBoxes(ctx, s.store.db, `WHERE fleet=? AND state='ready'`, fleet)
	if err != nil {
		log.Printf("console: managed lost %s: read boxes: %v", fleet, err)
		jobFailed(ctx, err)
		return
	}
	seen := make(map[string]time.Time, len(v.Boxes))
	active := make(map[string]bool, len(v.Boxes))
	for _, vb := range v.Boxes {
		active[vb.Label], seen[vb.Label] = true, vb.LastSeen
	}
	for _, b := range boxes {
		if !active[b.Label] {
			continue
		}
		last := seen[b.Label]
		silent := last.IsZero() || now.Sub(last) > fleetBoxLostAfter
		switch {
		case silent && managedSuspectable(b):
			next := b
			next.Lost = &managedLost{Since: now, LastSeen: last}
			next.NextCleanupAt = time.Time{}
			if err := s.saveManagedBox(ctx, b, next, now); err != nil {
				log.Printf("console: managed lost %s/%s: stamp: %v", b.Fleet, b.Label, err)
				jobFailed(ctx, err)
				continue
			}
			log.Printf("console: managed lost %s/%s: no heartbeat since %s", b.Fleet, b.Label, managedLostSeen(last))
			s.wakeManagedFleets()
		case !silent && b.Lost != nil && b.Lost.ConfirmedAt.IsZero() && last.After(b.Lost.Since):
			if err := s.clearManagedLost(ctx, b, now); err != nil {
				log.Printf("console: managed lost %s/%s: clear: %v", b.Fleet, b.Label, err)
				jobFailed(ctx, err)
			}
		}
	}
}

// managedLostSeen is a heartbeat time for the O04 log; "never" for none.
func managedLostSeen(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format(time.RFC3339)
}

// clearManagedLost drops b's unconfirmed loss stamp: the box reported
// after it was suspected. An active removal's NextCleanupAt is kept.
func (s *Server) clearManagedLost(ctx context.Context, b managedBox, now time.Time) error {
	next := b
	next.Lost = nil
	// An active removal owns the schedule (its once-a-minute reads); only a
	// loss's own schedule is dropped.
	if b.Removal == nil || b.Removal.Stopped != "" {
		next.NextCleanupAt = time.Time{}
	}
	if err := s.saveManagedBox(ctx, b, next, now); err != nil {
		return err
	}
	log.Printf("console: managed lost %s/%s: reporting again", b.Fleet, b.Label)
	return nil
}

// noteManagedLostFromSweep is the orphan sweep's suspicion (managed fleets
// 2c-lite Task 8): a live_but_terminated or live_but_missing finding on b.
// Under b's fleet lock it stamps a ready box that has no loss stamp and no
// active removal, with no evidence (the worker's exact lookup still
// decides), and wakes the worker. It is the only SQL a finding causes and
// the only suspicion path for a one-box fleet.
func (s *Server) noteManagedLostFromSweep(ctx context.Context, b managedBox, now time.Time) {
	if s.cfg.HostClaim {
		return
	}
	defer s.lockFleet(b.Fleet)()
	cur, err := s.loadManagedBox(ctx, b)
	if err != nil {
		log.Printf("console: managed lost %s/%s: sweep finding: read box: %v", b.Fleet, b.Label, err)
		jobFailed(ctx, err)
		return
	}
	b = cur
	if !managedSuspectable(b) {
		return
	}
	next := b
	next.Lost = &managedLost{Since: now}
	next.NextCleanupAt = time.Time{}
	if err = s.saveManagedBox(ctx, b, next, now); err != nil {
		log.Printf("console: managed lost %s/%s: sweep finding: stamp: %v", b.Fleet, b.Label, err)
		jobFailed(ctx, err)
		return
	}
	log.Printf("console: managed lost %s/%s: the orphan sweep found machine %s gone; checking it", b.Fleet, b.Label, b.CloudID)
	s.wakeManagedFleets()
}

// stepManagedLost is a suspected ready box's step (an unconfirmed loss
// stamp, no active removal): one exact Lookup of its persisted cloud ID
// outside the lock. That machine terminated with the box's identity tags
// confirms the loss (confirmManagedGoneHeld). Running or stopped sends
// nothing: one heartbeat read clears the stamp when the box reported after
// it; otherwise the next lookup is half an hour away. NotFound is held for
// an operator (no terminate was attempted, rule 4), and is never looked up
// again; any other answer is ambiguity on managedLostDelay's schedule.
func (s *Server) stepManagedLost(ctx context.Context, b managedBox, now time.Time) error {
	if s.cfg.HostClaim {
		return errManagedHostClaim
	}
	l := b.Lost
	if b.State != "ready" || l == nil || !l.ConfirmedAt.IsZero() || l.Evidence == managedLostNotFound {
		return errManagedWorker
	}
	var exact compute.Instance
	lookupErr := errors.New("managed lost: no provider configured")
	if s.cfg.ManagedCompute != nil && b.CloudID != "" {
		if err := s.managedOutsideLock(ctx, b, func(c context.Context) { exact, lookupErr = s.cfg.ManagedCompute.Lookup(c, b.Region, b.CloudID) }); err != nil {
			return err
		}
	}
	evidence := managedLostLookupFailed
	switch {
	case b.CloudID == "":
		evidence = managedLostIdentityMismatch
	case errors.Is(lookupErr, os.ErrNotExist):
		evidence = managedLostNotFound
	case lookupErr != nil:
	case exact.CloudID != b.CloudID || !managedInstanceMatches(b, exact):
		evidence = managedLostIdentityMismatch
	case exact.State == compute.StateTerminated:
		log.Printf("console: managed lost %s/%s: machine %s is %s", b.Fleet, b.Label, b.CloudID, managedLostTerminated)
		err := s.confirmManagedGoneHeld(ctx, b, managedLostByConsole, now)
		if err != nil {
			// Retried on the failed lookup's schedule, so a registry that
			// will not take the drain costs no lookup every pass.
			next := managedWithLost(b, func(n *managedLost) { n.Evidence, n.Lookups = managedLostTerminated, l.Lookups+1 })
			next.NextCleanupAt = now.Add(managedLostDelay(managedLostLookupFailed, l.Lookups+1))
			if serr := s.saveManagedBox(ctx, b, next, now); serr != nil {
				log.Printf("console: managed lost %s/%s: schedule the next check: %v", b.Fleet, b.Label, serr)
			}
		}
		return err
	case exact.State == compute.StateShuttingDown:
		evidence = managedLostShuttingDown
	case exact.State == compute.StateStopped:
		evidence = managedLostStopped
	case exact.State == compute.StateRunning, exact.State == compute.StatePending, exact.State == compute.StateStopping:
		evidence = managedLostRunning
	}
	if evidence == managedLostRunning || evidence == managedLostStopped {
		reported := false
		if err := s.managedOutsideLock(ctx, b, func(c context.Context) { reported = s.managedReportedSince(c, b, l.Since) }); err != nil {
			return err
		}
		if reported {
			return s.clearManagedLost(ctx, b, now)
		}
	}
	lookups := l.Lookups
	if b.CloudID != "" && s.cfg.ManagedCompute != nil {
		lookups++
	}
	next := managedWithLost(b, func(n *managedLost) { n.Evidence, n.Lookups = evidence, lookups })
	next.NextCleanupAt = now.Add(managedLostDelay(evidence, lookups))
	if evidence == managedLostNotFound {
		next.NextCleanupAt = time.Time{}
	}
	if err := s.saveManagedBox(ctx, b, next, now); err != nil {
		return err
	}
	if evidence != l.Evidence {
		log.Printf("console: managed lost %s/%s: machine %s is %s", b.Fleet, b.Label, b.CloudID, evidence)
	}
	return nil
}

// managedReportedSince reads b's heartbeat once (the call alone; callers
// run it outside the lock) and reports whether it is newer than since. A
// missing or unreadable heartbeat clears nothing.
func (s *Server) managedReportedSince(ctx context.Context, b managedBox, since time.Time) bool {
	beat, err := s.managedHeartbeat(ctx, b.Fleet, b.Label)
	return err == nil && beat != nil && beat.GeneratedAt.After(since)
}

// confirmManagedGoneHeld records that b's machine is gone, by "console"
// (its exact ID observed terminated with its tags) or an operator's
// address; the caller holds lockFleet. The box is drained in the registry
// first (SetFleetBoxDraining keeps an existing start, so a stopped
// removal's start survives), then one CAS gives it a removal (a new lost
// one from that drain, or its own removal kept with Stopped cleared), the
// confirmation and TerminationConfirmed. The box stays ready: its records
// move (stepManagedLostMove) before anything is revoked or detached.
func (s *Server) confirmManagedGoneHeld(ctx context.Context, b managedBox, by string, now time.Time) error {
	return s.confirmManagedGoneSeen(ctx, b, by, time.Time{}, now)
}

// confirmManagedGoneSeen is confirmManagedGoneHeld for an operator whose
// fresh heartbeat read found a report newer than the stamp but silent now
// (seen, its time): the confirming write moves Lost.Since and LastSeen to
// it, so the stamp says when the box last reported. A zero seen keeps them.
func (s *Server) confirmManagedGoneSeen(ctx context.Context, b managedBox, by string, seen, now time.Time) error {
	if s.cfg.HostClaim {
		return errManagedHostClaim
	}
	if b.State != "ready" || b.Lost == nil || !b.Lost.ConfirmedAt.IsZero() || by == "" {
		return errManagedWorker
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return err
	}
	since, err := reg.SetFleetBoxDraining(b.Fleet, b.Label, now.UnixNano())
	if err != nil {
		return err
	}
	next := b
	switch {
	case b.Removal == nil:
		next.Removal = &managedRemoval{Reason: managedRemovalLost, RequestedAt: now, By: by, DrainStart: since}
	case b.Removal.DrainStart != since:
		// Never expected: no door clears a removal's drain (Task 5 carry).
		log.Printf("console: ERROR managed lost %s/%s: the removal's drain %d differs from the registry's %d; the loss cannot be confirmed", b.Fleet, b.Label, b.Removal.DrainStart, since)
		return errManagedRemoveDrain
	default:
		next = managedWithRemoval(b, func(r *managedRemoval) { r.Stopped, r.StoppedAt = "", time.Time{} })
	}
	evidence := managedLostTerminated
	if by != managedLostByConsole {
		evidence = managedLostOperator
	}
	next = managedWithLost(next, func(l *managedLost) {
		l.Evidence, l.ConfirmedBy, l.ConfirmedAt = evidence, by, now
		l.Lookups++
		if seen.After(l.Since) && by != managedLostByConsole {
			l.Since, l.LastSeen = seen, seen
		}
	})
	next.TerminationConfirmed = true
	// The removal owns the drain from here, as beginManagedRemovalHeld's
	// does: the enrolment drain's clear never runs for this box.
	next.DrainClearCompleted = true
	next.NextCleanupAt = time.Time{}
	if err = s.saveManagedBox(ctx, b, next, now); err != nil {
		return err
	}
	log.Printf("console: managed lost %s/%s: confirmed gone by %s", b.Fleet, b.Label, by)
	s.wakeManagedFleets()
	return nil
}

// stepManagedLostMove is a confirmed lost box's step, while it is still
// ready: under the fleet's lock (the worker step's) it reads the fleet's
// view whole (loadFleetViewRequiredAt with requireComplete, which reads
// the heartbeats, the deployment's listing and the inventory even for one
// active box; the dead box is active and draining there, so it is never a
// destination) and moves every non-replica record labelled to the box
// that has a destination (relabelPlan, as the relabel pass would, the
// pause by another box counting as no destination; records the platform
// cannot move are left and do not count). Only when the view was whole and
// every movable record naming the box was written does one CAS drain it to
// terminating; the existing cleanup then revokes, deletes ready.json and
// detaches with no Terminate (TerminationConfirmed). Otherwise the next
// attempt follows managedConfirmDelay by MoveChecks and NoBox says how
// many records had nowhere to go. A restart repeats the step: moved
// records no longer name the box.
func (s *Server) stepManagedLostMove(ctx context.Context, b managedBox, now time.Time) error {
	if s.cfg.HostClaim {
		return errManagedHostClaim
	}
	if b.State != "ready" || b.Lost == nil || b.Lost.ConfirmedAt.IsZero() || b.Removal == nil || !b.TerminationConfirmed {
		return errManagedWorker
	}
	whole, naming, planned, moved := false, 0, 0, 0
	if s.cfg.Releases != nil && s.cfg.Registry != "" {
		ctx = withAppPolicyMemo(withWriteMemo(ctx))
		v, err := s.loadFleetViewRequiredAt(ctx, b.Fleet, now, true)
		if err != nil {
			log.Printf("console: managed lost %s/%s: view: %v", b.Fleet, b.Label, err)
		} else {
			whole = v.Complete
			plan, unmovable := s.relabelPlan(ctx, b.Fleet, v, now, b.Label)
			// A record the platform cannot move (a unit, an HA or demo
			// record, an unverifiable manifest) never holds the detach: it
			// is left on the box, as a detach on main leaves it.
			naming = managedLostNaming(v.Records, b.Label) - unmovable
			if unmovable > 0 {
				log.Printf("console: managed lost %s/%s: %d records the platform cannot move are left on the box", b.Fleet, b.Label, unmovable)
			}
			planned = len(plan)
			moved = s.writeRelabels(ctx, b.Fleet, plan, now)
		}
	}
	noBox := b.Lost.NoBox
	if whole {
		noBox = naming - planned
	}
	if whole && moved == naming {
		next := managedWithRemoval(b, func(r *managedRemoval) { r.DrainedAt = now })
		next = managedWithLost(next, func(l *managedLost) { l.NoBox = 0 })
		next.State = "terminating"
		next.NextCleanupAt = time.Time{}
		if err := s.saveManagedBox(ctx, b, next, now); err != nil {
			return err
		}
		log.Printf("console: managed lost %s/%s: moved %d of %d records, %d have no box to move to", b.Fleet, b.Label, moved, naming, 0)
		return nil
	}
	next := managedWithRemoval(b, func(r *managedRemoval) { r.MoveChecks++ })
	next = managedWithLost(next, func(l *managedLost) { l.NoBox = noBox })
	next.NextCleanupAt = now.Add(managedConfirmDelay(b.Removal.MoveChecks))
	if err := s.saveManagedBox(ctx, b, next, now); err != nil {
		return err
	}
	if whole {
		log.Printf("console: managed lost %s/%s: moved %d of %d records, %d have no box to move to", b.Fleet, b.Label, moved, naming, noBox)
	} else {
		log.Printf("console: managed lost %s/%s: the fleet was not read whole; moved %d records, holding the detach", b.Fleet, b.Label, moved)
	}
	return nil
}

// managedLostGuard is AdvanceManagedBox's loss rules. Lost.Since never
// changes while the stamp is set, except forward in an operator's
// confirming write; a confirmation's evidence is terminated (by the
// console) or operator; a stamp is cleared only while it is
// unconfirmed; ConfirmedAt (with ConfirmedBy and the evidence) is set
// once; operator evidence needs ConfirmedBy; a new stamp lands only on a
// ready row; and a ready row is TerminationConfirmed only with a confirmed
// loss. The prior stamp is read from the stored bytes the CAS compares.
func managedLostGuard(before, after managedBox) error {
	prior := before.Lost
	if before.storedLaunch != "" {
		var stored struct {
			Lost *managedLost `json:"lost"`
		}
		if err := json.Unmarshal([]byte(before.storedLaunch), &stored); err != nil {
			return err
		}
		prior = stored.Lost
	}
	l := after.Lost
	switch {
	case prior != nil && l == nil && !prior.ConfirmedAt.IsZero():
		return errors.New("managed confirmed loss is never cleared")
	case prior != nil && l != nil && !prior.Since.Equal(l.Since) && !(prior.ConfirmedAt.IsZero() && !l.ConfirmedAt.IsZero() && l.Evidence == managedLostOperator && l.Since.After(prior.Since)):
		// Only an operator's confirming write moves it, and only forward
		// (to a report newer than the stamp, silent now).
		return errors.New("managed loss stamp time is immutable")
	case prior != nil && l != nil && !prior.ConfirmedAt.IsZero() && (!prior.ConfirmedAt.Equal(l.ConfirmedAt) || prior.ConfirmedBy != l.ConfirmedBy || prior.Evidence != l.Evidence):
		return errors.New("managed loss confirmation is recorded once")
	case prior == nil && l != nil && before.State != "ready":
		return errors.New("managed loss is stamped only on a ready box")
	case l != nil && l.Since.IsZero():
		return errors.New("managed loss stamp needs a time")
	case l != nil && l.ConfirmedAt.IsZero() && l.ConfirmedBy != "":
		return errors.New("managed loss confirmer needs a confirmation time")
	case l != nil && l.Evidence == managedLostOperator && (l.ConfirmedBy == "" || l.ConfirmedBy == managedLostByConsole):
		return errors.New("managed loss operator evidence needs an operator")
	case l != nil && !l.ConfirmedAt.IsZero() && (l.Evidence != managedLostTerminated && l.Evidence != managedLostOperator || (l.ConfirmedBy == managedLostByConsole) != (l.Evidence == managedLostTerminated)):
		return errors.New("managed loss is confirmed only on observed termination by the console or by an operator")
	case after.State == "ready" && after.TerminationConfirmed && (l == nil || l.ConfirmedAt.IsZero()):
		return errors.New("managed ready box is confirmed terminated only by a confirmed loss")
	}
	return nil
}

// managedLostNote is show's sentence for a box with a loss stamp: the
// confirmation (by the console, by an operator, or with records still
// waiting for a box), or what the last lookup showed and since when the
// box has not reported. An operator's address is never shown.
func managedLostNote(b managedBox) string {
	l := b.Lost
	if b.State == "terminated" {
		return managedNoteRemoved
	}
	if !l.ConfirmedAt.IsZero() {
		switch {
		case l.NoBox > 0 && b.State == "ready":
			return fmt.Sprintf(managedNoteLostNoBox, b.Fleet)
		case l.ConfirmedBy == managedLostByConsole:
			return fmt.Sprintf(managedNoteLostConfirmed, b.Fleet)
		}
		return fmt.Sprintf(managedNoteLostOperator, b.Fleet)
	}
	seen := l.LastSeen
	if seen.IsZero() {
		seen = l.Since
	}
	at := seen.UTC().Format("2006-01-02 15:04")
	var note string
	switch l.Evidence {
	case managedLostRunning:
		note = fmt.Sprintf(managedNoteLostRunning, at)
	case managedLostStopped:
		note = fmt.Sprintf(managedNoteLostStopped, at)
	case managedLostNotFound:
		note = fmt.Sprintf(managedNoteLostNotFound, at)
	default:
		note = fmt.Sprintf(managedNoteLostChecking, at)
	}
	// Only the exact opening changes; C38, which goes on "UTC and its
	// machine cannot be found", keeps its own.
	if since := fmt.Sprintf(managedNoteLostSince, at); l.LastSeen.IsZero() && strings.HasPrefix(note, since) {
		note = fmt.Sprintf(managedNoteLostFoundMissing, at) + strings.TrimPrefix(note, since)
	}
	return note
}

// confirmGoneBeforeLock runs in the confirm-gone door after its fresh
// evidence and before it takes the fleet lock. Test-only
// (TestManagedLostOperatorConfirm); nil in production.
var confirmGoneBeforeLock func()

// managedAwaitsOperator reports whether b is the one kind of box
// confirm-gone acts on: ready, its machine not found and unconfirmed.
func managedAwaitsOperator(b managedBox) bool {
	return b.State == "ready" && b.Lost != nil && b.Lost.Evidence == managedLostNotFound && b.Lost.ConfirmedAt.IsZero()
}

// handleAPISystemManagedConfirmGone is POST /api/cli/system/managed-fleets/
// confirm-gone (carlos system managed-fleets confirm-gone, a configured
// system operator only; decision D1, Paul's rule 18). Its body is exactly
// {"fleet","label"}, and accept_no_saved_copy on the retry that names the
// instances savedCopyGate listed. It acts only on a box waiting for an operator (its
// machine not found) and only on fresh evidence read before the fleet
// lock: one exact Lookup and one heartbeat read. A heartbeat fresh now
// (within fleetBoxLostAfter) clears the unconfirmed stamp under the lock
// and refuses (C47b once cleared; C47 if the clear failed). Otherwise the Lookup must answer NotFound, or
// terminated with the box's tags; a report newer than the stamp but silent
// now moves the stamp to it in the confirming write. Under the lock the
// box must still be the one it read; then the loss is confirmed in the
// operator's name and audited.
func (s *Server) handleAPISystemManagedConfirmGone(w http.ResponseWriter, r *http.Request) {
	if !s.managedOperator(w, r) {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, errManagedHostClaim.Error())
		return
	}
	var in struct {
		Fleet  string          `json:"fleet"`
		Label  string          `json:"label"`
		Accept acceptedUnsaved `json:"accept_no_saved_copy"`
	}
	if !readManagedJSONLimit(w, r, &in, acceptBodyLimit) {
		return
	}
	if !registry.ValidTunnelName(in.Fleet) || !registry.ValidTunnelName(in.Label) {
		jsonError(w, http.StatusBadRequest, "invalid managed fleet request")
		return
	}
	p, _ := principalFrom(r.Context())
	ctx := r.Context()
	notWaiting := func() {
		jsonError(w, http.StatusConflict, fmt.Sprintf(msgManagedConfirmNotWaiting, in.Fleet, in.Label))
	}
	unchecked := func() {
		jsonError(w, http.StatusServiceUnavailable, fmt.Sprintf(msgManagedConfirmUnchecked, in.Fleet, in.Label))
	}
	found, err := managedLoadBoxes(ctx, s.store.db, `WHERE fleet=? AND label=?`, in.Fleet, in.Label)
	if err != nil {
		log.Printf("console: managed confirm-gone %s/%s: %v", in.Fleet, in.Label, err)
		unchecked()
		return
	}
	if len(found) != 1 || !managedAwaitsOperator(found[0]) {
		notWaiting()
		return
	}
	b := found[0]
	if s.cfg.ManagedCompute == nil || b.CloudID == "" {
		unchecked()
		return
	}
	// Fresh evidence first, outside the fleet lock: provider and store
	// calls never run under it.
	call, cancel := context.WithTimeout(ctx, managedCallTimeout)
	exact, lookupErr := s.cfg.ManagedCompute.Lookup(call, b.Region, b.CloudID)
	beat, beatErr := s.managedHeartbeat(call, b.Fleet, b.Label)
	cancel()
	now := s.managedClockNow()
	absent := errors.Is(lookupErr, os.ErrNotExist)
	if beatErr != nil && !errors.Is(beatErr, os.ErrNotExist) {
		log.Printf("console: managed confirm-gone %s/%s: heartbeat: %v", in.Fleet, in.Label, beatErr)
		unchecked()
		return
	}
	var seen time.Time
	if beatErr == nil && beat != nil {
		seen = beat.GeneratedAt
	}
	// The heartbeat is judged by whether the box is silent now, as the
	// relabel pass judges it: one fresh now clears the unconfirmed stamp
	// (the box is reporting) and confirms nothing.
	fresh := !seen.IsZero() && now.Sub(seen) <= fleetBoxLostAfter
	if !fresh && lookupErr != nil && !absent {
		log.Printf("console: managed confirm-gone %s/%s: lookup: %v", in.Fleet, in.Label, lookupErr)
		unchecked()
		return
	}
	terminated := lookupErr == nil && exact.CloudID == b.CloudID && managedInstanceMatches(b, exact) && exact.State == compute.StateTerminated
	if !fresh && !absent && !terminated {
		notWaiting()
		return
	}
	if confirmGoneBeforeLock != nil {
		confirmGoneBeforeLock()
	}
	unlock := s.lockFleet(b.Fleet)
	current, err := s.loadManagedBox(ctx, b)
	if err == nil && (!managedAwaitsOperator(current) || !current.Lost.Since.Equal(b.Lost.Since)) {
		unlock()
		notWaiting()
		return
	}
	if err == nil && fresh {
		if err = s.clearManagedLost(ctx, current, now); err != nil {
			log.Printf("console: managed confirm-gone %s/%s: clear: %v", in.Fleet, in.Label, err)
			unlock()
			notWaiting()
			return
		}
		unlock()
		jsonError(w, http.StatusConflict, fmt.Sprintf(msgManagedConfirmReporting, in.Fleet, in.Label))
		return
	}
	if err == nil {
		// The box's instances move to the fleet's other boxes after this,
		// and what it held on its disk is gone (#1969).
		if err := s.confirmGoneSavedCopyGate(ctx, b, in.Accept); err != nil {
			unlock()
			answerSavedCopyGate(w, err, fmt.Sprintf(msgManagedConfirmUnchecked, in.Fleet, in.Label))
			return
		}
		// A report newer than the stamp but silent now does not block: the
		// confirming write moves the stamp to it.
		err = s.confirmManagedGoneSeen(ctx, current, p.Address, seen, now)
	}
	unlock()
	if err != nil {
		log.Printf("console: managed confirm-gone %s/%s: %v", in.Fleet, in.Label, err)
		unchecked()
		return
	}
	s.auditSystem(p.Address, "managed-confirm-gone", fmt.Sprintf("confirmed %s/%s gone (operator)", in.Fleet, in.Label))
	writeJSON(w, http.StatusOK, map[string]string{"message": fmt.Sprintf(msgManagedConfirmed, in.Fleet, in.Label)})
}

// managedLostNaming is how many of recs are non-replica records labelled
// to label: what a confirmed lost box must move before it is detached.
func managedLostNaming(recs []provision.Record, label string) int {
	n := 0
	for _, rec := range recs {
		if rec.ReplicaAssignment == nil && fleetLabelsRecord(rec) && rec.FleetBox == label {
			n++
		}
	}
	return n
}
