// rootfs_service.go is the Service's half of rootfs apps Plan 3: what the
// activator decides about a rootfs row before and around a start, as
// opposed to the backend's half (rootfs.go). Task N1 adds the health
// bound; Tasks 7, 8 and R3 add the start gates, residency and the wake
// ceiling.
package activator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/rolloutwords"
	"github.com/carlosframework/platform/internal/runs"
)

// errRuntimeUnknown refuses a row whose runtime this agent does not know
// (registry.ValidRuntime): it is never started as a binary nor as
// rootfs-v1, so no future value degrades to either. Every start path that
// meets one marks it with refuseRootfs, which verdictOf and classifyStep
// read as a refusal, never the build's failure.
var errRuntimeUnknown = errors.New("activator: this agent does not know the instance's runtime")

// healthBoundFor is the bound on a generation's health check: the rootfs
// web process's (rootfsHealthTimeout, 120 s, spec §5.2) for a rootfs row,
// spawnHealthTimeout (30 s) otherwise. StartStaged returns a generation as
// soon as it runs, so the caller's one check (genHealthy) and a planned
// first wake's verdict window (verdictFloorGate) are sized by it.
func healthBoundFor(rt registry.Route) time.Duration {
	if rt.Runtime == registry.RuntimeRootfsV1 {
		return rootfsHealthTimeout
	}
	return spawnHealthTimeout
}

// firstWakeBudgetFor is a first wake's whole budget (zero-downtime spec
// §8.2): firstWakeBudget for a binary row; for a rootfs row its own health
// bound plus the kill reserve, so a 120 s boot is judged on its own bound,
// not the binary 55 s (Plan 3 Task 7). spawnPlanned's health deadline and
// awaitWake's extension both read it.
func firstWakeBudgetFor(rt registry.Route) time.Duration {
	if rt.Rootfs() {
		return healthBoundFor(rt) + firstWakeKillReserve
	}
	return firstWakeBudget
}

// wakeBaseCeiling is a wake's ceiling for a binary row: wake() ends its
// context after it, whatever is left to do.
const wakeBaseCeiling = 5 * time.Minute

// haImageAllowance is the time an HA wake has for a second full image: a
// start that cannot prove its copy waits for its level 0 upload as well as
// its snapshot before the write fence starts (lease.startProtected). The
// fence would have stopped it 30 s in, so this only adds to what a start
// had.
const haImageAllowance = 2 * time.Minute

// wakeCeilingFor is how long one wake of rt may take in all (wake()'s
// context) [pf R3.5]: wakeBaseCeiling, and for a rootfs row the longest a
// release may run (runs.MaxTimeout, which caps releaseTimeout) on top, so
// a migration inside a wake ends at its own timeout, never at the wake's.
// A wake that may take an HA lease has haImageAllowance on top of either.
func wakeCeilingFor(rt registry.Route) time.Duration {
	ceiling := wakeBaseCeiling
	if rt.Rootfs() {
		ceiling += runs.MaxTimeout
	}
	if mayTakeHALease(rt) {
		ceiling += haImageAllowance
	}
	return ceiling
}

// The admission refusals (Plan 3 Task 7, INV-3), each asked before the
// lease. errRootfsUnarmed: generations are off, or the overlap scheduler
// has not armed on this boot (deviation D2). errRootfsUnswept: the startup
// sweep did not prove every leftover unit of the previous agent gone
// (Astra R3 3; the controller's ruling: closed for the Service's life).
var (
	errRootfsUnarmed = errors.New("activator: rootfs instances need generations and the overlap scheduler armed on this box")
	errRootfsUnswept = errors.New("activator: rootfs instances stay off until the agent restarts: the startup sweep did not prove every leftover unit gone")
)

// rootfsReplicaMissingText is RFS-3-C15, the member's wake reason for
// errRootfsReplicaMissing.
const rootfsReplicaMissingText = "the instance has served before and its database replica is missing, so it was not started with an empty database" // RFS-3-C15

// errRootfsReplicaMissing refuses a rootfs row that has served (its
// GoodVersion is set) when Restore found no local database and no replica:
// booting it would hand a member an empty database where their data was
// (Review Focus 4). Nothing starts and no placeholder is written.
var errRootfsReplicaMissing = errors.New(rootfsReplicaMissingText)

// errRootfsNotAdmitted marks a refusal of the Service's early rootfs gate
// (rootfsStartRefusal): asked before the lease, so it took nothing. The
// wake's member event and the HTTP answer read it (noteRootfsRefusal,
// serveWakeError).
var errRootfsNotAdmitted = errors.New("activator: rootfs start not admitted")

// rootfsAdmission wraps an early-gate refusal: errors.Is matches both
// errRootfsRefused (a refusal, never the build's failure: verdictOf,
// classifyStep) and errRootfsNotAdmitted. The text is the cause's.
type rootfsAdmission struct{ err error }

func (e rootfsAdmission) Error() string { return e.err.Error() }
func (e rootfsAdmission) Unwrap() error { return e.err }
func (e rootfsAdmission) Is(target error) bool {
	return target == errRootfsRefused || target == errRootfsNotAdmitted
}

func notAdmitted(err error) error {
	if err == nil {
		return nil
	}
	return rootfsAdmission{err: err}
}

// rootfsStartable is the backend's own rootfs gates, asked before the
// lease. ExecBackend answers rootfsGates(rt); SplitBackend forwards to its
// exec side and refuses a unit-backed row. A backend without it refuses a
// rootfs row (refuseRootfs(errNoRootfsControl)): there is no unchecked
// path. It may do I/O (the control service's readiness, a cached owner
// read), so it is never called with a.mu held [Astra R1 8]. ctx bounds
// every I/O it does.
type rootfsStartable interface {
	rootfsStartable(ctx context.Context, rt registry.Route) error
}

// rootfsGateBound bounds one ask of the backend's gates: the readiness ask
// (DeadlineReady, 5 s) and an owner read (10 s), with room.
const rootfsGateBound = 30 * time.Second

// ArmRootfs records that the overlap scheduler has armed on this boot (D2:
// the runtime half of "rootfs rows need the rollout scheduler"). Only
// internal/host calls it, once the manager is armed; never cleared.
func (a *Service) ArmRootfs() { a.rootfsArmed.Store(true) }

// MarkRootfsSwept records that the startup sweep answered with no error,
// so every unit a previous agent left is proven gone (Astra R3 3). Only
// internal/host calls it, once, from the startup sweep; never cleared, and
// never set later in the Service's life: after a failed sweep rootfs
// admission stays closed until an agent restart sweeps clean (the seeds'
// seedSweptAtStart shape).
func (a *Service) MarkRootfsSwept() { a.rootfsSwept.Store(true) }

// RootfsGates is the box-wide half of rootfsRefusalLocked, for the status
// tick (#1761): armed is generations on and ArmRootfs called, swept is
// MarkRootfsSwept called. A box publishes rootfs_ready only with both, so
// it never reports ready for rootfs rows this Service would refuse. No
// lock: gens is fixed at New and both marks are atomic and never cleared.
func (a *Service) RootfsGates() (armed, swept bool) {
	return a.gens && a.rootfsArmed.Load(), a.rootfsSwept.Load()
}

// rootfsRefusalLocked is the cheap half of the rootfs admission, under
// a.mu: nil for a binary row with a valid runtime; an unknown runtime on
// any row is errRuntimeUnknown; a rootfs row is errRootfsUnarmed unless
// generations are on and ArmRootfs was called, then errRootfsUnswept until
// MarkRootfsSwept. It does no I/O.
func (a *Service) rootfsRefusalLocked(rt registry.Route) error {
	if !registry.ValidRuntime(rt.Runtime) {
		return fmt.Errorf("%s: runtime %q: %w", rt.Host, rt.Runtime, errRuntimeUnknown)
	}
	if !rt.Rootfs() {
		return nil
	}
	if !a.gens || !a.rootfsArmed.Load() {
		return fmt.Errorf("%s: %w", rt.Host, errRootfsUnarmed)
	}
	if !a.rootfsSwept.Load() {
		return fmt.Errorf("%s: %w", rt.Host, errRootfsUnswept)
	}
	return nil
}

// rootfsStartRefusal is the whole rootfs admission, never with a.mu held:
// the locked half (taking a.mu briefly), then, for a rootfs row, the
// backend's rootfsStartable, shared per host (rootfsBackendGates). Every
// non-nil answer of either half is marked errRootfsRefused and
// errRootfsNotAdmitted, except the caller's own ctx ending, which is
// returned as it is.
func (a *Service) rootfsStartRefusal(ctx context.Context, rt registry.Route) error {
	a.mu.Lock()
	err := a.rootfsRefusalLocked(rt)
	a.mu.Unlock()
	if err != nil {
		return notAdmitted(err)
	}
	if !rt.Rootfs() {
		return nil
	}
	if err := a.rootfsBackendGates(ctx, rt); err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return err
		}
		return notAdmitted(refuseRootfs(err))
	}
	a.clearRootfsRefusal(rt.Host)
	return nil
}

// rootfsGateKey is the identity of the row an admission judged: every
// field the early gates read (the runtime; the layout, from the host and
// both paths; the backing and tunnel; the account, slug and app the
// placement reads). An admission, and a shared ask of the backend's gates,
// holds only for a row with the same key: a cached row and the registry's
// current one that differ in any of them are judged apart [Astra Task 7
// R1 1, INV-3: admission authorizes the row whose storage is touched].
func rootfsGateKey(rt registry.Route) string {
	return fmt.Sprintf("%q", []string{rt.Host, rt.Kind, rt.Runtime, rt.Account, rt.Slug, rt.App,
		rt.DBPath, rt.Socket, rt.Backing, rt.Tunnel, fmt.Sprint(rt.Hibernate)})
}

// rootfsGateRun is one ask of the backend's gates for a host: its answer
// is published by closing done. waiters counts the callers that took it
// (the logs' and the tests' view of the coalescing), under rootfsGateMu.
type rootfsGateRun struct {
	host    string
	done    chan struct{}
	err     error
	waiters int
}

// rootfsBackendGates asks the backend's rootfsStartable for rt, one ask per
// row (rootfsGateKey) at a time: a caller that arrives while an ask of the
// same row is in flight waits for it and takes its answer, so a request
// storm on a cold host asks the gates once; a different row of the host is
// asked on its own. The ask runs on its own goroutine under the service's
// lifetime and rootfsGateBound, never under one caller's ctx (a caller
// that hangs up must not fail the others), and Shutdown's cancellation of
// the lifetime ends it. A caller stops waiting when its own ctx ends.
func (a *Service) rootfsBackendGates(ctx context.Context, rt registry.Route) error {
	s, ok := a.backend.(rootfsStartable)
	if !ok {
		return refuseRootfs(fmt.Errorf("%s: %w", rt.Host, errNoRootfsControl))
	}
	key := rootfsGateKey(rt)
	a.rootfsGateMu.Lock()
	run := a.rootfsGateRuns[key]
	if run == nil {
		run = &rootfsGateRun{host: rt.Host, done: make(chan struct{})}
		if a.rootfsGateRuns == nil {
			a.rootfsGateRuns = map[string]*rootfsGateRun{}
		}
		a.rootfsGateRuns[key] = run
		parent := a.lifeCtx
		if parent == nil {
			parent = context.Background()
		}
		go func() {
			gctx, cancel := context.WithTimeout(parent, rootfsGateBound)
			defer cancel()
			err := s.rootfsStartable(gctx, rt)
			a.rootfsGateMu.Lock()
			delete(a.rootfsGateRuns, key)
			run.err = err
			a.rootfsGateMu.Unlock()
			close(run.done)
		}()
	}
	run.waiters++
	a.rootfsGateMu.Unlock()
	select {
	case <-run.done:
		return run.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// noteRootfsRefusal reports an early-gate refusal once per change of its
// text for the host: the operator's log line, and for unarmed the member's
// event (RFS-3-C12 filled with RFS-3-C14). An unknown runtime (no member
// can cause one), an unproven startup sweep and a backend gate refusal
// (whose Plan 2 reason is the operator's) log only. A request storm or a
// sweep's due wakes against a refusing box report it once, not per try.
func (a *Service) noteRootfsRefusal(rt registry.Route, err error) {
	msg := err.Error()
	a.rootfsGateMu.Lock()
	if a.rootfsRefusedSeen == nil {
		a.rootfsRefusedSeen = map[string]string{}
	}
	same := a.rootfsRefusedSeen[rt.Host] == msg
	a.rootfsRefusedSeen[rt.Host] = msg
	a.rootfsGateMu.Unlock()
	if same {
		return
	}
	log.Printf("activator: %s: not started, refused before the lease: %v", rt.Host, err)
	if errors.Is(err, errRootfsUnarmed) {
		emitEvent(a.Logs, rt, "error", rootfsUnarmedEvent())
	}
}

// clearRootfsRefusal forgets the host's last reported refusal, once its
// admission passes: a later refusal is a change and is reported again.
func (a *Service) clearRootfsRefusal(host string) {
	a.rootfsGateMu.Lock()
	delete(a.rootfsRefusedSeen, host)
	a.rootfsGateMu.Unlock()
}

// rootfsUnarmedEvent is the member's event for errRootfsUnarmed:
// RFS-3-C12 filled with RFS-3-C14.
func rootfsUnarmedEvent() string {
	return fmt.Sprintf(rolloutwords.EventRootfsRefused, rolloutwords.RootfsRefusedUnarmed)
}

// rootfsWakeRefusal is doWake's ask of the admission, off a.mu, before the
// lease: the whole of it, unless begin asked the backend's gates for this
// very row an instant before (e.rootfsAdmittedKey is rt's key), when only
// the locked half is asked again (it is cheap, and a ruling that changed
// since is seen). A row the refresh changed in any gate field is asked in
// full.
func (a *Service) rootfsWakeRefusal(ctx context.Context, e *actEntry, rt registry.Route) error {
	if e.rootfsAdmittedKey != "" && e.rootfsAdmittedKey == rootfsGateKey(rt) {
		a.mu.Lock()
		err := a.rootfsRefusalLocked(rt)
		a.mu.Unlock()
		return notAdmitted(err)
	}
	return a.rootfsStartRefusal(ctx, rt)
}

// rootfsDBPlacer places the empty SQLite database of a rootfs first boot
// (D7). ExecBackend has it; SplitBackend forwards it.
type rootfsDBPlacer interface {
	PlaceRootfsDB(ctx context.Context, rt registry.Route) error
}

// errNoRootfsDB is a backend that cannot place a rootfs instance's
// database: the first boot fails before anything starts.
var errNoRootfsDB = errors.New("activator: this backend cannot place a rootfs instance's database")

// placeRootfsDB is doWake's D7 step: the backend's PlaceRootfsDB, or
// errNoRootfsDB. Either failure is marked a refusal (nothing of the build
// has run, so it is never the build's failure).
func (a *Service) placeRootfsDB(ctx context.Context, rt registry.Route) error {
	p, ok := a.backend.(rootfsDBPlacer)
	if !ok {
		return refuseRootfs(fmt.Errorf("%s: %w", rt.Host, errNoRootfsDB))
	}
	if err := p.PlaceRootfsDB(ctx, rt); err != nil {
		return refuseRootfs(fmt.Errorf("%s: place the first database: %w", rt.Host, err))
	}
	return nil
}

// syncRootfsPlaceholder is the placeholder's first upload, step 5b's shape
// (SeedPlaced): once replication runs, so the replica holds a database
// before the scheduler can record the build as good. A failure only logs:
// the replicator keeps trying on its interval, the next sleep's checkpoint
// uploads it, and if neither lands the next fresh wake on any box finds the
// lifetime's first-boot marker, written and confirmed before the
// placement (rootfsmarker.go), and refuses (errRootfsReplicaMissing), the safe
// direction. GoodVersion alone could not say so on another box.
func syncRootfsPlaceholder(ctx context.Context, host string, rep Rep) {
	s, ok := rep.(interface{ SyncAndWait(context.Context) error })
	if !ok {
		log.Printf("activator: %s: first database placed; the replicator cannot confirm its first upload", host)
		return
	}
	if err := s.SyncAndWait(ctx); err != nil {
		log.Printf("activator: %s: first database placed; its first upload is not confirmed yet: %v", host, err)
	}
}

// ---- Residency (Plan 3 Task 8, spec §5.6) ---------------------------------
//
// A resident is an always-awake rootfs instance (registry.Route.Resident):
// the activator starts it at boot with no request, restarts it after a
// crash or a lost lease with a backoff, never stops it for idleness, and
// starts at most residentStartCeiling of them at a time. What stops one,
// and nothing else does: its row going away (RetireExcept), a fence, a lost
// lease (restarted under a fresh lease after the backoff), the agent's
// shutdown, and the stops it restarts from (a crash, a release cycle, a
// bounce). Every start goes through the same admission as a request's
// (rootfsRefusalLocked, then the backend's gates through
// rootfsStartRefusal) and the same wake (wake, doWake): there is no
// second gate.

// ResidentLister lists the resident instances this box carries.
// *registry.Registry satisfies it. New reads it from the DueStore: a
// DueStore without it (a test double) has no residents.
type ResidentLister interface {
	ResidentInstances() ([]registry.Route, error)
}

// residentPoll is the resident tick's period: a crash is seen, and a
// resident due a start is started, within it. A var so tests can shrink it.
var residentPoll = 2 * time.Second

// residentStartCeiling bounds the proactive starts in flight on a box, gate
// checks and wakes together: each takes a lease and restores a database.
const residentStartCeiling = 4

// residentHealthyRun is how long a resident must have run for its exit to
// count as the first failure again (the backoff resets).
const residentHealthyRun = 60 * time.Second

// residentBackoff is the delay before a resident's next start after its
// failures-th failure in a row: 1, 2, 4, 8, 16, 32 seconds, then 60, times
// (1 + jitter), jitter in [0, 0.2) (clamped into it).
func residentBackoff(failures int, jitter float64) time.Duration {
	d := 60 * time.Second
	if failures < 1 {
		failures = 1
	}
	if failures <= 6 {
		d = time.Second << (failures - 1)
	}
	if jitter < 0 {
		jitter = 0
	}
	if jitter > 0.2 {
		jitter = 0.2
	}
	return time.Duration(float64(d) * (1 + jitter))
}

// defaultResidentJitter is residentBackoff's jitter in production.
func defaultResidentJitter() float64 { return rand.Float64() * 0.2 }

// residentState is the Service's view of one resident, by host, under a.mu.
type residentState struct {
	failures int       // failures in a row (residentFailure, a crash, a lost lease)
	retryAt  time.Time // no start, proactive or by request, before it
	starting bool      // a proactive wake of this host is in flight
	restarts int       // restarts after a crash or a lost lease
	refused  string    // the current refusal's text, "" when none: logged once per change
	// waitUntil is ownership pacing, kept apart from the build's backoff
	// [Astra Task 8 R1 5]: a lease another holder still has, or config this
	// box cannot provide yet, is no failure of the build, so it counts
	// nothing and a request is not held back by it; only the tick waits, so
	// it does not ask the store for the lease every residentPoll. An install
	// wait (errBuildNotInstalled) is paced the same way (installWaitPace).
	waitUntil time.Time
	// secretsSince: since when its wakes, the last one included, have been
	// refused because the instance's shared secrets could not be had
	// (errStatelessSecretsWaiting); zero otherwise. A copy's permitted step
	// reads it to answer instead of waiting on them for ever
	// (replicaRestartedFailure), and past replicaRestartBound a wake says
	// so plainly (secretsRefusal; #511 drill 1, R21 and R21b).
	secretsSince time.Time
	// configSince: since when its wakes, the last one included, have been
	// waiting for its configuration (releaseConfigWait); zero otherwise. A
	// copy's permitted step keeps its step open for releaseConfigBound
	// from it (replicaRestartedFailure; round 2).
	configSince time.Time
	// install is the install wait (#1061): set by the first wake refused
	// because no build is installed for it on this box yet, for one key
	// (row lifetime, target build; installKey). noteInstallWaitLocked
	// alone sets and clears it, bindInstallTargetLocked gives a wait begun
	// before any deploy its first target, and installWaitLocked reads it.
	install installWait
}

// errResidentBackoff is begin's answer for a resident inside its backoff:
// a request never starts what the backoff holds back. serveWakeError
// answers it 503 with Retry-After.
type errResidentBackoff struct{ retryAfter time.Duration }

func (e *errResidentBackoff) Error() string {
	return fmt.Sprintf("activator: the resident instance is backing off after a failed start; next start in %s", e.retryAfter)
}

// retryAfterSeconds is d in whole seconds, rounded up, at least 1.
func retryAfterSeconds(d time.Duration) int {
	s := int((d + time.Second - 1) / time.Second)
	if s < 1 {
		s = 1
	}
	return s
}

// residentFailure reports whether a resident's failed wake counts toward its
// backoff. Never for an ownership end or a refusal (INV-4): a fence
// (ErrFenced, or the replica record observation's replicas.ErrFenced:
// fenceRefusal), the agent shutting down, a cancelled wake, anything verdictOf
// reads as gateNoOwnership or superseded (every rootfs refusal, a lost
// lease), another generation operation in flight (errSwapBusy), or a host
// latched by an unproven earlier wake (errWakeUnproven, which holds the host
// until its record is proven; a backoff would only add to it). The build's
// own failures (a health failure, a crash at start) and anything
// unclassified (an Acquire failing on a store outage) count, so a store
// outage backs off instead of retrying every tick. A lease another holder
// has (errLeaseHeld) and refused config (errConfigRefused) are refusals
// through verdictOf once doWake has marked them for the row's runtime
// (markOwnershipRefusal); their retry pacing is residentOwnerWait's, never
// a failure. A release command's own result (Group R: a *ReleaseError or
// one of the release's sentinels, isReleaseResult) counts only when
// classifyRelease reads it as the build's failure (a *ReleaseError): an
// unproven unit holds the host as errWakeUnproven does, and a lease end, a
// vanished unit or one with no exit recorded is not the build's (INV-R3).
// Nor is a wake the planner refused because no build is installed for the
// instance on this box yet (errBuildNotInstalled, #1061): that waits for
// root's install, and the next tick after the stamp starts it.
func residentFailure(err error) bool {
	switch {
	case err == nil:
		return false
	case isReleaseResult(err):
		return classifyRelease(err, false) == releaseFailed
	case fenceRefusal(err), errors.Is(err, errShuttingDown), errors.Is(err, context.Canceled),
		errors.Is(err, errSwapBusy), errors.Is(err, errWakeUnproven), errors.Is(err, errBuildNotInstalled):
		return false
	}
	switch verdictOf(err) {
	case gateNoOwnership, gateSuperseded:
		return false
	}
	return true
}

// errOwnershipRefused marks a lease another holder still has
// (*errLeaseHeld) or config this box cannot provide yet (*errConfigRefused)
// met by a row with a runtime (markOwnershipRefusal): a refusal before
// anything of the build ran (INV-4; Astra Task 8 R1 5), which verdictOf
// reads as gateNoOwnership. A binary row's same errors stay unmarked and
// keep main's classification (INV-6; Astra Task 8 R2 2).
var errOwnershipRefused = errors.New("activator: ownership refused before the start")

// ownershipRefusal wraps one: errors.Is matches errOwnershipRefused, and
// errors.As still reaches the typed cause (residentOwnerWait reads its
// retry-after). The text is the cause's.
type ownershipRefusal struct{ err error }

func (e ownershipRefusal) Error() string        { return e.err.Error() }
func (e ownershipRefusal) Unwrap() error        { return e.err }
func (e ownershipRefusal) Is(target error) bool { return target == errOwnershipRefused }

// markOwnershipRefusal marks err for rt when rt has a runtime and err is a
// held lease or refused config; anything else, and any binary row's error,
// is returned as it is.
func markOwnershipRefusal(rt registry.Route, err error) error {
	if err == nil || rt.Runtime == "" {
		return err
	}
	var held *errLeaseHeld
	var refused *errConfigRefused
	if errors.As(err, &held) || errors.As(err, &refused) {
		return ownershipRefusal{err: err}
	}
	return err
}

// installWaitPace is how long the tick waits before it plans an install
// wait's wake again (Fable final P2-2, #1061): each plan runs the host's
// install pass, with its store reads, so the wait for root's install asks
// a few times a minute, not every residentPoll.
const installWaitPace = 10 * time.Second

// residentOwnerWait is how long the tick waits before it asks again after
// an ownership refusal: a held lease's own retry-after, or the config
// guard's; after an install wait (errBuildNotInstalled), installWaitPace;
// 0 for anything else.
func residentOwnerWait(err error) time.Duration {
	var held *errLeaseHeld
	var refused *errConfigRefused
	var config *releaseConfigWait
	var secrets *secretsRefused
	switch {
	case errors.Is(err, errBuildNotInstalled):
		return installWaitPace
	case errors.As(err, &config):
		return releaseConfigPace
	case errors.As(err, &secrets):
		return configRefusedRetryAfter * time.Second
	case errors.As(err, &held):
		return held.retryAfter
	case errors.As(err, &refused):
		return configRefusedRetryAfter * time.Second
	}
	return 0
}

// residentLocked is host's state, made on first use. The caller holds a.mu.
func (a *Service) residentLocked(host string) *residentState {
	st := a.residents[host]
	if st == nil {
		if a.residents == nil {
			a.residents = map[string]*residentState{}
		}
		st = &residentState{}
		a.residents[host] = st
	}
	return st
}

// residentDelayLocked is how long host's backoff still holds a start back,
// 0 for none. The caller holds a.mu.
func (a *Service) residentDelayLocked(host string) time.Duration {
	st := a.residents[host]
	if st == nil {
		return 0
	}
	if d := st.retryAt.Sub(a.now()); d > 0 {
		return d
	}
	return 0
}

// residentJitterLocked is the configured jitter, or production's.
func (a *Service) residentJitterLocked() float64 {
	if a.residentJitter != nil {
		return a.residentJitter()
	}
	return defaultResidentJitter()
}

// residentHeldLocked reports why host may not start now beside what the
// backoff says: a fence, a live entry, or an uncertainty latch (a failed
// wake or a legacy sidecar not proven stopped, or a release command's
// record in any state, Group R), or its plan turned it off. The caller
// holds a.mu.
func (a *Service) residentHeldLocked(rt registry.Route) bool {
	if a.fences[rt.Host] != 0 || a.entries[rt.Host] != nil {
		return true
	}
	if _, latched := a.unprovenWakes[rt.Host]; latched || len(a.straySidecars[rt.Host]) > 0 {
		return true
	}
	if a.releaseOps[rt.Host] != nil {
		return true
	}
	return a.disabled(rt)
}

// residentWaitingLocked reports whether st's time has not come: the build's
// backoff (retryAt) or ownership pacing (waitUntil). The caller holds a.mu.
func (a *Service) residentWaitingLocked(st *residentState) bool {
	now := a.now()
	return now.Before(st.retryAt) || now.Before(st.waitUntil)
}

// residentShaped reports whether rt is a row the tick may start: an
// instance with a runtime that does not hibernate. A rootfs-v1 row is a
// resident; any other runtime is refused by rootfsRefusalLocked, so it is
// reported and never started.
func statelessResident(rt registry.Route) bool {
	return rt.Kind == "instance" && rt.Stateless && !rt.Hibernate && (rt.Runtime == "" || rt.Rootfs())
}

func residentShaped(rt registry.Route) bool {
	return rt.Kind == "instance" && !rt.Hibernate && (rt.Runtime != "" || statelessResident(rt))
}

// errResidentNotRunnable refuses a proactive wake whose row, read again
// before the lease, is no longer one the resident listing returns
// (residentRunnable) [Astra Task 8 R1 3]: a retirement, a hold or a move
// that landed while its admission was pending launches nothing.
var errResidentNotRunnable = errors.New("activator: the row is no longer an always-on instance this box runs")

// residentRunnable is registry.ResidentInstances' filter on one row: a
// rootfs instance that does not hibernate, ready, with no hold or import
// gate, a socket, and neither a unit backing nor a tunnel.
func residentRunnable(rt registry.Route) error {
	switch {
	case !rt.Resident(), rt.Status != "" && rt.Status != "ready", rt.HoldOp != "", rt.ImportGate != "",
		rt.Socket == "", rt.Backing != "", rt.Tunnel != "":
		return fmt.Errorf("%s: %w", rt.Host, errResidentNotRunnable)
	}
	return nil
}

// noteResidentRefusalLocked records a refusal of a resident's admission: it
// counts no failure and moves no retry time. One log line per change of
// its text, and for unarmed one member event (RFS-3-C12 with RFS-3-C14),
// through noteRootfsRefusal, which a request's refusal shares. The caller
// holds a.mu (noteRootfsRefusal takes only the leaf rootfsGateMu).
func (a *Service) noteResidentRefusalLocked(rt registry.Route, st *residentState, err error) {
	msg := err.Error()
	if st.refused == msg {
		return
	}
	st.refused = msg
	a.noteRootfsRefusal(rt, err)
}

// unreserveResidentLocked gives back a proactive start's reservation: the
// job's own state and its slot under the ceiling. The caller holds a.mu.
func (a *Service) unreserveResidentLocked(st *residentState) {
	st.starting = false
	a.residentStarting--
}

// residentOrderLocked is the listing in host order, rotated to begin just
// after the host the tick last reserved (residentCursor) [Astra Task 8 R1
// 2]: four residents that keep being refused cannot take every slot of
// every tick, so a fifth is reached on the next one. The caller holds a.mu.
func (a *Service) residentOrderLocked(routes []registry.Route) []registry.Route {
	slices.SortFunc(routes, func(x, y registry.Route) int { return strings.Compare(x.Host, y.Host) })
	i, _ := slices.BinarySearchFunc(routes, a.residentCursor, func(rt registry.Route, host string) int {
		if rt.Host <= host {
			return -1
		}
		return 1
	})
	return append(routes[i:len(routes):len(routes)], routes[:i]...)
}

// rootfsTick is the resident tick, on its own residentPoll ticker in the
// sweeper goroutine (Start), so Shutdown's stop of the sweeper stops it. It
// reserves and never does a gate's I/O: every awake entry depends on the
// sweeper's lease check, and Shutdown waits for the sweeper before it stops
// anything [Astra R3 1]. The one read it makes, the listing, is off a.mu.
//
//  1. The listing. An error logs and ends the tick: it is never read as "no
//     residents", so nothing is stopped and nothing forgotten.
//  2. Every awake rootfs entry whose process exited is stopped as the
//     sweep's crash arm stops one (StopExited), so a crash is seen within
//     residentPoll rather than the sweep's 30 s. A resident, or a
//     hibernating rootfs entry with a one-shot unit that may run, with no
//     lease watch (its replica has no lease signal), awake or stopping,
//     whose replica reports its lease lost has its one-shot units killed
//     once (Plan 6 Task 7a) and, a resident, its generations killed, its
//     workers stopped (stopRootfsWorkersAtLoss) and its stop begun
//     (residentLeaseLostLocked): the second line under the watch
//     installProcLocked installs. Then superviseRootfsLocked (the
//     workers, Group W) for every other awake rootfs entry.
//  3. A host no longer listed is forgotten. Each listed row, from just
//     after the last host reserved (residentOrderLocked), not held
//     (residentHeldLocked), not starting, not waiting (residentWaitingLocked),
//     under the ceiling, and admitted by rootfsRefusalLocked is reserved
//     and handed to residentJob.
func (a *Service) rootfsTick() {
	var routes []registry.Route
	if a.residentLister != nil {
		var err error
		if routes, err = a.residentLister.ResidentInstances(); err != nil {
			log.Printf("activator: resident instances: %v; nothing stopped or forgotten this tick", err)
			return
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	for _, e := range a.entries {
		if !e.route.Rootfs() && !statelessResident(e.route) {
			continue
		}
		// The second line under the lease watch, for a resident, or a
		// hibernating rootfs entry with a one-shot unit that may run, whose
		// replica has no lease signal (no watch was installed): awake or
		// already stopping, fenced or not, a lost lease kills its one-shot
		// units and a resident's generations once
		// (residentLeaseLostLocked), each off a.mu.
		if e.route.Rootfs() && (e.route.Resident() || oneShotHoldsLocked(e)) && e.ownerDone == nil && !e.ownerKilled && e.rep != nil &&
			(e.state == actAwake || e.state == actStopping) {
			if err := e.rep.Err(); err != nil {
				e.ownerKilled = true
				gens, oneShots := a.residentLeaseLostLocked(e, err)
				for _, f := range oneShots {
					go f()
				}
				if gens != nil {
					go a.killResidentGens(e.route, gens)
					go a.stopRootfsWorkersAtLoss(e) // [pf W1.10]
				}
				continue
			}
		}
		if e.state != actAwake || e.probeHeld || e.workerRespawning || a.fences[e.host] != 0 {
			continue
		}
		if e.proc != nil && e.proc.Exited() {
			log.Printf("activator: rootfs instance %s exited; stopping it", e.host)
			// Not an intentional stop: a first wake's observation reads it
			// as the build's failure (spec §6.4), as the sweep's arm does.
			e.unexpectedExit = true
			a.beginStopLocked(e, StopExited)
			continue
		}
		a.superviseRootfsLocked(e)
	}
	listed := make(map[string]bool, len(routes))
	for _, rt := range routes {
		listed[rt.Host] = true
	}
	for host := range a.residents {
		if !listed[host] {
			delete(a.residents, host)
		}
	}
	for _, rt := range a.residentOrderLocked(routes) {
		if !residentShaped(rt) {
			continue
		}
		st := a.residentLocked(rt.Host)
		if a.residentHeldLocked(rt) || st.starting || a.residentWaitingLocked(st) {
			continue
		}
		if a.residentStarting >= residentStartCeiling {
			break
		}
		if err := a.rootfsRefusalLocked(rt); err != nil {
			a.noteResidentRefusalLocked(rt, st, notAdmitted(err))
			continue
		}
		st.starting = true
		a.residentStarting++
		a.residentCursor = rt.Host
		go a.residentJob(a.lifeCtx, rt, st)
	}
}

// residentJob is one reserved proactive start, off the sweeper: the
// admission's gates (rootfsStartRefusal) under ctx, the Service's
// lifetime, so a blocked readiness ask or owner read ends when Shutdown
// begins; then, under a.mu, admission is checked again from the top before
// anything is published: st still this host's and reserved (RetireExcept
// and a delisting forget it), not shutting down, not held (a fence, a live
// entry, a latch, turned off), not waiting (a backoff a request's failed
// wake set meanwhile), and rootfsRefusalLocked. A refusal clears the
// reservation and counts no failure. Otherwise the job publishes a waking
// entry marked resident and runs the ordinary wake, which reads the row
// again and refuses it unless it is still runnable (residentRunnable)
// before the lease; its outcome gives the reservation back
// (noteResidentWakeLocked). Shutdown does not wait for a job still in its
// gates: its re-check finds a.shuttingDown and starts nothing.
func (a *Service) residentJob(ctx context.Context, rt registry.Route, st *residentState) {
	err := a.rootfsStartRefusal(ctx, rt)
	if a.residentGatesPassed != nil {
		a.residentGatesPassed(rt.Host)
	}
	a.mu.Lock()
	if a.residents[rt.Host] != st || !st.starting || a.shuttingDown || a.residentHeldLocked(rt) || a.residentWaitingLocked(st) {
		a.unreserveResidentLocked(st)
		a.mu.Unlock()
		return
	}
	if err == nil {
		err = notAdmitted(a.rootfsRefusalLocked(rt))
	}
	if err != nil {
		a.unreserveResidentLocked(st)
		if errors.Is(err, errRootfsNotAdmitted) {
			a.noteResidentRefusalLocked(rt, st, err)
		}
		a.mu.Unlock()
		return
	}
	st.refused = ""
	// The gates just passed for this very row: doWake asks only the locked
	// half again (rootfsWakeRefusal), as for a request begin admitted.
	e := &actEntry{host: rt.Host, route: rt, state: actWaking, ready: make(chan struct{}), resident: true,
		rootfsAdmittedKey: rootfsGateKey(rt)}
	a.putEntryLocked(rt.Host, e)
	a.mu.Unlock()
	if !a.heldNow(rt.Host) {
		// While its last start was held by a release attempt, a retry
		// says nothing until the attempt or its class changes (#511 F11).
		log.Printf("activator: %s: always-on rootfs instance is not running; starting it", rt.Host)
	}
	a.wake(e)
}

// forgetResidentsLocked drops the residency state, and with it any pending
// reservation, of every host not in keep (RetireExcept) [Astra Task 8 R1
// 3]: a job still in its gates finds its state gone and starts nothing.
// The caller holds a.mu.
func (a *Service) forgetResidentsLocked(keep map[string]bool) {
	for host := range a.residents {
		if !keep[host] {
			delete(a.residents, host)
		}
	}
}

// ---- A resident's lease (Astra Task 8 R1 1, C7) ---------------------------
//
// A resident never sleeps, so the idle sweep's lease check (every Idle/4, up
// to 30 s) is too slow a guard for it: the lease package latches loss at its
// safety deadline (SafeUntil), lease.RenewMargin (5 s) before the lease can
// pass to another box. Each awake resident is watched on the lease's own
// signal: a graceful stop begins while the safe time left can still cover
// one (residentDrainBudget), and at loss every generation of the entry is
// killed outright (KillGen, which returns once its cgroup is proven empty)
// whatever the stop is doing. The lease is released, and the entry
// forgotten, only by the stop path, after its own termination proof
// (releasable); until then the live entry keeps the tick and requests off
// the host.

// residentOwnership is the lease's own signal on the replica handle
// (*lease.Replicator): Lost closes on a failed renewal or at the safety
// deadline; SafeUntil is that deadline while ownership holds.
type residentOwnership interface {
	Lost() <-chan struct{}
	SafeUntil() (time.Time, error)
}

// The production replica is lease.Held's *lease.Replicator (execLease.
// Replicate): pinned, so a change to its signal fails the build.
var _ residentOwnership = (*lease.Replicator)(nil)

// residentDrainBudget is the safe time a graceful stop needs: the next-due
// probe (5 s), the SIGTERM drain (actStopTimeout, 20 s) and the proof. With
// less than this left before the safety deadline the resident is stopped at
// once; a var so tests can shrink it, before they build their Service
// (New copies it to Service.drainBudget, which the watch reads).
var residentDrainBudget = 30 * time.Second

// watchResidentLeaseLocked starts e's lease watch. Only installProcLocked
// calls it, as a rootfs process is installed (a resident's, and since Plan
// 6 Task 7a a hibernating rootfs row's too, whose one-shot units the
// watch reaches), so the watch exists before
// any transition after the install can stop the entry. Idempotent: a swap's
// successor keeps the entry's one watch. A replica without the lease's
// signal is left to the tick's rep.Err check. The watch is held through
// stopping and ends only when finishStop, after the termination proof,
// closes ownerDone. The caller holds a.mu.
func (a *Service) watchResidentLeaseLocked(e *actEntry) {
	if e.gen.Stateless {
		return
	}
	sig, ok := e.rep.(residentOwnership)
	if !ok || e.ownerDone != nil {
		return
	}
	done := make(chan struct{})
	e.ownerDone = done
	a.leaseWork.Add(1)
	go a.watchResidentLease(e, sig, done)
}

// watchResidentLease is one rootfs entry's lease watch: the safe deadline
// is read again whenever it was due to fall inside the drain budget (a
// renewal may have moved it); once it does, its one-shot units are stopped
// and a resident's graceful stop begins (StopLeaseLost) if the entry is
// still awake (residentLeaseShort); at loss, whatever the entry's state
// (awake, stopping, a drain stalled), its one-shot units and a resident's
// generations are killed at once (residentLeaseLost), and the stop path's
// proof still decides when the lease goes.
func (a *Service) watchResidentLease(e *actEntry, sig residentOwnership, done <-chan struct{}) {
	defer a.leaseWork.Done()
	draining := false
	for {
		until, err := sig.SafeUntil()
		if err != nil {
			a.residentLeaseLost(e, err)
			return
		}
		var t *time.Timer
		var due <-chan time.Time
		if !draining {
			left := time.Until(until)
			if left <= a.drainBudget {
				draining = true
				a.residentLeaseShort(e, left)
			} else {
				t = time.NewTimer(left - a.drainBudget)
				due = t.C
			}
		}
		select {
		case <-done:
			stopTimer(t)
			return
		case <-a.leaseWatchStop: // nil, never ready, outside tests
			stopTimer(t)
			return
		case <-sig.Lost():
			stopTimer(t)
			select {
			case <-done:
				return // forgotten as the loss latched: nothing left to kill
			default:
			}
			_, err := sig.SafeUntil()
			if err == nil {
				err = lease.ErrLost
			}
			a.residentLeaseLost(e, err)
			return
		case <-due:
		}
	}
}

// stopTimer stops t when there is one.
func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}

// residentLeaseShort is the watch's answer when the lease's safe time left
// (left) can no longer wait: renewals are not landing, and a drain begun
// later would outlast the deadline. Every one-shot unit of e that may run
// is stopped now, off a.mu, whatever e's state (awake or already stopping,
// resident or hibernating: Plan 6 Task 7a, C7), and a resident that is
// still awake begins its graceful stop.
func (a *Service) residentLeaseShort(e *actEntry, left time.Duration) {
	a.mu.Lock()
	if a.entries[e.host] != e {
		a.mu.Unlock()
		return
	}
	oneShots := a.stopOneShotsAtLeaseLocked(e, e.route, false)
	if len(oneShots) > 0 {
		log.Printf("activator: %s: its lease is not renewing and is safe for %s more; stopping its commands", e.host, left.Round(time.Millisecond))
	}
	if e.route.Resident() && e.state == actAwake {
		log.Printf("activator: %s: its lease is not renewing and is safe for %s more; stopping it while a drain still fits", e.host, left.Round(time.Millisecond))
		a.beginStopLocked(e, StopLeaseLost)
	}
	a.mu.Unlock()
	for _, f := range oneShots {
		a.leaseWork.Add(1)
		go func() {
			defer a.leaseWork.Done()
			f()
		}()
	}
}

// residentLeaseLost is the loss itself, off a.mu: every one-shot unit of
// e that may run is killed (Plan 6 Task 7a, Call A1), and a resident is
// stopped if it is still awake and every generation it has is killed and
// proven gone.
//
// A resident's workers are stopped at the same moment, beside the kills
// and without waiting for the entry's stop [pf W1.10]: root kills only a
// generation, so each is stopped and proven gone (stopRootfsWorkersAtLoss).
func (a *Service) residentLeaseLost(e *actEntry, err error) {
	a.mu.Lock()
	gens, oneShots := a.residentLeaseLostLocked(e, err)
	rt := e.route
	a.mu.Unlock()
	var wg sync.WaitGroup
	for _, f := range oneShots {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f()
		}()
	}
	if gens != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.stopRootfsWorkersAtLoss(e)
		}()
		a.killResidentGens(rt, gens)
	}
	wg.Wait()
}

// residentLeaseLostLocked is the loss for e under a.mu. oneShots is one
// kill func per one-shot unit of e that may run, whatever e's state
// (stopOneShotsAtLeaseLocked, kill true), for the caller to run off a.mu.
// For a resident it also begins e's stop (if it is still awake), cancels
// its generation attempts, and returns in gens every generation number the
// entry has (the current one and each operation member's) for
// killResidentGens. gens is nil for a hibernating entry (its generations
// stay the sweep's: its rep.Err stop) and, with oneShots, for an entry
// that is no longer the host's. The caller holds a.mu.
func (a *Service) residentLeaseLostLocked(e *actEntry, err error) (gens []uint64, oneShots []func()) {
	if a.entries[e.host] != e {
		return nil, nil
	}
	if haUnexpectedLoss(e, err) {
		a.latchHALossLocked(e)
	}
	oneShots = a.stopOneShotsAtLeaseLocked(e, e.route, true)
	if !e.route.Resident() {
		if len(oneShots) > 0 {
			log.Printf("activator: LEASE LOST for %s (%v); killing its commands", e.host, err)
		}
		return nil, oneShots
	}
	log.Printf("activator: LEASE LOST for always-on %s (%v); killing it", e.host, err)
	if e.state == actAwake {
		a.beginStopLocked(e, StopLeaseLost)
	}
	gens = []uint64{}
	if e.gen.N != 0 {
		gens = append(gens, e.gen.N)
	}
	for n, m := range e.ops.members {
		if m.cancel != nil {
			m.cancel()
		}
		if n != 0 && n != e.gen.N {
			gens = append(gens, n)
		}
	}
	return gens, oneShots
}

// killResidentGens kills each generation outright through the backend's
// KillGen, which returns once that generation's cgroup is proven empty, all
// at once. A failure is logged: the stop path's own proof (releasable)
// keeps the lease and the entry until termination is proven.
func (a *Service) killResidentGens(rt registry.Route, gens []uint64) {
	k, ok := a.backend.(genKiller)
	if !ok {
		log.Printf("activator: %s: this backend has no generation kill; its stop's own proof decides", rt.Host)
		return
	}
	var wg sync.WaitGroup
	for _, n := range gens {
		wg.Add(1)
		go func(n uint64) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), instancectl.DeadlineControl+roleEmptyBound)
			defer cancel()
			if err := k.KillGen(ctx, rt, n); err != nil {
				log.Printf("activator: %s: kill generation %d after its lease was lost: %v; its stop keeps the lease until it is proven", rt.Host, n, err)
				return
			}
			log.Printf("activator: %s: generation %d killed and proven gone after its lease was lost", rt.Host, n)
		}(n)
	}
	wg.Wait()
}

// noteResidentWakeLocked is a wake's outcome for residency, in wake's final
// critical section. A proactive wake (e.resident) gives back its
// reservation. For any wake of a resident row, proactive or by request, a
// failure counts only when residentFailure says so: failures++ and the
// backoff. Anything else (a refusal, an ownership end) sets the retry time
// to now and counts nothing [Astra R1 11]. The caller holds a.mu.
func (a *Service) noteResidentWakeLocked(e *actEntry, err error) {
	if e.resident {
		a.residentStarting--
		if st := a.residents[e.host]; st != nil {
			st.starting = false
		}
	}
	if e.route.Resident() && (err != nil || a.residents[e.host] != nil) {
		st := a.residentLocked(e.host)
		switch {
		case !errors.Is(err, errStatelessSecretsWaiting):
			st.secretsSince = time.Time{}
		case st.secretsSince.IsZero():
			st.secretsSince = a.now()
		}
		var config *releaseConfigWait
		switch {
		case !errors.As(err, &config):
			st.configSince = time.Time{}
		case st.configSince.IsZero():
			st.configSince = a.now()
		}
		switch {
		case err == nil:
			a.noteInstallWaitLocked(st, e.route, installStarted)
		case errors.Is(err, errBuildNotInstalled):
			a.noteInstallWaitLocked(st, e.route, installRefused)
		}
	}
	if err == nil || !e.route.Resident() {
		return
	}
	st := a.residentLocked(e.host)
	now := a.now()
	if !residentFailure(err) {
		st.retryAt = now
		if d := residentOwnerWait(err); d > 0 {
			st.waitUntil = now.Add(d)
		}
		return
	}
	st.failures++
	st.retryAt = now.Add(residentBackoff(st.failures, a.residentJitterLocked()))
}

// installWait is a resident's install wait (#1061): since when its wakes
// have been refused because no build is installed for it on this box yet,
// for key. Zero: no wait.
type installWait struct {
	since time.Time
	key   installKey
}

// installKey is what an install wait is for: the row lifetime and the
// target build of the replica deploy observed for it (SetReplicaDeploy),
// "" while none is observed. Not the permit, and not the deploy's ID
// (final fix, option A): a wait seen before this box's permit arrived
// must still count once it has, and a later permit or deploy of the same
// target inherits the wait, which can only make its step answer kept
// (halt), never switched.
type installKey struct {
	incarnation, target string
}

// installKeyLocked is rt's install key now. The caller holds a.mu.
func (a *Service) installKeyLocked(rt registry.Route) installKey {
	k := installKey{incarnation: rt.ReplicaIncarnation}
	if p, ok := a.replicaPolicies[rt.Host]; ok && p.deploy.Incarnation == rt.ReplicaIncarnation {
		k.target = p.deploy.Target.Version
	}
	return k
}

// covers reports whether a wait of key w counts for key k: the same row
// lifetime, and the same target, or a wait begun before any target was
// observed (w.target "") read while still none is (bindInstallTargetLocked
// binds it to the first target observed, so it never spans two targets).
func (w installKey) covers(k installKey) bool {
	return w.incarnation == k.incarnation && (w.target == "" || w.target == k.target)
}

// The events of an install wait (noteInstallWaitLocked).
type installEvent int

const (
	installRefused installEvent = iota // a wake refused: no build installed (errBuildNotInstalled)
	installStarted                     // a wake served: a generation started
	installCrashed                     // a started generation crashed or lost its lease
)

// noteInstallWaitLocked is the one place the install wait (#1061) is set
// and cleared (fix round 2, the controller's invariant):
//   - set by a refusal for no installed build, when there is no wait for
//     rt's key now (none, or one of another row lifetime or target starts
//     its own); a wait begun before any target was observed takes the
//     target observed since and keeps its start;
//   - cleared only by a generation that started (a wake that served) or
//     a started generation's crash (the build's failure).
//
// Nothing else touches it: not a registry outage, not the moving
// refusal, not any other refusal or failure of a wake that started
// nothing. Backoff is separate (residentFailure). The caller holds a.mu.
func (a *Service) noteInstallWaitLocked(st *residentState, rt registry.Route, ev installEvent) {
	switch ev {
	case installRefused:
		if k := a.installKeyLocked(rt); st.install.since.IsZero() || !st.install.key.covers(k) {
			st.install = installWait{since: a.now(), key: k}
		}
	case installStarted, installCrashed:
		st.install = installWait{}
	}
}

// bindInstallTargetLocked is a replica deploy of target observed for
// host's row lifetime incarnation (SetReplicaDeploy): a wait begun before
// any deploy was observed (target "") is for this target, the first one
// observed, keeping its start (Astra final check, P2). A later deploy of
// another target then finds a wait of another key, which is no wait, and
// its own first refusal starts its own. The caller holds a.mu.
func (a *Service) bindInstallTargetLocked(host, incarnation, target string) {
	st := a.residents[host]
	if st == nil || st.install.since.IsZero() || target == "" ||
		st.install.key.target != "" || st.install.key.incarnation != incarnation {
		return
	}
	st.install.key.target = target
}

// installWaitLocked is since when rt's wakes have waited for its build's
// install, for rt's key now; zero when there is no such wait. The caller
// holds a.mu.
func (a *Service) installWaitLocked(rt registry.Route) time.Time {
	st := a.residents[rt.Host]
	if st == nil || st.install.since.IsZero() || !st.install.key.covers(a.installKeyLocked(rt)) {
		return time.Time{}
	}
	return st.install.since
}

// noteResidentStopLocked is a stop's outcome for residency, in finishStop as
// the entry is forgotten. A crash (StopExited) or a lost lease
// (StopLeaseLost) is a failure: a run of residentHealthyRun or more resets
// the count first; then failures++, restarts++, the backoff, and the
// member's event (RFS-3-C11) with the delay. Any other reason (a release
// cycle, a bounce, retirement, a fence, shutdown) sets the retry time to
// now and counts nothing: a resident is back on the next tick after an
// adoption or a carlos restart. The caller holds a.mu.
func (a *Service) noteResidentStopLocked(e *actEntry) {
	if !e.route.Resident() {
		return
	}
	st := a.residentLocked(e.host)
	now := a.now()
	if e.stopWhy != StopExited && e.stopWhy != StopLeaseLost {
		st.retryAt = now
		return
	}
	a.noteInstallWaitLocked(st, e.route, installCrashed)
	if now.Sub(e.spawnedAt) >= residentHealthyRun {
		st.failures = 0
	}
	st.failures++
	st.restarts++
	delay := residentBackoff(st.failures, a.residentJitterLocked())
	st.retryAt = now.Add(delay)
	wait := time.Duration(retryAfterSeconds(delay)) * time.Second
	emitEvent(a.Logs, e.route, "error", fmt.Sprintf(rolloutwords.EventResidentExited, wait.String()))
}
