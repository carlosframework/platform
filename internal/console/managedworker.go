package console

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/registry"
)

const managedCallTimeout = 30 * time.Second

// COPY: worker error codes and the claim-mode message await controller review.
var errManagedWorker = errors.New("managed_worker_failed")
var errManagedHostClaim = errors.New("managed fleets are off on a host-claim console")

// The generation is sampled before a pass and acknowledged afterwards. A
// commit racing the last work scan therefore remains dirty. The buffered
// channel wakes a sleeping worker without making writers wait for a pass.
type managedWorkerState struct {
	run              sync.Mutex
	mu               sync.Mutex
	wake             chan struct{}
	generation, seen uint64
	loaded           bool
	next             time.Time
}

func (s *Server) managedWakeChannel() chan struct{} {
	w := &s.managedWorker
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wake == nil {
		w.wake = make(chan struct{}, 1)
	}
	return w.wake
}
func (s *Server) wakeManagedFleets() {
	ch := s.managedWakeChannel()
	w := &s.managedWorker
	w.mu.Lock()
	w.generation++
	w.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}
func (s *Server) StartManagedFleets(ctx context.Context) {
	if s.cfg.HostClaim {
		log.Print("console: managed fleets: off on a host-claim console")
		return
	}
	ch := s.managedWakeChannel()
	for ctx.Err() == nil {
		_ = s.RunManagedFleetsPass(ctx, time.Now())
		w := &s.managedWorker
		w.mu.Lock()
		next, dirty := w.next, !w.loaded || w.generation != w.seen
		w.mu.Unlock()
		if dirty {
			next = time.Now().Add(10 * time.Second)
		}
		var timer *time.Timer
		var tick <-chan time.Time
		if !next.IsZero() {
			d := time.Until(next)
			if d < 0 {
				d = 0
			}
			timer = time.NewTimer(d)
			tick = timer.C
		}
		select {
		case <-ctx.Done():
		case <-ch:
		case <-tick:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}
func (s *Server) RunManagedFleetsPass(ctx context.Context, now time.Time) error {
	if s.cfg.HostClaim {
		return errManagedHostClaim
	}
	w := &s.managedWorker
	w.run.Lock()
	defer w.run.Unlock()
	w.mu.Lock()
	generation := w.generation
	idle := w.loaded && generation == w.seen && (w.next.IsZero() || now.Before(w.next))
	w.mu.Unlock()
	if idle {
		return nil
	}
	var result error
	ran := s.lifetimesIteration(ctx, "managed fleets", true, false, func(ctx context.Context) {
		result = s.jobs.Run(ctx, "ManagedFleets", func(ctx context.Context) error { return s.managedFleetsPass(ctx, now) })
	})
	w.mu.Lock()
	defer w.mu.Unlock()
	if ran && result == nil {
		w.loaded = true
		w.seen = generation
	} else {
		w.next = now.Add(10 * time.Second)
	}
	return result
}

// managedClockKey anchors a pass's time, now, to a clock reading taken when
// the pass began. managedCurrentTime adds the clock time elapsed since, so
// decisions that depend on age see slow calls earlier in the pass.
type managedClockKey struct{}
type managedClockAnchor struct{ now, started time.Time }

func (s *Server) managedClockNow() time.Time {
	if s.managedClock != nil {
		return s.managedClock()
	}
	return time.Now()
}

// managedPassClock anchors ctx once; a step inside a pass keeps the pass's.
func (s *Server) managedPassClock(ctx context.Context, now time.Time) context.Context {
	if _, ok := ctx.Value(managedClockKey{}).(managedClockAnchor); ok {
		return ctx
	}
	return context.WithValue(ctx, managedClockKey{}, managedClockAnchor{now: now, started: s.managedClockNow()})
}

// managedCurrentTime is the pass time plus the clock time elapsed since the
// pass began: a fresh reading in the pass's own time frame. Deadlines keep
// using the persisted ReadyAt and launch times.
func (s *Server) managedCurrentTime(ctx context.Context, now time.Time) time.Time {
	a, ok := ctx.Value(managedClockKey{}).(managedClockAnchor)
	if !ok {
		return now
	}
	return a.now.Add(s.managedClockNow().Sub(a.started))
}

// managedUnpreparedKey carries the operations whose preparation failed in
// this pass; their never-dispatched reservations do not launch in it.
type managedUnpreparedKey struct{}

func (s *Server) managedFleetsPass(ctx context.Context, now time.Time) error {
	ctx = context.WithValue(ctx, managedReadinessPassKey{}, &managedReadinessPass{})
	ctx = s.managedPassClock(ctx, now)
	unprepared := map[string]bool{}
	ops, _, err := s.store.ManagedWork(ctx)
	if err != nil {
		return errManagedWorker
	}
	for _, op := range ops {
		owned, e := managedLoadBoxes(ctx, s.store.db, `WHERE op_id=?`, op.ID)
		if e != nil {
			return errManagedWorker
		}
		needs := len(owned) == 0
		for _, b := range owned {
			if b.State == "reserved" {
				needs = true
			}
		}
		if !needs {
			continue
		}
		if !now.Before(op.PreparationStartedAt.Add(30 * time.Minute)) {
			complete, e := s.store.managedPreparationComplete(ctx, op)
			if e != nil {
				return errManagedWorker
			}
			if !complete || len(owned) == 0 {
				if e = s.store.failManagedPreparation(ctx, op, "managed_preparation_timeout"); e != nil {
					return errManagedWorker
				}
				continue
			}
		}
		call, cancel := context.WithTimeout(ctx, managedCallTimeout)
		// Before any bucket, user or key is made for a deleted account.
		retired, e := s.managedAccountRetired(call, op.Account)
		if e == nil && retired {
			cancel()
			if e = s.store.failManagedPreparation(ctx, op, "account_deleted"); e != nil {
				return errManagedWorker
			}
			continue
		}
		if e == nil {
			e = s.prepareManagedFleet(call, op, owned)
		}
		cancel()
		if e != nil {
			// Credentials, for one, may be unusable: no reservation of this
			// operation dispatches until a later preparation succeeds.
			unprepared[op.ID] = true
			continue
		}
		if len(owned) == 0 {
			snap, e := s.managedSnapshot(ctx)
			if e != nil {
				continue
			}
			key, _, e := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
			if e != nil {
				continue
			}
			// The fleet lock covers the bounded registry snapshot and the
			// allocation, as it does for a member's reservation.
			unlock := s.lockFleet(op.Fleet)
			_, _ = s.store.AllocatePreparedManaged(ctx, op.ID, snap, s.cfg.ManagedDeployment, now, func(token string) (string, error) { _, hash := deriveManagedEnrolToken(key, token); return hash, nil })
			unlock()
		}
	}
	_, boxes, err := s.store.ManagedWork(ctx)
	if err != nil {
		return errManagedWorker
	}
	ctx = context.WithValue(ctx, managedUnpreparedKey{}, unprepared)
	for _, b := range boxes {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e := s.stepManagedBox(ctx, b, now); e != nil {
			err = errManagedWorker
		}
	}
	for _, op := range ops {
		if e := s.store.FinishManagedOp(ctx, op.ID, now); e != nil {
			err = errManagedWorker
		}
	}
	ops, boxes, e := s.store.ManagedWork(ctx)
	if e != nil {
		return errManagedWorker
	}
	next := time.Time{}
	earlier := func(t time.Time) {
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	if len(ops) > 0 {
		earlier(now.Add(10 * time.Second))
	}
	for _, b := range boxes {
		// A retry schedule never postpones the readiness deadline.
		if (b.State == "launching" || b.State == "booting" || b.State == "enrolled") && !b.LaunchStartedAt.IsZero() {
			earlier(b.LaunchStartedAt.Add(20 * time.Minute))
		}
		switch {
		case !b.NextCleanupAt.IsZero():
			earlier(b.NextCleanupAt)
		case b.State == "enrolled":
			due := b.LastHeartbeatAt.Add(time.Minute)
			if due.Before(now) {
				due = now.Add(10 * time.Second)
			}
			earlier(due)
		default:
			earlier(now.Add(10 * time.Second))
		}
	}
	s.managedWorker.mu.Lock()
	s.managedWorker.next = next
	s.managedWorker.mu.Unlock()
	return err
}
func (s *Server) loadManagedBox(ctx context.Context, b managedBox) (managedBox, error) {
	bs, err := managedLoadBoxes(ctx, s.store.db, `WHERE fleet=? AND label=? AND op_id=?`, b.Fleet, b.Label, b.OpID)
	if err != nil || len(bs) != 1 {
		return managedBox{}, errManagedWorker
	}
	return bs[0], nil
}
func (s *Server) saveManagedBox(ctx context.Context, b, next managedBox, now time.Time) error {
	next.UpdatedAt = now
	pass := ctx
	ctx = withManagedCASClock(ctx, func() time.Time { return s.managedCurrentTime(pass, now) })
	ok, err := s.store.AdvanceManagedBox(ctx, b, next)
	if err != nil || !ok {
		return errManagedWorker
	}
	return nil
}

// errManagedBootMissing: the box has no frozen boot inputs, so no user
// data can be rendered for it. errManagedEnrolKeyChanged: the enrolment key
// no longer derives the box's stored token hash.
var (
	errManagedBootMissing     = errors.New("managed_boot_missing")
	errManagedEnrolKeyChanged = errors.New("enrolment key changed")
)

// managedLaunchRequest is the box's frozen launch: its spec plus user data
// rendered from the frozen Boot and the derived one-time token. Retries and
// recoveries render identical bytes whatever the configuration is now.
func (s *Server) managedLaunchRequest(b managedBox) (compute.LaunchSpec, error) {
	if b.Boot.IsZero() {
		return compute.LaunchSpec{}, errManagedBootMissing
	}
	key, _, err := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
	if err != nil {
		return compute.LaunchSpec{}, errManagedEnrolKeyChanged
	}
	token, hash := deriveManagedEnrolToken(key, b.ClientToken)
	if hash != b.EnrolHash {
		return compute.LaunchSpec{}, errManagedEnrolKeyChanged
	}
	data, err := managedboot.RenderUserData(managedboot.LaunchInput{Frozen: b.Boot, Fleet: b.Fleet, Label: b.Label, Op: b.OpID, Token: token, Expires: b.EnrolExpires.UTC()})
	if err != nil {
		return compute.LaunchSpec{}, err
	}
	spec := b.Launch
	spec.SecurityGroups = append([]string(nil), b.Launch.SecurityGroups...)
	spec.UserData = data
	return spec, nil
}

// managedLaunchRefusal is the failure reason for a request that cannot be
// rendered.
func managedLaunchRefusal(err error) string {
	switch {
	case errors.Is(err, errManagedEnrolKeyChanged):
		return errManagedEnrolKeyChanged.Error()
	case errors.Is(err, errManagedBootMissing):
		return errManagedBootMissing.Error()
	}
	return "managed_boot_invalid"
}

// managedBootFrozen is what a box launching in this pass freezes: the
// verified stable pointer's linux-arm64 artifact (one pointer read per
// pass, shared with readiness), this console's origins and its release
// public key. Any missing or invalid part is an error and nothing launches.
func (s *Server) managedBootFrozen(ctx context.Context) (managedboot.Frozen, error) {
	p, err := s.managedStable(ctx)
	if err != nil {
		return managedboot.Frozen{}, err
	}
	if p == nil {
		return managedboot.Frozen{}, errManagedWorker
	}
	a, ok := p.Current.Artifacts[managedboot.SeedArtifactPlatform]
	if !ok || len(s.cfg.ReleasePub) != ed25519.PublicKeySize {
		return managedboot.Frozen{}, errManagedWorker
	}
	f := managedboot.Frozen{Format: managedboot.FormatV1, ConsoleOrigin: s.cfg.Origin, TunnelHost: s.cfg.TunnelHost, ReleasePubkey: base64.StdEncoding.EncodeToString(s.cfg.ReleasePub), SeedVersion: p.Current.Version, SeedKey: a.Key, SeedSHA256: a.SHA256}
	if err = f.Validate(); err != nil {
		return managedboot.Frozen{}, err
	}
	return f, nil
}

// managedHeldLock is the fleet lock a worker step holds. Slow provider and
// observation calls give it up through managedOutsideLock.
type managedHeldLockKey struct{}
type managedHeldLock struct {
	fleet  string
	unlock func()
}

// errManagedStale reports that the box changed while the fleet lock was
// released. The step discards what it learned; another pass is woken.
var errManagedStale = errors.New("managed box changed during an unlocked call")

// managedOutsideLock runs call without the step's fleet lock and without an
// SQL transaction, under the provider timeout, then takes the lock back and
// reloads b. Any error ends the step: a changed envelope (errManagedStale),
// cancellation or SQL. call reports its own result through its closure.
func (s *Server) managedOutsideLock(ctx context.Context, b managedBox, call func(context.Context)) error {
	func() {
		if held, ok := ctx.Value(managedHeldLockKey{}).(*managedHeldLock); ok {
			held.unlock()
			defer func() { held.unlock = s.lockFleet(held.fleet) }()
		}
		c, cancel := context.WithTimeout(ctx, managedCallTimeout)
		defer cancel()
		call(c)
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := s.loadManagedBox(ctx, b)
	if err != nil {
		return err
	}
	if current.storedLaunch != b.storedLaunch || current.State != b.State || current.CloudID != b.CloudID || !current.EnrolUsedAt.Equal(b.EnrolUsedAt) {
		s.wakeManagedFleets()
		return errManagedStale
	}
	return nil
}

// stepManagedBox holds the fleet lock to reload, validate and commit, and
// for registry authority changes. Compute, readiness and ready-object I/O
// run outside it; their results apply only to an unchanged envelope.
func (s *Server) stepManagedBox(ctx context.Context, b managedBox, now time.Time) error {
	if s.cfg.HostClaim {
		return errManagedHostClaim
	}
	held := &managedHeldLock{fleet: b.Fleet, unlock: s.lockFleet(b.Fleet)}
	defer func() { held.unlock() }()
	ctx = s.managedPassClock(ctx, now)
	err := s.stepManagedBoxHeld(context.WithValue(ctx, managedHeldLockKey{}, held), b, now)
	if errors.Is(err, errManagedStale) {
		return nil
	}
	return err
}
func (s *Server) stepManagedBoxHeld(ctx context.Context, b managedBox, now time.Time) error {
	var err error
	b, err = s.loadManagedBox(ctx, b)
	if err != nil {
		return err
	}
	// Deadlines precede every retry schedule: an hourly backoff never
	// postpones or renews them. Publishing and ready boxes have none.
	switch b.State {
	case "reserved":
		if !now.Before(b.CreatedAt.Add(30 * time.Minute)) {
			return s.failManagedBoxHeld(ctx, b, "managed_preparation_timeout", now)
		}
	case "launching", "booting", "enrolled":
		if !b.LaunchStartedAt.IsZero() && !now.Before(b.LaunchStartedAt.Add(20*time.Minute)) {
			return s.failManagedBoxHeld(ctx, b, "managed_readiness_timeout", now)
		}
	}
	if !b.NextCleanupAt.IsZero() && now.Before(b.NextCleanupAt) {
		return nil
	}
	if b.State == "terminated" {
		return nil
	}
	if b.State == "ready" {
		// Precedence (managed fleets 2c-lite, Astra r1 #7): a confirmed loss
		// first (Task 7's stepManagedLostMove); then an active removal; then
		// an unconfirmed loss (Task 7's stepManagedLost, which also runs for
		// a stopped removal); then the enrolment drain.
		// A box with any removal never runs the enrolment drain's clear:
		// the removal owns the drain (Fable P2-1). A loss waiting for an
		// operator (not_found) looks nothing up.
		switch {
		case b.Lost != nil && !b.Lost.ConfirmedAt.IsZero():
			return s.stepManagedLostMove(ctx, b, now)
		case b.Removal != nil && b.Removal.Stopped == "":
			return s.stepManagedRemoval(ctx, b, now)
		case b.Lost != nil && b.Lost.Evidence != managedLostNotFound:
			return s.stepManagedLost(ctx, b, now)
		case b.Removal != nil:
			return nil
		}
		return s.finishManagedDrain(ctx, b, now)
	}
	if b.State == "publishing" {
		return s.verifyManagedPublication(ctx, b, now)
	}
	if b.State == "failed" || b.State == "terminating" {
		return s.cleanupManagedBox(ctx, b, now)
	}
	if b.State == "reserved" {
		if s.cfg.ManagedCompute == nil || b.Storage.Bucket == "" || b.Storage.Region == "" {
			return nil
		}
		// Nothing launches after this pass failed to prepare the operation,
		// nor for a fleet waiting for an operator.
		if unprepared, _ := ctx.Value(managedUnpreparedKey{}).(map[string]bool); unprepared[b.OpID] {
			return nil
		}
		if waiting, err := s.managedFleetNeedsOperator(ctx, b); err != nil || waiting {
			return err
		}
		// The boot inputs are read outside the lock. Until they are
		// available and valid the box stays reserved under its preparation
		// deadline, and nothing is dispatched.
		var frozen managedboot.Frozen
		var frozenErr error
		if err = s.managedOutsideLock(ctx, b, func(c context.Context) { frozen, frozenErr = s.managedBootFrozen(c) }); err != nil {
			return err
		}
		if frozenErr != nil {
			return nil
		}
		next := b
		next.State = "launching"
		next.LaunchStartedAt = now
		next.EnrolExpires = now.Add(30 * time.Minute)
		next.Boot = frozen
		// Validate before recording an attempt: a changed key on a never-launched
		// reservation is positive evidence that no cloud instance exists.
		if _, err = s.managedLaunchRequest(next); err != nil {
			return s.failManagedBoxHeld(ctx, b, managedLaunchRefusal(err), now)
		}
		// Boot is persisted in the same commit as the launch time; the
		// first dispatch follows only that commit.
		if err = s.saveManagedBox(ctx, b, next, now); err != nil {
			return err
		}
		b, err = s.loadManagedBox(ctx, b)
		if err != nil {
			return err
		}
		// Only this call follows the durable launching commit directly.
		return s.launchManagedBox(ctx, b, now, true)
	}
	if !b.EnrolUsedAt.IsZero() && (b.State == "launching" || b.State == "booting") {
		return s.failManagedBoxHeld(ctx, b, "managed_enrolment_incomplete", now)
	}
	if b.LaunchStartedAt.IsZero() {
		return s.failManagedBoxHeld(ctx, b, "managed_launch_time_missing", now)
	}
	if b.State == "enrolled" {
		if !b.LastHeartbeatAt.IsZero() && now.Before(b.LastHeartbeatAt.Add(time.Minute)) {
			return nil
		}
		return s.checkManagedReadiness(ctx, b, now)
	}
	if s.cfg.ManagedCompute == nil {
		return nil
	}
	var found []compute.Instance
	var findErr error
	if err = s.managedOutsideLock(ctx, b, func(c context.Context) { found, findErr = s.findManagedBox(c, b) }); err != nil {
		return err
	}
	if findErr != nil {
		return s.managedRetry(ctx, b, "managed_find_failed", now, false)
	}
	if len(found) > 1 {
		return s.managedRetry(ctx, b, "managed_identity_multiple", now, true)
	}
	if len(found) == 1 {
		a := found[0]
		if !managedInstanceMatches(b, a) || (b.CloudID != "" && a.CloudID != b.CloudID) {
			return s.managedRetry(ctx, b, "managed_identity_mismatch", now, true)
		}
		return s.observeManagedInstance(ctx, b, a, now)
	}
	if b.State == "launching" && b.CloudID == "" {
		// A recovery call, including one after a restart between the
		// launching commit and dispatch: an earlier request may have landed.
		return s.launchManagedBox(ctx, b, now, false)
	}
	return s.managedRetry(ctx, b, "managed_instance_missing", now, false)
}

// managedFleetNeedsOperator reads the fleet's credential state from SQL.
func (s *Server) managedFleetNeedsOperator(ctx context.Context, b managedBox) (bool, error) {
	var state string
	err := s.store.db.QueryRowContext(ctx, `SELECT credential_state FROM managed_fleet_storage WHERE fleet=? AND account=?`, b.Fleet, b.Account).Scan(&state)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return state == managedNeedsOperator, err
}
func managedInstanceMatches(b managedBox, a compute.Instance) bool {
	return a.CloudID != "" && a.Identity == b.Launch.Identity && a.Region == b.Launch.Region && a.Region == b.Region
}

// findManagedBox is the provider call alone; callers run it through
// managedOutsideLock.
func (s *Server) findManagedBox(ctx context.Context, b managedBox) ([]compute.Instance, error) {
	found, err := s.cfg.ManagedCompute.Find(ctx, b.Launch.Region, b.Launch.Identity)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return found, err
}

// launchManagedBox dispatches the frozen request outside the fleet lock.
// firstDispatch is true only for the call that directly follows the live
// reserved-to-launching commit: there alone ErrLaunchRejected proves that
// nothing launched. After any possible earlier dispatch a rejection, like a
// token conflict, leaves quota held for identity-checked cleanup.
func (s *Server) launchManagedBox(ctx context.Context, b managedBox, now time.Time, firstDispatch bool) error {
	spec, err := s.managedLaunchRequest(b)
	if err != nil && firstDispatch {
		// The request could not even be built (the enrolment key changed
		// or became unreadable since the launching commit): nothing was
		// dispatched and nothing came before, so, as for ErrLaunchNotSent,
		// no instance can exist and the quota is released.
		next := b
		next.State = "terminated"
		next.LastError = managedLaunchRefusal(err)
		return s.saveManagedBox(ctx, b, next, now)
	}
	if err != nil {
		// A recovery call: an earlier dispatch may have landed, so the box
		// fails and quota stays held for identity-checked cleanup.
		return s.failManagedBoxHeld(ctx, b, managedLaunchRefusal(err), now)
	}
	if s.cfg.ManagedCompute == nil {
		return nil
	}
	var a compute.Instance
	var launchErr error
	var denied bool
	if err = s.managedOutsideLock(ctx, b, func(c context.Context) {
		// Check at dispatch, even on restart after the launching commit.
		// A recovery Find that discovers a machine never reaches this point.
		allowed, checkErr := s.managedLaunchAllowed(c, b.Account)
		if checkErr != nil {
			launchErr = compute.ErrLaunchNotSent
			return
		}
		if !allowed {
			denied = true
			return
		}
		a, launchErr = s.cfg.ManagedCompute.Launch(c, spec)
	}); err != nil {
		return err
	}
	switch {
	case denied && firstDispatch:
		next := b
		next.State = "terminated"
		next.LastError = managedAccountDenied
		return s.saveManagedBox(ctx, b, next, now)
	case denied:
		// An earlier attempt may have landed. Keep looking under the
		// original readiness deadline without releasing its quota.
		return s.managedRetry(ctx, b, managedAccountDenied, now, false)
	case errors.Is(launchErr, compute.ErrLaunchConflict):
		return s.failManagedBoxHeld(ctx, b, "managed_launch_conflict", now)
	case errors.Is(launchErr, compute.ErrLaunchRejected) && firstDispatch:
		next := b
		next.State = "terminated"
		next.LastError = "managed_launch_rejected"
		next.LaunchReason = compute.LaunchRejectionReason(launchErr)
		return s.saveManagedBox(ctx, b, next, now)
	case errors.Is(launchErr, compute.ErrLaunchNotSent) && firstDispatch:
		// The request was never dispatched and nothing came before it
		// (2b-1 carry C1): no instance can exist, so the quota is released.
		// After any possible earlier dispatch it stays ambiguity (below).
		next := b
		next.State = "terminated"
		next.LastError = "managed_launch_not_sent"
		return s.saveManagedBox(ctx, b, next, now)
	case errors.Is(launchErr, compute.ErrLaunchRejected):
		return s.failManagedBoxHeld(ctx, b, "managed_launch_uncertain", now)
	case launchErr != nil:
		return s.managedRetry(ctx, b, "managed_launch_uncertain", now, false)
	}
	if !managedInstanceMatches(b, a) {
		return s.managedRetry(ctx, b, "managed_identity_mismatch", now, true)
	}
	return s.observeManagedInstance(ctx, b, a, now)
}
func (s *Server) observeManagedInstance(ctx context.Context, b managedBox, a compute.Instance, now time.Time) error {
	next := b
	next.CloudID = a.CloudID
	next.NextCleanupAt = time.Time{}
	switch a.State {
	case compute.StateRunning:
		next.State = "booting"
	case compute.StateTerminated:
		next.State = "failed"
		next.TerminationConfirmed = true
		next.LastError = "managed_instance_terminated"
	}
	return s.saveManagedBox(ctx, b, next, now)
}
func (s *Server) managedRetry(ctx context.Context, b managedBox, reason string, now time.Time, hourly bool) error {
	return s.saveManagedBox(ctx, b, managedRetryNext(b, reason, now, hourly), now)
}
func managedRetryNext(b managedBox, reason string, now time.Time, hourly bool) managedBox {
	next := b
	next.RecoveryReason = reason
	next.Checks = make(map[string]managedCheck, len(b.Checks)+1)
	for k, v := range b.Checks {
		next.Checks[k] = v
	}
	if reason != "uncertain" {
		next.Checks["recovery"] = managedCheck{State: "pending", Reason: reason}
	}
	if reason == "uncertain" {
		next.LastError = reason
	}
	if hourly || !b.NextCleanupAt.IsZero() {
		next.NextCleanupAt = now.Add(time.Hour)
	}
	return next
}
func (s *Server) failManagedBox(ctx context.Context, b managedBox, reason string, now time.Time) error {
	if s.cfg.HostClaim {
		return errManagedHostClaim
	}
	defer s.lockFleet(b.Fleet)()
	b, err := s.loadManagedBox(ctx, b)
	if err != nil {
		return err
	}
	return s.failManagedBoxHeld(ctx, b, reason, now)
}
func (s *Server) failManagedBoxHeld(ctx context.Context, b managedBox, reason string, now time.Time) error {
	return s.failManagedBoxWith(ctx, b, reason, nil, now)
}

// failManagedBoxWith is failManagedBoxHeld that also stamps removal (a
// member's removal of a box before it was ready) in the same write; a
// reserved box that never launched goes straight to terminated in it.
func (s *Server) failManagedBoxWith(ctx context.Context, b managedBox, reason string, removal *managedRemoval, now time.Time) error {
	if b.State == "ready" || b.State == "publishing" || b.State == "terminated" {
		return nil
	}
	next := b
	next.State = "failed"
	next.LastError = reason
	next.NextCleanupAt = time.Time{}
	if removal != nil {
		next.Removal = removal
	}
	if b.State == "reserved" && b.LaunchStartedAt.IsZero() && b.CloudID == "" {
		next.State = "terminated"
	}
	return s.saveManagedBox(ctx, b, next, now)
}
func (s *Server) cleanupManagedBox(ctx context.Context, b managedBox, now time.Time) error {
	// No publishing row can reach this method, and a ready row reaches it
	// only through the removal CAS. Failure was committed before
	// revocation; a crash repeats revocation before any termination. Every
	// retry of a box with a removal follows its confirm schedule.
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return s.managedCleanupRetry(ctx, b, "managed_registry_unavailable", now)
	}
	boxes, err := reg.ListFleetBoxes(b.Fleet)
	if err != nil {
		return s.managedCleanupRetry(ctx, b, "managed_registry_unavailable", now)
	}
	present := false
	for _, box := range boxes {
		present = present || managedPresent(b, box)
	}
	// A removal that drained a registered box must find that same drain on
	// its row before anything is revoked, found or terminated. One with no
	// drain start (removed before enrolment, so no row may exist) keeps
	// the failed box's cleanup.
	if b.Removal != nil && b.Removal.DrainStart > 0 && !b.TokenRevoked && !present {
		return s.managedCleanupRetry(ctx, b, "managed_registry_mismatch", now)
	}
	if !b.TokenRevoked {
		if present {
			token := make([]byte, 32)
			if _, err = rand.Read(token); err != nil {
				return errManagedWorker
			}
			hash := sha256.Sum256(token)
			if err = reg.SetFleetBoxToken(b.Fleet, b.Label, hex.EncodeToString(hash[:])); err != nil {
				return s.managedCleanupRetry(ctx, b, "managed_token_revoke_failed", now)
			}
		}
		next := b
		next.TokenRevoked = true
		if err = s.saveManagedBox(ctx, b, next, now); err != nil {
			return err
		}
		b, err = s.loadManagedBox(ctx, b)
		if err != nil {
			return err
		}
	}
	if b.TerminationConfirmed {
		return s.finishManagedCleanup(ctx, b, present, now)
	}
	// While the fleet's removal gate is set, every box of it, whatever its
	// own removal's reason (member, fleet, a resumed stopped one, or a
	// failed box with none), re-checks the fleet's placed apps before Find:
	// the gate refuses every placement write, but a placement only an older
	// build's routes carry is outside it. The gate read and one placed-apps
	// read per pass, no store.
	gated, err := s.store.ManagedFleetRemoving(ctx, b.Fleet)
	if err != nil {
		return s.managedCleanupRetry(ctx, b, "managed_apps_unreadable", now)
	}
	if gated {
		var apps []AppRef
		var appsErr error
		if err = s.managedOutsideLock(ctx, b, func(c context.Context) { apps, appsErr = s.fleetInventoryApps(c, registry.PlacementTarget(b.Fleet)) }); err != nil {
			return err
		}
		if appsErr != nil {
			return s.managedCleanupRetry(ctx, b, "managed_apps_unreadable", now)
		}
		if len(apps) > 0 {
			log.Printf("console: managed remove %s/%s: an app is placed on fleet %s; holding before terminate", b.Fleet, b.Label, b.Fleet)
			return s.managedRetry(ctx, b, "managed_apps_placed", now, true)
		}
	}
	if s.cfg.ManagedCompute == nil {
		return s.managedCleanupRetry(ctx, b, "managed_provider_unavailable", now)
	}
	if b, err = s.recordManagedBreadcrumbs(ctx, b, now); err != nil {
		return err
	}
	var found []compute.Instance
	var findErr error
	if err = s.managedOutsideLock(ctx, b, func(c context.Context) { found, findErr = s.findManagedBox(c, b) }); err != nil {
		return err
	}
	if findErr != nil {
		return s.managedCleanupRetry(ctx, b, "managed_find_failed", now)
	}
	if len(found) > 1 {
		return s.managedCleanupRetry(ctx, b, "managed_identity_multiple", now)
	}
	if len(found) == 0 {
		reason := "managed_absence_unconfirmed"
		if b.RecoveryReason == "managed_identity_mismatch" {
			reason = b.RecoveryReason
		}
		if b.CloudID != "" && !b.TerminateAttemptedAt.IsZero() && b.TerminateAttemptCloudID == b.CloudID {
			var exact compute.Instance
			var lookupErr error
			if err = s.managedOutsideLock(ctx, b, func(c context.Context) { exact, lookupErr = s.cfg.ManagedCompute.Lookup(c, b.Region, b.CloudID) }); err != nil {
				return err
			}
			absent := errors.Is(lookupErr, os.ErrNotExist)
			if lookupErr != nil && !absent {
				return s.managedCleanupRetry(ctx, b, "managed_find_failed", now)
			}
			if !absent && (!managedInstanceMatches(b, exact) || exact.CloudID != b.CloudID) {
				return s.managedCleanupRetry(ctx, b, "managed_identity_mismatch", now)
			}
			if absent || exact.State == compute.StateTerminated {
				next := b
				next.TerminationConfirmed = true
				if err = s.saveManagedBox(ctx, b, next, now); err != nil {
					return err
				}
				b, err = s.loadManagedBox(ctx, b)
				if err != nil {
					return err
				}
				return s.finishManagedCleanup(ctx, b, present, now)
			}
		}
		return s.managedCleanupRetry(ctx, b, reason, now)
	}

	a := found[0]
	if !managedInstanceMatches(b, a) || (b.CloudID != "" && b.CloudID != a.CloudID) {
		return s.managedCleanupRetry(ctx, b, "managed_identity_mismatch", now)
	}
	if b.CloudID == "" && a.State != compute.StateTerminated {
		// Discovered only now (a lost launch reply, say): the identity-checked
		// ID is recorded first, so the one diagnostic read happens before
		// any termination intent.
		next := b
		next.CloudID = a.CloudID
		if err = s.saveManagedBox(ctx, b, next, now); err != nil {
			return err
		}
		if b, err = s.loadManagedBox(ctx, b); err != nil {
			return err
		}
		if b, err = s.recordManagedBreadcrumbs(ctx, b, now); err != nil {
			return err
		}
	}
	// After a recorded attempt on the exact persisted ID, a machine not yet
	// terminated is only confirmed: a removal sends nothing more until an
	// hourly-phase check (managedTerminateResendDue); any box whose machine
	// is already shutting down is never sent a second Terminate. 2b-1's
	// failed-box cleanup otherwise keeps its hourly re-attempt.
	resend := false
	if b.CloudID != "" && a.CloudID == b.CloudID && !b.TerminateAttemptedAt.IsZero() && b.TerminateAttemptCloudID == b.CloudID && a.State != compute.StateTerminated {
		switch {
		case b.Removal == nil && a.State != compute.StateShuttingDown:
		case b.Removal != nil && managedTerminateResendDue(b, a, now):
			resend = true
		default:
			return s.saveManagedBox(ctx, b, managedConfirmOnly(b, now), now)
		}
	}
	next := b
	next.CloudID = a.CloudID
	if a.State == compute.StateTerminated {
		next.TerminationConfirmed = true
		if err = s.saveManagedBox(ctx, b, next, now); err != nil {
			return err
		}
		b, err = s.loadManagedBox(ctx, b)
		if err != nil {
			return err
		}
		return s.finishManagedCleanup(ctx, b, present, now)
	}
	next.State = "terminating"
	if resend {
		// The first attempt's time stays; this check's resend is durable
		// with the next check an hour out, so a restart sends no other.
		next = managedWithRemoval(next, func(r *managedRemoval) { r.ConfirmChecks = max(r.ConfirmChecks, len(managedConfirmSteps)) + 1 })
		next.NextCleanupAt = now.Add(time.Hour)
	} else {
		next.TerminateAttemptedAt = now
		next.TerminateAttemptCloudID = a.CloudID
		if next.Removal != nil {
			// Pre-terminate retries do not spend the confirm schedule.
			next = managedWithRemoval(next, func(r *managedRemoval) { r.ConfirmChecks = 0 })
		}
		next = managedCleanupSchedule(next, now)
	}
	if err = s.saveManagedBox(ctx, b, next, now); err != nil {
		return err
	}
	b, err = s.loadManagedBox(ctx, b)
	if err != nil {
		return err
	}
	// The termination intent is durable; the call runs without the lock.
	var terminateErr error
	if err = s.managedOutsideLock(ctx, b, func(c context.Context) {
		terminateErr = s.cfg.ManagedCompute.Terminate(c, b.Region, b.CloudID, b.Launch.Identity)
	}); err != nil {
		return err
	}
	if terminateErr != nil {
		reason := "managed_terminate_uncertain"
		if errors.Is(terminateErr, compute.ErrIdentityMismatch) {
			reason = "managed_identity_mismatch"
		}
		if b.Removal != nil {
			// One schedule advance per pass: keep the one the attempt CAS
			// recorded.
			next = managedRetryNext(b, reason, now, true)
			next.NextCleanupAt = b.NextCleanupAt
			return s.saveManagedBox(ctx, b, next, now)
		}
		return s.managedCleanupRetry(ctx, b, reason, now)
	}
	next = b
	next.TerminateSentAt = now
	return s.saveManagedBox(ctx, b, next, now)
}

// managedBreadcrumbsWanted reports whether b is a launched box that missed
// its readiness deadline, or used its token without finishing enrolment,
// and has not had its one console-output read.
func managedBreadcrumbsWanted(b managedBox) bool {
	return b.State == "failed" && (b.LastError == "managed_readiness_timeout" || b.LastError == "managed_enrolment_incomplete") && b.CloudID != "" && !b.BootDiagnosed && !b.TerminationConfirmed && b.TerminateAttemptedAt.IsZero()
}

// recordManagedBreadcrumbs is the only ConsoleOutput call site. Inside the
// cleanup step, before termination, a box that missed its readiness
// deadline gets exactly one read: the intent is committed first, so a crash
// or a failed read never leads to a second one. The call runs outside the
// fleet lock, and only the fixed breadcrumb codes are kept (the provider
// already sanitizes; this keeps the console's own copy just as narrow).
// A successful read sets BootRead, even with no codes; a failed read is
// logged by class and records nothing more. Cleanup continues either way.
func (s *Server) recordManagedBreadcrumbs(ctx context.Context, b managedBox, now time.Time) (managedBox, error) {
	if !managedBreadcrumbsWanted(b) {
		return b, nil
	}
	next := b
	next.BootDiagnosed = true
	if err := s.saveManagedBox(ctx, b, next, now); err != nil {
		return b, err
	}
	b, err := s.loadManagedBox(ctx, b)
	if err != nil {
		return b, err
	}
	var out string
	var outErr error
	if err = s.managedOutsideLock(ctx, b, func(c context.Context) { out, outErr = s.cfg.ManagedCompute.ConsoleOutput(c, b.Region, b.CloudID) }); err != nil {
		return b, err
	}
	if outErr != nil {
		// The class only: provider errors are fixed text, but no console
		// output ever reaches a log.
		log.Printf("console: managed box %s/%s: boot progress could not be read (%s)", b.Fleet, b.Label, managedOutputErrClass(outErr))
		return b, nil
	}
	next = b
	next.BootRead = true
	next.BootBreadcrumbs = managedBreadcrumbCodes(out)
	if err = s.saveManagedBox(ctx, b, next, now); err != nil {
		return b, err
	}
	return s.loadManagedBox(ctx, b)
}

// managedOutputErrClass names a console-output failure without its text.
func managedOutputErrClass(err error) string {
	switch {
	case errors.Is(err, compute.ErrIdentityMismatch):
		return "identity mismatch"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "timed out"
	}
	return "provider error"
}

// managedBreadcrumbLimit matches the provider sanitizer's line bound.
const managedBreadcrumbLimit = 32

var managedBreadcrumbKnown = map[string]bool{
	managedboot.CodeSeedVerified: true, managedboot.CodeEnrolPending: true, managedboot.CodeEnrolFailed: true,
	managedboot.CodeStableVerified: true, managedboot.CodeJoining: true, managedboot.CodeBootstrapFailed: true,
}

// managedBreadcrumbCodes keeps the last managedBreadcrumbLimit lines of out
// that are exactly a known code, joined by newlines.
func managedBreadcrumbCodes(out string) string {
	var codes []string
	for _, line := range strings.Split(out, "\n") {
		if managedBreadcrumbKnown[line] {
			codes = append(codes, line)
		}
	}
	if len(codes) > managedBreadcrumbLimit {
		codes = codes[len(codes)-managedBreadcrumbLimit:]
	}
	return strings.Join(codes, "\n")
}

func managedReadyKey(b managedBox) string {
	return "fleets/" + b.Fleet + "/boxes/" + b.Label + "/ready.json"
}

// managedReadyWire is the box's ready object: the record signed with the
// console's release key (Config.Key), which the box's root verifies with
// the identity's release key before admitting anything. Deterministic, so
// a re-issued create-only PUT carries identical bytes.
func (s *Server) managedReadyWire(b managedBox) ([]byte, error) {
	return managedboot.SignReady(s.cfg.Key, managedboot.ReadyRecord{Schema: 1, Kind: managedboot.ReadyKind, Fleet: b.Fleet, Label: b.Label, Op: b.OpID, ReadyAt: b.ReadyAt})
}

// managedReadyMatches reports whether raw is b's own signed ready object.
func (s *Server) managedReadyMatches(raw []byte, b managedBox) bool {
	got, err := managedboot.VerifyReady(s.cfg.ReleasePub, raw, managedboot.Identity{Fleet: b.Fleet, Label: b.Label, Op: b.OpID})
	return err == nil && !b.ReadyAt.IsZero() && got.ReadyAt.Equal(b.ReadyAt)
}

// managedReadyKeyMissing is the publishing box's reason while the console
// has no signing key: no ready object can be written, so none is.
const managedReadyKeyMissing = "waiting for the console's release signing key to publish the ready record" // COPY

// managedPublicationFreshFor is how long completed checks may authorize a
// first ready-object PUT. Older or missing ReadinessCheckedAt needs a refresh.
const managedPublicationFreshFor = time.Minute

// verifyManagedPublication classifies the ready object first. A matching
// object is authority already granted (C08) and completes ready whatever the
// box looks like now; a mismatched or unreadable one is uncertainty. Only a
// definitely absent object may be written, create-only, with the original
// ReadyAt and operation, and only on six checks completed within the last
// minute. The worker is the one publisher and no member path fails or
// replaces a publishing box, so this I/O runs without the fleet lock.
func (s *Server) verifyManagedPublication(ctx context.Context, b managedBox, now time.Time) error {
	if s.cfg.Releases == nil {
		return s.managedPublicationUncertain(ctx, b, now)
	}
	key := managedReadyKey(b)
	var raw []byte
	var err, getErr error
	if err = s.managedOutsideLock(ctx, b, func(c context.Context) { raw, _, getErr = s.cfg.Releases.Get(c, key) }); err != nil {
		return err
	}
	keyMissing := len(s.cfg.Key) != ed25519.PrivateKeySize
	if errors.Is(getErr, os.ErrNotExist) && !keyMissing && !b.ReadyAt.IsZero() && b.ReadyAt.Before(b.LaunchStartedAt.Add(20*time.Minute)) {
		read, published, err := s.managedPublishFresh(ctx, b, now)
		if err != nil {
			return err
		}
		if !published {
			var passed bool
			if b, passed, err = s.refreshManagedPublication(ctx, b, now); err != nil {
				return err
			}
			if passed {
				if read, published, err = s.managedPublishFresh(ctx, b, now); err != nil {
					return err
				}
			}
		}
		if published {
			raw, getErr = read.raw, read.err
		}
	}
	err = getErr
	if errors.Is(err, os.ErrNotExist) {
		if now.Before(b.LaunchStartedAt.Add(20 * time.Minute)) {
			if keyMissing && b.Checks["recovery"].Reason != managedReadyKeyMissing {
				return s.managedRetry(ctx, b, managedReadyKeyMissing, now, false)
			}
			return nil
		}
		next := clearManagedPublicationUncertainty(b)
		next.State = "failed"
		next.LastError = "managed_publication_absent"
		next.NextCleanupAt = time.Time{}
		return s.saveManagedBox(ctx, b, next, now)
	}
	if err != nil {
		return s.managedPublicationUncertain(ctx, b, now)
	}
	// Unsigned, foreign-key, other-kind or mismatched: uncertainty, exactly
	// as a mismatched plain object was (no PUT, no revoke, no terminate).
	if !s.managedReadyMatches(raw, b) {
		return s.managedPublicationUncertain(ctx, b, now)
	}
	next := clearManagedPublicationUncertainty(b)
	next.State = "ready"
	next.NextCleanupAt = time.Time{}
	if err = s.saveManagedBox(ctx, b, next, now); err != nil {
		return err
	}
	b, err = s.loadManagedBox(ctx, b)
	if err != nil {
		return err
	}
	s.bumpSerial(ctx)
	return s.finishManagedDrain(ctx, b, now)
}

// managedReadyRead is the GET that follows a ready-object PUT.
type managedReadyRead struct {
	raw []byte
	err error
}

// managedPublishFresh is the only create-only PUT of an absent ready object,
// and the one place its freshness invariant is enforced. Inside the unlocked
// call, immediately before the PUT, it takes a clock reading and requires
// b's persisted six checks to all pass and to have completed less than
// managedPublicationFreshFor before it; ReadinessCheckedAt is the completion
// time read inside the observation. A timeout may hide a successful write, so
// only the following GET decides. published false means no PUT was issued.
func (s *Server) managedPublishFresh(ctx context.Context, b managedBox, now time.Time) (managedReadyRead, bool, error) {
	if len(s.cfg.Key) != ed25519.PrivateKeySize {
		return managedReadyRead{}, false, nil
	}
	body, err := s.managedReadyWire(b)
	if err != nil {
		return managedReadyRead{}, false, errManagedWorker
	}
	var read managedReadyRead
	published := false
	err = s.managedOutsideLock(ctx, b, func(c context.Context) {
		if !managedChecksFresh(b, s.managedCurrentTime(ctx, now)) {
			return
		}
		published = true
		_, _ = s.cfg.Releases.Put(c, managedReadyKey(b), body, "")
		read.raw, _, read.err = s.cfg.Releases.Get(c, managedReadyKey(b))
	})
	return read, published, err
}
func (s *Server) managedPublicationUncertain(ctx context.Context, b managedBox, now time.Time) error {
	return s.managedRetry(ctx, b, "uncertain", now, !now.Before(b.LaunchStartedAt.Add(20*time.Minute)))
}
func (s *Server) finishManagedDrain(ctx context.Context, b managedBox, now time.Time) error {
	if b.DrainClearCompleted {
		return nil
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return errManagedWorker
	}
	if _, err = reg.ClearFleetBoxDraining(b.Fleet, b.Label, b.EnrolDrainStart); err != nil {
		return errManagedWorker
	}
	next := b
	next.DrainClearCompleted = true
	return s.saveManagedBox(ctx, b, next, now)
}
func (s *Server) finishManagedCleanup(ctx context.Context, b managedBox, present bool, now time.Time) error {
	if !b.TerminationConfirmed {
		return errManagedWorker
	}
	if s.cfg.Releases == nil {
		return s.managedCleanupRetry(ctx, b, "managed_ready_delete_failed", now)
	}
	call, cancel := context.WithTimeout(ctx, managedCallTimeout)
	err := s.cfg.Releases.Delete(call, managedReadyKey(b))
	cancel()
	if err != nil {
		return s.managedCleanupRetry(ctx, b, "managed_ready_delete_failed", now)
	}
	if present {
		reg, err := openRegistry(s.cfg.Registry)
		if err != nil {
			return s.managedCleanupRetry(ctx, b, "managed_detach_failed", now)
		}
		if err = reg.SetFleetBoxStatus(b.Fleet, b.Label, "detached"); err != nil {
			return s.managedCleanupRetry(ctx, b, "managed_detach_failed", now)
		}
	}
	next := b
	next.State = "terminated"
	next.NextCleanupAt = time.Time{}
	return s.saveManagedBox(ctx, b, next, now)
}

func clearManagedPublicationUncertainty(b managedBox) managedBox {
	if b.LastError == "uncertain" {
		b.LastError = ""
	}
	if b.RecoveryReason == "uncertain" {
		b.RecoveryReason = ""
	}
	checks := make(map[string]managedCheck, len(b.Checks))
	for k, v := range b.Checks {
		if k != "recovery" || v.Reason != "uncertain" {
			checks[k] = v
		}
	}
	b.Checks = checks
	return b
}
