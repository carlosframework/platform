package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The lifetime recovery pass (self-serve moves plan 1, Task 3): every intent
// a crash, a failed write or an ambiguous answer left pending is finished
// or ended here, from the console's SQLite rows and fresh reads alone. It
// never relies on memory of the operation that wrote the row. Each row is
// recovered under s.lockApp then withHostname, admitted against every other
// pending operation of its hostname, after a fresh classification; a re-read
// that fails leaves the row pending and selects no terminal branch.

const lifetimeRecoveryInterval = 60 * time.Second

// StartLifetimeRecoveryPass runs the recovery pass now and every 60 seconds
// for the life of the process. Each iteration is a unit of record work
// admitted as a writer, and it does work only when admitted on. A host-claim
// console has no lifetimes: it logs that and returns.
func (s *Server) StartLifetimeRecoveryPass(ctx context.Context) {
	if s.cfg.HostClaim {
		log.Printf("console: lifetime recovery pass: off on a host-claim console, where lifetimes are not for it")
		return
	}
	if !s.lifetimesGoverned() {
		return
	}
	lifetimesWorker(ctx, lifetimeRecoveryInterval, func(ctx context.Context) { s.lifetimeRecoveryIteration(ctx) })
}

// lifetimeRecoveryIteration is one pass as a unit: skipped unless admitted on.
// It reports whether the pass ran.
func (s *Server) lifetimeRecoveryIteration(ctx context.Context) bool {
	ran, off := s.lifetimesIterationWhy(ctx, "lifetime recovery", true, true, func(ctx context.Context) {
		if err := s.jobs.Run(ctx, "StartLifetimeRecoveryPass", s.recoverLifetimes); err != nil {
			log.Printf("console: lifetime recovery pass: %v", err)
		}
	})
	if off {
		s.jobs.Skipped("StartLifetimeRecoveryPass", JobSkipWaiting, jobNoteLifetimesOff)
	}
	return ran
}

// recoverLifetimes is one pass: the retirements of every kind (those
// cancelling an allocation first), then the allocations, then the
// migrations. An error is a listing that failed; a row that could not be
// settled stays pending for the next pass.
func (s *Server) recoverLifetimes(ctx context.Context) error {
	ctx = provision.WithLifetimes(ctx, s.judge)
	rets, err := s.store.PendingRetirementsCancellingFirst()
	if err != nil {
		return fmt.Errorf("pending retirements: %w", err)
	}
	for _, r := range rets {
		// Each item is an operation: the sign-in shape lock, shared, before
		// its first lock (spec §4.3), and a protected app's row stays
		// pending.
		s.recoverUnderSignin(ctx, "retirement "+r.OpID, r.Account, r.App, func(h signinHold) {
			_ = s.withAppHost(r.Account, r.App, r.Host, func() error {
				switch r.Kind {
				case retireOrphan:
					s.recoverOrphanLocked(ctx, h, r)
				case retireNormal, retireCleanup:
					s.recoverRetirementLocked(ctx, h, r) // lifetimes_retire.go
				default:
					s.lifetimeLogHourly("retirement-kind "+r.OpID, "console: lifetime recovery: retirement %s of %s is of kind %s, which this console does not know; it stays pending", r.OpID, r.Host, r.Kind)
				}
				return nil
			})
		})
	}
	allocs, err := s.store.PendingAllocations()
	if err != nil {
		return fmt.Errorf("pending allocations: %w", err)
	}
	for _, a := range allocs {
		s.recoverUnderSignin(ctx, "allocation "+a.OpID, a.Account, a.App, func(h signinHold) {
			// A recovered record and a fleet key replacement share the account
			// lock, taken before the app and hostname locks as at the create door.
			defer s.lockAccount(a.Account)()
			_ = s.withAppHost(a.Account, a.App, a.Host, func() error {
				s.recoverAllocationLocked(ctx, h, a)
				return nil
			})
		})
	}
	migs, err := s.store.PendingMigrations()
	if err != nil {
		return fmt.Errorf("pending migrations: %w", err)
	}
	for _, m := range migs {
		s.recoverUnderSignin(ctx, "migration "+m.OpID, m.Account, m.App, func(h signinHold) {
			_ = s.withAppHost(m.Account, m.App, m.Host, func() error {
				s.recoverMigrationLocked(ctx, h, m)
				return nil
			})
		})
	}
	return nil
}

// recoverUnderSignin runs one item's recovery under the sign-in shape lock,
// shared, unless its app's gate leaves the row pending (signinReplayRefused).
func (s *Server) recoverUnderSignin(ctx context.Context, what, sqid, app string, item func(signinHold)) {
	_ = s.withSigninShape(func(h signinHold) error {
		if !s.signinReplayRefused(ctx, h, what, sqid, app) {
			item(h)
		}
		return nil
	})
}

// recoverOrphanLocked is the orphan branch of the retirement table: a
// successor slot voids it; the slot already retired by it commits it once
// any body under the key is gone; the captured live slot (pred) runs O1;
// anything else stays pending.
func (s *Server) recoverOrphanLocked(ctx context.Context, h signinHold, r Retirement) {
	if err := s.admit(r.Host, r.OpID); err != nil {
		s.lifetimeLogHourly("retirement "+r.OpID, "console: lifetime recovery: retirement %s of %s waits: %v", r.OpID, r.Host, err)
		return
	}
	obs, err := s.classifyLocked(ctx, r.Account, r.App, r.Host)
	if err != nil {
		s.lifetimeLogHourly("retirement "+r.OpID, "console: lifetime recovery: retirement %s of %s stays pending: %v", r.OpID, r.Host, err)
		jobFailed(ctx, fmt.Errorf("lifetime recovery: retirement %s of %s stays pending: %w", r.OpID, r.Host, err))
		return
	}
	slot := obs.Slot
	owned := slotOwnedBy(slot, r.Account, r.App)
	succ := slot != nil && (slot.Incarnation > r.Incarnation || !owned)
	pred := owned && slot.Incarnation == r.Incarnation && slot.State == provision.SlotLive && slot.Intent == r.SlotIntent
	retired := owned && slot.Incarnation == r.Incarnation && slot.State == provision.SlotRetired
	switch {
	case succ:
		_ = s.settleRetirement(ctx, r, lifetimeVoid, nil)
	case retired:
		if err := s.deleteUnderRetiredSlot(ctx, h, r, true); err != nil {
			s.lifetimeLogHourly("retirement "+r.OpID, "console: lifetime recovery: retirement %s of %s: remove the body under the retired slot: %v (pending)", r.OpID, r.Host, err)
			jobFailed(ctx, fmt.Errorf("lifetime recovery: retirement %s of %s: remove the body under the retired slot: %w (pending)", r.OpID, r.Host, err))
			return
		}
		_ = s.settleRetirement(ctx, r, lifetimeCommitted, nil)
	case pred:
		_ = s.orphanStepsLocked(ctx, h, r)
	default:
		s.lifetimeLogHourly("retirement "+r.OpID, "console: lifetime recovery: retirement %s of %s: the slot is neither its own nor a successor (%+v); it stays pending", r.OpID, r.Host, slot)
	}
}

// recoverAllocationLocked is the allocation table, first matching branch:
//
//   - unreadable: pending;
//   - a successor slot (a later incarnation, or N held by another key or
//     another intent): superseded;
//   - the app lifetime that authorised the allocation is gone (no apps row,
//     another lifetime, trashed, or the store's trash marker): the
//     allocation's own slot is retired as an orphan cancelling it, in one
//     transaction; with no slot of its own it is void. So is an allocation
//     whose record has not landed when its body is a binary instance of an
//     app whose established kind is rootfs (allocationLostFirstKind); a
//     kind that cannot be read leaves it pending;
//   - its slot and a record at N under this key: committed;
//   - its slot and a stale or corrupt body: step 5 on the current ETag, then
//     6 and 7;
//   - its slot and no record: 6 and 7;
//   - in the three branches above, first the previous owner's stale body
//     the create planned to remove (Allocation.PrevOwnerKey), observed
//     afresh: pending until it is gone;
//   - no slot and no predecessor, or the predecessor still there: step 4
//     onward;
//   - anything else: pending, logged once an hour.
//
// A branch that wrote a step classifies again (bounded), so the next step is
// chosen from what is there now, never from memory.
func (s *Server) recoverAllocationLocked(ctx context.Context, h signinHold, a Allocation) {
	logKey := "allocation " + a.OpID
	if err := s.admit(a.Host, a.OpID); err != nil {
		s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s waits: %v", a.OpID, a.Host, err)
		return
	}
	for round := 0; round < 3; round++ {
		obs, err := s.classifyLocked(ctx, a.Account, a.App, a.Host)
		if err != nil {
			s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s stays pending: %v", a.OpID, a.Host, err)
			jobFailed(ctx, fmt.Errorf("lifetime recovery: allocation %s of %s stays pending: %w", a.OpID, a.Host, err))
			return
		}
		slot := obs.Slot
		if allocationSuperseded(slot, a) {
			_ = s.settleAllocation(ctx, a, lifetimeSuperseded, nil)
			return
		}
		alive, err := s.allocationAppAlive(ctx, a)
		if err != nil {
			s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s: read the app: %v (pending)", a.OpID, a.Host, err)
			jobFailed(ctx, fmt.Errorf("lifetime recovery: allocation %s of %s: read the app: %w (pending)", a.OpID, a.Host, err))
			return
		}
		ours := allocationOwnsSlot(slot, a)
		landed := ours && obs.Present && obs.Rec != nil && !obs.Rec.Retired && obs.Rec.Incarnation == a.Incarnation
		if alive && !landed {
			// The first-kind backstop (rootfs spec §5.0; Plan 4 Task 5): a
			// binary body is never published into an app a rootfs first
			// ship has fixed. Such an allocation is cancelled as one whose
			// app is gone; a kind it cannot read leaves it pending.
			lost, err := s.allocationLostFirstKind(ctx, a)
			if err != nil {
				s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s: read the app's kind: %v (pending)", a.OpID, a.Host, err)
				return
			}
			if lost {
				s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s is a binary instance of an app whose first release is rootfs; it is cancelled", a.OpID, a.Host)
				alive = false
			}
		}
		if alive && !landed {
			if a, err = s.restoredGate(ctx, a); err != nil {
				s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s: the gate of the instance it restores: %v (pending)", a.OpID, a.Host, err)
				jobFailed(ctx, fmt.Errorf("lifetime recovery: allocation %s of %s: the gate of the instance it restores: %w (pending)", a.OpID, a.Host, err))
				return
			}
		}
		if !alive {
			if ours {
				if err := s.retireSlotOrphanLocked(ctx, h, a.Host, slot, obs.SlotETag, a.OpID); err != nil && !errors.Is(err, errLifetimeSettling) {
					s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s: cancel it: %v", a.OpID, a.Host, err)
					jobFailed(ctx, fmt.Errorf("lifetime recovery: allocation %s of %s: cancel it: %w", a.OpID, a.Host, err))
				}
				return
			}
			_ = s.settleAllocation(ctx, a, lifetimeVoid, nil)
			return
		}
		switch {
		case ours && obs.Present && obs.Rec != nil && !obs.Rec.Retired && obs.Rec.Incarnation == a.Incarnation:
			if err := s.allocPrevOwnerCleanLocked(ctx, h, a); err != nil {
				return
			}
			// The record landed before the door could finish: it may not
			// have taken the app's image keys yet (spec §5).
			s.convergeLandedImageKeysLocked(ctx, a.Account, a.App, a.Host)
			_ = s.settleAllocation(ctx, a, lifetimeCommitted, nil)
			return
		case ours && obs.Present:
			if err := s.allocCleanLocked(ctx, h, a, obs.ETag, createPlan{}); err != nil {
				return
			}
			if err := s.allocPrevOwnerCleanLocked(ctx, h, a); err != nil {
				return
			}
			_, _ = s.allocRecordLocked(ctx, a, false)
			return
		case ours:
			if err := s.allocPrevOwnerCleanLocked(ctx, h, a); err != nil {
				return
			}
			_, _ = s.allocRecordLocked(ctx, a, false)
			return
		case (slot == nil && a.PredecessorETag == "") || (slot != nil && obs.SlotETag == a.PredecessorETag):
			if err := s.allocSlotLocked(ctx, a); err != nil {
				return
			}
			continue // the slot is ours now: on from what is there
		}
		s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s: the slot is %+v and the record %v; it stays pending", a.OpID, a.Host, slot, obs.Present)
		return
	}
}

// restoredGate is a, with the gate of the instance it restores in its body.
// A restore allocated by this console carries it already. One left pending
// by an older console may not, and its body is what recovery writes. The
// change is in memory: the row keeps what the older console wrote. An error
// means the retired gate cannot be known or used, so nothing may be written.
// A retired body that also has a sign-in gate, which the door now refuses to
// restore, gives its password alone: the record comes back closed.
func (s *Server) restoredGate(ctx context.Context, a Allocation) (Allocation, error) {
	if a.RestoreOf == "" {
		return a, nil
	}
	var rec provision.Record
	if err := json.Unmarshal(a.Body, &rec); err != nil {
		return a, fmt.Errorf("decode the allocation's body: %w", err)
	}
	if rec.Gate != "" {
		return a, nil
	}
	raw, err := s.store.RetirementBody(ctx, a.RestoreOf)
	if err != nil {
		return a, err
	}
	retired, err := provision.DecodeRecord(raw)
	if err != nil {
		return a, fmt.Errorf("decode the body of retirement %s: %w", a.RestoreOf, err)
	}
	if retired.Gate == "" {
		return a, nil
	}
	if err := usableGate(retired.Gate); err != nil {
		return a, fmt.Errorf("retirement %s: %w", a.RestoreOf, err)
	}
	rec.Gate = retired.Gate
	body, err := json.Marshal(rec)
	if err != nil {
		return a, err
	}
	a.Body = body
	return a, nil
}

// allocationLostFirstKind reports whether a's body is a binary instance
// (binaryInstance) of an app whose established kind is rootfs: an instance
// that can never serve (§5.0). The ship's first-kind slot counts pending
// allocations and refuses (firstRootfsShipRefusal), so this is a backstop
// for a kind fixed without that check. A body that does not decode, or a
// kind that cannot be read, is an error, never an answer.
func (s *Server) allocationLostFirstKind(ctx context.Context, a Allocation) (bool, error) {
	var rec provision.Record
	if err := json.Unmarshal(a.Body, &rec); err != nil {
		return false, fmt.Errorf("decode its body: %w", err)
	}
	if !binaryInstance(rec) {
		return false, nil
	}
	info, err := release.EstablishedKind(ctx, s.cfg.Releases, a.Account, a.App)
	if err != nil {
		return false, err
	}
	return info.Kind == release.KindRootfs, nil
}

// allocationAppAlive reports whether the app lifetime that authorised a is
// still the app's: its apps row exists under the same lifetime, untrashed,
// and the store has no trash marker for it. A read that fails is an error,
// never an answer.
func (s *Server) allocationAppAlive(ctx context.Context, a Allocation) (bool, error) {
	acct, err := s.store.AccountBySqid(a.Account)
	if err != nil {
		return false, err
	}
	if acct == nil {
		return false, nil
	}
	life, err := s.store.AppLife(acct.ID, a.App)
	if err != nil {
		return false, err
	}
	marker, err := release.ReadAppTombstone(ctx, s.cfg.Releases, a.Account, a.App)
	if err != nil {
		return false, err
	}
	return life != nil && life.Lifetime == a.AppLifetime && !life.Trashed() && marker == nil, nil
}
