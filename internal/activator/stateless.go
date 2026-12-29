package activator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/safefile"
)

// statelessArgv keeps the binary socket contract without naming a database.
// The caller must have verified the selected build's storage declaration.
func (b *ExecBackend) statelessArgv(rt registry.Route, exe, sock string) []string {
	return []string{exe, "--socket", sock}
}

// statelessCurrent checks the registry and the record observed by this attempt.
// Preparation uses the existing reconcile observation; the backend performs
// the one fresh record read at its final exec gate.
func (a *Service) statelessCurrent(ctx context.Context, rt registry.Route) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.Routes == nil {
		return ErrFenced
	}
	now, err := a.Routes.Get(rt.Host)
	if err != nil {
		return err
	}
	if err := leaseRouteChanged(rt, now, rt.IsSidecar()); err != nil {
		return err
	}
	if rootfsGateKey(rt) != rootfsGateKey(*now) || rt.Channel != now.Channel || rt.Environment != now.Environment || rt.Caps != now.Caps || rt.Args != now.Args || rt.CreatedAt != now.CreatedAt || rt.Stateless != now.Stateless {
		return errStatelessRowChanged
	}
	if observed, ok := ctx.Value(statelessRecordKey{}).(registry.Route); !ok || observed != rt {
		return errStatelessRowChanged
	}
	_, _, _, err = ObservedReplicaRelease(ctx, rt)
	return err
}

type statelessRecordKey struct{}

// statelessRowChanged is a stateless start refused because the route row it
// was prepared on is not the row it would start on (#511 F11). Nothing
// started. It is ErrFenced to every classifier, as before, but its text
// names no fence, since none is involved. copy SR-4-C58
type statelessRowChanged struct{}

func (statelessRowChanged) Error() string {
	return "the instance changed after this start was prepared, so nothing started"
}
func (statelessRowChanged) Is(target error) bool { return target == ErrFenced }

var errStatelessRowChanged error = statelessRowChanged{}

// sameRowLifetime reports whether a hold's pinned wake may move its swap's
// preparation from the row the swap read (prepared) onto the row the wake
// read (wake): the same row lifetime (Incarnation, ServingSeq), no hold
// operation begun or ended, and the same pointer build. Every other column
// may differ; statelessCurrent then checks the launch fields.
func sameRowLifetime(prepared, wake registry.Route) bool {
	return prepared.Incarnation == wake.Incarnation && prepared.ServingSeq == wake.ServingSeq && prepared.HoldOp == wake.HoldOp && prepared.Version == wake.Version
}

func (b *ExecBackend) coordinationAuthority(host string) replicas.Authority {
	if b.Coordination == nil {
		return nil
	}
	return b.Coordination.HeldForHost(host)
}

var errStatelessSecretsWaiting = errors.New("the new copy is waiting for the instance's shared secrets. existing copies keep serving")

var errStorageDeclaration = errors.New("could not verify this build's storage declaration, so it was not started")

type storageProjectionKey struct{}
type unplannedStorageKey struct{}

// storage is how one build runs on one instance: by default with its
// database, under the instance's lease.
type storage struct {
	// stateless is a build that declares it keeps no database, run beside
	// the lease: nothing is locked, restored or replicated.
	stateless bool
	// noDatabase is the same build on an HA instance. An HA instance runs
	// every build under its lease, so nothing written to its database can
	// be missed by the build after it; this one is only launched without
	// the database (#2202).
	noDatabase bool
	ha         bool   // what the instance was when this was read
	digest     string // the declaring manifest's
}

func (s storage) declared() bool { return s.stateless || s.noDatabase }

// storageMode is how build id runs on rt: its verified declaration, and
// for one that keeps no database whether rt is an HA instance. An answer
// already carried on ctx holds only while that classification does: the
// acquire can be what learns that the instance is HA.
func (a *Service) storageMode(ctx context.Context, rt registry.Route, id release.StagedIdentity) (storage, error) {
	ha := false
	if rt.FleetBoxes == "" && !rt.IsDemo() {
		var err error
		if ha, err = a.IsHA(ctx, rt); err != nil {
			return storage{}, err
		}
	}
	if observed, ok := ctx.Value(storageModeKey{}).(storageModeObservation); ok && observed.id == id && observed.account == rt.Account && observed.app == rt.App && observed.ha == ha {
		if rt.IsDemo() && (observed.stateless || rt.Stateless) {
			return storage{}, errDemoData
		}
		if err := release.VerifyStaged(id); err != nil {
			return storage{}, fmt.Errorf("%w: %w", errStorageDeclaration, err)
		}
		if projected, _ := ctx.Value(storageProjectionKey{}).(bool); !ha && (rt.Stateless || projected) && observed.digest == "" {
			return storage{}, errStorageDeclaration
		}
		return observed.storage, nil
	}
	if ha {
		return a.declaredOnHA(ctx, rt, id)
	}
	declared, digest, err := a.declaredStateless(ctx, rt, id)
	return storage{stateless: declared, digest: digest}, err
}

// declaredOnHA is declaredStateless for an HA instance. Its row never says
// that its build keeps no database, since every build runs under the
// lease. So nothing is inferred from the row or its good build: the answer
// is a planner's selection, then the manifest staged beside the build when
// it names these bytes, then the published one, and evidence that can't be
// read refuses the start. A build with no manifest anywhere is started
// with a database, as before manifests existed. Wrong, that is a build
// that refuses its arguments or keeps its data under the lease: never a
// write another box could miss.
func (a *Service) declaredOnHA(ctx context.Context, rt registry.Route, id release.StagedIdentity) (storage, error) {
	if err := release.VerifyStaged(id); err != nil {
		return storage{}, fmt.Errorf("%w: %w", errStorageDeclaration, err)
	}
	if s, ok := plannedDeclaration(ctx, rt, id); ok && s.ManifestDigest != "" {
		return storage{ha: true, noDatabase: s.Stateless, digest: s.ManifestDigest}, nil
	}
	m, digest, stagedErr := stagedDeclaration(rt, id)
	if stagedErr == nil && namesBuild(m, id) {
		return storage{ha: true, noDatabase: m.Stateless, digest: digest}, nil
	}
	neverStaged := errors.Is(stagedErr, os.ErrNotExist)
	if a.StorageDeclaration == nil {
		if !neverStaged {
			return storage{}, errStorageDeclaration
		}
		return storage{ha: true}, nil
	}
	rt.Stateless = true // the read's errors are returned, not taken for a database
	noDatabase, digest, err := a.StorageDeclaration(ctx, rt, id)
	switch {
	case neverStaged && errors.Is(err, os.ErrNotExist):
		return storage{ha: true}, nil
	case err != nil:
		return storage{}, fmt.Errorf("%w: %w", errStorageDeclaration, err)
	case digest == "":
		return storage{}, errStorageDeclaration
	}
	return storage{ha: true, noDatabase: noDatabase, digest: digest}, nil
}

// namesBuild reports whether m is the manifest of id's own bytes, which
// the caller has verified: a build staged again under a version it had
// before can keep the earlier one's manifest beside it.
func namesBuild(m release.Manifest, id release.StagedIdentity) bool {
	art, ok := m.BoxArtifact(runtime.GOOS + "-" + runtime.GOARCH)
	return ok && id.Digest != "" && strings.EqualFold(art.SHA256, id.Digest)
}

// plannedDeclaration is what the wake's or swap's planner read of build id.
func plannedDeclaration(ctx context.Context, rt registry.Route, id release.StagedIdentity) (release.RuntimeSelection, bool) {
	planned, ok := ctx.Value(storageDeclarationsKey{}).(storageDeclarations)
	if !ok || planned.account != rt.Account || planned.app != rt.App {
		return release.RuntimeSelection{}, false
	}
	for _, s := range planned.values {
		if s.Identity == id {
			return s, true
		}
	}
	return release.RuntimeSelection{}, false
}

// declaredStateless is whether build id declares that it keeps no
// database, and the digest of the manifest that says so.
func (a *Service) declaredStateless(ctx context.Context, rt registry.Route, id release.StagedIdentity) (mode bool, digest string, err error) {
	defer func() {
		if rt.IsDemo() && (mode || rt.Stateless) {
			mode, digest, err = false, "", errDemoData
		}
	}()
	if projected, _ := ctx.Value(storageProjectionKey{}).(bool); projected {
		rt.Stateless = true
	}
	if selection, ok := plannedDeclaration(ctx, rt, id); ok {
		if err := release.VerifyStaged(id); err != nil {
			return false, "", fmt.Errorf("%w: %w", errStorageDeclaration, err)
		}
		if rt.Stateless && selection.ManifestDigest == "" {
			return false, "", errStorageDeclaration
		}
		return selection.Stateless, selection.ManifestDigest, nil
	}
	// Swap-off wakes discover stateless builds from the staged sibling.
	// It is only a hint: canonical verification still decides the mode.
	// Missing local evidence keeps the legacy stateful path (R18, R26).
	if unplanned, _ := ctx.Value(unplannedStorageKey{}).(bool); unplanned && !rt.Stateless {
		if m, _, _ := stagedDeclaration(rt, id); !m.Stateless {
			return false, "", nil
		}
		rt.Stateless = true
	}
	// A retained good stateful build needs no new declaration read. Its
	// staged bytes are still verified by the existing start path.
	if !rt.Stateless && rt.GoodVersion == id.Version && rt.GoodDigest != "" && rt.GoodDigest == id.Digest {
		return false, "", nil
	}
	if a.StorageDeclaration == nil {
		if rt.Stateless {
			return false, "", errStorageDeclaration
		}
		return false, "", nil
	}
	if err := release.VerifyStaged(id); err != nil {
		return false, "", fmt.Errorf("%w: %w", errStorageDeclaration, err)
	}
	mode, digest, err = a.StorageDeclaration(ctx, rt, id)
	if err != nil {
		if !rt.Stateless && !errors.Is(err, release.ErrStagedDigestMismatch) {
			return false, "", nil
		}
		return false, "", fmt.Errorf("%w: %w", errStorageDeclaration, err)
	}
	if rt.Stateless && digest == "" {
		return false, "", errStorageDeclaration
	}
	return mode, digest, nil
}

// stagedDeclaration is the manifest staged beside id, and its digest. The
// error is os.ErrNotExist only when there is no such file: one that can't
// be read, a link, or one of another app or version is not a missing one.
func stagedDeclaration(rt registry.Route, id release.StagedIdentity) (m release.Manifest, digest string, err error) {
	raw, err := safefile.ReadFile(id.StagedPath + ".manifest.json")
	if err != nil {
		return release.Manifest{}, "", err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return release.Manifest{}, "", err
	}
	if m.App != rt.App || m.Version != id.Version {
		return release.Manifest{}, "", errStorageDeclaration
	}
	sum := sha256.Sum256(raw)
	return m, hex.EncodeToString(sum[:]), nil
}

// needsWholeWake reports whether a build in mode may not run in a wake that
// prepared for one without a database: only a wake of its own restores,
// protects and seeds the database first (overlapsLocked is a swap's rule).
func needsWholeWake(rt registry.Route, mode storage) bool {
	return rt.NoDatabase && !mode.declared()
}

type statelessWakeKey struct{}
type statelessWakeInput struct {
	rt     registry.Route
	plan   WakePlan
	w      *wokenInstance
	digest string
}

func (a *Service) doStatelessWake(ctx context.Context, e *actEntry, id release.StagedIdentity) (*wokenInstance, error) {
	in, ok := ctx.Value(statelessWakeKey{}).(statelessWakeInput)
	if !ok {
		return nil, errStorageDeclaration
	}
	rt, w := in.rt, in.w
	if err := a.wakeHostProven(ctx, e, rt); err != nil {
		return w, err
	}
	prepared, err := a.prepareStateless(ctx, rt, id, in.digest)
	if err != nil {
		if a.releaseOpen(rt.Host) {
			w.stopOutcome.uncertain = true
		}
		return w, a.secretsRefusal(rt.Host, err)
	}
	// A stateless rootfs launch waits for its instance's config file, as
	// its release does (#511 drill 1 round 1, Fable I1): a copy that joins
	// on a box where its instance directory was never made would
	// otherwise start with no configuration. Nothing has started; an
	// always-on copy asks again after releaseConfigPace.
	if g, ok := a.backend.(releaseConfigGate); ok && rt.Rootfs() {
		if err := g.releaseConfigWait(ctx, rt); err != nil {
			return w, err
		}
	}
	ctx = prepared
	gate := func() error {
		if ctx.Err() != nil || !a.wakeGoesOn(e) {
			return ErrFenced
		}
		if in.plan.planned() {
			if err := a.planGate(ctx, e, nil, in.plan, id.Version)(); err != nil {
				return err
			}
		}
		if e.pinCheck != nil {
			a.mu.Lock()
			err := e.pinCheck()
			a.mu.Unlock()
			if err != nil {
				return err
			}
		}
		return a.statelessCurrent(ctx, in.rt)
	}
	if err := gate(); err != nil {
		return w, err
	}
	rt.Stateless = true
	if c, ok := a.backend.(Classifier); ok {
		w.launchLayout, _ = c.Layout(rt)
	}
	pin := genOf(id)
	pin.Stateless = true
	started := a.now()
	*w.stopOutcome = stopObservation{uncertain: true}
	w.proc, w.spawnVersion, w.gen, err = a.startPinnedAt(ctx, rt, pin, gate, time.Time{})
	w.spawnTook = a.now().Sub(started)
	w.spawnIdentity = id
	w.bootRan = err == nil || startMayHaveRun(w.proc, err)
	if in.plan.planned() {
		w.planned = w.gen
	}
	if err != nil {
		w.genUnproven, w.legacyUncertain = genStartUnproven(err), legacyStartMayRun(err)
		if launchNotStarted(err) && w.proc == nil && !w.genUnproven && !w.legacyUncertain {
			w.stopOutcome.notStarted()
		}
		if w.proc != nil || w.genUnproven || w.legacyUncertain {
			a.cleanupFailedWake(ctx, e, rt, w, nil)
		}
		if in.plan.FirstWake && in.plan.Mode == ModeOverlap && in.plan.Fallback != nil && w.bootRan && classifyStep(ctx, err) == stepFailed && !w.genUnproven && !w.legacyUncertain && w.proc != nil && a.failedWakeStopped(rt, w.gen, w.proc, w.launchLayout) {
			w.failed, w.failReason = &id, err.Error()
			return w, &wakeModeChange{id: *in.plan.Fallback}
		}
		return w, a.secretsRefusal(rt.Host, err)
	}
	if !a.wakeAllowed(rt.Host) || ctx.Err() != nil {
		a.cleanupFailedWake(ctx, e, rt, w, nil)
		return w, ErrFenced
	}
	if !e.worker && a.backend.HasSidecar(rt) {
		w.sidecarWanted, w.sidecarGen = true, w.gen.N
		sidecar, sidecarErr := a.startSidecar(ctx, e, rt, w.gen, true)
		w.sidecar, w.sidecarUncertain = sidecar, sidecarErr != nil
	}
	w.stopOutcome = nil
	a.declareRootfsWorkers(e, rt, w)
	return w, nil
}

// servingError is why e cannot serve: a lost lease (its replica's error),
// no replica, or the write fence's event (writeFenced, answered before the
// replica is read: the renewer may have latched nothing, or an earlier
// error). nil serves. The caller holds a.mu.
func servingError(e *actEntry) error {
	if e.writeFenced {
		return lease.ErrReplicaStale
	}
	if e.gen.Stateless {
		return nil
	}
	if e.rep == nil {
		return errSwapLeaseLost
	}
	return e.rep.Err()
}

func (b *ExecBackend) statelessLaunchEnv(ctx context.Context, rt registry.Route, id release.StagedIdentity) (map[string]string, instancekey.Layer, error) {
	if id.StagedPath != "" {
		if err := release.VerifyStaged(id); err != nil {
			return nil, instancekey.LayerNone, err
		}
	}
	env, layer, err := b.launchEnvLayerForMode(ctx, rt)
	if err != nil {
		return nil, layer, err
	}
	return withoutVars(env, "CARLOS_DB"), layer, nil
}

func storageVars(rt registry.Route, env map[string]string) map[string]string {
	if rt.LaunchedWithoutDatabase() {
		return withoutVars(env, "CARLOS_DB")
	}
	return env
}

type storageModeKey struct{}
type storageModeObservation struct {
	id           release.StagedIdentity
	account, app string
	storage
}

func withStorageMode(ctx context.Context, rt registry.Route, id release.StagedIdentity, mode storage) context.Context {
	return context.WithValue(ctx, storageModeKey{}, storageModeObservation{id, rt.Account, rt.App, mode})
}

type wakeFallbackKey struct{}
type wakeModeChange struct {
	id        release.StagedIdentity
	selection *release.RuntimeSelection
	rescued   bool // refusedStartRescue's
}

func (*wakeModeChange) Error() string { return errStorageDeclaration.Error() }

// doWakeChangingMode is doWake's body: the wake, and once more as the other
// storage mode when the build it found keeps its data the other way.
func (a *Service) doWakeChangingMode(ctx context.Context, e *actEntry) (*wokenInstance, error) {
	w, err := a.doWakeRetryingTake(ctx, e)
	var change *wakeModeChange
	if !errors.As(err, &change) || w == nil {
		return w, err
	}
	a.mu.Lock()
	unproven := a.unprovenWakes[e.host] != nil || len(a.straySidecars[e.host]) > 0 || a.releaseOps[e.host] != nil
	original := e.plan
	a.mu.Unlock()
	if unproven || (w.proc != nil && !a.failedWakeStopped(e.route, w.gen, w.proc, w.launchLayout)) {
		return w, errWakeUnproven
	}
	if !w.gen.Stateless && w.stopOutcome != nil && !w.stopOutcome.leaseReleased {
		return w, errWakeUnproven
	}
	next := original
	next.Boot, next.Fallback, next.FirstWake, next.rescued = change.id, nil, false, change.rescued
	if change.selection != nil {
		next.Declarations = append(append([]release.RuntimeSelection(nil), next.Declarations...), *change.selection)
	}
	nextCtx := context.WithValue(ctx, wakeFallbackKey{}, next)
	nextCtx = WithPlannedSelection(nextCtx, PlannedSelection{Build: change.id.Version, InPlaceOf: original.Boot.Version})
	if change.rescued {
		nextCtx = WithRescue(nextCtx)
	}
	result, nextErr := a.doWakeOnce(nextCtx, e)
	a.mu.Lock()
	e.plan = original
	if w.pend != 0 {
		a.dropPendingGenerationLocked(w.pend)
	}
	a.mu.Unlock()
	if result != nil {
		result.stopOutcome.afterSeededAttempt(w.stopOutcome, w.launchLayout)
		result.failed, result.failReason, result.bootRan = w.failed, w.failReason, w.bootRan
		result.fellBack = nextErr == nil && w.failed != nil
		result.untried = nextErr == nil && w.failed == nil
	}
	return result, nextErr
}

// restoreFailed settles a wake whose restore failed with err, and returns
// what the wake answers: the lease goes back, unless an earlier seed may
// still write the database, and a wake the start rule refused (#1969) is
// first asked whether it may run as a stateless one instead
// (refusedStartRescue), then noted as refused.
func (a *Service) restoreFailed(ctx context.Context, w *wokenInstance, e *actEntry, ib identityBackend, planned bool, lease Lease, rt, declarationRoute registry.Route, rec *provision.Record, err error) error {
	if errors.Is(err, ErrSeedUnproven) {
		// An earlier seed's processes are still not proven gone (its
		// <db>.seed-unproven obligation, Task 8): they may still write
		// the database, so the lease is left to its TTL, as the seed's
		// own ErrSeedUnproven leaves it (step 3).
		log.Printf("activator: %s: %v; leaving the lease to its TTL", rt.Host, err)
		w.stopOutcome.uncertain = true
	} else {
		w.stopOutcome.leaseReleased = a.giveBack(ctx, rt.Host, lease)
	}
	if ib != nil && !planned && e.pin == nil && errors.Is(err, ErrNothingToRestore) {
		err = a.refusedStartRescue(ctx, ib, declarationRoute, rec, err)
		var change *wakeModeChange
		if errors.As(err, &change) {
			return err
		}
	}
	if !e.worker {
		a.noteStartRefusal(ctx, rt, rec, err)
	}
	return fmt.Errorf("restore %s: %w", rt.Host, err)
}

// refusedStartRescue is what a wake with no plan and no pin answers for
// refusal, the start rule's (ErrNothingToRestore) (#1969). With swaps off a
// wake reads its build's storage declaration only after the restore, so a
// row that once ran a build with a database stayed refused after its owner
// shipped a stateless one. The live build is captured here, and one that is
// verified stateless answers a wakeModeChange: the wake runs again as a
// stateless one, which restores and replicates nothing. The
// instance must not be kept on another build (keptOnAnother), and the live
// exec gate is asked before the build is chosen, since the retry is planned
// and does not ask it. Anything else keeps refusal, with the gate's answer
// beside it. The caller has given the lease back.
func (a *Service) refusedStartRescue(ctx context.Context, ib identityBackend, rt registry.Route, rec *provision.Record, refusal error) error {
	id, err := ib.LiveIdentity(ctx, rt)
	if err != nil {
		log.Printf("activator: %s: start refused, and its live build cannot be read: %v", rt.Host, err)
		return refusal
	}
	if id.StagedPath == "" || id.Version == "" || a.keptOnAnother(rt.Host, rec, id.Version) {
		return refusal
	}
	mode, err := a.storageMode(ctx, rt, id)
	if err != nil {
		log.Printf("activator: %s: start refused, and the storage declaration of its live build %s cannot be verified: %v", rt.Host, id.Version, err)
		return refusal
	}
	if !mode.stateless {
		return refusal
	}
	if err := a.askLiveExecGate(rt, id.Version); err != nil {
		return fmt.Errorf("%w; its stateless build %s may not run on this box: %w", refusal, id.Version, err)
	}
	log.Printf("activator: %s: nothing to restore, and its live build %s keeps no database: starting it stateless", rt.Host, id.Version)
	return &wakeModeChange{id: id, selection: &release.RuntimeSelection{Identity: id, Stateless: true, ManifestDigest: mode.digest}, rescued: true}
}

// keptOnAnother reports whether host may be kept on a build other than
// build: rec, the record read under the lease, pins another, or root holds
// the instance on one, also one that failed, or cannot say. It is the whole
// rule for which build a rescue may start, asked for the first attempt and
// again at the second one's last check (statelessFinalRecord), and knows
// none of the exemptions a planner's choice has: no planner chose a rescue.
// That last check comes after the pre-exec record, which names build as the
// last one executed and so can hide a hold: the record itself refuses a
// rescue under a hold on another build (WithRescue).
func (a *Service) keptOnAnother(host string, rec *provision.Record, build string) bool {
	if rec != nil && rec.Pin != "" && rec.Pin != build {
		return true
	}
	return a.HeldTarget != nil && a.HeldTarget(host).OnAnother(build)
}

func (a *Service) statelessObservation(ctx context.Context, rt registry.Route, id release.StagedIdentity, digest string) (context.Context, error) {
	if _, target, _, err := ObservedReplicaRelease(ctx, rt); err == nil && target.Version == id.Version && target.Digest == digest {
		observed := context.WithValue(ctx, statelessRecordKey{}, rt)
		return observed, a.statelessCurrent(observed, rt)
	}
	if a.cfg.ReplicaRecord == nil {
		return ctx, ErrFenced
	}
	facts, err := a.cfg.ReplicaRecord(ctx, rt)
	if err == nil {
		err = a.refuseBesideHALock(rt, facts)
	}
	if err != nil {
		return ctx, err
	}
	observed := WithReplicaReleaseObservation(ctx, facts, replicas.Build{Version: id.Version, Digest: digest}, true)
	observed = context.WithValue(observed, statelessRecordKey{}, rt)
	return observed, a.statelessCurrent(observed, rt)
}

func (a *Service) statelessFinalRecord(ctx context.Context, rt registry.Route) error {
	if err := a.statelessCurrent(ctx, rt); err != nil {
		return err
	}
	identity, _, _, err := ObservedReplicaRelease(ctx, rt)
	if err != nil {
		return err
	}
	_, rec, err := a.currentWakeRoute(ctx, rt, rt.IsSidecar())
	if err != nil {
		return err
	}
	if plan, ok := ctx.Value(wakeFallbackKey{}).(WakePlan); ok && plan.rescued && a.keptOnAnother(rt.Host, rec, plan.Boot.Version) {
		return ErrFenced // kept on another build since the first attempt
	}
	var facts RecordFacts
	if rec != nil {
		if rec.Channel != rt.Channel || rec.Environment != rt.Environment || rec.Runtime != rt.Runtime || rec.Region != rt.Region {
			return ErrFenced
		}
		facts, err = RecordFactsOf(*rec)
	} else if a.cfg.Record != nil {
		facts, err = a.cfg.Record(ctx, rt)
	} else {
		return ErrFenced
	}
	if err != nil {
		return err
	}
	if facts.Identity != identity || facts.ID != identity.Incarnation {
		return ErrFenced
	}
	if err := a.refuseBesideHALock(rt, facts); err != nil {
		return err
	}
	prepared, ok := ctx.Value(statelessPreparedKey{}).(*statelessPreparation)
	if rt.FleetBoxes != "" {
		// A copy of an assigned instance: the record read now decides every
		// build, the target and the baseline alike (replicadeploy.go). Its
		// target also needs the attempt this launch prepared.
		if !ok || !facts.ReplicaDeploy.Allows(a.Fleet.Label, identity.Incarnation, prepared.digest) {
			return errReplicaTurn
		}
		if d := facts.ReplicaDeploy; !prepared.baseline && (d.ID != prepared.deployID || d.Target != (replicas.Build{Version: prepared.id.Version, Digest: prepared.digest})) {
			return ErrFenced
		}
	} else if ok {
		if prepared.recovery {
			good, err := a.committedGood(rt)
			if err != nil || good.Version != prepared.id.Version || good.Digest != prepared.id.Digest {
				return ErrFenced
			}
		} else {
			d := facts.ReplicaDeploy
			if d == nil || d.ID != prepared.deployID || d.Incarnation != identity.Incarnation || d.Target != (replicas.Build{Version: prepared.id.Version, Digest: prepared.digest}) || !replicas.ReleasePassed(d.Phase) {
				return ErrFenced
			}
		}
	}
	return a.statelessCurrent(ctx, rt)
}

// refuseBesideHALock refuses a start beside the lock (storage.stateless)
// when the record says the instance is HA: this box's row was behind it.
// The host is marked, so the next wake takes the lock.
func (a *Service) refuseBesideHALock(rt registry.Route, facts RecordFacts) error {
	if !facts.HA {
		return nil
	}
	if m, ok := a.backend.(haMarker); ok {
		m.MarkHA(rt.Host)
	}
	return fmt.Errorf("%w: %s is an HA instance, and this start had no lease", ErrFenced, rt.Host)
}

// haMarker marks a host HA on this box from now on, ahead of its row.
type haMarker interface{ MarkHA(host string) }

func (b *ExecBackend) MarkHA(host string) {
	if b.Lifetimes != nil {
		b.Lifetimes.MarkHA(host)
	}
}

func (b *SplitBackend) MarkHA(host string) {
	if m, ok := b.Exec.(haMarker); ok {
		m.MarkHA(host)
	}
}

type statelessFinalCheckKey struct{}

func (a *Service) withStatelessFinalCheck(ctx context.Context, rt registry.Route) context.Context {
	if prepared, ok := ctx.Value(statelessPreparedKey{}).(*statelessPreparation); ok {
		rt = prepared.route
	}
	check := sync.OnceValue(func() error { return a.statelessFinalRecord(ctx, rt) })
	return context.WithValue(ctx, statelessFinalCheckKey{}, check)
}

func runStatelessFinalCheck(ctx context.Context) error {
	if check, ok := ctx.Value(statelessFinalCheckKey{}).(func() error); ok {
		if err := check(); err != nil {
			return err
		}
		return askExecGate(ctx)
	}
	return nil
}

type storageDeclarationsKey struct{}
type storageDeclarations struct {
	account, app string
	values       []release.RuntimeSelection
}

func withDeclarations(ctx context.Context, rt registry.Route, values []release.RuntimeSelection) context.Context {
	if len(values) == 0 {
		return ctx
	}
	return context.WithValue(ctx, storageDeclarationsKey{}, storageDeclarations{rt.Account, rt.App, values})
}

func (a *Service) prepareStateless(ctx context.Context, rt registry.Route, id release.StagedIdentity, digest string) (context.Context, error) {
	if prepared, ok := ctx.Value(statelessPreparedKey{}).(*statelessPreparation); ok && prepared.id == id && prepared.route.Host == rt.Host && prepared.route.Account == rt.Account && prepared.route.App == rt.App && prepared.digest == digest {
		observed := context.WithValue(ctx, replicaObservationKey{}, prepared.observation)
		observed = context.WithValue(observed, statelessRecordKey{}, prepared.route)
		if err := a.statelessCurrent(observed, prepared.route); err != nil {
			return ctx, err
		}
		if rt == prepared.route {
			return observed, nil
		}
		// A hold's pinned wake (#511 F11): the swap prepared, and ran, the
		// release on the row it read before the incumbent stopped. The wake
		// re-reads the row after that stop, and other writers (the release's
		// own build-state write among them) land in between. With the same
		// row lifetime, hold operation and pointer build, and a prepared row
		// that still matches the registry in every field statelessCurrent
		// checks, the preparation moves onto the row this wake read, and
		// that row is checked the same way. Every later gate, the exec's
		// fresh record read included, then reads one row.
		if !sameRowLifetime(prepared.route, rt) {
			return ctx, errStatelessRowChanged
		}
		rebased := *prepared
		rebased.route = rt
		observed = context.WithValue(observed, statelessRecordKey{}, rt)
		observed = context.WithValue(observed, statelessPreparedKey{}, &rebased)
		if err := a.statelessCurrent(observed, rt); err != nil {
			return ctx, err
		}
		return observed, nil
	}

	observed, err := a.statelessObservation(ctx, rt, id, digest)
	if err != nil {
		return ctx, err
	}
	if _, _, _, err := ObservedReplicaRelease(observed, rt); err != nil {
		return ctx, err
	}
	observation, _ := observed.Value(replicaObservationKey{}).(replicaObservation)
	if rt.FleetBoxes != "" {
		// A copy of an assigned instance (D4). What it may start without a
		// release is decided per box from the record, whatever its pointer
		// says: a lagging pointer and a rollback look the same from here.
		//   - This box's baseline (replicas.Deploy.Baseline): no release.
		//   - This box's permitted target: the passed attempt is adopted,
		//     its escrow initialization included; no new attempt.
		//   - Anything else begins a new attempt, and only for the build the
		//     pointer names (the rollback path, D3). A build the pointer does
		//     not name is never released here; the box's local good build is
		//     never used. The final gate asks the record again.
		d, box, inc := observation.record.ReplicaDeploy, a.Fleet.Label, observation.record.Identity.Incarnation
		build := replicas.Build{Version: id.Version, Digest: digest}
		prepared := &statelessPreparation{route: rt, id: id, digest: digest, observation: observation}
		switch {
		case d != nil && d.Incarnation == inc && digest != "" && build == d.Baseline(box):
			// This box's baseline first: a completed box, or any box once
			// done, restarts on the target even while a retry is requested;
			// consuming the retry stays with the coordinator's release path.
			if build == d.Target && replicas.ReleasePassed(d.Phase) {
				// The passed target: the escrow recovery the adopt path runs
				// (it never coordinates or reruns a release).
				if escrow, ok := a.backend.(statelessEscrowInitializer); ok {
					launch := rt
					launch.Stateless = true
					if err := escrow.prepareStatelessEscrow(observed, launch, observation.record.Identity); err != nil {
						return ctx, err
					}
				}
			}
			prepared.baseline = true
			return context.WithValue(observed, statelessPreparedKey{}, prepared), nil
		case d != nil && d.Incarnation == inc && build == d.Target && d.TargetAllowed(box):
			if replicas.DurableAttempt(d, inc, d.Target) == nil {
				return ctx, errReplicaTurn // a requested retry: only a named build begins one
			}
			launch := rt
			launch.Stateless = true
			deployID, err := a.prepareStatelessRelease(observed, launch, id, a.ReplicaDeployID)
			if err != nil {
				return ctx, withAttempt(deployID, err)
			}
			prepared.deployID = deployID
			return context.WithValue(observed, statelessPreparedKey{}, prepared), nil
		case id.Version != rt.Version:
			return ctx, errReplicaTurn
		}
		// The pointer names it: the release path below.
	} else if rt.FleetBoxes == "" && id.Version != rt.Version && id.Version != "" && id.Digest != "" {
		// Recovery uses the committed good build without replacing the failed
		// deploy or rerunning its predecessor's release. The final gate checks it again.
		good, err := a.committedGood(rt)
		if err != nil {
			return ctx, err
		}
		if good.Version == id.Version && good.Digest == id.Digest {
			prepared := &statelessPreparation{route: rt, id: id, digest: digest, observation: observation, recovery: true}
			return context.WithValue(observed, statelessPreparedKey{}, prepared), nil
		}
	}
	if a.ReplicaDeployID == nil {
		return ctx, ErrFenced
	}
	launch := rt
	launch.Stateless = true
	// The book is consulted only after the coordinator term is held (R1).
	deployID, err := a.prepareStatelessRelease(observed, launch, id, a.ReplicaDeployID)
	if err != nil {
		return ctx, withAttempt(deployID, err)
	}
	prepared := &statelessPreparation{route: rt, id: id, digest: digest, deployID: deployID, observation: observation}
	return context.WithValue(observed, statelessPreparedKey{}, prepared), nil
}

type statelessPreparedKey struct{}
type statelessPreparation struct {
	route       registry.Route
	id          release.StagedIdentity
	digest      string
	deployID    string
	observation replicaObservation
	recovery    bool
	// baseline: a copy of an assigned instance starting its record's
	// baseline (replicas.Deploy.Baseline), with no release.
	baseline bool
}

func carryStatelessPreparation(ctx context.Context, p *statelessPreparation) context.Context {
	if p == nil {
		return ctx
	}
	ctx = withStorageMode(ctx, p.route, p.id, storage{stateless: true, digest: p.digest})
	return context.WithValue(ctx, statelessPreparedKey{}, p)
}
