package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The create protocol (self-serve moves plan 1, Task 3; spec §6.4). A
// claims-off create admitted on allocates the hostname's next incarnation
// through a persisted intent (host_allocations), writes the slot naming this
// record key and operation, then the record, then commits the intent. Once
// the intent is durable no failure returns an ordinary error: the outcome is
// errLifetimePending (the recovery pass owns it), a persisted terminal state,
// or the record. The slot is never deleted and never advanced to abandon a
// create, and every slot write names the exact prior state it replaces.

// createPlan is what step 2 found: the slot the allocation replaces (nil for
// none) and the stale bodies step 5 removes. owner* is a stale body under the
// retired slot's previous owner key. Its key is persisted with the
// allocation (Allocation.PrevOwnerKey), so recovery finishes its removal
// when the create could not.
type createPlan struct {
	slot           *provision.HostIncarnation
	slotETag       string
	staleETag      string
	ownerAccount   string
	ownerApp       string
	ownerStaleETag string
}

// createRecordWithLifetime is the one protocol every claims-off creation path
// admitted on runs (the create, seed and import doors): s.lockApp, then
// withHostname, then createRecordWithLifetimeLocked. lifetime is the
// apps.lifetime the door read before taking any lock.
func (s *Server) createRecordWithLifetime(ctx context.Context, h signinHold, rec provision.Record, lifetime string) (*provision.Record, error) {
	trace := objstore.TraceFrom(ctx) // a private create's timing (#1653 Step 0)
	defer trace.Step("record")()
	var out *provision.Record
	err := s.withAppHost(rec.Account, rec.App, rec.Host, func() error {
		var err error
		if out, err = s.createRecordWithLifetimeLocked(ctx, h, rec, lifetime); err == nil {
			instanceCreateStage(instanceCreateAfterRecordWrite, rec.Host) // still under both locks
		}
		return err
	})
	trace.Fail("record", err)
	return out, err
}

// createRecordWithLifetimeLocked is the protocol under both locks, which the
// caller holds (the attach door's form). It returns the record as written,
// or: release.ErrCASConflict (a valid record under this key, the slot
// untouched), *hostHeldError, *regionalHostError, *lifetimeAppError,
// errLifetimeSettling, errLifetimePending, or a read error with nothing
// persisted.
func (s *Server) createRecordWithLifetimeLocked(ctx context.Context, h signinHold, rec provision.Record, lifetime string) (*provision.Record, error) {
	defer s.copiesCreateNameLock(ctx)()
	if err := refuseReservedEnding(rec); err != nil {
		return nil, err
	}
	if err := s.demoRecordReservation(ctx, rec); err != nil {
		return nil, err
	}
	if len(rec.Maintenance) != 0 {
		return nil, provision.ErrMaintenanceProjection
	}
	// The first-kind boundary (rootfs.go): under the app lock the caller
	// holds, before anything is read for the protocol or persisted.
	if err := s.firstKindRecheck(ctx, rec); err != nil {
		return nil, err
	}
	// The owned-environment boundary (teamenv.go), the same shape.
	if err := s.ownedBindingRecheck(ctx, rec); err != nil {
		return nil, err
	}
	ctx = provision.WithLifetimes(ctx, s.judge)
	host := rec.Host
	// Step 0: the app's lifecycle, under the app lock.
	acct, life, err := s.lifetimeAppCheck(ctx, rec.Account, rec.App, lifetime)
	if err != nil {
		return nil, err
	}
	unlockFloor, err := s.copiesCreateCheck(ctx, &rec)
	if err != nil {
		return nil, err
	}
	defer unlockFloor()
	// The serving judgement (ruled 2026-11-14), under the app lock the
	// caller holds, before the write.
	if ref := s.judgeServing(ctx, rec.Account, rec.App, servingChange{record: &rec}); ref != nil {
		return nil, &statelessSelectionError{ref}
	}
	// The regional recheck (#447, spec §6.3 rev 5): the door's claim check
	// ran before any lock, so a regional claim written since is caught here,
	// under the hostname exclusion and before BeginAllocation. A refusal
	// after that point would leave a pending allocation that recovery
	// completes into the very record this refuses.
	if err := s.regionalRecheck(ctx, rec); err != nil {
		return nil, err
	}
	// An app with a process size (#1743, apiprocesssize.go): under the app
	// lock the caller holds, on the record about to be written, which it
	// may label, and before the allocation begins, since a refusal after
	// that would leave a pending allocation.
	if ref := s.sizedCreate(ctx, acct, rec.App, &rec, createDoorOf(ctx)); ref != nil {
		return nil, &hostsUsedError{*ref}
	}
	// A restore's deciding evaluation (instance restore #658, spec §3 items
	// 1 and 5): both stages again, under the app lock and the hostname
	// exclusion held here, about the record about to be written, and before
	// anything below may answer for it, whatever the record's kind. Its
	// verdict alone decides the restore for the rest of this hold.
	ask, restoring := restoreFrom(ctx)
	var restored restoreVerdict
	if restoring {
		// The history's admission (S5, S4) first, and only here for a
		// restore: nothing between the deciding evaluation and the mark may
		// answer for it but a store or bucket error. Both stay fail-closed.
		if rec.DataKind() {
			if ref := s.gateDataCreate(ctx, rec.Host, rec.Region); ref != nil {
				return nil, &hostsUsedError{*ref}
			}
		}
		ask.Account, ask.App, ask.Host, ask.AccountID, ask.Lifetime = rec.Account, rec.App, host, acct.ID, life.Lifetime
		shape := rec
		ask.Shape = &shape
		restored = s.restoreProof(ctx, ask)
		switch {
		case restored.Duplicate:
			return nil, fmt.Errorf("console: lifetimes: restore %s: a record of this lifetime exists: %w", host, release.ErrCASConflict)
		case restored.Refusal != nil:
			return nil, &hostsUsedError{*restored.Refusal}
		}
		// The request has no password field, so the retired record's gate
		// comes back here, before the body is marshalled: the allocation, the
		// record's first write and a recovery replay all carry it. Its
		// evidence (GateSince, GateIndexGen) does not: the sign-in gate's
		// wait is counted afresh.
		rec.Gate = restored.Body.Gate
	}
	// Step 1.
	if err := s.admit(host, ""); err != nil {
		return nil, err
	}
	// Step 2.
	plan, err := s.planCreateLocked(ctx, h, acct, rec)
	if err != nil {
		return nil, err
	}
	// Step 3.
	last, err := s.store.LastIncarnation(host)
	if err != nil {
		return nil, fmt.Errorf("console: lifetimes: last incarnation of %s: %w", host, err)
	}
	base := last
	if plan.slot != nil && plan.slot.Incarnation > base {
		base = plan.slot.Incarnation
	}
	if base >= math.MaxInt64 {
		return nil, fmt.Errorf("console: lifetimes: %s: %w", host, provision.ErrLifetimeExhausted)
	}
	opID, err := newLifetimeOpID()
	if err != nil {
		return nil, err
	}
	rec.Incarnation, rec.RecordSeq, rec.Retired, rec.IncarnationMigrating = base+1, 0, false, ""
	body, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	a := Allocation{OpID: opID, Account: rec.Account, App: rec.App, Host: host, Incarnation: rec.Incarnation,
		State: lifetimePending, Body: body, PredecessorETag: plan.slotETag, StaleETag: plan.staleETag,
		AppLifetime: life.Lifetime}
	if plan.ownerStaleETag != "" {
		a.PrevOwnerKey = provision.RecordKey(plan.ownerAccount, plan.ownerApp, host)
	}
	// The hostname history (hostsused.go): a data kind is admitted
	// (gateDataCreate) and marks its hostname after every check above,
	// step 2's record read among them, and before anything is persisted. Nothing is durable yet, so a refusal leaves
	// nothing behind.
	var obs markObservation
	if rec.DataKind() {
		if !restoring { // a restore was admitted before its deciding evaluation
			if ref := s.gateDataCreate(ctx, rec.Host, rec.Region); ref != nil {
				return nil, &hostsUsedError{*ref}
			}
		}
		var ref *doorRefusal
		obs, ref = s.markForCreate(ctx, recordUse(rec))
		switch {
		case ref == nil:
		case markConflicted(ref, host) && restoring:
			// The mark is this lineage's own: the deciding evaluation read
			// it naming this account and app, and found the restore
			// eligible. Nothing else passes a conflicting mark.
		case markConflicted(ref, host):
			// C2: S1, unless a restore of this same request would pass.
			return nil, &hostsUsedError{s.restoreHint(ctx, rec, acct.ID, life.Lifetime, *ref)}
		default:
			return nil, &hostsUsedError{*ref}
		}
	}
	// The restore origin (restore_origin.go; #658 spec §4 stage 2 item 3):
	// only the instance door's plain create, and only when this create's own
	// mark step read the history active and wrote the mark fresh, with
	// lifetimes on. The record's own seed and demo markers are a second
	// check, never the first. A restore never sets it (it sets RestoreOf).
	a.RestoreOrigin = originEligible(ctx) && rec.DataKind() && obs.fresh && obs.active && s.lifetimesOn() &&
		rec.Seed == nil && rec.Demo == nil && rec.DemoClaim == nil
	if restoring {
		a.RestoreOf = restored.RetirementOp
	}
	if err := s.store.BeginAllocation(a); err != nil {
		return nil, fmt.Errorf("console: lifetimes: begin allocation of %s: %w", host, err)
	}
	// Durable from here: pending, terminal or the record, never an
	// ordinary error.
	if err := s.allocSlotLocked(ctx, a); err != nil {
		return nil, err
	}
	if err := s.allocCleanLocked(ctx, h, a, a.StaleETag, plan); err != nil {
		return nil, err
	}
	return s.allocRecordLocked(ctx, a, true)
}

// lifetimeAppCheck is step 0: the account, then the apps row and the store's
// trash marker, read under the app lock. lifetime is the apps.lifetime the
// door admitted the request on; a different one is a purge and a recreate
// under the same name since.
func (s *Server) lifetimeAppCheck(ctx context.Context, sqid, app, lifetime string) (*Account, *AppLife, error) {
	acct, err := s.store.AccountBySqid(sqid)
	if err != nil {
		return nil, nil, fmt.Errorf("console: lifetimes: account %s: %w", sqid, err)
	}
	if acct == nil {
		return nil, nil, fmt.Errorf("console: lifetimes: account %s: %w", sqid, os.ErrNotExist)
	}
	life, err := s.store.AppLife(acct.ID, app)
	if err != nil {
		return nil, nil, &lifetimeAppError{http.StatusBadGateway, msgLifetimeAppUnreadable, err}
	}
	if life == nil {
		// The app is gone. Every door answers this as its family's
		// byte-identical http.NotFound (writeDoorRefusalJSON,
		// renderDoorRefusal); the text is never shown.
		return nil, nil, &lifetimeAppError{http.StatusNotFound, "404 page not found", os.ErrNotExist}
	}
	marker, err := release.ReadAppTombstone(ctx, s.cfg.Releases, sqid, app)
	if err != nil {
		return nil, nil, &lifetimeAppError{http.StatusBadGateway, msgLifetimeAppUnreadable, err}
	}
	if marker != nil || life.Trashed() {
		return nil, nil, &lifetimeAppError{Status: http.StatusConflict, Msg: msgLifetimeAppTrashed}
	}
	if life.Lifetime != lifetime {
		return nil, nil, &lifetimeAppError{Status: http.StatusConflict, Msg: msgLifetimeAppChanged}
	}
	return acct, life, nil
}

// planCreateLocked is step 2. A valid record under this key is the create's
// conflict. A live slot whose record key has no record is an orphan (a
// purge deleted the record, or a durable allocation row was lost, which this
// plan treats as outside its guarantees): it is retired first and the create
// continues from the retired slot. A live slot of this key with a corrupt or
// stale body is cleaned up first (retireStaleLocked, the corrupt bytes
// quarantined), and the create continues from the retired slot. Admission (step 1) ran under the same
// hostname lock, so no operation is pending for the hostname here. A live
// slot owned by another key with any record present under that key (valid,
// stale-looking or corrupt), or a holder hostHolder finds, refuses the
// create: another owner's slot is an orphan only when no record exists.
func (s *Server) planCreateLocked(ctx context.Context, h signinHold, acct *Account, rec provision.Record) (createPlan, error) {
	host := rec.Host
	for round := 0; ; round++ {
		obs, err := s.classifyLocked(ctx, rec.Account, rec.App, host)
		if err != nil {
			return createPlan{}, err
		}
		if validRecord(obs) {
			return createPlan{}, fmt.Errorf("console: lifetimes: %s: a record of this lifetime exists: %w", host, release.ErrCASConflict)
		}
		slot := obs.Slot
		owned := slotOwnedBy(slot, rec.Account, rec.App)
		if slot != nil && slot.State == provision.SlotLive {
			if !owned {
				other, err := s.classifyLocked(ctx, slot.Account, slot.App, host)
				if err != nil {
					return createPlan{}, err
				}
				// Only an absent record under the owner's key makes its
				// live slot an orphan. A present body of any verdict
				// (valid, stale-looking or corrupt) is the owner's to
				// settle: the create is refused and touches nothing.
				if other.Present {
					hold := &apexHold{Holder: slot.App}
					if slot.Account != rec.Account {
						hold.OtherAccount = slot.Account
					}
					return createPlan{}, &hostHeldError{Host: host, Hold: hold}
				}
			}
			if round > 0 {
				// The orphan was retired a moment ago and the slot is live
				// again: something outside this console wrote it.
				return createPlan{}, errLifetimeSettling
			}
			if owned && obs.Present {
				// A body this key's live slot does not vouch for (corrupt
				// or stale) is no orphan: it is cleaned up as Task 4's
				// cases (d) and (g), the corrupt bytes copied aside first,
				// then a cleanup retirement (the slot, then the body). The
				// create then classifies again. Nothing is durable before
				// the cleanup row, so a failure there (the copy among
				// them) touches nothing and answers pending.
				switch err := s.retireStaleLocked(ctx, h, rec.Account, rec.App, host, obs, true); {
				case err == nil:
				case errors.Is(err, errLifetimeSettling), errors.Is(err, errLifetimePending):
					return createPlan{}, err
				default:
					log.Printf("console: lifetimes: create %s: clean up the body under its live slot: %v (pending)", host, err)
					jobFailed(ctx, fmt.Errorf("lifetimes: create %s: clean up the body under its live slot: %w (pending)", host, err))
					return createPlan{}, errLifetimePending
				}
				continue
			}
			if err := s.retireSlotOrphanLocked(ctx, h, host, slot, obs.SlotETag, ""); err != nil {
				return createPlan{}, err
			}
			continue
		}
		plan := createPlan{slot: slot, slotETag: obs.SlotETag}
		if obs.Present {
			plan.staleETag = obs.ETag // a stale or corrupt body: never empty for a present one
		}
		if slot != nil && !owned {
			prev, err := s.classifyLocked(ctx, slot.Account, slot.App, host)
			if err != nil {
				return createPlan{}, err
			}
			if prev.Present && prev.Verdict == provision.LifetimeStale {
				plan.ownerAccount, plan.ownerApp, plan.ownerStaleETag = slot.Account, slot.App, prev.ETag
			}
		}
		switch hold, err := s.hostHolder(ctx, acct, host, rec.App); {
		case err != nil:
			return createPlan{}, fmt.Errorf("console: lifetimes: host holder of %s: %w", host, err)
		case hold != nil:
			return createPlan{}, &hostHeldError{Host: host, Hold: hold}
		}
		return plan, nil
	}
}

// allocationIntent is the slot intent of an allocation.
func allocationIntent(a Allocation) string { return "create " + a.OpID }

// allocationSlot is the slot an allocation writes.
func allocationSlot(a Allocation) provision.HostIncarnation {
	return provision.HostIncarnation{Incarnation: a.Incarnation, State: provision.SlotLive,
		Account: a.Account, App: a.App, Intent: allocationIntent(a)}
}

// allocationOwnsSlot reports whether slot is exactly the one a wrote.
func allocationOwnsSlot(slot *provision.HostIncarnation, a Allocation) bool {
	return slot != nil && *slot == allocationSlot(a)
}

// allocationSuperseded reports whether slot is a successor of a: a later
// incarnation, or a's incarnation held by another key or another intent.
func allocationSuperseded(slot *provision.HostIncarnation, a Allocation) bool {
	if slot == nil {
		return false
	}
	if slot.Incarnation > a.Incarnation {
		return true
	}
	return slot.Incarnation == a.Incarnation &&
		(!slotOwnedBy(slot, a.Account, a.App) || slot.Intent != allocationIntent(a))
}

// settleAllocation moves a to a terminal state and answers what the caller
// returns: done when the state is written, errLifetimePending when it could
// not be (recovery re-derives it).
func (s *Server) settleAllocation(ctx context.Context, a Allocation, state string, done error) error {
	if err := s.store.SetAllocationState(a.OpID, state); err != nil {
		log.Printf("console: lifetimes: allocation %s of %s: mark %s: %v", a.OpID, a.Host, state, err)
		jobFailed(ctx, fmt.Errorf("lifetimes: allocation %s of %s: mark %s: %w", a.OpID, a.Host, state, err))
		return errLifetimePending
	}
	return done
}

// allocSlotLocked is step 4: the slot, by CAS from the predecessor's ETag.
func (s *Server) allocSlotLocked(ctx context.Context, a Allocation) error {
	_, err := provision.WriteHostIncarnation(ctx, s.cfg.Releases, a.Host, allocationSlot(a), a.PredecessorETag)
	if err == nil {
		return nil
	}
	if !errors.Is(err, release.ErrCASConflict) {
		log.Printf("console: lifetimes: allocation %s of %s: write the slot: %v (pending)", a.OpID, a.Host, err)
		jobFailed(ctx, fmt.Errorf("lifetimes: allocation %s of %s: write the slot: %w (pending)", a.OpID, a.Host, err))
		return errLifetimePending
	}
	slot, _, rerr := provision.ReadHostIncarnation(ctx, s.cfg.Releases, a.Host)
	switch {
	case rerr != nil:
		log.Printf("console: lifetimes: allocation %s of %s: re-read the slot: %v (pending)", a.OpID, a.Host, rerr)
		jobFailed(ctx, fmt.Errorf("lifetimes: allocation %s of %s: re-read the slot: %w (pending)", a.OpID, a.Host, rerr))
		return errLifetimePending
	case allocationOwnsSlot(slot, a):
		return nil
	case allocationSuperseded(slot, a):
		return s.settleAllocation(ctx, a, lifetimeSuperseded, errLifetimeSettling)
	}
	// The predecessor again, or anything else: leave it to recovery.
	return errLifetimePending
}

// allocCleanLocked is step 5: the stale body under this key, on its ETag,
// and the best-effort stale body under the retired slot's previous owner.
// Any failure, a conflict included, leaves the allocation pending.
func (s *Server) allocCleanLocked(ctx context.Context, h signinHold, a Allocation, staleETag string, plan createPlan) error {
	if staleETag != "" {
		if err := s.deleteRecordIfMatch(ctx, h, a.Account, a.App, provision.RecordKey(a.Account, a.App, a.Host), staleETag); err != nil {
			log.Printf("console: lifetimes: allocation %s of %s: remove the stale record: %v (pending)", a.OpID, a.Host, err)
			jobFailed(ctx, fmt.Errorf("lifetimes: allocation %s of %s: remove the stale record: %w (pending)", a.OpID, a.Host, err))
			return errLifetimePending
		}
	}
	if plan.ownerStaleETag != "" {
		key := provision.RecordKey(plan.ownerAccount, plan.ownerApp, a.Host)
		if err := s.deleteRecordIfMatch(ctx, h, plan.ownerAccount, plan.ownerApp, key, plan.ownerStaleETag); err != nil {
			log.Printf("console: lifetimes: allocation %s of %s: remove the stale record under %s/%s: %v (pending)",
				a.OpID, a.Host, plan.ownerAccount, plan.ownerApp, err)
			jobFailed(ctx, fmt.Errorf("lifetimes: allocation %s of %s: remove the stale record under %s/%s: %w (pending)",
				a.OpID, a.Host, plan.ownerAccount, plan.ownerApp, err))
			return errLifetimePending
		}
	}
	return nil
}

// allocPrevOwnerCleanLocked is recovery's step 5 for the previous owner's
// stale body (merge review 5): with a.PrevOwnerKey set and the allocation's
// own slot live, the key is observed afresh on the bucket, and a body that
// slot does not vouch for is removed on its observed ETag, the create's
// conditional delete. A body gone already, or one the create's plan would
// not have removed (corrupt), is done. A read or delete that fails leaves
// the allocation pending, so recovery returns to it, logged once an hour.
func (s *Server) allocPrevOwnerCleanLocked(ctx context.Context, h signinHold, a Allocation) error {
	if a.PrevOwnerKey == "" {
		return nil
	}
	logKey := "allocation " + a.OpID + " previous owner"
	acctOf, _, _ := strings.Cut(strings.TrimPrefix(a.PrevOwnerKey, "apps/"), "/")
	acct, app, host, ok := provision.ParseRecordKey(a.PrevOwnerKey, map[string]bool{acctOf: true})
	if !ok || host != a.Host {
		s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s: the previous owner's key %q is not this host's record key; it is left alone", a.OpID, a.Host, a.PrevOwnerKey)
		return nil
	}
	prev, err := s.classifyLocked(ctx, acct, app, host)
	if err != nil {
		s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s: observe the previous owner's record %s: %v (pending)", a.OpID, a.Host, a.PrevOwnerKey, err)
		jobFailed(ctx, fmt.Errorf("lifetime recovery: allocation %s of %s: observe the previous owner's record %s: %w (pending)", a.OpID, a.Host, a.PrevOwnerKey, err))
		return errLifetimePending
	}
	if !prev.Present || prev.Verdict != provision.LifetimeStale {
		return nil
	}
	if !allocationOwnsSlot(prev.Slot, a) {
		s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s: the slot moved while removing the previous owner's record (pending)", a.OpID, a.Host)
		return errLifetimePending
	}
	if err := s.deleteRecordIfMatch(ctx, h, acct, app, a.PrevOwnerKey, prev.ETag); err != nil {
		s.lifetimeLogHourly(logKey, "console: lifetime recovery: allocation %s of %s: remove the stale record %s: %v (pending)", a.OpID, a.Host, a.PrevOwnerKey, err)
		jobFailed(ctx, fmt.Errorf("lifetime recovery: allocation %s of %s: remove the stale record %s: %w (pending)", a.OpID, a.Host, a.PrevOwnerKey, err))
		return errLifetimePending
	}
	return nil
}

// allocationDataKind reports whether an allocation's record is a data kind.
// A body that does not decode is treated as one: marking is the safe side.
func allocationDataKind(a Allocation) bool {
	var rec provision.Record
	if err := json.Unmarshal(a.Body, &rec); err != nil {
		return true
	}
	return rec.DataKind()
}

// allocRecordLocked is steps 6 and 7: the record create-only, with its
// record_seq introduced, then the intent committed.
//
// doorMarked is the create door's own call, which marked the hostname (or
// was refused) before BeginAllocation. Recovery's replays pass false: an
// allocation begun by an older console has no mark, so a data kind's
// hostname is marked, or required marked once active, first (hostsused.go).
func (s *Server) allocRecordLocked(ctx context.Context, a Allocation, doorMarked bool) (*provision.Record, error) {
	key := provision.RecordKey(a.Account, a.App, a.Host)
	if !doorMarked && allocationDataKind(a) && !s.recoveryMark(ctx, a) {
		return nil, errLifetimePending
	}
	if !doorMarked {
		// A recovery replay judges, as the door did, under the app lock
		// it holds, before it writes (Task 6 review P3, ruled 2026-11-14):
		// the switch may have gone on since the door's judgement. A
		// refused replay stays pending, and is judged again each pass.
		var rec provision.Record
		if err := json.Unmarshal(a.Body, &rec); err == nil {
			if ref := s.judgeServing(ctx, a.Account, a.App, servingChange{record: &rec}); ref != nil {
				log.Printf("console: lifetimes: allocation %s of %s: %s (pending)", a.OpID, a.Host, ref.Msg)
				return nil, errLifetimePending
			}
		}
	}
	published := s.publishedImageKeysLocked
	_, seq, err := provision.WriteRecord(provision.WithRecordSequence(ctx), s.cfg.Releases, key, []byte(`{}`), a.Body, "")
	if err != nil {
		if !errors.Is(err, release.ErrCASConflict) {
			log.Printf("console: lifetimes: allocation %s of %s: write the record: %v (pending)", a.OpID, a.Host, err)
			jobFailed(ctx, fmt.Errorf("lifetimes: allocation %s of %s: write the record: %w (pending)", a.OpID, a.Host, err))
			return nil, errLifetimePending
		}
		landed, _, rerr := s.readRecord(ctx, a.Account, a.App, a.Host)
		// Judged (a tombstone or a body its slot no longer vouches for reads
		// as absent): only this allocation's own lifetime counts as landed.
		if rerr != nil || landed.Incarnation != a.Incarnation {
			log.Printf("console: lifetimes: allocation %s of %s: the record write lost to another body (%v; pending)", a.OpID, a.Host, rerr)
			lost := rerr
			if lost == nil {
				lost = fmt.Errorf("incarnation %d landed, not %d", landed.Incarnation, a.Incarnation)
			}
			jobFailed(ctx, fmt.Errorf("lifetimes: allocation %s of %s: the record write lost to another body (%w; pending)", a.OpID, a.Host, lost))
			return nil, errLifetimePending
		}
		seq = landed.RecordSeq // a replay of this allocation landed
		published = s.convergeLandedImageKeysLocked
	}
	// The record is published: it takes the app's image keys now, under the
	// app lock every caller holds (spec §5), before the commit, so a commit
	// that fails leaves no keyless record standing until recovery. The door's
	// create and each recovery replay alike.
	published(ctx, a.Account, a.App, a.Host)
	var rec provision.Record
	if err := json.Unmarshal(a.Body, &rec); err != nil {
		log.Printf("console: lifetimes: allocation %s of %s: decode its body: %v (pending)", a.OpID, a.Host, err)
		jobFailed(ctx, fmt.Errorf("lifetimes: allocation %s of %s: decode its body: %w (pending)", a.OpID, a.Host, err))
		return nil, errLifetimePending
	}
	rec.RecordSeq = seq
	if err := s.store.SetAllocationState(a.OpID, lifetimeCommitted); err != nil {
		if landed, ok := s.committedElsewhere(ctx, a); ok {
			// Recovery (a second console) committed this allocation first:
			// the create is done, and its record is still this lifetime's.
			log.Printf("console: lifetimes: allocation %s of %s: committed already by recovery; the record stands", a.OpID, a.Host)
			return landed, nil
		}
		log.Printf("console: lifetimes: allocation %s of %s: commit: %v (pending)", a.OpID, a.Host, err)
		jobFailed(ctx, fmt.Errorf("lifetimes: allocation %s of %s: commit: %w (pending)", a.OpID, a.Host, err))
		return nil, errLifetimePending
	}
	return &rec, nil
}

// committedElsewhere is the answer to a refused commit: the allocation's row
// is committed (recovery got there first) and the judged record under its
// key is valid at its incarnation, so the create is a known success and the
// record is returned. Anything else (a row still pending, a terminal state
// other than committed, a record its slot no longer vouches for, a read that
// fails) is not known and stays pending.
func (s *Server) committedElsewhere(ctx context.Context, a Allocation) (*provision.Record, bool) {
	rows, err := s.store.allocations(`op_id = ?`, a.OpID)
	if err != nil || len(rows) != 1 || rows[0].State != lifetimeCommitted {
		return nil, false
	}
	landed, _, err := s.readRecord(ctx, a.Account, a.App, a.Host)
	if err != nil || landed.Incarnation != a.Incarnation || landed.Retired {
		return nil, false
	}
	return landed, true
}

// ---- the slot-bound orphan retirement ---------------------------------------

// slotDisposition is what a slot retirement found.
type slotDisposition int

const (
	slotRetired    slotDisposition = iota + 1 // the write landed, or the slot is already {N, retired, this key}
	slotSuperseded                            // a later incarnation, or another key
	slotUnreadable                            // the write's outcome or the re-read is unknown
)

// retireSlotOrphanLocked retires a live slot whose record key has no valid
// record: a record_retirements row of kind orphan carrying the captured slot
// ETag (cancelling the allocation named by cancels in the same SQLite
// transaction, when set), then O1. It assumes only the hostname lock (the
// lock table). nil: the slot is retired and the row committed;
// errLifetimeSettling: a successor took the slot (the row is void);
// errLifetimePending: the row is pending; anything else: nothing durable.
func (s *Server) retireSlotOrphanLocked(ctx context.Context, h signinHold, host string, slot *provision.HostIncarnation, slotETag, cancels string) error {
	opID, err := newLifetimeOpID()
	if err != nil {
		return err
	}
	r := Retirement{OpID: opID, Kind: retireOrphan, Account: slot.Account, App: slot.App, Host: host,
		Incarnation: slot.Incarnation, SlotETag: slotETag, SlotIntent: slot.Intent, Cancels: cancels, State: lifetimePending}
	if cancels == "" {
		err = s.store.BeginRetirement(r)
	} else {
		err = s.store.BeginCancellingRetirement(r, cancels)
	}
	if err != nil {
		return fmt.Errorf("console: lifetimes: begin the orphan retirement of %s: %w", host, err)
	}
	return s.orphanStepsLocked(ctx, h, r)
}

// orphanStepsLocked is O1: the slot retired by CAS from the captured ETag,
// then any body under the key (a late write, stale under the retired slot)
// deleted on its ETag, then the row committed.
func (s *Server) orphanStepsLocked(ctx context.Context, h signinHold, r Retirement) error {
	switch disp, err := s.retireSlotLocked(ctx, r); disp {
	case slotSuperseded:
		return s.settleRetirement(ctx, r, lifetimeVoid, errLifetimeSettling)
	case slotUnreadable:
		log.Printf("console: lifetimes: orphan retirement %s of %s: retire the slot: %v (pending)", r.OpID, r.Host, err)
		jobFailed(ctx, fmt.Errorf("lifetimes: orphan retirement %s of %s: retire the slot: %w (pending)", r.OpID, r.Host, err))
		return errLifetimePending
	}
	if err := s.deleteUnderRetiredSlot(ctx, h, r, false); err != nil {
		log.Printf("console: lifetimes: orphan retirement %s of %s: remove the body: %v (pending)", r.OpID, r.Host, err)
		jobFailed(ctx, fmt.Errorf("lifetimes: orphan retirement %s of %s: remove the body: %w (pending)", r.OpID, r.Host, err))
		return errLifetimePending
	}
	return s.settleRetirement(ctx, r, lifetimeCommitted, nil)
}

// settleRetirement is settleAllocation for a retirement row.
func (s *Server) settleRetirement(ctx context.Context, r Retirement, state string, done error) error {
	if err := s.store.SetRetirementState(r.OpID, state); err != nil {
		log.Printf("console: lifetimes: retirement %s of %s: mark %s: %v", r.OpID, r.Host, state, err)
		jobFailed(ctx, fmt.Errorf("lifetimes: retirement %s of %s: mark %s: %w", r.OpID, r.Host, state, err))
		return errLifetimePending
	}
	return done
}

// retireSlotLocked writes {N, retired, this key, "retire " + OpID} by CAS
// from the retirement's captured slot ETag; on a conflict the slot is
// re-read for the disposition.
func (s *Server) retireSlotLocked(ctx context.Context, r Retirement) (slotDisposition, error) {
	want := provision.HostIncarnation{Incarnation: r.Incarnation, State: provision.SlotRetired,
		Account: r.Account, App: r.App, Intent: "retire " + r.OpID}
	_, err := provision.WriteHostIncarnation(ctx, s.cfg.Releases, r.Host, want, r.SlotETag)
	if err == nil {
		return slotRetired, nil
	}
	if !errors.Is(err, release.ErrCASConflict) {
		return slotUnreadable, err
	}
	slot, _, rerr := provision.ReadHostIncarnation(ctx, s.cfg.Releases, r.Host)
	switch {
	case rerr != nil:
		return slotUnreadable, rerr
	case slot == nil:
		return slotUnreadable, fmt.Errorf("console: lifetimes: the slot of %s is gone", r.Host)
	case slot.Incarnation > r.Incarnation || !slotOwnedBy(slot, r.Account, r.App):
		return slotSuperseded, nil
	case slot.Incarnation == r.Incarnation && slot.State == provision.SlotRetired:
		return slotRetired, nil
	}
	return slotUnreadable, fmt.Errorf("console: lifetimes: the slot of %s is %+v", r.Host, *slot)
}

// deleteUnderRetiredSlot removes any body under r's key on its ETag: every
// body under a retired slot is stale. Each attempt is a fresh observation
// (the record, then the slot), and it deletes only while that slot is still
// r's key at N, retired: a body read before such a slot cannot be a
// successor's record, which is written only after the slot moves on. A slot
// that has moved on leaves nothing under it for r to remove (nil). A
// conflict means another body landed meanwhile, stale all the same: with
// again it is observed and deleted once more (a further conflict is an
// error), without it the conflict is logged and left.
func (s *Server) deleteUnderRetiredSlot(ctx context.Context, h signinHold, r Retirement, again bool) error {
	key := provision.RecordKey(r.Account, r.App, r.Host)
	for round := 0; ; round++ {
		obs, err := s.classifyLocked(ctx, r.Account, r.App, r.Host)
		if err != nil {
			return err
		}
		if !obs.Present {
			return nil
		}
		slot := obs.Slot
		if slot == nil || !slotOwnedBy(slot, r.Account, r.App) || slot.Incarnation != r.Incarnation || slot.State != provision.SlotRetired {
			log.Printf("console: lifetimes: retirement %s of %s: the slot moved on (%+v); the body under %s is not this retirement's to remove", r.OpID, r.Host, slot, key)
			return nil
		}
		err = s.deleteRecordIfMatch(ctx, h, r.Account, r.App, key, obs.ETag)
		switch {
		case err == nil, !errors.Is(err, release.ErrCASConflict):
			return err
		case !again:
			log.Printf("console: lifetimes: retirement %s of %s: a body landed under the retired slot; it is stale and the next create of the hostname removes it: %v", r.OpID, r.Host, err)
			jobFailed(ctx, fmt.Errorf("lifetimes: retirement %s of %s: a body landed under the retired slot; it is stale and the next create of the hostname removes it: %w", r.OpID, r.Host, err))
			return nil
		case round > 0:
			return err
		}
	}
}

// ---- the fence ---------------------------------------------------------------

// fenceOwner is what this operation's own outstanding write would look like:
// its tombstone at Incarnation (a retirement's N; 0 for a legacy body's
// tombstone), or a record marked with MarkerID. A tombstone of another
// incarnation is not this operation's: the fence rewrites it like any body.
type fenceOwner struct {
	Tombstone   bool
	Incarnation uint64
	MarkerID    string
}

// fenceResult is fenceRecord's answer.
type fenceResult int

const (
	// fenced: a body that is neither this operation's tombstone nor its
	// marker was rewritten with its sequence introduced or advanced, so no
	// outstanding conditional write against an earlier ETag can land. The
	// caller terminates on the observation.
	fenced fenceResult = iota + 1
	// ownWriteWon: the re-read found this operation's own write. The caller
	// does not terminate; it dispatches again from the observation.
	ownWriteWon
	// fenceAbsent: no body to fence; the slot is the fence for an absent key.
	fenceAbsent
)

// fenceRounds bounds the fence's CAS retries.
const fenceRounds = 3

// lifetimesFenceDisabled turns fenceRecord's write off. A TEST SEAM, and only
// one: it shows the defect the fence closes.
var lifetimesFenceDisabled bool

// fenceRecord makes every outstanding write against an earlier ETag of
// acct/app/host's record harmless before a recovery branch terminates an
// operation on evidence that the record is not what it captured: the current
// body is rewritten against its own ETag with the record sequence on. The
// caller holds the hostname lock. An error (an unreadable observation, a
// body the write primitive refuses, or fenceRounds lost CAS rounds) leaves
// the caller's operation pending.
func (s *Server) fenceRecord(ctx context.Context, acct, app, host string, op fenceOwner) (fenceResult, provision.Observation, error) {
	ctx = provision.WithRecordSequence(ctx)
	key := provision.RecordKey(acct, app, host)
	var obs provision.Observation
	for round := 0; round < fenceRounds; round++ {
		var err error
		obs, err = s.classifyLocked(ctx, acct, app, host)
		if err != nil {
			return 0, obs, err
		}
		switch {
		case !obs.Present:
			return fenceAbsent, obs, nil
		case obs.Rec != nil && op.Tombstone && obs.Rec.Retired && obs.Rec.Incarnation == op.Incarnation:
			return ownWriteWon, obs, nil
		case obs.Rec != nil && op.MarkerID != "" && obs.Rec.IncarnationMigrating == op.MarkerID:
			return ownWriteWon, obs, nil
		}
		if lifetimesFenceDisabled {
			return fenced, obs, nil
		}
		// A marker of another migration of this hostname: the caller was
		// admitted under the hostname lock, so that migration is not pending
		// and the fence may rewrite its exact bytes (Task 5).
		wctx := ctx
		if marker, err := provision.RecordMarker(obs.Raw); err == nil && marker != "" {
			wctx = provision.WithMigration(ctx, marker)
		}
		etag, _, err := provision.WriteRecord(wctx, s.cfg.Releases, key, obs.Raw, obs.Raw, obs.ETag)
		if err == nil {
			obs.ETag = etag
			return fenced, obs, nil
		}
		if !errors.Is(err, release.ErrCASConflict) {
			return 0, obs, fmt.Errorf("console: lifetimes: fence %s: %w", key, err)
		}
	}
	return 0, obs, fmt.Errorf("console: lifetimes: fence %s: lost %d CAS rounds", key, fenceRounds)
}

// terminateFenced is how a recovery branch ends an operation on record
// evidence: the record is fenced first and terminate runs only once it is.
// ownWriteWon and fenceAbsent hand the observation back (redispatch true):
// the caller dispatches again from it and never terminates on its earlier
// classification. A fence or terminate that fails is errLifetimePending.
func (s *Server) terminateFenced(ctx context.Context, acct, app, host string, op fenceOwner, terminate func() error) (obs provision.Observation, redispatch bool, err error) {
	res, obs, err := s.fenceRecord(ctx, acct, app, host, op)
	if err != nil {
		log.Printf("console: lifetimes: %s/%s/%s: %v (pending)", acct, app, host, err)
		jobFailed(ctx, fmt.Errorf("lifetimes: %s/%s/%s: %w (pending)", acct, app, host, err))
		return obs, false, errLifetimePending
	}
	if res != fenced {
		return obs, true, nil
	}
	if err := terminate(); err != nil {
		log.Printf("console: lifetimes: %s/%s/%s: terminate after the fence: %v (pending)", acct, app, host, err)
		jobFailed(ctx, fmt.Errorf("lifetimes: %s/%s/%s: terminate after the fence: %w (pending)", acct, app, host, err))
		return obs, false, errLifetimePending
	}
	return obs, false, nil
}
