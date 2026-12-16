package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Retirement through a tombstone (self-serve moves plan 1, Task 4; spec
// §6.4). Every claims-off removal of an instance record admitted with
// lifetimes on goes through a persisted retirement (record_retirements) of
// one kind:
//
//   - normal: a valid record at N under its live slot {N, this key}: N1 the
//     record becomes its tombstone (WriteRecord against the exact bytes read,
//     the sequence on), N2 the slot retires by CAS from the captured ETag, N3
//     the tombstone is deleted on its ETag;
//   - orphan: an owned live slot with no record: O1 the slot retires (Task 3);
//   - cleanup: a stale or corrupt body beside an owned live slot: C1 the slot
//     retires first, C2 the body is deleted on its ETag.
//
// The slot always retires before the key is absent, so no create-only write
// of an earlier incarnation can land on an empty key under a live slot. Once
// the row is durable no failure returns an ordinary error: the outcome is
// errLifetimePending (recovery owns the row), a persisted terminal state, or
// success. A retirement is terminated refused or void on evidence that the
// record changed only after fenceRecord rewrote the current body; on slot
// evidence (a successor) it is void with no record fence.

const (
	msgRetireRefused         = "the instance changed while it was being deleted. check it and try again"
	msgLifetimeDeletePending = "could not confirm the instance was deleted. check again in a minute"
)

// errRetireRefused: the record this retirement captured was changed within
// its own lifetime (another ETag at the same incarnation). The record is
// fenced and stands; the row is refused.
var errRetireRefused = errors.New("console: the record changed in its lifetime; the retirement is refused")

// errRetireExpectation is a caller stating more than one expectation: a
// programming error, answered 500 by every door.
var errRetireExpectation = errors.New("console: a retirement states more than one expectation")

// The named expectations (provision.RetireExpectation).
var (
	// retireExpectAbsent: the caller saw no record; a record present now is
	// left untouched.
	retireExpectAbsent = provision.RetireExpectation{Absent: true}
	// retireAny: retire whatever is current (detach).
	retireAny = provision.RetireExpectation{}
)

// retireExpectETag binds the retirement to the caller's read. An empty ETag
// is a programming error.
func retireExpectETag(etag string) provision.RetireExpectation {
	if etag == "" {
		panic("console: retireExpectETag of an empty ETag")
	}
	return provision.RetireExpectation{ETag: etag}
}

// retireExpectIncarnation binds the retirement to the lifetime the caller
// made. Incarnation 0 names no lifetime and is a programming error.
func retireExpectIncarnation(n uint64) provision.RetireExpectation {
	if n == 0 {
		panic("console: retireExpectIncarnation of incarnation 0")
	}
	return provision.RetireExpectation{Incarnation: n}
}

// retireRounds bounds the retirement dispatcher of one entry.
const retireRounds = 10

// retireRecordWithLifetime retires acct/app/host's record as expect states,
// under s.lockApp then the hostname lock (the lock table). See
// retireRecordWithLifetimeLocked for the answers.
func (s *Server) retireRecordWithLifetime(ctx context.Context, h signinHold, acct, app, host string, expect provision.RetireExpectation) error {
	if expect.Set() > 1 {
		return errRetireExpectation
	}
	// The canary-retire guard's evidence, first. The steps below begin the
	// deletion itself, for the record as they find it.
	s.noteRecordDeletion(acct, app, time.Now())
	return s.withAppHost(acct, app, host, func() error {
		return s.retireRecordWithLifetimeLocked(ctx, h, acct, app, host, expect)
	})
}

// retireRecordWithLifetimeLocked is the retirement under both locks, which
// the caller holds (detach's and the purge's form). nil means the key is
// absent (or was left untouched on purpose: an expectation the current
// record does not meet) and the slot, if any, is retired or someone else's.
// Otherwise: release.ErrCASConflict (an ETag expectation not met, or a
// legacy record that moved before its migration), errLifetimeSettling
// (another operation of the hostname is pending), errRetireRefused,
// errLifetimePending, errRetireExpectation, or a read error with nothing
// persisted.
func (s *Server) retireRecordWithLifetimeLocked(ctx context.Context, h signinHold, acct, app, host string, expect provision.RetireExpectation) error {
	if expect.Set() > 1 {
		return errRetireExpectation
	}
	ctx = provision.WithLifetimes(ctx, s.judge)
	key := provision.RecordKey(acct, app, host)
	if err := s.admit(host, ""); err != nil {
		return err
	}
	obs, err := s.classifyLocked(ctx, acct, app, host)
	if err != nil {
		return err
	}
	slot := obs.Slot
	owned := slotOwnedBy(slot, acct, app)
	// The caller's expectation.
	switch {
	case expect.Absent && obs.Present:
		return nil
	case expect.ETag != "" && (!obs.Present || obs.ETag != expect.ETag):
		return fmt.Errorf("console: lifetimes: %s changed since it was read: %w", key, release.ErrCASConflict)
	case expect.Incarnation != 0 && !(obs.Present && obs.Rec != nil && obs.Rec.Incarnation == expect.Incarnation &&
		owned && slot.Incarnation == expect.Incarnation):
		return nil
	}
	// The fleet seed hold (Task 16 review P1-1): a fleet file seed whose box
	// has not proved it gone is never retired, whichever entrance asked.
	// Read under both locks, before anything is persisted.
	// Asked of the stored body, not obs.Rec: a stale or corrupt body has
	// no Rec, and is held all the same (fleetSeedHoldRaw).
	if obs.Present {
		if err := fleetSeedHoldRaw(host, obs.Raw); err != nil {
			return err
		}
	}
	liveOwned := owned && slot.State == provision.SlotLive
	switch {
	case !obs.Present && slot == nil: // (a)
		return nil
	case !obs.Present && liveOwned: // (b): an orphan
		if err := s.retireSlotOrphanLocked(ctx, h, host, slot, obs.SlotETag, ""); !errors.Is(err, errLifetimeSettling) {
			return err
		}
		return nil // a successor took the slot: void
	case !obs.Present: // (c): another key's slot, or retired
		return nil
	case obs.Verdict == provision.LifetimeStale || obs.Verdict == provision.LifetimeCorrupt: // (d), (g)
		return s.retireStaleLocked(ctx, h, acct, app, host, obs, liveOwned)
	}
	rec, etag, slotETag := obs.Rec, obs.ETag, obs.SlotETag
	// The candidate for restore evidence (#658): the exact bytes at
	// RecordETag. A record migrated in this call keeps none (its migrated
	// bytes are not to hand, and it has no allocation at its incarnation).
	body := obs.Raw
	if rec.Incarnation == 0 && slot == nil { // (e): legacy, bound to this read
		mrec, _, metag, state, err := s.migrateHostLifetimeLocked(ctx, h, acct, app, host, obs.ETag)
		switch {
		case errors.Is(err, release.ErrCASConflict):
			return err
		case state != lifetimeCommitted:
			if err != nil && !errors.Is(err, errLifetimePending) && !errors.Is(err, errLifetimeSettling) {
				log.Printf("console: lifetimes: retire %s: migrate it first: %v", key, err)
				jobFailed(ctx, fmt.Errorf("lifetimes: retire %s: migrate it first: %w", key, err))
			}
			return errLifetimeSettling
		}
		if slot, slotETag, err = provision.ReadHostIncarnation(ctx, s.cfg.Releases, host); err != nil {
			return fmt.Errorf("console: lifetimes: retire %s: read the migrated slot: %w", key, err)
		}
		rec, etag, body = mrec, metag, nil
		liveOwned = slotOwnedBy(slot, acct, app) && slot.State == provision.SlotLive
	}
	// (f)
	if !liveOwned || rec == nil || rec.Retired || rec.Incarnation != slot.Incarnation {
		log.Printf("console: lifetimes: retire %s: the record (%v) and the slot (%+v) are no lifetime this console can retire", key, rec != nil, slot)
		return errLifetimeSettling
	}
	// The dispatcher re-reads the exact bytes it acts on (N1 is bound to
	// RecordETag).
	opID, err := newLifetimeOpID()
	if err != nil {
		return err
	}
	r := Retirement{OpID: opID, Kind: retireNormal, Account: acct, App: app, Host: host, Incarnation: rec.Incarnation,
		RecordETag: etag, SlotETag: slotETag, SlotIntent: slot.Intent, State: lifetimePending, RecordBody: body}
	if err := s.store.BeginRetirement(r); err != nil {
		return fmt.Errorf("console: lifetimes: begin the retirement of %s: %w", host, err)
	}
	// Durable from here: pending, terminal or done.
	return s.retirementStepsLocked(ctx, h, r)
}

// retireStaleLocked is cases (d) and (g): a body the slot does not vouch for.
// A corrupt body is copied aside first. Beside a live slot of this key it is
// a cleanup retirement (the slot first); otherwise the body is removed on its
// ETag with no intent, and a conflict is another writer still settling.
func (s *Server) retireStaleLocked(ctx context.Context, h signinHold, acct, app, host string, obs provision.Observation, liveOwned bool) error {
	key := provision.RecordKey(acct, app, host)
	if obs.Verdict == provision.LifetimeCorrupt {
		if err := s.quarantineCopy(ctx, acct, app, host, obs.Raw, obs.ETag); err != nil {
			return err
		}
	}
	if liveOwned {
		opID, err := newLifetimeOpID()
		if err != nil {
			return err
		}
		r := Retirement{OpID: opID, Kind: retireCleanup, Account: acct, App: app, Host: host, Incarnation: obs.Slot.Incarnation,
			RecordETag: obs.ETag, SlotETag: obs.SlotETag, SlotIntent: obs.Slot.Intent, State: lifetimePending}
		if err := s.store.BeginRetirement(r); err != nil {
			return fmt.Errorf("console: lifetimes: begin the cleanup of %s: %w", host, err)
		}
		return s.retirementStepsLocked(ctx, h, r)
	}
	switch err := s.deleteRecordIfMatch(ctx, h, acct, app, key, obs.ETag); {
	case err == nil:
		return nil
	case errors.Is(err, release.ErrCASConflict):
		return errLifetimeSettling
	default:
		return fmt.Errorf("console: lifetimes: remove the stale body %s: %w", key, err)
	}
}

// retirementStepsLocked is the retirement dispatcher, the one way into the
// steps at the first entry and at every recovery: classify, choose from the
// observation and the row alone, act, and classify again. With owned,
// succ = a later incarnation or another key, pred = the captured live slot,
// retired = this key's slot at N retired:
//
//   - succ: void (slot evidence; no record fence);
//   - retired: any body under the key is stale and is deleted on its ETag
//     (re-read once on a conflict), then committed;
//   - neither succ, pred nor retired: pending, logged once an hour;
//   - pred, orphan: O1 (Task 3's steps);
//   - pred, cleanup: C1, then the retired branch (C2);
//   - pred, normal: absent → N2; corrupt → quarantine, convert to cleanup;
//     the tombstone at N → N2; another incarnation → fence, void; the
//     captured bytes → N1; another ETag at N → fence, refused.
//
// A failed write or re-read is pending, never a terminal branch.
//
// A normal row with a captured body is marked restorable (#658, spec §5)
// once its tombstone is proven, and the mark is durable before N2 or N3:
// N1's own write landed, or a tombstone observed at the key (the pred
// branch before N2, the retired branch before N3) is the one written over
// exactly that body (provenTombstone). A failed mark is pending, so the
// tombstone stays for the next pass to prove.
func (s *Server) retirementStepsLocked(ctx context.Context, h signinHold, r Retirement) error {
	key := provision.RecordKey(r.Account, r.App, r.Host)
	logf := func(format string, args ...any) {
		log.Printf("console: lifetimes: retirement %s (%s) of %s: "+format, append([]any{r.OpID, r.Kind, r.Host}, args...)...)
	}
	// pending is a failed read or write: logged as before, and the failure
	// of the run it is in (jobs.go), so a recovery pass that leaves the
	// retirement pending is not OK. The next pass retries it.
	pending := func(step string, err error) error {
		if step == "" {
			logf("%v (pending)", err)
			jobFailed(ctx, fmt.Errorf("lifetimes: retirement %s of %s: %w", r.OpID, r.Host, err))
		} else {
			logf("%s: %v (pending)", step, err)
			jobFailed(ctx, fmt.Errorf("lifetimes: retirement %s of %s: %s: %w", r.OpID, r.Host, step, err))
		}
		return errLifetimePending
	}
	// Before anything is deleted: N1 turns the record into its tombstone,
	// which every reader takes as gone, and recovery enters here with no
	// wrapper of its own (#415).
	if err := s.beginRecordDeletion(ctx, r.Account, r.App, key); err != nil {
		return pending("begin the deletion", err)
	}
	ctx = provision.WithLifetimes(ctx, s.judge)
	marked := false
	mark := func() error {
		if marked || r.Kind != retireNormal || r.RecordBody == nil {
			return nil
		}
		if err := s.store.MarkRetirementRestorable(r.OpID); err != nil {
			return pending("record the restore evidence", err)
		}
		marked = true
		return nil
	}
	for round := 0; round < retireRounds; round++ {
		obs, err := s.classifyLocked(ctx, r.Account, r.App, r.Host)
		if err != nil {
			return pending("", err)
		}
		slot := obs.Slot
		owned := slotOwnedBy(slot, r.Account, r.App)
		succ := slot != nil && (slot.Incarnation > r.Incarnation || !owned)
		pred := slot != nil && owned && slot.Incarnation == r.Incarnation && slot.State == provision.SlotLive && slot.Intent == r.SlotIntent
		retired := slot != nil && owned && slot.Incarnation == r.Incarnation && slot.State == provision.SlotRetired
		switch {
		case succ:
			return s.settleRetirement(ctx, r, lifetimeVoid, nil)
		case retired:
			if obs.Present {
				if provenTombstone(r, obs) {
					if err := mark(); err != nil {
						return err
					}
				}
				if err := s.deleteUnderRetiredSlot(ctx, h, r, true); err != nil {
					return pending("remove the body under the retired slot", err)
				}
			}
			return s.settleRetirement(ctx, r, lifetimeCommitted, nil)
		case !pred:
			s.lifetimeLogHourly("retirement "+r.OpID, "console: lifetimes: retirement %s of %s: the slot is neither its own nor a successor (%+v); it stays pending", r.OpID, r.Host, slot)
			return errLifetimePending
		}
		switch r.Kind {
		case retireOrphan:
			return s.orphanStepsLocked(ctx, h, r)
		case retireCleanup:
			if done, err := s.retireSlotStep(ctx, r, logf); done {
				return err
			}
			continue // C2 from the retired branch
		}
		// normal, under its own live slot.
		switch rec := obs.Rec; {
		case !obs.Present:
			// The record is gone beneath the live slot (an older delayed
			// deletion): N2, then committed with no tombstone to remove.
			if done, err := s.retireSlotStep(ctx, r, logf); done {
				return err
			}
		case obs.Verdict == provision.LifetimeCorrupt:
			if err := s.quarantineCopy(ctx, r.Account, r.App, r.Host, obs.Raw, obs.ETag); err != nil {
				return pending("quarantine the corrupt body", err)
			}
			if err := s.store.ConvertRetirementKind(r.OpID, retireCleanup, obs.ETag); err != nil {
				return pending("convert to a cleanup", err)
			}
			r.Kind, r.RecordETag, r.RecordBody = retireCleanup, obs.ETag, nil
		case rec.Retired && rec.Incarnation == r.Incarnation:
			if provenTombstone(r, obs) {
				if err := mark(); err != nil {
					return err
				}
			}
			if done, err := s.retireSlotStep(ctx, r, logf); done { // N2, then N3 from the retired branch
				return err
			}
		case rec.Incarnation != r.Incarnation:
			_, redispatch, err := s.terminateFenced(ctx, r.Account, r.App, r.Host, fenceOwner{Tombstone: true, Incarnation: r.Incarnation}, func() error {
				return s.store.SetRetirementState(r.OpID, lifetimeVoid)
			})
			switch {
			case err != nil:
				return errLifetimePending
			case redispatch:
				continue
			}
			return nil
		case obs.ETag == r.RecordETag:
			// N1: the exact bytes captured become their tombstone.
			tomb, err := provision.TombstoneBody(obs.Raw)
			if err != nil {
				return pending("the tombstone of "+key, err)
			}
			_, _, err = provision.WriteRecord(provision.WithRecordSequence(ctx), s.cfg.Releases, key, obs.Raw, tomb, obs.ETag)
			if err != nil && !errors.Is(err, release.ErrCASConflict) {
				return pending("write the tombstone", err)
			}
			if err == nil && bytes.Equal(obs.Raw, r.RecordBody) {
				// N1's own CAS on the captured bytes landed: proven.
				if err := mark(); err != nil {
					return err
				}
			}
			// Landed or lost: on from what is there now.
		default:
			// The same lifetime under another ETag: changed in its lifetime.
			_, redispatch, err := s.terminateFenced(ctx, r.Account, r.App, r.Host, fenceOwner{Tombstone: true, Incarnation: r.Incarnation}, func() error {
				return s.store.SetRetirementState(r.OpID, lifetimeRefused)
			})
			switch {
			case err != nil:
				return errLifetimePending
			case redispatch:
				continue
			}
			return errRetireRefused
		}
	}
	logf("no settled step after %d rounds (pending)", retireRounds)
	return errLifetimePending
}

// provenTombstone reports whether obs is the tombstone N1 writes over r's
// captured body (#658, spec §5): a normal row with a body, a retired record
// at the key with the row's incarnation, and a record_seq exactly one past
// the body's (TombstoneBody keeps record_seq and WriteRecord advances it by
// one; a body with no counter reads as 0). Anything unreadable is no proof.
func provenTombstone(r Retirement, obs provision.Observation) bool {
	if r.Kind != retireNormal || r.RecordBody == nil || !obs.Present || obs.Rec == nil ||
		!obs.Rec.Retired || obs.Rec.Incarnation != r.Incarnation {
		return false
	}
	_, base, err := provision.RecordSequence(r.RecordBody)
	if err != nil || base == ^uint64(0) {
		return false
	}
	_, seq, err := provision.RecordSequence(obs.Raw)
	return err == nil && seq == base+1
}

// retireSlotStep is N2, O1 and C1's slot write. done reports that the caller
// returns err; otherwise the slot is retired and the dispatcher goes on.
func (s *Server) retireSlotStep(ctx context.Context, r Retirement, logf func(string, ...any)) (bool, error) {
	switch disp, err := s.retireSlotLocked(ctx, r); disp {
	case slotSuperseded:
		return true, s.settleRetirement(ctx, r, lifetimeVoid, nil)
	case slotUnreadable:
		logf("retire the slot: %v (pending)", err)
		jobFailed(ctx, fmt.Errorf("lifetimes: retirement %s of %s: retire the slot: %w", r.OpID, r.Host, err))
		return true, errLifetimePending
	}
	return false, nil
}

// recoverRetirementLocked is recovery of a normal or cleanup retirement:
// admitted against every other pending operation of the hostname, then the
// dispatcher from a fresh classification. The caller holds s.lockApp then
// the hostname lock.
func (s *Server) recoverRetirementLocked(ctx context.Context, h signinHold, r Retirement) {
	logKey := "retirement " + r.OpID
	if err := s.admit(r.Host, r.OpID); err != nil {
		s.lifetimeLogHourly(logKey, "console: lifetime recovery: retirement %s of %s waits: %v", r.OpID, r.Host, err)
		return
	}
	if err := s.retirementStepsLocked(ctx, h, r); errors.Is(err, errLifetimePending) {
		s.lifetimeLogHourly(logKey, "console: lifetime recovery: retirement %s of %s stays pending", r.OpID, r.Host)
	}
}

// lifetimeRetireRefusal maps a retirement's error onto a door's answer:
// settling and refused are 409s, pending is pendingStatus with the door's
// own sentence. ok is false for release.ErrCASConflict and ordinary errors
// (errRetireExpectation among them), which each door answers as it always
// has.
func lifetimeRetireRefusal(err error, settlingMsg, pendingMsg string, pendingStatus int) (*doorRefusal, bool) {
	switch {
	case errors.Is(err, errLifetimeSettling):
		return &doorRefusal{Status: http.StatusConflict, Msg: settlingMsg}, true
	case errors.Is(err, errRetireRefused):
		return &doorRefusal{Status: http.StatusConflict, Msg: msgRetireRefused}, true
	case errors.Is(err, errLifetimePending):
		return &doorRefusal{Status: pendingStatus, Msg: pendingMsg}, true
	}
	return nil, false
}
