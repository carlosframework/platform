package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// The removal core (managed fleets 2c-lite Task 4, Paul's rule 21).
//
// A ready box leaves ready only through a durable removal stamp in its
// launch blob. The stamp names the registry drain it began with, so the
// cleanup that follows finds the box's registry row as it does for a
// failed box (managedPresent), revokes its token and detaches it. Before
// anything is terminated the box closes admission itself: once no record
// names it, the console sends it a signed hold through the probe path, the
// box's root commits it as a second systemd condition on every workload
// unit, and the box's heartbeat then carries the hold id and root's own
// count of workload units still running. The removal terminates only on
// such a heartbeat carrying this removal's hold id with that count and the
// registry counts all zero; without one by WaitUntil it stops, terminates
// nothing and says why. The hold is one-way: a stopped removal leaves the
// box held, and a re-run reuses the same hold id.

// managedRemoval is a box's removal stamp. HoldID is generated once, in the
// write that creates a member or fleet removal with DrainStart > 0, and
// reused by every send, re-run and restart. HoldSentAt and HoldSends are
// written by CAS before each send; HoldCommittedAt is the console's clock
// when a hold reply or a heartbeat first showed HoldID. MoveChecks is
// managed fleets 2c-lite Task 7's.
type managedRemoval struct {
	Reason          string    `json:"reason"`
	RequestedAt     time.Time `json:"requested_at"`
	By              string    `json:"by"`
	DrainStart      int64     `json:"drain_start"`
	WaitUntil       time.Time `json:"wait_until,omitzero"`
	HoldID          string    `json:"hold_id,omitempty"`
	HoldSentAt      time.Time `json:"hold_sent_at,omitzero"`
	HoldSends       int       `json:"hold_sends,omitempty"`
	HoldCommittedAt time.Time `json:"hold_committed_at,omitzero"`
	DrainedAt       time.Time `json:"drained_at,omitzero"`
	StoppedAt       time.Time `json:"stopped_at,omitzero"`
	Stopped         string    `json:"stopped,omitempty"`
	ConfirmChecks   int       `json:"confirm_checks,omitempty"`
	MoveChecks      int       `json:"move_checks,omitempty"`
	// RunningReported is the last report of this run carrying HoldID:
	// true when its counts were above zero. The pass at WaitUntil reads no
	// heartbeat, so it names instances_running from this.
	RunningReported bool `json:"running_reported,omitempty"`
	// LastReport is that report's counts, kept for the stop log so an
	// operator can see what still ran (a plainly active timer counts in
	// held_active for as long as it is active). Nil until a report of
	// this run.
	LastReport *managedHoldCounts `json:"last_report,omitempty"`
	// SavesReported is that the box spoke of open saves, readable or not, at
	// any time in this removal: a report that doesn't is none, not a zero.
	SavesReported bool `json:"saves_reported,omitempty"`
	// LostSaves is the open saves someone accepted losing, by host, each
	// with the time it opened: a later one of the same host is not it.
	LostSaves map[string]time.Time `json:"lost_saves,omitempty"`
}

// managedHoldCounts is one hold report's counts: root's held_active, the
// registry's resident, hibernating and sidecar counts summed, and the
// instances whose last changes the box may hold alone (when each opened),
// without those whose loss was accepted.
type managedHoldCounts struct {
	HeldActive int                  `json:"held_active"`
	Registry   int                  `json:"registry"`
	Running    int                  `json:"running,omitempty"` // by the agent's own count
	OpenSaves  map[string]time.Time `json:"open_saves,omitempty"`
}

func (c managedHoldCounts) total() int {
	return c.HeldActive + c.Registry + c.Running + len(c.OpenSaves)
}

// onlySaves is whether everything has stopped and a last save is still open.
func (c *managedHoldCounts) onlySaves() bool {
	return c != nil && c.HeldActive+c.Registry+c.Running == 0 && c.total() > 0
}

// managedLost is a ready box's loss stamp. Task 4 only carries it (its
// ConfirmedAt is a proof the store accepts in place of a hold); managed
// fleets 2c-lite Task 7 gives it behaviour.
type managedLost struct {
	Since       time.Time `json:"since"`
	LastSeen    time.Time `json:"last_seen,omitzero"`
	Evidence    string    `json:"evidence,omitempty"`
	Lookups     int       `json:"lookups,omitempty"`
	ConfirmedBy string    `json:"confirmed_by,omitempty"`
	ConfirmedAt time.Time `json:"confirmed_at,omitzero"`
	NoBox       int       `json:"no_box,omitempty"`
}

const (
	managedRemovalMember = "member"
	managedRemovalFleet  = "fleet"
	managedRemovalLost   = "lost"
)

// Why a removal stopped without terminating anything.
const (
	managedStopInstancesRunning    = "instances_running"
	managedStopHoldUnconfirmed     = "hold_unconfirmed"
	managedStopNoReport            = "no_report"
	managedStopInventoryIncomplete = "inventory_incomplete"
	managedStopAppsPlaced          = "apps_placed"
	// managedStopSavesOpen: everything stopped, and the box may still hold
	// the only copy of an instance's last changes.
	managedStopSavesOpen = "saves_open"
)

// managedRemovalWait is how long a removal waits for its box to report
// held with nothing running before it stops.
const managedRemovalWait = 15 * time.Minute

// managedHolder sends a removing box its hold. committed is the hold id the
// box answered with; ok is false for every answer that is not exactly the
// box's own. The reply only tells the console to stop sending: it never
// decides a terminate, which needs a heartbeat (managedHoldReport).
type managedHolder interface {
	SendHold(ctx context.Context, b managedBox, now time.Time) (committed string, ok bool)
}

// managedHoldReport reads beat as this removal's report: ok only when the
// snapshot carries r's own hold id and root's held_active count. Every count
// is from that one snapshot, and a negative one is no report. A box from
// before open saves says nothing of them and is taken as it was then; one
// that could not read them, or stopped speaking of them, reports nothing.
func managedHoldReport(r *managedRemoval, beat *status.Box) (counts managedHoldCounts, ok bool) {
	if r == nil || beat == nil || r.HoldID == "" || beat.ManagedHold != r.HoldID || beat.ManagedHeldActive == nil {
		return counts, false
	}
	if min(*beat.ManagedHeldActive, beat.Routes.Resident, beat.Routes.Hibernating, beat.Sidecars) < 0 {
		return counts, false
	}
	saves := beat.ManagedOpenSaves
	if saves == nil && r.SavesReported || saves != nil && (saves.Unread || saves.Instances == nil || saves.Running < 0) {
		return counts, false
	}
	counts = managedHoldCounts{HeldActive: *beat.ManagedHeldActive, Registry: beat.Routes.Resident + beat.Routes.Hibernating + beat.Sidecars}
	if saves != nil {
		counts.Running = saves.Running
		counts.OpenSaves = maps.Clone(saves.Instances)
		maps.DeleteFunc(counts.OpenSaves, func(host string, since time.Time) bool {
			lost, ok := r.LostSaves[host]
			return ok && lost.Equal(since)
		})
	}
	return counts, true
}

// managedPresent reports whether row is b's own registry identity: active,
// and draining since the enrolment drain or since the removal's drain.
func managedPresent(b managedBox, row registry.FleetBox) bool {
	if row.Status != "active" || row.Label != b.Label {
		return false
	}
	if b.EnrolDrainStart > 0 && row.DrainingSince == b.EnrolDrainStart {
		return true
	}
	return b.Removal != nil && b.Removal.DrainStart > 0 && row.DrainingSince == b.Removal.DrainStart
}

// managedConfirmDelay is the delay before the next check of a removed box's
// termination (or of a confirmed loss's record moves), by how many checks
// came before: 1, 2, 5, 10 minutes, then hourly.
func managedConfirmDelay(checks int) time.Duration {
	if checks >= 0 && checks < len(managedConfirmSteps) {
		return managedConfirmSteps[checks]
	}
	return time.Hour
}

var managedConfirmSteps = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}

// managedTerminateResendAfter is when a removal's confirm schedule reaches
// its hourly phase (1+2+5+10 minutes after the attempt).
const managedTerminateResendAfter = 18 * time.Minute

// managedTerminateResendDue reports whether a removal may send Terminate
// again to its exact, identity-checked machine a, after the recorded
// attempt: only at a check in the hourly phase that still sees the machine
// running or stopped. Before that every check only confirms.
func managedTerminateResendDue(b managedBox, a compute.Instance, now time.Time) bool {
	return !now.Before(b.TerminateAttemptedAt.Add(managedTerminateResendAfter)) && (a.State == compute.StateRunning || a.State == compute.StateStopped)
}

// managedConfirmOnly is a confirmation-only check's write: the next check
// scheduled, and no stale recovery reason left while the machine is plainly
// on its way (Fable P3-3).
func managedConfirmOnly(b managedBox, now time.Time) managedBox {
	next := managedCleanupSchedule(b, now)
	next.RecoveryReason = ""
	if _, ok := b.Checks["recovery"]; ok {
		next.Checks = make(map[string]managedCheck, len(b.Checks))
		for k, v := range b.Checks {
			if k != "recovery" {
				next.Checks[k] = v
			}
		}
	}
	return next
}

// managedWithRemoval is b with a copy of its removal edited: next := b
// shares the pointer, and the store compares before with after.
func managedWithRemoval(b managedBox, edit func(*managedRemoval)) managedBox {
	r := *b.Removal
	edit(&r)
	b.Removal = &r
	return b
}

// managedCleanupSchedule sets next's retry time in cleanup: a box with a
// removal follows managedConfirmDelay and counts the check; any other box
// keeps today's hour.
func managedCleanupSchedule(next managedBox, now time.Time) managedBox {
	if next.Removal == nil {
		next.NextCleanupAt = now.Add(time.Hour)
		return next
	}
	next.NextCleanupAt = now.Add(managedConfirmDelay(next.Removal.ConfirmChecks))
	return managedWithRemoval(next, func(r *managedRemoval) { r.ConfirmChecks++ })
}

// managedCleanupRetry is managedRetry's hourly form for cleanup, with a
// removal's confirm schedule in place of the hour.
func (s *Server) managedCleanupRetry(ctx context.Context, b managedBox, reason string, now time.Time) error {
	if b.Removal == nil {
		return s.managedRetry(ctx, b, reason, now, true)
	}
	next := managedRetryNext(b, reason, now, true)
	return s.saveManagedBox(ctx, b, managedCleanupSchedule(next, now), now)
}

var (
	errManagedRemoveState = errors.New("managed removal: the box is not ready")
	errManagedRemoveDrain = errors.New("managed removal: the drain start differs from the removal's")
)

// beginManagedRemovalHeld stamps a ready box's removal; the caller holds
// lockFleet and has drained the box since drainStart. A box with no
// removal gets a new one with a fresh hold id; a stopped one resumes with
// its drain start, reason, hold id and hold times kept (the box stays held,
// so once committed a re-run only reads heartbeats) and a fresh wait. An
// active removal is left as it is. Either write clears NextCleanupAt, so
// no earlier schedule postpones the removal past its wait. lost is the open
// saves by accepted losing (openSavesGate).
func (s *Server) beginManagedRemovalHeld(ctx context.Context, b managedBox, reason, by string, drainStart int64, lost map[string]time.Time, now time.Time) error {
	if s.cfg.HostClaim {
		return errManagedHostClaim
	}
	if b.State != "ready" {
		return errManagedRemoveState
	}
	if reason != managedRemovalMember && reason != managedRemovalFleet || drainStart <= 0 {
		return errors.New("managed removal: invalid reason or drain start")
	}
	var next managedBox
	switch {
	case b.Removal == nil:
		id, err := managedboot.NewHoldID()
		if err != nil {
			return err
		}
		next = b
		next.Removal = &managedRemoval{Reason: reason, RequestedAt: now, By: by, DrainStart: drainStart, WaitUntil: now.Add(managedRemovalWait), HoldID: id}
	case b.Removal.Stopped == "":
		return nil
	case b.Removal.DrainStart != drainStart:
		return errManagedRemoveDrain
	default:
		next = managedWithRemoval(b, func(r *managedRemoval) {
			r.Stopped, r.StoppedAt = "", time.Time{}
			r.RequestedAt, r.WaitUntil = now, now.Add(managedRemovalWait)
			r.RunningReported, r.LastReport = false, nil
			if len(lost) > 0 {
				all := maps.Clone(r.LostSaves)
				if all == nil {
					all = map[string]time.Time{}
				}
				maps.Copy(all, lost)
				r.LostSaves = all
			}
		})
	}
	next.NextCleanupAt = time.Time{}
	// The removal owns the drain from here: the enrolment drain's clear
	// never runs for this box (a removal begun before it adopted the same
	// start, Fable P2-1).
	next.DrainClearCompleted = true
	if err := s.saveManagedBox(ctx, b, next, now); err != nil {
		return err
	}
	r := next.Removal
	log.Printf("console: managed remove %s/%s: %s removal, draining since %s, %d records to move", b.Fleet, b.Label, r.Reason, time.Unix(0, r.DrainStart).UTC().Format(time.RFC3339), s.managedRecordsCached(b.Fleet, b.Label))
	s.wakeManagedFleets()
	return nil
}

// managedRecordsCached counts, for the begin log only, the records naming
// label in the fleet inventory the drain just read. It reads nothing.
func (s *Server) managedRecordsCached(fleet, label string) int {
	inv := s.fleetInventory(fleet)
	inv.mu.Lock()
	defer inv.mu.Unlock()
	placement := registry.PlacementTarget(fleet)
	n := 0
	for _, object := range inv.records {
		var rec provision.Record
		if json.Unmarshal(object.raw, &rec) == nil && rec.Region == placement && managedRecordNames(rec, label) {
			n++
		}
	}
	return n
}

// managedRecordNames reports whether rec still names label: a non-replica
// record labelled to it, or a replica assignment listing it in Boxes or
// Retiring (drainBox skips replica records, and a failed replica
// reconcile only logs, so neither is assumed to have moved).
func managedRecordNames(rec provision.Record, label string) bool {
	if a := rec.ReplicaAssignment; a != nil {
		return slices.Contains(a.Boxes, label) || slices.Contains(a.Retiring, label)
	}
	return rec.FleetBox == label
}

// stepManagedRemoval is a removing ready box's step, at most once a minute.
// One inventory read decides whether the records are clear; only then is a
// hold sent (while none is committed, at most once a minute) and, once one
// was sent, one heartbeat read. The box drains only on records clear and a
// report from that heartbeat with every count zero; otherwise it waits, and
// at WaitUntil stops without terminating anything.
func (s *Server) stepManagedRemoval(ctx context.Context, b managedBox, now time.Time) error {
	if s.cfg.HostClaim {
		return errManagedHostClaim
	}
	if b.Removal == nil || b.Removal.Stopped != "" || b.Removal.DrainStart <= 0 || b.Removal.HoldID == "" {
		return errManagedWorker
	}
	var apps []AppRef
	var records []provision.Record
	var complete bool
	var appsErr, invErr error
	fleetRemoval := b.Removal.Reason == managedRemovalFleet
	if err := s.managedOutsideLock(ctx, b, func(c context.Context) {
		if fleetRemoval {
			if apps, appsErr = s.fleetInventoryApps(c, registry.PlacementTarget(b.Fleet)); appsErr != nil || len(apps) > 0 {
				return
			}
		}
		records, _, complete, invErr = s.fleetInventoryFor(c, b.Fleet)
	}); err != nil {
		return err
	}
	if fleetRemoval && appsErr == nil && len(apps) > 0 {
		if err := s.stopManagedRemoval(ctx, b, managedStopAppsPlaced, now); err != nil {
			return err
		}
		log.Printf("console: managed remove %s/%s: stopped: an app is placed on fleet %s", b.Fleet, b.Label, b.Fleet)
		return nil
	}
	whole := appsErr == nil && invErr == nil && complete
	naming := 0
	for _, rec := range records {
		if managedRecordNames(rec, b.Label) {
			naming++
		}
	}
	clear := whole && naming == 0
	// expired reads the clock afresh: the inventory read, the hold send and
	// the heartbeat read can each cross WaitUntil (Astra branch r1 P1-1,
	// Fable r2 P3-1), so it is checked before the hold is sent and after
	// each call. Evidence that first arrives during a call that ends at or
	// after the deadline never counts; the store refuses the drain on its
	// own fresh reading too.
	expired := func() (time.Time, bool) {
		at := s.managedCurrentTime(ctx, now)
		if at.Before(now) {
			at = now // a clock that stepped back never reopens the wait
		}
		return at, !at.Before(b.Removal.WaitUntil)
	}
	// The deadline comes first: a pass at or after WaitUntil sends no hold,
	// reads no heartbeat and never drains; the run stops and only a member
	// re-run waits again. A report that appears after it never counts.
	if at, late := expired(); late {
		return s.stopManagedRemovalAtCap(ctx, b, whole, naming, at)
	}
	var beat *status.Box
	if clear {
		var err error
		r := b.Removal
		if r.HoldCommittedAt.IsZero() && s.managedHold != nil && (r.HoldSentAt.IsZero() || !now.Before(r.HoldSentAt.Add(time.Minute))) {
			if b, err = s.sendManagedHold(ctx, b, now); err != nil {
				return err
			}
			if at, late := expired(); late {
				return s.stopManagedRemovalAtCap(ctx, b, whole, naming, at)
			}
		}
		if !b.Removal.HoldSentAt.IsZero() {
			var beatErr error
			if err = s.managedOutsideLock(ctx, b, func(c context.Context) { beat, beatErr = s.managedHeartbeat(c, b.Fleet, b.Label) }); err != nil {
				return err
			}
			if beatErr != nil {
				beat = nil
			}
			// Kept by whichever write ends this pass, the stop at the cap
			// included: a report too late to count still tells this much.
			if beat != nil && beat.ManagedOpenSaves != nil {
				b = managedWithRemoval(b, func(r *managedRemoval) { r.SavesReported = true })
			}
			if at, late := expired(); late {
				return s.stopManagedRemovalAtCap(ctx, b, whole, naming, at)
			}
		}
	}
	return s.settleManagedRemoval(ctx, b, clear, beat, now)
}

// stopManagedRemovalAtCap stops b's run at WaitUntil and names why from the
// pass's records and the run's last report carrying the hold.
func (s *Server) stopManagedRemovalAtCap(ctx context.Context, b managedBox, whole bool, naming int, now time.Time) error {
	r := b.Removal
	reason := managedStopNoReport
	switch {
	case !whole:
		reason = managedStopInventoryIncomplete
	case naming == 0 && r.RunningReported && r.LastReport.onlySaves():
		reason = managedStopSavesOpen
	case naming > 0 || r.RunningReported:
		reason = managedStopInstancesRunning
	case r.HoldCommittedAt.IsZero():
		reason = managedStopHoldUnconfirmed
	}
	if err := s.stopManagedRemoval(ctx, b, reason, now); err != nil {
		return err
	}
	log.Printf("console: managed remove %s/%s: stopped after 15 minutes: %s (%s)", b.Fleet, b.Label, reason, managedStopDetail(r, whole, naming))
	return nil
}

// managedStopDetail is the stop log's evidence: the records still naming
// the box at the last pass and the run's last report carrying its hold.
func managedStopDetail(r *managedRemoval, whole bool, naming int) string {
	records := fmt.Sprintf("records naming the box: %d", naming)
	if !whole {
		records = "the fleet's records were not read whole"
	}
	if r.LastReport == nil {
		return fmt.Sprintf("%s; no report carried hold %s this run", records, r.HoldID)
	}
	detail := fmt.Sprintf("%s; last report: held_active %d, registry %d", records, r.LastReport.HeldActive, r.LastReport.Registry)
	if r.SavesReported {
		detail += fmt.Sprintf(", running %d, open saves %d", r.LastReport.Running, len(r.LastReport.OpenSaves))
	}
	return detail
}

// stopManagedRemoval ends the run without terminating anything: the box
// stays ready, draining and (once committed) held; ManagedWork no longer
// loads it.
func (s *Server) stopManagedRemoval(ctx context.Context, b managedBox, reason string, now time.Time) error {
	next := managedWithRemoval(b, func(r *managedRemoval) { r.Stopped, r.StoppedAt = reason, now })
	next.NextCleanupAt = time.Time{}
	return s.saveManagedBox(ctx, b, next, now)
}

// sendManagedHold records the attempt by CAS, sends the hold outside the
// lock, and records a reply naming this removal's hold id as the commit.
// A lost attempt CAS sends nothing; a crash after it leaves the attempt
// counted and the next send a minute later. It returns the reloaded box.
func (s *Server) sendManagedHold(ctx context.Context, b managedBox, now time.Time) (managedBox, error) {
	next := managedWithRemoval(b, func(r *managedRemoval) { r.HoldSentAt = now; r.HoldSends++ })
	next.NextCleanupAt = now.Add(time.Minute)
	if err := s.saveManagedBox(ctx, b, next, now); err != nil {
		return b, err
	}
	b, err := s.loadManagedBox(ctx, b)
	if err != nil {
		return b, err
	}
	var committed string
	var ok bool
	if err = s.managedOutsideLock(ctx, b, func(c context.Context) { committed, ok = s.managedHold.SendHold(c, b, now) }); err != nil {
		return b, err
	}
	r := b.Removal
	switch {
	case !ok:
		return b, nil
	case committed != r.HoldID:
		log.Printf("console: managed remove %s/%s: the box reports hold %s, not this removal's %s", b.Fleet, b.Label, committed, r.HoldID)
		return b, nil
	case !r.HoldCommittedAt.IsZero():
		return b, nil
	}
	next = managedWithRemoval(b, func(r *managedRemoval) { r.HoldCommittedAt = now })
	if err = s.saveManagedBox(ctx, b, next, now); err != nil {
		return b, err
	}
	log.Printf("console: managed remove %s/%s: the box committed hold %s (drain %d)", b.Fleet, b.Label, r.HoldID, r.DrainStart)
	return s.loadManagedBox(ctx, b)
}

// settleManagedRemoval applies one pass's evidence (before WaitUntil) in
// one CAS: a heartbeat carrying the hold id records the commit if none was
// recorded and the run's last report; records clear and a zero report
// drain the box to terminating; otherwise the next pass is a minute away.
func (s *Server) settleManagedRemoval(ctx context.Context, b managedBox, clear bool, beat *status.Box, now time.Time) error {
	r := b.Removal
	carries := beat != nil && beat.ManagedHold == r.HoldID
	if beat != nil && !carries && beat.ManagedHold != "" {
		log.Printf("console: managed remove %s/%s: the box reports hold %s, not this removal's %s", b.Fleet, b.Label, beat.ManagedHold, r.HoldID)
	}
	counts, reported := managedHoldReport(r, beat)
	newlyCommitted := carries && r.HoldCommittedAt.IsZero()
	next := managedWithRemoval(b, func(n *managedRemoval) {
		if newlyCommitted {
			n.HoldCommittedAt = now
		}
		if reported {
			n.RunningReported = counts.total() > 0
			n.LastReport = &counts
		}
	})
	switch {
	case clear && reported && counts.total() == 0:
		// Never before the recorded commit, even on a clock that stepped
		// back since (Fable P3-4).
		next.Removal.DrainedAt = now
		if next.Removal.HoldCommittedAt.After(now) {
			next.Removal.DrainedAt = next.Removal.HoldCommittedAt
		}
		next.State = "terminating"
		next.NextCleanupAt = time.Time{}
	default:
		next.NextCleanupAt = now.Add(time.Minute)
	}
	if err := s.saveManagedBox(ctx, b, next, now); err != nil {
		return err
	}
	if newlyCommitted {
		log.Printf("console: managed remove %s/%s: the box committed hold %s (drain %d)", b.Fleet, b.Label, r.HoldID, r.DrainStart)
	}
	if next.State == "terminating" {
		log.Printf("console: managed remove %s/%s: drained, terminating %s", b.Fleet, b.Label, b.CloudID)
	}
	return nil
}

// managedRemovalGuard is AdvanceManagedBox's removal rules. A ready row
// leaves ready only to terminating, and only with a drained removal;
// DrainedAt needs a recorded hold commit no later than it, or a confirmed
// loss. A member or fleet removal with a drain start carries a 64-hex hold
// id from its first write; a lost one, or one with no drain start, has
// none. Once set, a removal is never cleared, and its drain start, reason,
// by, hold id, hold commit and drain time never change. Publishing rows
// never gain one; one with no drain start is added to a pre-ready row only
// in the write that fails or terminates it. The prior removal is read from
// the stored bytes the CAS compares, not from before's (possibly shared)
// pointer. A drain proved by the hold alone (no confirmed loss) is
// accepted only before the removal's WaitUntil on clock, a fresh reading
// taken at the CAS (Astra branch r1 P1-1); with no clock it is refused.
func managedRemovalGuard(before, after managedBox, clock func() time.Time) error {
	prior := before.Removal
	if before.storedLaunch != "" {
		var stored struct {
			Removal *managedRemoval `json:"removal"`
		}
		if err := json.Unmarshal([]byte(before.storedLaunch), &stored); err != nil {
			return err
		}
		prior = stored.Removal
	}
	r := after.Removal
	if before.State == "ready" && after.State != "ready" && (after.State != "terminating" || r == nil || r.DrainedAt.IsZero()) {
		return errors.New("managed ready box leaves ready only through a drained removal")
	}
	if prior != nil {
		if r == nil {
			return errors.New("managed removal is never cleared")
		}
		if r.DrainStart != prior.DrainStart || r.Reason != prior.Reason || r.By != prior.By || r.HoldID != prior.HoldID {
			return errors.New("managed removal identity is immutable")
		}
		if !prior.HoldCommittedAt.IsZero() && !prior.HoldCommittedAt.Equal(r.HoldCommittedAt) || !prior.DrainedAt.IsZero() && !prior.DrainedAt.Equal(r.DrainedAt) {
			return errors.New("managed removal hold commit and drain are recorded once")
		}
	}
	if r == nil {
		return nil
	}
	if before.State == "publishing" || after.State == "publishing" {
		return errors.New("managed publishing box cannot be removed")
	}
	if r.Reason != managedRemovalMember && r.Reason != managedRemovalFleet && r.Reason != managedRemovalLost || r.DrainStart < 0 {
		return errors.New("managed removal reason or drain start is invalid")
	}
	if prior == nil {
		preReady := before.State == "reserved" || before.State == "launching" || before.State == "booting" || before.State == "enrolled"
		if r.DrainStart == 0 && (!preReady || after.State != "failed" && after.State != "terminated") || r.DrainStart > 0 && before.State != "ready" {
			return errors.New("managed removal begins only on a ready box, or with the write that fails a box before ready")
		}
	}
	held := r.DrainStart > 0 && r.Reason != managedRemovalLost
	if held && !managedHashRE.MatchString(r.HoldID) || !held && r.HoldID != "" {
		return errors.New("managed removal hold id is invalid")
	}
	if !r.DrainedAt.IsZero() {
		holdProof := !r.HoldCommittedAt.IsZero() && !r.HoldCommittedAt.After(r.DrainedAt)
		lossProof := after.Lost != nil && !after.Lost.ConfirmedAt.IsZero()
		if !holdProof && !lossProof {
			return errors.New("managed removal drains only on a committed hold or a confirmed loss")
		}
		newly := prior == nil || prior.DrainedAt.IsZero() || before.State == "ready" && after.State != "ready"
		if newly && !lossProof && (clock == nil || r.WaitUntil.IsZero() || !clock().Before(r.WaitUntil)) {
			return errors.New("managed removal drains on its hold only before its wait ends")
		}
	}
	return nil
}

// managedCASClockKey carries the clock AdvanceManagedBox reads for
// managedRemovalGuard's deadline: the worker's managedCurrentTime, in the
// pass's own time frame (saveManagedBox sets it).
type managedCASClockKey struct{}

func withManagedCASClock(ctx context.Context, clock func() time.Time) context.Context {
	return context.WithValue(ctx, managedCASClockKey{}, clock)
}

func managedCASClock(ctx context.Context) func() time.Time {
	clock, _ := ctx.Value(managedCASClockKey{}).(func() time.Time)
	return clock
}

// The member door (managed fleets 2c-lite Task 5): carlos fleets boxes
// remove. It never terminates anything itself. A ready box is drained
// through drainBoxHeld and stamped (beginManagedRemovalHeld) under one
// fleet lock; a box not yet ready is failed with its removal in one write
// and left to the failed box's cleanup. The worker does the rest.

// managedRemoveOutcome is the remove door's answer on success.
type managedRemoveOutcome string

const (
	managedRemoveStarted         managedRemoveOutcome = "started"
	managedRemoveAlreadyRemoving managedRemoveOutcome = "already_removing"
	managedRemoveAlreadyRemoved  managedRemoveOutcome = "already_removed"
)

var (
	errManagedRemovePublishing = errors.New("managed removal: the box is publishing its ready record")
	errManagedRemoveHostClaim  = errors.New("managed removal is off on a host-claim console")
	errManagedRemoveNoBox      = errors.New("managed removal: no such box")
)

// Approved copy (2c-lite C05-C10, C13, C16).
const (
	msgManagedRemoveStrands    = "cannot remove %s/%s. no other box can take the instances of %s yet. nothing changed"
	msgManagedRemovePublishing = "%s/%s is publishing its ready record. try again in a minute. nothing changed"
	msgManagedRemoveBYO        = "carlos fleets boxes remove works on managed fleets only. for your own boxes use carlos fleets drain, then carlos fleets detach-box --terminated"
	msgManagedRemoveHostClaim  = "carlos fleets boxes remove is not available on this console"
	msgManagedRemoveDetached   = "%s/%s is detached. there is nothing to remove"
	msgManagedRemoveFailed     = "could not start the removal. try again"
)

// removeManagedBoxHeld removes box label of managed fleet f for by; the
// caller holds lockFleet(f.Name). A ready box (no removal, or a stopped
// one) is drained first: apps with nowhere to go come back as stuck with
// nothing changed. The stamp lands on the row as it is after the drain
// (the drain may have saved it), with the drain start the registry holds,
// so a re-run after a restart between the drain and the stamp adopts the
// first drain. A box before ready is failed with its removal in one
// write. A publishing box is never removed (C08 of 2b-1).
// A box stopped over open saves asks about them first (openSavesGate).
func (s *Server) removeManagedBoxHeld(ctx context.Context, f *registry.Fleet, label, by, reason string, accepted, lost acceptedUnsaved, now time.Time) (managedRemoveOutcome, []string, error) {
	if s.cfg.HostClaim {
		return "", nil, errManagedRemoveHostClaim
	}
	if f == nil || !f.Managed {
		return "", nil, errors.New("managed removal: not a managed fleet")
	}
	_, boxes, err := s.store.ManagedFleet(ctx, f.Account, f.Name)
	if err != nil {
		return "", nil, err
	}
	var b managedBox
	found := false
	for _, x := range boxes {
		if x.Label == label {
			b, found = x, true
			break
		}
	}
	if !found {
		return "", nil, errManagedRemoveNoBox
	}
	switch b.State {
	case "ready":
		if b.Removal != nil && b.Removal.Stopped == "" {
			return managedRemoveAlreadyRemoving, nil, nil
		}
		given, err := s.openSavesGate(ctx, b, reason, lost)
		if err != nil {
			return "", nil, err
		}
		stuck, since, err := s.drainBoxHeld(ctx, f.Name, label, now, func(plan []relabel) error {
			return s.savedCopyGate(ctx, f.Name, label, relabelMoves(plan), accepted, now)
		})
		if err != nil || len(stuck) > 0 {
			return "", stuck, err
		}
		if b, err = s.loadManagedBox(ctx, b); err != nil {
			return "", nil, err
		}
		if err = s.beginManagedRemovalHeld(ctx, b, reason, by, since, given, now); err != nil {
			return "", nil, err
		}
		return managedRemoveStarted, nil, nil
	case "failed", "terminating":
		return managedRemoveAlreadyRemoving, nil, nil
	case "terminated":
		return managedRemoveAlreadyRemoved, nil, nil
	case "publishing":
		return "", nil, errManagedRemovePublishing
	case "reserved", "launching", "booting", "enrolled":
		r := &managedRemoval{Reason: reason, RequestedAt: now, By: by}
		if err = s.failManagedBoxWith(ctx, b, "managed_removed", r, now); err != nil {
			return "", nil, err
		}
		log.Printf("console: managed remove %s/%s: %s removal of a box in state %s, before it was ready", b.Fleet, b.Label, reason, b.State)
		s.wakeManagedFleets()
		return managedRemoveStarted, nil, nil
	}
	return "", nil, errManagedRemoveState
}

// readEmptyJSONObject reads a body that must be exactly one JSON object
// with no fields: null, an array, a scalar, a field or trailing JSON is
// refused with readManagedJSON's own 400, before anything is read or
// written. (A struct{} destination would take null.)
func readEmptyJSONObject(w http.ResponseWriter, r *http.Request) bool {
	return readManagedObject(w, r, &struct{}{})
}

// readManagedObject is readEmptyJSONObject for a body that may hold out's
// fields and no other, up to acceptBodyLimit.
func readManagedObject(w http.ResponseWriter, r *http.Request, out any) bool {
	var raw json.RawMessage
	if !readManagedJSONLimit(w, r, &raw, acceptBodyLimit) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) == 0 || raw[0] != '{' || d.Decode(out) != nil {
		jsonError(w, http.StatusBadRequest, "invalid managed fleet request")
		return false
	}
	return true
}

// handleAPIManagedBoxRemove is POST /api/cli/fleets/{account}/{fleet}/
// boxes/{label}/remove (any member, a human act like drain). Its body is
// an empty JSON object, accept_no_saved_copy (savedCopyGate) and
// accept_lost_changes (openSavesGate); its answer is {"outcome": managedRemoveOutcome}.
func (s *Server) handleAPIManagedBoxRemove(w http.ResponseWriter, r *http.Request) {
	addr, acct, fleet, _, ok := s.apiFleet(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, msgManagedRemoveHostClaim)
		return
	}
	if !fleet.Managed {
		jsonError(w, http.StatusConflict, msgManagedRemoveBYO)
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. wait a minute and try again")
		return
	}
	var in struct {
		Accept acceptedUnsaved `json:"accept_no_saved_copy"`
		Lost   acceptedUnsaved `json:"accept_lost_changes"`
	}
	if !readManagedObject(w, r, &in) {
		return
	}
	label := r.PathValue("label")
	if !registry.ValidTunnelName(label) {
		jsonError(w, http.StatusNotFound, "no such box")
		return
	}
	unlock := s.lockFleet(fleet.Name)
	outcome, stuck, err := s.removeManagedBoxHeld(r.Context(), fleet, label, addr, managedRemovalMember, in.Accept, in.Lost, s.managedClockNow())
	unlock()
	if writeNoSavedCopy(w, err) || writeOpenSaves(w, err) {
		return
	}
	var paused *fleetPausedError
	switch {
	case errors.Is(err, errManagedRemoveHostClaim):
		jsonError(w, http.StatusConflict, msgManagedRemoveHostClaim)
	case errors.Is(err, errManagedRemoveNoBox):
		jsonError(w, http.StatusNotFound, "no such box")
	case errors.Is(err, errFleetBoxNotActive):
		jsonError(w, http.StatusConflict, fmt.Sprintf(msgManagedRemoveDetached, fleet.Name, label))
	case errors.As(err, &paused):
		jsonError(w, http.StatusConflict, paused.Error())
	case errors.Is(err, errManagedRemovePublishing):
		jsonError(w, http.StatusConflict, fmt.Sprintf(msgManagedRemovePublishing, fleet.Name, label))
	case len(stuck) > 0:
		jsonError(w, http.StatusConflict, fmt.Sprintf(msgManagedRemoveStrands, fleet.Name, label, strings.Join(stuck, ", ")))
	case errors.Is(err, errFleetDrainIncomplete):
		log.Printf("console: managed remove %s/%s/%s: %v", acct.Sqid, fleet.Name, label, err)
		jsonError(w, http.StatusServiceUnavailable, "could not read the whole fleet. nothing changed. try again")
	case err != nil:
		// The box may be draining with no stamp yet: a re-run adopts that
		// drain (drainBoxHeld answers its first start).
		log.Printf("console: managed remove %s/%s/%s: %v", acct.Sqid, fleet.Name, label, err)
		jsonError(w, http.StatusServiceUnavailable, msgManagedRemoveFailed)
	default:
		if outcome == managedRemoveStarted {
			s.audit(acct, fleet.Name, addr, "fleet-remove-box", "began removing "+fleet.Name+"/"+label+" (cli)")
		}
		writeJSON(w, http.StatusOK, map[string]string{"outcome": string(outcome)})
	}
}

// The fleet door (managed fleets 2c-lite Task 6): carlos fleets remove.
// Under one fleet lock it refuses a fleet with an open operation or a
// publishing box, then sets the fleet's removal gate before it reads which
// apps are placed on the fleet: a placement that committed before the gate
// is seen by that read, and one after it is refused by its own UPDATE (each
// placement write carries the gate in its WHERE clause). With no app
// placed, every live box is removed through removeManagedBoxHeld. The
// fleet record, registry fleet row, storage row, bucket and IAM user are
// kept. The gate is accepted before the first box is touched; from then
// only the worker clears it, with the fleet's last live box.

// Approved copy (2c-lite C27-C30, C53).
const (
	msgManagedFleetRemoveApps      = "cannot remove fleet %s while apps are placed on it: %s. move them with carlos apps place, then try again. nothing changed"
	msgManagedFleetRemoveOpen      = "fleet %s has an operation in progress. wait for it to finish with carlos fleets show %s, then try again. nothing changed"
	msgManagedFleetRemoveBYO       = "carlos fleets remove works on managed fleets only. for your own boxes use carlos fleets drain, then carlos fleets detach-box --terminated"
	msgManagedFleetRemoveHostClaim = "carlos fleets remove is not available on this console"
	msgManagedFleetRemoving        = "fleet %s is being removed. wait until carlos fleets show %s lists only terminated boxes, then try again. nothing changed"
)

var (
	errManagedFleetRemoveBYO  = errors.New("managed fleet removal: not a managed fleet")
	errManagedFleetRemoveOpen = errors.New("managed fleet removal: an operation is open")
	errManagedFleetNoGate     = errors.New("managed fleet removal: the fleet has no storage row to hold its removal gate")
)

// managedFleetPublishingError names the box that is publishing its ready
// record (C06).
type managedFleetPublishingError struct{ label string }

func (e *managedFleetPublishingError) Error() string {
	return "managed fleet removal: " + e.label + " is publishing its ready record"
}

// managedFleetAppsError names the apps placed on the fleet (C27).
type managedFleetAppsError struct{ apps []string }

func (e *managedFleetAppsError) Error() string {
	return "managed fleet removal: apps are placed on the fleet: " + strings.Join(e.apps, ", ")
}

// fleetRemoveBeforeGate runs in removeManagedFleetHeld after its first
// checks and before it sets the gate. Test-only
// (TestManagedFleetRemovePlacedBeforeGate); nil in production.
var fleetRemoveBeforeGate func()

// removeManagedFleetHeld removes every live box of managed fleet f for by;
// the caller holds lockFleet(f.Name). started is how many boxes are being
// removed when it returns: those it began, and those whose removal was
// already running (a re-run resumes, the gate already set). An app placed
// on the fleet, by its placement column or (from an older build) its
// routes, refuses it with nothing changed: a provisional gate is cleared
// again, an accepted one kept. A trashed app keeps its placement and still
// counts.
func (s *Server) removeManagedFleetHeld(ctx context.Context, f *registry.Fleet, by string, now time.Time) (started int, err error) {
	started, _, err = s.removeManagedFleetCounted(ctx, f, by, now)
	return started, err
}

// removeManagedFleetCounted is removeManagedFleetHeld that also reports
// begun: how many removals this call began or resumed (the audit line's
// condition; started also counts removals that were already running).
func (s *Server) removeManagedFleetCounted(ctx context.Context, f *registry.Fleet, by string, now time.Time) (started, begun int, err error) {
	if s.cfg.HostClaim {
		return 0, 0, errManagedRemoveHostClaim
	}
	if f == nil || !f.Managed {
		return 0, 0, errManagedFleetRemoveBYO
	}
	ops, boxes, err := s.store.ManagedFleet(ctx, f.Account, f.Name)
	if err != nil {
		// A failed read clears nothing.
		return 0, 0, err
	}
	// clear undoes a provisional gate (set, never accepted) on a refusal on
	// the merits (an operation open, a box publishing, an app placed) or a
	// failed accept write, so the fleet is left as it was before any
	// request set the gate: also a gate left by a console that died between
	// setting it and accepting (Astra branch r1 P2-1). A failed read never
	// clears (Astra r3 P2-1); the next run that gets further does. clear is
	// one CAS on the accepted state and reads nothing first, so neither a
	// failed read nor per-box removal reasons can make an accepted gate look
	// provisional (Astra r2 P1-1, P1-2). A failed clear is returned in place
	// of cause (the gate may still be set, so nothing-changed copy would be
	// false): the door answers its generic failure.
	clear := func(cause error) error {
		if cerr := s.store.ClearProvisionalManagedFleetRemoval(context.WithoutCancel(ctx), f.Name); cerr != nil {
			return fmt.Errorf("managed fleet removal: clear the removal gate after %v: %w", cause, cerr)
		}
		return cause
	}
	for _, op := range ops {
		if op.State == "open" {
			return 0, 0, clear(errManagedFleetRemoveOpen)
		}
	}
	live := 0
	for _, b := range boxes {
		if b.State == "publishing" {
			return 0, 0, clear(&managedFleetPublishingError{label: b.Label})
		}
		if b.State != "terminated" {
			live++
		}
	}
	if live == 0 {
		return 0, 0, nil
	}
	if fleetRemoveBeforeGate != nil {
		fleetRemoveBeforeGate()
	}
	set, err := s.store.SetManagedFleetRemoving(ctx, f.Name, true)
	if err != nil {
		return 0, 0, err
	}
	if !set {
		on, err := s.store.ManagedFleetRemoving(ctx, f.Name)
		if err != nil {
			return 0, 0, err
		}
		if !on {
			return 0, 0, errManagedFleetNoGate
		}
	}
	// A failed read never clears (Paul 2026-11-30, literal): a gate set
	// here stays provisional, and the next run that reads and refuses on
	// the merits clears it.
	apps, err := s.fleetInventoryApps(ctx, registry.PlacementTarget(f.Name))
	if err != nil {
		return 0, 0, err
	}
	if len(apps) > 0 {
		var names []string
		for _, a := range apps {
			if !slices.Contains(names, a.App) {
				names = append(names, a.App)
			}
		}
		return 0, 0, clear(&managedFleetAppsError{apps: names})
	}
	if fleetRemoveAfterApps != nil {
		fleetRemoveAfterApps()
	}
	// Read again after the gate: a box added before it is removed too.
	if _, boxes, err = s.store.ManagedFleet(ctx, f.Account, f.Name); err != nil {
		return 0, 0, err
	}
	// Accepted before any box is touched (Paul 2026-11-30): from here only
	// the last box's terminating write clears the gate, and a failure below
	// keeps it; a re-run resumes.
	if err = s.store.AcceptManagedFleetRemoval(ctx, f.Name); err != nil {
		return 0, 0, clear(err)
	}
	for _, b := range boxes {
		if b.State == "terminated" {
			continue
		}
		outcome, stuck, err := s.removeManagedBoxHeld(ctx, f, b.Label, by, managedRemovalFleet, nil, nil, now)
		if err == nil && len(stuck) > 0 {
			// No app is placed, so the inventory holds no record: a drain
			// has nothing to strand. Never expected; refused all the same.
			err = fmt.Errorf("managed fleet removal: %s/%s strands %s", f.Name, b.Label, strings.Join(stuck, ", "))
		}
		if err != nil {
			return started, begun, &managedFleetAcceptedError{err: err}
		}
		if outcome == managedRemoveStarted {
			begun++
		}
		if outcome == managedRemoveStarted || outcome == managedRemoveAlreadyRemoving {
			started++
		}
	}
	return started, begun, nil
}

// fleetRemoveAfterApps runs in removeManagedFleetCounted after the placed
// apps check passed and before the boxes are read again. Test-only
// (TestManagedFleetRemoveAcceptedGate); nil in production.
var fleetRemoveAfterApps func()

// managedFleetAcceptedError is a failure after the fleet removal was
// accepted: the gate stays, so the door never answers nothing-changed
// copy for it.
type managedFleetAcceptedError struct{ err error }

func (e *managedFleetAcceptedError) Error() string {
	return "managed fleet removal accepted, then: " + e.err.Error()
}
func (e *managedFleetAcceptedError) Unwrap() error { return e.err }

// handleAPIManagedFleetRemove is POST /api/cli/fleets/{account}/{fleet}/
// remove (any member, a human act like drain). Its body is an empty JSON
// object; its answer is {"started": n}, the number of boxes being removed.
func (s *Server) handleAPIManagedFleetRemove(w http.ResponseWriter, r *http.Request) {
	addr, acct, fleet, _, ok := s.apiFleet(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, msgManagedFleetRemoveHostClaim)
		return
	}
	if !fleet.Managed {
		jsonError(w, http.StatusConflict, msgManagedFleetRemoveBYO)
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. wait a minute and try again")
		return
	}
	if !readEmptyJSONObject(w, r) {
		return
	}
	unlock := s.lockFleet(fleet.Name)
	started, begun, err := s.removeManagedFleetCounted(r.Context(), fleet, addr, s.managedClockNow())
	unlock()
	var paused *fleetPausedError
	var publishing *managedFleetPublishingError
	var placed *managedFleetAppsError
	var accepted *managedFleetAcceptedError
	switch {
	case errors.Is(err, errManagedRemoveHostClaim):
		jsonError(w, http.StatusConflict, msgManagedFleetRemoveHostClaim)
	case errors.Is(err, errManagedFleetRemoveBYO):
		jsonError(w, http.StatusConflict, msgManagedFleetRemoveBYO)
	case errors.Is(err, errManagedFleetRemoveOpen):
		jsonError(w, http.StatusConflict, fmt.Sprintf(msgManagedFleetRemoveOpen, fleet.Name, fleet.Name))
	case errors.As(err, &publishing):
		jsonError(w, http.StatusConflict, fmt.Sprintf(msgManagedRemovePublishing, fleet.Name, publishing.label))
	case errors.As(err, &placed):
		jsonError(w, http.StatusConflict, fmt.Sprintf(msgManagedFleetRemoveApps, fleet.Name, strings.Join(placed.apps, ", ")))
	case errors.As(err, &paused):
		jsonError(w, http.StatusConflict, paused.Error())
	case errors.Is(err, errFleetDrainIncomplete) && started == 0 && !errors.As(err, &accepted):
		log.Printf("console: managed fleet remove %s/%s: %v", acct.Sqid, fleet.Name, err)
		jsonError(w, http.StatusServiceUnavailable, "could not read the whole fleet. nothing changed. try again")
	case err != nil:
		// Boxes begun before the failure keep their removals and the gate
		// stays: a re-run resumes.
		log.Printf("console: managed fleet remove %s/%s: %v", acct.Sqid, fleet.Name, err)
		jsonError(w, http.StatusServiceUnavailable, msgManagedRemoveFailed)
	default:
		if begun > 0 {
			s.audit(acct, fleet.Name, addr, "fleet-remove", "began removing fleet "+fleet.Name+" (cli)")
		}
		writeJSON(w, http.StatusOK, map[string]int{"started": started})
	}
}
