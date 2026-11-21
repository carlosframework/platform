package activator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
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

func (a *Service) storageMode(ctx context.Context, rt registry.Route, id release.StagedIdentity) (mode bool, digest string, err error) {
	defer func() {
		if rt.IsDemo() && (mode || rt.Stateless) {
			mode, digest, err = false, "", errDemoData
		}
	}()
	if projected, _ := ctx.Value(storageProjectionKey{}).(bool); projected {
		rt.Stateless = true
	}
	if observed, ok := ctx.Value(storageModeKey{}).(storageModeObservation); ok && observed.id == id && observed.account == rt.Account && observed.app == rt.App {
		if err := release.VerifyStaged(id); err != nil {
			return false, "", fmt.Errorf("%w: %w", errStorageDeclaration, err)
		}
		if rt.Stateless && observed.digest == "" {
			return false, "", errStorageDeclaration
		}
		return observed.mode, observed.digest, nil
	}
	if selections, ok := ctx.Value(storageDeclarationsKey{}).(storageDeclarations); ok && selections.account == rt.Account && selections.app == rt.App {
		for _, selection := range selections.values {
			if selection.Identity == id {
				if err := release.VerifyStaged(id); err != nil {
					return false, "", fmt.Errorf("%w: %w", errStorageDeclaration, err)
				}
				if rt.Stateless && selection.ManifestDigest == "" {
					return false, "", errStorageDeclaration
				}
				return selection.Stateless, selection.ManifestDigest, nil
			}
		}
	}
	// Swap-off wakes discover stateless builds from the staged sibling.
	// It is only a hint: canonical verification still decides the mode.
	// Missing local evidence keeps the legacy stateful path (R18, R26).
	if unplanned, _ := ctx.Value(unplannedStorageKey{}).(bool); unplanned && !rt.Stateless {
		raw, err := os.ReadFile(id.StagedPath + ".manifest.json")
		var hint release.Manifest
		if err != nil || json.Unmarshal(raw, &hint) != nil || !hint.Stateless || hint.App != rt.App || hint.Version != id.Version {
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
	if rt.Stateless {
		return withoutVars(env, "CARLOS_DB")
	}
	return env
}

type storageModeKey struct{}
type storageModeObservation struct {
	id           release.StagedIdentity
	account, app string
	mode         bool
	digest       string
}

func withStorageMode(ctx context.Context, rt registry.Route, id release.StagedIdentity, mode bool, digest string) context.Context {
	return context.WithValue(ctx, storageModeKey{}, storageModeObservation{id, rt.Account, rt.App, mode, digest})
}

type wakeFallbackKey struct{}
type wakeModeChange struct {
	id        release.StagedIdentity
	selection *release.RuntimeSelection
}

func (*wakeModeChange) Error() string { return errStorageDeclaration.Error() }

func (a *Service) statelessObservation(ctx context.Context, rt registry.Route, id release.StagedIdentity, digest string) (context.Context, error) {
	if _, target, _, err := ObservedReplicaRelease(ctx, rt); err == nil && target.Version == id.Version && target.Digest == digest {
		observed := context.WithValue(ctx, statelessRecordKey{}, rt)
		return observed, a.statelessCurrent(observed, rt)
	}
	if a.cfg.ReplicaRecord == nil {
		return ctx, ErrFenced
	}
	facts, err := a.cfg.ReplicaRecord(ctx, rt)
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
	ctx = withStorageMode(ctx, p.route, p.id, true, p.digest)
	return context.WithValue(ctx, statelessPreparedKey{}, p)
}
