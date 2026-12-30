package activator

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Region HA P1a, the wake (spec §5, §7.3): a host born HA (its record's ha,
// or its lock HA-format) is acquired through lease.AcquireHA, only in the
// nested layout, and woken by keeping its local copy on positive proof
// (hafresh.DecideKeep) or else restoring the database and the files into
// a clean tree. Every box applies these rules to an HA host, whatever its
// own CARLOS_REGION_HA. Every other host takes today's path unchanged.

// errLeaseRefused: the wake was refused before or by the lease, with
// nothing written (a born-HA host outside the nested layout, an HA-format
// lock on a route with no instance record, or one of the HA acquire's
// refusals). The condition outlives a request, so the edge answers 503 with
// Retry-After: 10.
type errLeaseRefused struct{ reason string }

func (e *errLeaseRefused) Error() string { return "instance lease refused: " + e.reason }

// leaseRefusedRetryAfter is the Retry-After, in seconds, of a refused wake.
const leaseRefusedRetryAfter = 10

// haLease is the HA side of the Lease execLease hands back (*lease.Held's).
type haLease interface {
	HA() bool
	View() hafresh.View
	SetMonitorInterval(d time.Duration)
}

// haRep is the HA side of the Rep an HA lease replicates through.
type haRep interface {
	HA() bool
	Finish(ctx context.Context) (uint64, error)
	ReleaseMarker(ctx context.Context, m hafresh.Marker) error
}

// haSnapshotRep is an HA replica whose final sync can end with a
// snapshot at the final position: the drain's release (releaseHAClean).
type haSnapshotRep interface {
	FinishSnapshot(ctx context.Context) (txid uint64, snapErr, err error)
}

var (
	_ haLease       = (*execLease)(nil)
	_ haRep         = (*lease.Replicator)(nil)
	_ haSnapshotRep = (*lease.Replicator)(nil)
)

func (l *execLease) HA() bool                           { return l.held.HA() }
func (l *execLease) View() hafresh.View                 { return l.held.View() }
func (l *execLease) SetMonitorInterval(d time.Duration) { l.held.SetMonitorInterval(d) }

// The lease calls behind seams, so the classification is testable against
// the lock fixture with a short-circuit where a test needs one.
// acquireHALease is lease.AcquireHA with the acquire's switches
// (lease.AcquireOptions): AcquireHAForDuty with no refusal callback.
var (
	acquireLegacyLease = lease.Acquire
	acquireHALease     = func(ctx context.Context, bucket, prefix, region string, base hafresh.Marker, p hafresh.Proofs, opts lease.AcquireOptions) (*lease.Held, error) {
		return lease.AcquireHAForDuty(ctx, bucket, prefix, region, base, p, nil, opts)
	}
)

// generationsSwitchEnv is the box's storage-generations switch (region HA
// storage generations §9): "on" takes every HA wake in generations mode
// (the acquire table unchanged); "fast" is on plus slice 4's table change;
// "single" is for a fixed box that serves its region's HA instances alone.
// Unset, "0" or any other value is off. Set per group, or by hand on a
// fixed box, never by default.
const generationsSwitchEnv = "CARLOS_HA_GENERATIONS"

// haGetenv is the environment the switch is read from, once per wake.
var haGetenv = os.Getenv

// generationsMode is what the switch means on this box.
type generationsMode struct {
	Eligible bool // takes generations locks (hafresh.Proofs.GenerationsEligible)
	Fast     bool // the acquire table's fast rows (GenerationsFast)
	Single   bool // a fixed box on single
}

// generationsModeOf is Option A (8a3d302 for Paul, 2026-11-19) with the
// single box beside it (#2161). A member of a region's group (host.env's
// CARLOS_BOX_REFERENCE=group, which only a group member's boot writes)
// takes storage-generations locks when its switch is on or fast. A fixed
// box does when it is single, which brings the fast rows with it: nobody
// else is there to take over after a crash. single needs the hibernation
// prefix the box's permission covers (generationsPrefix). Any other box refuses every
// one (hafresh.ReasonGenerationsIneligible), so the wake fails there. The
// group's generations_floor lives only in the roll engine's group config,
// so it is not part of the test here; the runbook requires it before the
// switch. Read once per wake from getenv, never polled.
func generationsModeOf(getenv func(string) string) generationsMode {
	member := strings.TrimSpace(getenv(hostenv.BoxReference)) == hostenv.GroupReference
	switch v := getenv(generationsSwitchEnv); {
	case member && v == "on":
		return generationsMode{Eligible: true}
	case member && v == "fast":
		return generationsMode{Eligible: true, Fast: true}
	case !member && v == "single" && strings.Trim(strings.TrimSpace(getenv("CARLOS_HIBERNATE_PREFIX")), "/") == generationsPrefix:
		return generationsMode{Eligible: true, Fast: true, Single: true}
	}
	return generationsMode{}
}

// generationsPrefix is the one CARLOS_HIBERNATE_PREFIX a fixed box's
// permission to copy backup files covers (infra's region-host,
// single_box_generations). Under another, an instance would start in
// generations and fail its every later wake.
const generationsPrefix = "instances"

// TakesGenerationsLocks is whether the box getenv describes takes
// storage-generations locks: what its edges file says of it.
func TakesGenerationsLocks(getenv func(string) string) bool {
	return generationsModeOf(getenv).Eligible
}

// acquireOptions is what a wake's take is asked for: a member turns every
// instance it wakes to generations; a single box only starts new ones
// there, and leaves an ordinary lock ordinary.
func (m generationsMode) acquireOptions() lease.AcquireOptions {
	return lease.AcquireOptions{GenerationsOn: m.Eligible && !m.Single, GenerationsFirstWake: m.Single}
}

// haLegacyRoute reports a route that is legacy before any record lookup
// (r3.4): an unstamped sidecar, a route the provision pass did not mint,
// or a kind other than an instance or native sidecar. It keeps today's acquire, and an HA-format
// lock under it refuses the wake.
func haLegacyRoute(rt registry.Route) bool {
	return !rt.Provisioned || (rt.IsSidecar() && !rt.HA) || (rt.Kind != "instance" && !rt.IsSidecar())
}

// mayTakeHALease reports a route whose wake can end up with an HA lease.
// The row's own mark (Route.HA) does not decide that: the lifetime index,
// the record or an HA-format lock may each say so once the wake has begun
// (acquireClassified).
func mayTakeHALease(rt registry.Route) bool {
	return !rt.IsDemo() && !haLegacyRoute(rt)
}

// isHA is the HA classification, its one place: record facts only, never
// the lock. A legacy route (haLegacyRoute) is not HA and reads nothing.
// Otherwise the lifetime index answers first; a miss, or an entry with no
// lifetime (a host only marked HA), reads the record (Config.Record). A
// failed read is an error, and the caller fails the wake: it never falls
// back to legacy. The row's sticky mark (registry.Route.HA) and the index's
// sticky marks only ever add HA. A nil Config.Record is a box with no
// record source: the row and the index decide, and an HA host there has no
// lifetime, so it never keeps a local copy.
func (b *ExecBackend) isHA(ctx context.Context, rt registry.Route) (provision.LifetimeEntry, bool, error) {
	if rt.IsDemo() {
		return provision.LifetimeEntry{}, false, demoDataShape(rt)
	}
	if haLegacyRoute(rt) {
		return provision.LifetimeEntry{}, false, nil
	}
	var e provision.LifetimeEntry
	var ok bool
	if b.Lifetimes != nil {
		e, ok = b.Lifetimes.Lookup(rt.Host)
	}
	if (!ok || e.ID == "") && b.Cfg.Record != nil {
		got, err := b.Cfg.Record(ctx, rt)
		if err != nil {
			return provision.LifetimeEntry{}, false, fmt.Errorf("%s: read the instance record: %w", rt.Host, err)
		}
		got.HA = got.HA || e.HA
		e = got.LifetimeEntry
	}
	e.HA = e.HA || rt.HA
	return e, e.HA, nil
}

// IsHA is isHA for the rest of the box (internal/host): whether rt is an
// HA host, by the one classification.
func (b *ExecBackend) IsHA(ctx context.Context, rt registry.Route) (bool, error) {
	_, ha, err := b.isHA(ctx, rt)
	return ha, err
}

func (b *ExecBackend) TerminationLifetime(ctx context.Context, host string) (string, error) {
	if b.Registry == nil {
		return "", errors.New("ha_registry_missing")
	}
	rt, err := b.Registry.Get(host)
	if err != nil {
		return "", err
	}
	if rt == nil {
		return "", errors.New("ha_route_missing")
	}
	e, ha, err := b.isHA(ctx, *rt)
	if err != nil {
		return "", err
	}
	if !ha || e.ID == "" {
		return "", errors.New("ha_lifetime_missing")
	}
	return e.ID, nil
}

// haContained is the containment admission (r3.2): nil only for a row in
// the nested layout, not unit-backed, on a box whose nested gate passes
// (the control channel configured and NestedOK). An HA host never runs
// anywhere else, and there is no uncontained fallback.
//
// The box half is nestedReady, nestedGate's own: nestedGate also refuses
// every rootfs row, because it guards the binary launch, and a rootfs row
// is nested under root's control service too (its start asks nestedReady).
func (b *ExecBackend) haContained(rt registry.Route) error {
	if rt.IsSidecar() && (!rt.Provisioned || !rt.Hibernate || rt.Socket != "" || rt.Addr != "" || rt.Replica || rt.Tunnel != "" || rt.Runtime != "" || rt.Seed != "" || rt.SeedSource != "") {
		return errors.New("unsupported HA sidecar shape")
	}
	if rt.Backing == registry.BackingUnit {
		return errors.New("the row is unit-backed")
	}
	if p := b.pathsFor(rt); p.layout != LayoutNested {
		reason := string(p.layout)
		if p.reason != "" {
			reason += ": " + p.reason
		}
		return fmt.Errorf("the row's layout is %s", reason)
	}
	return b.nestedReady(rt)
}

func refusedUncontained(err error) error {
	return &errLeaseRefused{reason: "high availability needs the nested layout: " + err.Error()}
}

// haWake is what Acquire classified for a host, for the Restore after it
// (and the spawns under that lease): whether it took the HA path, the view
// it classified before its take, the host's lifetime entry, and the HA
// lease it holds (nil off the HA path), whose lock is in storage
// generations mode when its GenName is set: the Restore runs the take on
// it (restoreHAGenerations).
type haWake struct {
	ha    bool
	view  hafresh.View
	entry provision.LifetimeEntry
	held  *lease.Held
}

// haWakes holds each host's last Acquire classification, and the
// replication class an HA restore imported from the host's published wake
// state, if it imported one, for the wake that restore belongs to.
type haWakes struct {
	mu      sync.Mutex
	m       map[string]haWake
	classes map[string]string
	// fileSets is the files publisher an HA restore opened for its wake's
	// entry (stageWakeFiles), until the entry takes it (openHostFiles).
	fileSets map[string]*hostFiles
}

func (w *haWakes) setFiles(host string, f *hostFiles) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fileSets == nil {
		w.fileSets = map[string]*hostFiles{}
	}
	w.fileSets[host] = f
}

func (w *haWakes) files(host string) (*hostFiles, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f, ok := w.fileSets[host]
	return f, ok
}

func (w *haWakes) takeFiles(host string) (*hostFiles, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f, ok := w.fileSets[host]
	delete(w.fileSets, host)
	return f, ok
}

func (w *haWakes) set(host string, s haWake) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.m == nil {
		w.m = map[string]haWake{}
	}
	w.m[host] = s
}

func (w *haWakes) get(host string) (haWake, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, ok := w.m[host]
	return s, ok
}

func (w *haWakes) forget(host string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.m, host)
	delete(w.classes, host)
	delete(w.fileSets, host)
}

func (w *haWakes) setClass(host, class string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.classes == nil {
		w.classes = map[string]string{}
	}
	w.classes[host] = class
}

func (w *haWakes) class(host string) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c, ok := w.classes[host]
	return c, ok
}

// restoredReplicator is the optional Backend capability doWake asks after
// a successful Restore: the replication class the restore imported for
// rt's host (an HA restore's published wake state, ImportWake), so this
// wake replicates at the class it restored, not the row's older one.
type restoredReplicator interface {
	restoredReplication(rt registry.Route) (class string, ok bool)
}

func (b *ExecBackend) restoredReplication(rt registry.Route) (string, bool) {
	return b.haWakes.class(rt.Host)
}

// self is this box's lease identity: Config.Self, else the backend's
// LeaseIdentity, else lease's own.
func (b *ExecBackend) self() hafresh.Self {
	if b.Cfg.Self != nil {
		return b.Cfg.Self()
	}
	if b.LeaseIdentity != nil {
		return *b.LeaseIdentity
	}
	return lease.CurrentSelf()
}

// acquireLegacy is the legacy acquire of the lock under prefix. With
// neither LeaseIdentity nor LeaseTTL set (production) it is
// acquireLegacyLease exactly, lease.Acquire: the process's own identity and
// lease.LeaseTTL. Either set, the lock names LeaseIdentity (nil: the
// process's own) and lasts LeaseTTL (0: lease.LeaseTTL).
func (b *ExecBackend) acquireLegacy(ctx context.Context, prefix string) (*lease.Held, error) {
	if b.LeaseIdentity == nil && b.LeaseTTL == 0 {
		return acquireLegacyLease(ctx, b.Cfg.Bucket, prefix, b.Cfg.Region)
	}
	ttl := b.LeaseTTL
	if ttl == 0 {
		ttl = lease.LeaseTTL
	}
	return lease.AcquireAs(ctx, b.Cfg.Bucket, prefix, b.Cfg.Region, ttl, b.LeaseIdentity)
}

// errLeaseHeld: the per-host lease is held elsewhere. On one box this means a
// previous incarnation hasn't released (crashed agent; lease expires within
// ~lease.LeaseTTL) — the edge answers 503 with Retry-After. leaseError,
// below, makes one from the lease package's.
type errLeaseHeld struct {
	holder     string
	retryAfter time.Duration
	// gen is the held lock's generation, when the HA acquire read it.
	gen int64
	// learned is the holder ref learnLeaseHolder installed in the holder
	// cache for this refusal, before the wake's waiters are released: a
	// live box this box can forward to (#1815, beginAfterLearned). "" when
	// it installed nothing.
	learned string
}

func (e *errLeaseHeld) Error() string {
	return fmt.Sprintf("instance lease held by %q (retry in %s)", e.holder, e.retryAfter)
}

// leaseError maps a lease package error onto the activator's: a held lease
// is errLeaseHeld (503 with the holder's Retry-After), an HA acquire's
// refusal errLeaseRefused, and anything else as it is (an obligation that
// could not be settled, a missing obligation store, a store error).
func leaseError(err error) error {
	var he *lease.HeldError
	if errors.As(err, &he) {
		retry := time.Until(he.ExpiresAt)
		if retry < time.Second {
			retry = time.Second
		}
		return &errLeaseHeld{holder: he.Owner, retryAfter: retry, gen: he.Generation}
	}
	var re *lease.RefusedError
	if errors.As(err, &re) {
		return &errLeaseRefused{reason: re.Reason}
	}
	return err
}

// acquireClassified is Acquire after the config gate: the classification
// order (r3.1, r3.2, r3.4), in one place.
//
//  1. A legacy route takes the legacy acquire before any record lookup; an
//     HA-format lock there refuses the wake.
//  2. Otherwise the record facts (isHA); a failed read fails the wake.
//  3. Not HA: the legacy acquire. An HA-format lock (a stale index entry, or
//     a host re-created born HA) marks the host HA for good and goes on to 4
//     in the same call.
//  4. HA: the containment admission, before any lock request, then the HA
//     acquire.
func (b *ExecBackend) acquireClassified(ctx context.Context, rt registry.Route) (Lease, error) {
	host := rt.Host
	prefix := b.Cfg.hibernatePrefix(host)
	b.haWakes.forget(host)
	if rt.IsDemo() {
		if err := demoDataShape(rt); err != nil {
			return nil, err
		}
		if b.pathsFor(rt).layout != LayoutNested {
			return nil, errDemoData
		}
		// Never upgrade a demo to HA, even if a stale lock is HA-format.
		held, err := b.acquireLegacy(ctx, prefix)
		if err != nil {
			return nil, leaseError(err)
		}
		b.haWakes.set(host, haWake{})
		return &execLease{held: held, defaultDB: b.pathsFor(rt).dbPath}, nil
	}
	if haLegacyRoute(rt) {
		held, err := b.acquireLegacy(ctx, prefix)
		if err != nil {
			var hl *lease.HALockError
			if errors.As(err, &hl) {
				reason := "ha lock on a route with no instance record"
				if rt.IsSidecar() {
					reason = "ha lock on an unstamped sidecar"
				}
				return nil, &errLeaseRefused{reason: reason}
			}
			return nil, leaseError(err)
		}
		b.haWakes.set(host, haWake{})
		return &execLease{held: held, defaultDB: b.pathsFor(rt).dbPath}, nil
	}
	entry, ha, err := b.isHA(ctx, rt)
	if err != nil {
		return nil, fmt.Errorf("refusing to wake: %w", err)
	}
	if !ha {
		held, err := b.acquireLegacy(ctx, prefix)
		if err == nil {
			b.haWakes.set(host, haWake{entry: entry})
			return &execLease{held: held, defaultDB: b.pathsFor(rt).dbPath}, nil
		}
		var hl *lease.HALockError
		if !errors.As(err, &hl) {
			return nil, leaseError(err)
		}
		if b.Lifetimes != nil {
			b.Lifetimes.MarkHA(host)
		}
		entry.HA = true
		log.Printf("activator: %s: the lock is HA-format; the host is HA from now on", host)
	}
	if err := b.haContained(rt); err != nil {
		return nil, refusedUncontained(err)
	}
	if rt.IsSidecar() {
		if entry.ID == "" {
			return nil, &errLeaseRefused{reason: "ha_lifetime_missing"}
		}
		if b.FilesStore == nil {
			return nil, &errLeaseRefused{reason: "no files store configured"}
		}
		if _, err := b.sealerFor(rt); err != nil {
			return nil, err
		}
	}
	if b.Registry != nil {
		if err := b.Registry.AdvanceHADuty(ctx, host); err != nil {
			return nil, err
		}
	}

	// The Live proofs are what the `fast` rows ask about an unexpired
	// generations lock: the same proofs without the refusal alarms, which
	// stay for expired locks only (a live holder is held, as without fast).
	proofs := hafresh.Proofs{
		LocalEligible:       func() bool { return b.poolEligible(rt) },
		SameBoxEmpty:        b.sameBoxEmpty(ctx, rt),
		OwnerTerminated:     b.ownerTerminated(ctx, rt),
		LiveSameBoxEmpty:    b.sameBoxEmptyLive(rt),
		LiveOwnerTerminated: b.ownerTerminatedLive(ctx, rt),
		ObserveRefusal:      b.observeHARefusal(ctx, rt),
	}
	if b.TerminationProofs != nil {
		adapter := *b.TerminationProofs
		adapter.Observe = func(iid string, gone bool, err error) { b.reportTakeover(ctx, rt, iid, gone, err) }
		adapter.ObserveLive = func(iid string, gone bool, err error) { b.reportLiveTakeover(rt, iid, gone, err) }
		if b.OwnerTerminated != nil {
			plain := func(iid string) (bool, error) { return b.OwnerTerminated(ctx, iid) }
			proofs.OwnerTerminated, proofs.LiveOwnerTerminated = plain, plain
		}
		ctx = lease.WithTerminationProof(ctx, &adapter)
	}
	// The switch and the box's group membership, read once for this wake
	// (generationsModeOf, Option A). Eligible, the take writes a
	// generations lock over any lock (on a single box, over an absent one
	// or another generations lock), and the Restore takes a generation on
	// it. Not eligible (a fixed box on anything but single, or the switch
	// off), the acquire table refuses every generations lock and the take
	// writes none. Fast (slice 4) lets the table take a generations lock without the marker
	// wait or the owner's expiry, on the same proofs
	// (hafresh.DecideAcquire); any other lock is decided as without it.
	mode := generationsModeOf(haGetenv)
	proofs.GenerationsEligible = mode.Eligible
	proofs.GenerationsFast = mode.Fast
	opts := mode.acquireOptions()
	var held *lease.Held
	if duty, ok := ctx.Value(dutyContextKey{}).(dutyRestriction); ok {
		held, err = lease.AcquireHAForDuty(ctx, b.Cfg.Bucket, prefix, b.Cfg.Region, hafresh.Marker{Lifetime: entry.ID}, proofs, duty.allow, opts)
	} else {
		held, err = acquireHALease(ctx, b.Cfg.Bucket, prefix, b.Cfg.Region, hafresh.Marker{Lifetime: entry.ID}, proofs, opts)
	}
	if err != nil {
		return nil, leaseError(err)
	}
	b.haWakes.set(host, haWake{ha: true, view: held.View(), entry: entry, held: held})
	if note, ok := ctx.Value(dutyAcquiredKey{}).(func(context.Context, registry.Route, hafresh.Marker)); ok {
		note(ctx, rt, hafresh.Marker{Lifetime: entry.ID})
	}
	return &execLease{held: held, defaultDB: b.pathsFor(rt).dbPath,
		replicating: func(rep *lease.Replicator) { b.startRetirement(host, held, rep) }}, nil
}

// haAcquired reports whether host's last Acquire took the HA path, and
// what it classified.
func (b *ExecBackend) haAcquired(host string) (haWake, bool) {
	s, ok := b.haWakes.get(host)
	return s, ok && s.ha
}

// haSpawnGate is the containment admission again before every spawn of a
// host this backend acquired HA (the wake's start, a generation start, a
// co-spawned sidecar, a seed): a layout change mid-life refuses the next
// spawn instead of running it uncontained.
func (b *ExecBackend) haSpawnGate(rt registry.Route) error {
	if (rt.HA || rt.Provisioned) && !b.poolEligible(rt) {
		return &errLeaseRefused{reason: hafresh.ReasonPoolIneligible}
	}
	if err := b.tenantStartRefusal(rt); err != nil {
		return err
	}
	if _, ok := b.haAcquired(rt.Host); !ok {
		return nil
	}
	if err := b.haContained(rt); err != nil {
		return refusedUncontained(err)
	}
	return nil
}

// refuseHAUnit is SplitBackend's question for a unit-backed row, which
// never reaches ExecBackend.Acquire: an HA host there is refused (it is
// not contained), and a failed record read fails the wake.
func (b *ExecBackend) refuseHAUnit(ctx context.Context, rt registry.Route) error {
	_, ha, err := b.isHA(ctx, rt)
	if err != nil {
		return fmt.Errorf("refusing to wake: %w", err)
	}
	if ha {
		return refusedUncontained(errors.New("the row is unit-backed"))
	}
	return nil
}

// haRestore is Restore's question for an HA host: the classification its
// Acquire recorded, or, with none recorded, the record facts (a Restore
// that did not follow this backend's Acquire). An HA host with no HA
// acquire behind it fails: its restore needs the view that acquire
// classified.
func (b *ExecBackend) haRestore(ctx context.Context, rt registry.Route) (haWake, bool, error) {
	if s, ok := b.haWakes.get(rt.Host); ok {
		return s, s.ha, nil
	}
	if haLegacyRoute(rt) {
		return haWake{}, false, nil
	}
	_, ha, err := b.isHA(ctx, rt)
	if err != nil {
		return haWake{}, false, err
	}
	if ha {
		return haWake{}, false, fmt.Errorf("%s: a high availability host restored without its HA lease", rt.Host)
	}
	return haWake{}, false, nil
}

// restoreHAWake is an HA host's restore for the wake w recorded: the
// generation take when its lock is in storage generations mode
// (restoreHAGenerations), and otherwise restoreHA.
func (b *ExecBackend) restoreHAWake(ctx context.Context, rt registry.Route, w haWake) (bool, error) {
	if w.held != nil && w.held.GenName() != "" {
		return b.restoreHAGenerations(ctx, rt, w)
	}
	return b.restoreHA(ctx, rt, w.view, w.view.Absent)
}

// haRestorePrelude is what every HA restore does first: the containment
// admission, an earlier seed whose processes were not proven gone
// answered (as restorePlain does), and a database a foreign seed left
// purged: neither is a copy this box released.
func (b *ExecBackend) haRestorePrelude(ctx context.Context, rt registry.Route) error {
	if err := b.haContained(rt); err != nil {
		return refusedUncontained(err)
	}
	p := b.pathsFor(rt)
	if err := b.settleSeedObligation(ctx, rt, p.dbPath); err != nil {
		return err
	}
	return reconcileSeedMarker(rt, p.dbPath, p.layout)
}

// restoreHA is an HA host's restore when its lock is not in storage
// generations mode, in place of restorePlain (and never the staging
// fallback). first, an absent lock, is a first wake: the prefix was
// proven empty by the acquire, so the local copy is set aside and the
// wake is fresh, with an empty tree. Otherwise head.json is read once: a
// host that has one is only ever taken in generations mode, so its wake
// is refused (lock_not_generations, paged); with none, the local copy is
// kept only on proof (hafresh.DecideKeep over v, the view the acquire
// classified). Anything else restores the database and the files into a clean
// tree, and sets the local copy aside once the backup isn't refused. A local state that cannot be read
// restores. Every error fails the wake, and fresh is false on every error
// path.
func (b *ExecBackend) restoreHA(ctx context.Context, rt registry.Route, v hafresh.View, first bool) (fresh bool, err error) {
	host := rt.Host
	if err := b.haRestorePrelude(ctx, rt); err != nil {
		return false, err
	}
	p := b.pathsFor(rt)
	if !first {
		if err := b.refuseHeadWithoutGenerations(ctx, rt); err != nil {
			return false, err
		}
	}
	if first {
		if err := b.setAside(p, host); err != nil {
			return false, fmt.Errorf("%s: set aside the local copy: %w", host, err)
		}
		log.Printf("activator: %s: restored (%s): first wake, the prefix proven empty, booting fresh", host, hafresh.KeepNoMarker)
		// The acquire proved the prefix empty, so there is no manifest.
		b.stageWakeFiles(rt, hostfiles.Baseline{})
		return true, nil
	}
	lifetime, err := b.haLifetime(ctx, rt)
	if err != nil {
		return false, err
	}
	now, rerr := readLocalNow(p, host)
	keep, reason := false, "local-unreadable"
	if rerr == nil {
		keep, reason = hafresh.DecideKeep(v, b.self(), lifetime, now)
	} else {
		log.Printf("activator: %s: %v", host, rerr)
	}
	var base hostfiles.Baseline
	if keep && b.FilesStore != nil {
		var ok bool
		base, ok, err = b.keptBaseline(ctx, rt, v.Lock.Release.FilesGen)
		if err != nil {
			return false, fmt.Errorf("%s: files: %w", host, err)
		}
		if !ok {
			keep, reason = false, hafresh.KeepFilesGen
		}
	}
	if keep {
		log.Printf("activator: %s: kept local", host)
		// The manifest the keep was decided on, never a later read: one that
		// replaced it since does not describe the local files.
		b.stageWakeFiles(rt, base)
		return false, nil
	}
	// From the root, without reading head.json again: this wake read it
	// above (refuseHeadWithoutGenerations) and found none, and none can
	// appear while it holds the lock. One head.json GET per wake.
	restored, err := restoreRootReplica(ctx, p.dbPath, b.Cfg.Bucket, b.Cfg.hibernatePrefix(host), b.Cfg.Region, func() error {
		if err := b.setAside(p, host); err != nil {
			return fmt.Errorf("%s: set aside the local copy: %w", host, err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if restored {
		if err := checkRestoredDB(p, host); err != nil {
			return false, err
		}
	}
	if err := b.restoreFilesClean(ctx, rt); err != nil {
		return false, fmt.Errorf("%s: restore files: %w", host, err)
	}
	log.Printf("activator: %s: restored (%s)", host, reason)
	return !restored, nil
}

// checkRestoredDB is restorePlain's rule for a restored database: a
// corrupt restore never serves and never boots fresh. It is quarantined
// (one, the newest), or removed if it cannot be, and the next wake
// restores again.
func checkRestoredDB(p instancePaths, host string) error {
	err := lease.CheckDB(p.dbPath)
	if err == nil {
		return nil
	}
	dbDir, dbName := filepath.Dir(p.dbPath), filepath.Base(p.dbPath)
	if qerr := errors.Join(removeIfThere(dbDir, dbName+quarantineSuffix), renameIfThere(dbDir, dbName, dbName+quarantineSuffix)); qerr != nil {
		_ = removeIfThere(dbDir, dbName)
	}
	_ = removeIfThere(dbDir, dbName+"-wal")
	_ = removeIfThere(dbDir, dbName+"-shm")
	return fmt.Errorf("restored replica for %s is corrupt: %w", host, err)
}

// newTakeStore is the hibernate bucket by exact object version, for a
// generation take's listing and copies (lease.NewVersionedS3): a seam so
// a test can count or fail them.
var newTakeStore = func(ctx context.Context, bucket, region string) (lease.VersionedStore, error) {
	return lease.NewVersionedS3(ctx, map[string]string{bucket: region})
}

// errFilesFenced is a files fence whose conditional write lost (spec §7):
// the manifest changed since this wake read it (a predecessor's late
// commit). The wake fails as on a moved head.json, and retries once.
var errFilesFenced = errors.New("the files manifest changed under the generation take's fence")

// takeRaced reports a wake that failed because its generation take lost a
// conditional write, head.json's switch (lease.ErrHeadMoved) or the files
// fence (errFilesFenced): doWake retries it once (retryTake).
func takeRaced(err error) bool {
	return errors.Is(err, lease.ErrHeadMoved) || errors.Is(err, errFilesFenced)
}

// lockNotGenerations is the refusal of a wake whose lock is not in
// storage generations mode over a host that has head.json.
const lockNotGenerations = "lock_not_generations"

// refuseHeadWithoutGenerations is a non-generations wake's one added
// request (spec §9): head.json, read once through the files store (the
// hibernate bucket). None: nil, and today's wake goes on unchanged. One:
// the host is only ever taken in generations mode, so the wake is refused
// and paged. A read that fails fails the wake.
func (b *ExecBackend) refuseHeadWithoutGenerations(ctx context.Context, rt registry.Route) error {
	if b.FilesStore == nil {
		return errors.New("no files store configured: head.json cannot be read")
	}
	_, _, found, err := lease.ReadHead(ctx, b.FilesStore, b.Cfg.hibernatePrefix(rt.Host))
	if err != nil {
		return fmt.Errorf("%s: %w", rt.Host, err)
	}
	if found {
		return b.refuseGeneration(rt.Host, lockNotGenerations, errors.New("head.json exists and the lock is not a storage generations lock"))
	}
	return nil
}

// refuseGeneration fails a wake whose generation take is refused (a
// *lease.StartRefusal's reason, or lockNotGenerations): it is logged as
// ha_generation_refused, paged (pageGenerationRefusal), and answered as a
// refused lease, since the condition outlives the request.
func (b *ExecBackend) refuseGeneration(host, reason string, cause error) error {
	log.Printf("ha_generation_refused host=%s reason=%s: %v", host, reason, cause)
	b.pageGenerationRefusal(host, reason)
	return &errLeaseRefused{reason: "ha_generation_refused reason=" + reason}
}

// restoreHAGenerations is the restore of an HA wake whose lock is in
// storage generations mode (spec §4, §7), all of it before the spawn:
//
//  1. The take (lease.Held.StartGeneration): a first wake creates head.json
//     for an empty g-N; any other copies the predecessor's start into g-N.
//     A *lease.StartRefusal refuses the wake and pages.
//  2. The keep rule: the local copy is kept only when hafresh.DecideKeep
//     keeps it and the take started exactly at the marker's TXID; the take
//     runs either way. Otherwise the copy is set aside and g-N restored
//     (lease.RestoreTake, checked as restorePlain checks), and the files
//     restored into a clean tree.
//  3. The files fence (hostfiles.FenceManifest) with this lock's
//     generation: the publisher continues from its write. A first wake
//     fences an empty manifest.
//  4. The switch of head.json to g-N.
//
// A lost condition at 3 or 4 fails the wake (takeRaced); the lease goes
// back settled, since nothing replicated, and doWake retries once.
func (b *ExecBackend) restoreHAGenerations(ctx context.Context, rt registry.Route, w haWake) (fresh bool, err error) {
	host := rt.Host
	if err := b.haRestorePrelude(ctx, rt); err != nil {
		return false, err
	}
	if b.FilesStore == nil {
		return false, errors.New("no files store configured")
	}
	p := b.pathsFor(rt)
	v := w.view
	first := v.Absent
	lifetime, err := b.haLifetime(ctx, rt)
	if err != nil {
		return false, err
	}
	opt := lease.TakeOptions{First: first, Self: b.self(), Lifetime: lifetime}
	// A clean marker's TXID, the bound a failed take before this one
	// carried forward (min_txid), or the bound a take that died before its
	// switch left in its held lock (carlos_min_txid); the lease raises it
	// to the same.
	opt.CleanTXID = v.TakeBound()
	var vs lease.VersionedStore
	if !first {
		if vs, err = newTakeStore(ctx, b.Cfg.Bucket, b.Cfg.Region); err != nil {
			return false, fmt.Errorf("%s: take a generation: %w", host, err)
		}
	}
	take, err := w.held.StartGeneration(ctx, b.FilesStore, vs, opt)
	if err != nil {
		var sr *lease.StartRefusal
		if errors.As(err, &sr) {
			return false, b.refuseGeneration(host, sr.Reason, err)
		}
		return false, fmt.Errorf("%s: take a generation: %w", host, err)
	}

	var base hostfiles.Baseline
	keep, restored, reason := false, false, hafresh.KeepNoMarker
	switch {
	case first:
		if err := b.setAside(p, host); err != nil {
			return false, fmt.Errorf("%s: set aside the local copy: %w", host, err)
		}
		// The acquire proved the prefix empty, so there is no manifest.
	default:
		now, rerr := readLocalNow(p, host)
		reason = "local-unreadable"
		if rerr == nil {
			keep, reason = hafresh.DecideKeep(v, b.self(), lifetime, now)
		} else {
			log.Printf("activator: %s: %v", host, rerr)
		}
		// The local copy is the marker holder's: it may stand for the
		// replica only when the take copied from the generation that
		// holder wrote, g-<its lock generation> (or the root layout, with
		// no head.json), and another generation can reach the same TXID
		// with different contents (Task 14 R1). An operator's point
		// (carlos ops ha-generations) names a copy after the lock's own
		// generation, so it leaves the marker unclean instead: nothing is
		// kept after one.
		if read := take.HeadGeneration(); keep && read != replicagen.Root && read != replicagen.Name(v.Lock.Generation) {
			keep, reason = false, fmt.Sprintf("head %s, marker holder's %s", read, replicagen.Name(v.Lock.Generation))
		}
		if keep && take.StartTXID != v.Lock.Release.TXID {
			keep, reason = false, fmt.Sprintf("take-txid %d, marker %d", take.StartTXID, v.Lock.Release.TXID)
		}
		if keep {
			var ok bool
			if base, ok, err = b.keptBaseline(ctx, rt, v.Lock.Release.FilesGen); err != nil {
				return false, fmt.Errorf("%s: files: %w", host, err)
			}
			if ok {
				break
			}
			keep, reason = false, hafresh.KeepFilesGen
		}
		if err := b.keepCrashCopy(p, host, v, take, lifetime); err != nil {
			return false, fmt.Errorf("%s: keep the copy a crash left: %w", host, err)
		}
		if err := b.setAside(p, host); err != nil {
			return false, fmt.Errorf("%s: set aside the local copy: %w", host, err)
		}
		if restored, err = lease.RestoreTake(ctx, p.dbPath, take); err != nil {
			return false, fmt.Errorf("%s: restore %s: %w", host, take.Generation, err)
		}
		if restored {
			if err := checkRestoredDB(p, host); err != nil {
				return false, err
			}
		}
		if err := b.restoreFilesCleanRead(ctx, rt, func(read hostfiles.Baseline) { base = read }); err != nil {
			return false, fmt.Errorf("%s: restore files: %w", host, err)
		}
	}
	fenced, err := hostfiles.FenceManifest(ctx, b.FilesStore, b.filesPrefix(host), base, w.held.LockGeneration())
	if errors.Is(err, release.ErrCASConflict) {
		return false, fmt.Errorf("%s: %w: %w", host, errFilesFenced, err)
	}
	if err != nil {
		return false, fmt.Errorf("%s: files fence: %w", host, err)
	}
	b.noteStart(p, host, lifetime, take)
	if err := take.Switch(ctx); err != nil {
		return false, fmt.Errorf("%s: switch head.json to %s: %w", host, take.Generation, err)
	}
	b.stageWakeFiles(rt, fenced)
	b.noteLeftOut(host, take)
	switch {
	case first:
		log.Printf("activator: %s: restored (%s): first wake, the prefix proven empty, booting fresh in %s", host, hafresh.KeepNoMarker, take.Generation)
		return true, nil
	case keep:
		log.Printf("activator: %s: kept local, replicating to %s from TXID %d", host, take.Generation, take.StartTXID)
		return false, nil
	}
	log.Printf("activator: %s: restored (%s) from %s into %s at TXID %d", host, reason, take.Predecessor, take.Generation, take.StartTXID)
	return !restored, nil
}

// retireTimeout bounds one retirement pass (spec §8): it runs in the
// background, so a slow bucket costs storage for a while, never a wake.
const retireTimeout = 2 * time.Minute

// startRetirement runs one retirement pass (lease.Held.Retire, spec §8)
// for the take on held, in the background, once its replicator is
// running: the generations its switch dropped from head.json's history,
// abandoned g-* prefixes over a day old, and the root layout's LTX files
// once @root has left history. A held that is not a storage generations
// lock does nothing. The pass checks the lease through rep (Replicate
// spent held) before each generation, has its own two-minute bound, and
// a failure is logged as ha_generation_retire_failed and never fails the
// wake: the next take retries what is left.
func (b *ExecBackend) startRetirement(host string, held *lease.Held, rep *lease.Replicator) {
	if held == nil || rep == nil || held.GenName() == "" {
		return
	}
	b.retiring.Add(1)
	go func() {
		defer b.retiring.Done()
		ctx, cancel := context.WithTimeout(context.Background(), retireTimeout)
		defer cancel()
		stats, err := b.retire(ctx, held, rep)
		if errors.Is(err, lease.ErrNoStoreTime) {
			// The switch's store gave no Date: retirement has no store
			// time to judge by, and never takes the box's instead.
			log.Printf("ha_generation_retire_failed host=%s reason=no_store_time: %v", host, err)
			return
		}
		if err != nil {
			log.Printf("ha_generation_retire_failed host=%s retired=%v objects=%d: %v", host, stats.Retired, stats.Objects, err)
			return
		}
		if len(stats.Retired) > 0 || len(stats.Young) > 0 {
			log.Printf("activator: %s: retired generations %v (%d objects); kept abandoned under a day old %v", host, stats.Retired, stats.Objects, stats.Young)
		}
	}()
}

// retire is startRetirement's pass over the hibernate bucket: head.json's
// store (FilesStore) and the bucket by version (newTakeStore).
func (b *ExecBackend) retire(ctx context.Context, held *lease.Held, rep *lease.Replicator) (lease.RetireStats, error) {
	if b.FilesStore == nil {
		return lease.RetireStats{}, errors.New("no files store configured")
	}
	vs, err := newTakeStore(ctx, b.Cfg.Bucket, b.Cfg.Region)
	if err != nil {
		return lease.RetireStats{}, err
	}
	return held.Retire(ctx, b.FilesStore, vs, rep.Err)
}

// keptBaseline is the manifest a kept wake continues from, which a
// generations wake fences: the one its release kept beside the local
// record when that is the revision the marker names (gen; no request),
// else the manifest as it is now (one GET), when that is. ok is false when
// neither is: the local files are then not what the bucket's manifest
// describes, and the wake restores (#2179).
func (b *ExecBackend) keptBaseline(ctx context.Context, rt registry.Route, gen string) (base hostfiles.Baseline, ok bool, err error) {
	prefix := b.filesPrefix(rt.Host)
	base, err = readFilesBaseline(b.pathsFor(rt))
	if err == nil {
		// Compared, never continued: the wake's own publisher opens on
		// the fence's result (stageWakeFiles), so no publisher is opened
		// here (the publication guard's raw-secret rule).
		var have string
		if have, err = hostfiles.BaselineGen(prefix, base); err == nil {
			if have == gen {
				return base, true, nil
			}
			err = fmt.Errorf("revision %s, the marker names %s", have, gen)
		}
	}
	log.Printf("activator: %s: files: the kept manifest is not the marker's (%v); reading it again", rt.Host, err)
	if base, err = hostfiles.ReadBaseline(ctx, b.FilesStore, prefix); err != nil {
		return hostfiles.Baseline{}, false, err
	}
	have, err := hostfiles.BaselineGen(prefix, base)
	if err != nil {
		return hostfiles.Baseline{}, false, err
	}
	if have != gen {
		log.Printf("activator: %s: files: the bucket's manifest is not the marker's either (revision %s, the marker names %s); restoring", rt.Host, have, gen)
		return hostfiles.Baseline{}, false, nil
	}
	return base, true, nil
}

// haLifetime is the host's lifetime ID for the keep decision: the one its
// Acquire classified with, else the record facts read now.
func (b *ExecBackend) haLifetime(ctx context.Context, rt registry.Route) (string, error) {
	if s, ok := b.haAcquired(rt.Host); ok && s.entry.ID != "" {
		return s.entry.ID, nil
	}
	e, _, err := b.isHA(ctx, rt)
	if err != nil {
		return "", err
	}
	return e.ID, nil
}

// staleSuffix names what setAside keeps of the copy it set aside: one, the
// newest; the one before is removed.
const staleSuffix = ".stale"

// setAside clears the host's local copy for a restore into a clean tree:
// the database becomes <db>.stale (its WAL <db>.stale-wal), the files
// directory <host>.stale; the shared-memory file, the local release record,
// a seed marker, litestream's local state and the host's own env file
// (<host>.env) are removed. The previous stale copy is removed first, so
// there is only ever one. Every operation goes through instancefs, beneath
// directories opened without following a link, since a nested host's
// directory is the tenant's to write. Anything absent is skipped; any other
// failure is returned and fails the wake, since a restore over a tree that
// was not cleared could serve old files.
func (b *ExecBackend) setAside(p instancePaths, host string) error {
	dbDir, dbName := filepath.Dir(p.dbPath), filepath.Base(p.dbPath)
	steps := []func() error{
		// litestream's local state first, before anything is moved: it
		// describes the copy being set aside, and a directory of it that
		// survived would let replication resume from the discarded
		// history's position. Both are removed checked, beneath their
		// directory: a failure fails the wake with nothing else touched.
		// (PurgeLocalDBArtifacts discards its errors, so it is not used.)
		func() error { return removeAllIfThere(dbDir, dbName+"-litestream") },
		func() error { return removeAllIfThere(dbDir, ".activator-"+dbName+"-litestream") },
		func() error { return removeIfThere(dbDir, dbName+staleSuffix) },
		func() error { return removeIfThere(dbDir, dbName+staleSuffix+"-wal") },
		func() error { return renameIfThere(dbDir, dbName, dbName+staleSuffix) },
		func() error { return renameIfThere(dbDir, dbName+"-wal", dbName+staleSuffix+"-wal") },
		func() error { return removeIfThere(dbDir, dbName+"-shm") },
		func() error { return removeIfThere(dbDir, filepath.Base(recordPath(p, host))) },
		func() error { return removeIfThere(dbDir, filepath.Base(filesBaselinePath(p))) },
		func() error { return removeIfThere(dbDir, dbName+SeedMarkerSuffix) },
		func() error { return removeAllIfThere(p.dataDir, host+staleSuffix) },
		func() error { return renameIfThere(p.dataDir, host, host+staleSuffix) },
		func() error { return removeIfThere(filepath.Dir(p.envFile), filepath.Base(p.envFile)) },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	for _, dir := range uniqueDirs(dbDir, p.dataDir, filepath.Dir(p.envFile)) {
		if err := syncDirIfThere(dir); err != nil {
			return err
		}
	}
	return nil
}

func gone(err error) bool { return errors.Is(err, fs.ErrNotExist) }

func removeIfThere(dir, name string) error {
	if err := instancefs.RemoveBeneath(dir, name); err != nil && !gone(err) {
		return err
	}
	return nil
}

// removeTreeBeneath is removeAllIfThere's removal, a seam for the test of
// state that cannot be removed.
var removeTreeBeneath = instancefs.RemoveAllBeneath

func removeAllIfThere(dir, name string) error {
	if err := removeTreeBeneath(dir, name); err != nil && !gone(err) {
		return err
	}
	return nil
}

func renameIfThere(dir, from, to string) error {
	if err := instancefs.RenameBetween(dir, from, dir, to); err != nil && !gone(err) {
		return err
	}
	return nil
}

func syncDirIfThere(dir string) error {
	f, err := instancefs.OpenDirBeneath(dir, ".")
	if err != nil {
		if gone(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	return f.Sync()
}

func uniqueDirs(dirs ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range dirs {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// filesPrefix is the host's files generation prefix in the hibernate
// bucket: <hibernate prefix>/files/0/.
func (b *ExecBackend) filesPrefix(host string) string {
	return b.Cfg.hibernatePrefix(host) + "/files/0/"
}

// restoreSuffix names the directory restoreFilesClean restores into
// before it renames it over the files directory.
const restoreSuffix = ".restore"

// sealedShadow is the restore's precedence rule for host: a live raw trio
// entry at the files directory's root is shadowed when the manifest holds
// the sealed item of its name (pubclass.SealedPath), exactly the items
// restoreFilesClean then opens and writes itself.
func sealedShadow(host string) hostfiles.Shadowed {
	return func(m hostfiles.Manifest, rel string) bool {
		r, ok := pubclass.SealedPath(pubclass.Nested, host, host+"/"+rel)
		if !ok {
			return false
		}
		_, sealed := m.Platform[r.Item()]
		return sealed
	}
}

// restoreFilesClean restores the host's published files into a clean
// tree: into <host>.restore/ (a leftover one removed first), which is
// renamed into place as the files directory, never over one (setAside
// moved the old one away; anything there now refuses). The manifest's
// sealed env item, opened, becomes <host>.env (a manifest an older box
// wrote holds the raw env item instead, restored as before), and its wake
// state goes into the registry (hostfiles.ImportWake). A host with no
// manifest gets an empty files directory and no env file. Every failure
// fails the wake.
//
// The trio (durability 3a): each sealed trio item the manifest holds is
// opened and written into the restore directory, mode 0600, before the
// rename. A raw entry of that name an older box published is shadowed
// (sealedShadow): never fetched or written, so a missing or damaged raw
// object cannot fail the wake, and a sealed item that does not open fails
// it rather than falling back to the raw one. A raw trio entry is
// restored only when no sealed item of its name is there and the entry is
// live: the first sealed commit tombstoned it (DropRawSecrets), so a key
// deleted since is never resurrected.
func (b *ExecBackend) restoreFilesClean(ctx context.Context, rt registry.Route) error {
	// The manifest just read is the one this wake's publisher continues.
	return b.restoreFilesCleanRead(ctx, rt, func(base hostfiles.Baseline) { b.stageWakeFiles(rt, base) })
}

// restoreFilesCleanRead is restoreFilesClean that hands the manifest it
// read (Found false for none) to read, once it is read and before any of
// it is restored, in place of staging the wake's publisher on it: a
// generations wake fences it first, and its publisher continues from the
// fence's write.
func (b *ExecBackend) restoreFilesCleanRead(ctx context.Context, rt registry.Route, read func(hostfiles.Baseline)) error {
	host := rt.Host
	if b.FilesStore == nil {
		return errors.New("no files store configured")
	}
	p := b.pathsFor(rt)
	prefix := b.filesPrefix(host)
	tmp := host + restoreSuffix
	if err := removeAllIfThere(p.dataDir, tmp); err != nil {
		return err
	}
	if _, err := instancefs.EnsureDirBeneath(p.dataDir, tmp, 0o700); err != nil {
		return err
	}
	root, err := instancefs.OpenRootBeneath(p.dataDir, tmp)
	if err != nil {
		return err
	}
	// One read of the manifest; none is an empty one, and an empty tree.
	// The detector sees the manifest as soon as it is validated, before any
	// entry is restored, so a raw item is reported even when the restore
	// then fails (no request added).
	rm, st, base, err := hostfiles.RestoreRootBaselineObserved(ctx, b.FilesStore, prefix, root, nil, sealedShadow(host), func(m hostfiles.Manifest) { b.noteRawSecrets(host, m) })
	root.Close()
	if err != nil {
		return err
	}
	read(base)
	if len(st.Skipped) > 0 {
		log.Printf("activator: %s: %d file(s) the manifest holds as unpublished were not restored: %s", host, len(st.Skipped), strings.Join(st.Skipped, ", "))
	}
	// The sealer is made only for a manifest that holds a sealed item: one
	// an older box wrote restores on a box without a key as before (its
	// wake still needs one to publish).
	var seal *hostfiles.ItemSealer
	openSealed := func(item string) ([]byte, error) {
		if seal == nil {
			s, err := b.sealerFor(rt)
			if err != nil {
				return nil, fmt.Errorf("restore %s: %w", item, err)
			}
			seal = s
		}
		return hostfiles.ReadSealed(ctx, b.FilesStore, prefix, rm, item, nil, seal)
	}
	sealedTrio := false
	for _, r := range pubclass.SealedRels(pubclass.Nested, host) {
		dir, name := path.Split(r.Rel())
		if r.Item() == hostfiles.SealedEnvItem || dir != host+"/" {
			continue // the env file is restored beside the directory, below
		}
		if _, ok := rm.Platform[r.Item()]; !ok {
			continue
		}
		plain, err := openSealed(r.Item())
		if err != nil {
			return err
		}
		if err := instancefs.WriteAtomic(filepath.Join(p.dataDir, tmp), name, plain, 0o600); err != nil {
			return fmt.Errorf("restore %s: %w", r.Rel(), err)
		}
		sealedTrio = true
	}
	if sealedTrio {
		if err := syncDirIfThere(filepath.Join(p.dataDir, tmp)); err != nil {
			return err
		}
	}
	if err := instancefs.RenameBetweenNoReplace(p.dataDir, tmp, p.dataDir, host); err != nil {
		return err
	}
	var env []byte
	haveEnv := false
	if _, ok := rm.Platform[hostfiles.SealedEnvItem]; ok {
		if env, err = openSealed(hostfiles.SealedEnvItem); err != nil {
			return err
		}
		haveEnv = true
	} else if _, ok := rm.Platform[hostfiles.EnvItem]; ok {
		if env, err = hostfiles.ReadPlatform(ctx, b.FilesStore, prefix, rm, hostfiles.EnvItem, nil); err != nil {
			return err
		}
		haveEnv = true
	}
	if haveEnv {
		if err := instancefs.WriteAtomic(filepath.Dir(p.envFile), filepath.Base(p.envFile), env, 0o600); err != nil {
			return err
		}
	}
	for _, dir := range uniqueDirs(p.dataDir, filepath.Dir(p.envFile)) {
		if err := syncDirIfThere(dir); err != nil {
			return err
		}
	}
	ws, ok, err := hostfiles.LoadWake(ctx, b.FilesStore, prefix, rm, nil)
	if err != nil {
		return err
	}
	if ok {
		if b.Registry == nil {
			return errors.New("the files manifest carries wake state and no registry is configured")
		}
		if err := hostfiles.ImportHAOrdinaryWake(b.Registry, host, ws); err != nil {
			return err
		}
		// This wake replicates at the imported class (restoredReplication).
		b.haWakes.setClass(host, ws.Replication)
	}
	return nil
}
