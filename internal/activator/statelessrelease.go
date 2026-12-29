package activator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

var errReplicaReleaseFailed = fmt.Errorf("release: %w", errReleaseNotPassed)
var errReplicaReleaseUnknown = fmt.Errorf("release: %w", ErrReplicaReleaseUnknown)

// A release step that did not go through, and ran nothing, says only what
// is known (#511 F11). None is an unknown command result, and none is a
// failure of the build (verdictOf).
var (
	// errReplicaRecordRefused: the record's writer refused the step, and the
	// attempt it holds is not one this box adopts. copy SR-4-C55
	errReplicaRecordRefused = errors.New("the deploy record did not accept this release step, so nothing started")
	// errReplicaTermLost: this box no longer held the coordinator term, so
	// it asked the record nothing. copy SR-4-C56
	errReplicaTermLost = errors.New("this box is no longer coordinating this deploy, so nothing started")
	// errReplicaStepUnconfirmed: the step's answer did not arrive or did not
	// match (a lost reply); the begin may have been recorded, and an
	// identical begin replays it. copy SR-4-C57
	errReplicaStepUnconfirmed = errors.New("the deploy record did not confirm this release step, so nothing started. the next start tries again")
	// errReplicaMarkUnsaved: this box could not save its own evidence of
	// the attempt before the step, so it took no step. copy SR-4-C60
	errReplicaMarkUnsaved = errors.New("this box could not record its release step, so nothing started")
	// errReplicaReleaseNotStarted: an attempt this box moved to releasing,
	// whose command it knows it never started, is closed as unknown on the
	// record (retry semantics unchanged). copy SR-4-C59
	errReplicaReleaseNotStarted = errors.New("the release command did not start, and the release attempt is closed. deploy again to retry it")
)

// errReplicaReleaseNotStartedHeld is errReplicaReleaseNotStarted adopted
// from the record, as errReplicaReleaseUnknown is the unknown phase's: the
// deploy holds until a deploy retries it.
var errReplicaReleaseNotStartedHeld = fmt.Errorf("release: %w", errReplicaReleaseNotStarted)

// knownNotStarted reports whether this box's own mark shows that it moved
// attempt d to releasing and never reached the command's exec. term is the
// term the releasing phase was written under; an empty term asks instead
// whether this box already closed d knowing that (Closed). No mark, another
// attempt or another term is no evidence: the box cannot tell.
func (a *Service) knownNotStarted(identity replicas.Identity, d *replicas.Deploy, term string) bool {
	if a.ReplicaReleaseMark == nil || d == nil {
		return false
	}
	m, ok := a.ReplicaReleaseMark(identity)
	if !ok || m.ID != d.ID || m.Started {
		return false
	}
	if term == "" {
		return m.Closed
	}
	return m.Term == term
}

// noteClosedNotStarted records that this box closed attempt id, which it
// knows never started here, so a later adoption of its unknown phase says
// so. A failed save only loses that evidence; the later message is then
// the unknown one, which is still true.
func (a *Service) noteClosedNotStarted(identity replicas.Identity, id, term string) {
	if a.MarkReplicaRelease != nil {
		_ = a.MarkReplicaRelease(identity, replicas.ReleaseMark{ID: id, Term: term, Closed: true})
	}
}

// adoptDurable is R9's adoption of the record's attempt d for this lifetime
// and target: a passed release (with its escrow recovery), a failed one or
// an unknown one. ok is false when d holds no such attempt in one of those
// phases.
func (a *Service) adoptDurable(ctx context.Context, rt registry.Route, identity replicas.Identity, target replicas.Build, d *replicas.Deploy) (string, error, bool) {
	durable := replicas.DurableAttempt(d, identity.Incarnation, target)
	if durable == nil {
		return "", nil, false
	}
	switch {
	case replicas.ReleasePassed(durable.Phase):
		if escrow, ok := a.backend.(statelessEscrowInitializer); ok {
			return durable.ID, escrow.prepareStatelessEscrow(ctx, rt, identity), true
		}
		return durable.ID, nil, true
	case durable.Phase == "unknown":
		if a.knownNotStarted(identity, durable, "") {
			return durable.ID, errReplicaReleaseNotStartedHeld, true
		}
		return durable.ID, errReplicaReleaseUnknown, true
	case durable.Phase == "failed":
		return durable.ID, errReplicaReleaseFailed, true
	}
	return "", nil, false
}

// refusedStep is a release step's answer when it did not go through. A
// writer's refusal carries the record's attempt as the writer's caller read
// it: adoption runs on it once, with no read of this box's own, and the
// exec's fresh record check stays the final gate. Anything else ran nothing
// and says which kind of answer it was (stepError).
func (a *Service) refusedStep(ctx context.Context, rt registry.Route, identity replicas.Identity, target replicas.Build, deployID string, err error) (string, error) {
	var refused *replicas.ReleaseRefused
	if errors.As(err, &refused) {
		if id, aerr, ok := a.adoptDurable(ctx, rt, identity, target, refused.Current); ok {
			return id, aerr
		}
	}
	return deployID, stepError(err)
}

// stepError is a release step that did not go through, before any release
// command of it ran on this box, said as known. Only an unreachable
// console keeps its own error: it is no refusal, so a resident's retries
// against it back off as they did before #511 F11 (residentFailure).
func stepError(err error) error {
	var refused *replicas.ReleaseRefused
	switch {
	case errors.As(err, &refused):
		return errReplicaRecordRefused
	case errors.Is(err, errReleaseTermNotHeld):
		return errReplicaTermLost
	case errors.Is(err, replicas.ErrConsoleUnreachable):
		return err
	}
	return errReplicaStepUnconfirmed
}

// PrepareStatelessRelease runs one release attempt named deployID. The
// production path is prepareStatelessRelease with the box's ID selector.
func (a *Service) PrepareStatelessRelease(ctx context.Context, rt registry.Route, id release.StagedIdentity, deployID string) error {
	_, err := a.prepareStatelessRelease(ctx, rt, id, func(replicas.Identity, replicas.Build, *replicas.Deploy) (string, error) {
		if deployID == "" {
			return "", replicas.ErrFenced
		}
		return deployID, nil
	})
	return err
}

// prepareStatelessRelease adopts the record's attempt whenever it is the
// attempt for this lifetime and target (R9), whatever its phase, so a
// passed, failed or unknown result never needs coordination. Otherwise it
// acquires the coordinator term first and only then asks selectID for the
// attempt (R1). It returns the attempt ID it acted on.
func (a *Service) prepareStatelessRelease(ctx context.Context, rt registry.Route, id release.StagedIdentity, selectID func(replicas.Identity, replicas.Build, *replicas.Deploy) (string, error)) (string, error) {
	ctx, end := a.attemptCtx(ctx)
	defer end()
	lock, _ := a.replicaReleaseLocks.LoadOrStore(rt.Host, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	if !mu.TryLock() {
		return "", errSwapBusy
	}
	defer mu.Unlock()
	if a.ObserveReplicaRelease == nil || selectID == nil {
		return "", replicas.ErrFenced
	}
	identity, target, old, err := a.ObserveReplicaRelease(ctx, rt)
	if err != nil {
		return "", err
	}
	if identity.Account != rt.Account || identity.App != rt.App || identity.Host != rt.Host || identity.Incarnation == "" || target.Version != id.Version || target.Digest == "" {
		return "", replicas.ErrFenced
	}
	if id, err, ok := a.adoptDurable(ctx, rt, identity, target, old); ok {
		return id, err
	}
	if old.PermitOutstanding() {
		// R2: no new attempt begins while another attempt's copy switch is
		// unresolved; the new deploy waits for that step. The writer would
		// refuse the begin too, but that refusal would read as an unknown
		// release result. copy SR-4-C31
		return "", provision.ErrReplicaSwitchOpen
	}
	if a.releaseOpen(rt.Host) {
		return "", ErrReplicaReleaseUnknown
	}
	// R20 (#511 drill 1): a release never runs before its instance's
	// config is written here. It waits, before any term or attempt, so no
	// attempt is consumed and nothing is recorded as failed. Past
	// releaseConfigBound it waits no more: the attempt begins and is held
	// as failed, with nothing run (configHeld).
	configHeld := false
	if g, ok := a.backend.(releaseConfigGate); ok && rt.Rootfs() {
		err := g.releaseConfigWait(ctx, rt)
		var wait *releaseConfigWait
		switch {
		case err == nil:
			a.releaseConfigDone(rt.Host)
		case !errors.As(err, &wait):
			return "", err
		case !a.releaseConfigExpired(rt.Host, wait.err == nil):
			// A configuration the bucket could not be read for keeps
			// waiting, past the bound too: it is no evidence the
			// configuration is missing (round 1 minor).
			return "", err
		default:
			configHeld = true
		}
	}
	if a.Coordinator == nil {
		return "", replicas.ErrFenced
	}
	held, err := a.Coordinator.Acquire(ctx, identity)
	if err != nil {
		return "", err
	}
	if held == nil {
		return "", replicas.ErrFenced
	}
	// Only the term holder selects an attempt; the record's attempt still
	// wins (R9), and the writer refuses any other new ID.
	deployID, err := selectID(identity, target, old)
	if err != nil {
		return "", err
	}
	if deployID == "" || (old != nil && old.ID == deployID && (old.Incarnation != identity.Incarnation || old.Target != target)) {
		return "", replicas.ErrFenced
	}
	retryOf := ""
	if replicas.RetryRequested(old) && old.ID != deployID {
		retryOf = old.ID
	}
	// Keep coordination with the client; its existing tick renews it, and
	// an unproven command must retain its stop obligation through expiry.
	valid := func() error {
		until, err := held.SafeUntil()
		if err != nil || held.Err() != nil || !time.Now().Before(until) {
			return replicas.ErrFenced
		}
		return ctx.Err()
	}
	if err := valid(); err != nil {
		return deployID, err
	}
	revision := uint64(0)
	if old != nil {
		revision = old.Revision
	}
	term := ""
	change := func(op string) (replicas.Deploy, error) {
		c := replicas.ReleaseChange{Op: op, ID: deployID, Target: target, Revision: revision, Term: term}
		if op == "begin" {
			c.RetryOf = retryOf
		}
		d, err := a.Coordinator.ReleaseState(ctx, identity, c)
		if err == nil {
			revision = d.Revision
			term = d.Term
		}
		return d, err
	}
	if old != nil && old.Phase == "releasing" {
		// A releasing observation is never permission to execute, even when
		// this client still holds its term after a lost begin/exec response.
		closed, closeErr := a.Coordinator.ReleaseState(ctx, identity, replicas.ReleaseChange{Op: "unknown", ID: old.ID, Target: old.Target, Revision: old.Revision})
		if closeErr != nil {
			// The close did not go through, and nothing ran here. A refusal
			// means the record moved past the observed releasing attempt
			// (#511 F11), so the record decides; a lost term or answer is
			// said as such. None of these establishes the deploy's outcome.
			return a.refusedStep(ctx, rt, identity, target, deployID, closeErr)
		}
		if old.ID == deployID {
			// The record now durably holds this attempt's result as unknown.
			// When this box wrote that releasing phase and never reached the
			// exec, it knows the command did not start (#511 F11).
			if a.knownNotStarted(identity, old, old.Term) {
				a.noteClosedNotStarted(identity, old.ID, old.Term)
				return deployID, errReplicaReleaseNotStarted
			}
			return deployID, ErrReplicaReleaseUnknown
		}
		revision = closed.Revision
	}
	if old != nil && old.ID == deployID && old.Phase != "pending" {
		return deployID, ErrReplicaReleaseUnknown
	}
	if _, err := change("begin"); err != nil {
		// No release command ran. A refusal usually means the observation
		// is older than the record (the reconcile index has not yet read a
		// release that passed, #511 F11); the record's attempt decides.
		return a.refusedStep(ctx, rt, identity, target, deployID, err)
	}
	if configHeld {
		// Held as failed, with nothing run: the release never ran without
		// its configuration. An explicit retry begins a new attempt, which
		// waits again from the start.
		if _, err := change("failed"); err != nil {
			return deployID, stepError(err)
		}
		a.releaseConfigDone(rt.Host)
		return deployID, errReleaseConfigHeld
	}
	// Only this path discards stateful good-build inference. The durable
	// deploy ID, canonical target and lifetime decide whether work is due.
	rt.GoodVersion, rt.GoodDigest, rt.GoodDemand = "", "", ""
	a.mu.Lock()
	e := a.entries[rt.Host]
	owner := e
	if e == nil {
		e = &actEntry{host: rt.Host, route: rt}
	}
	a.mu.Unlock()
	gate := func() error {
		if err := valid(); err != nil {
			return err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.shuttingDown {
			return errShuttingDown
		}
		if a.fences[rt.Host] != 0 || e.retired {
			return ErrFenced
		}
		if a.entries[rt.Host] != owner {
			return errSwapSuperseded
		}
		return nil
	}
	releasing := false
	// notStarted: this box wrote releasing and knows it has not reached the
	// exec; it holds only with marks on (#511 F11).
	notStarted := false
	run := func() (bool, error) {
		if !rt.Rootfs() {
			if err := release.VerifyStaged(id); err != nil {
				return false, err
			}
			return false, gate()
		}
		return a.runReleaseAdmitted(ctx, e, rt, id, watchOf(held), gate, func() error {
			// The mark goes first, so a releasing write whose reply is lost
			// is one this box can later say it never ran.
			if a.MarkReplicaRelease != nil {
				if err := a.MarkReplicaRelease(identity, replicas.ReleaseMark{ID: deployID, Term: term}); err != nil {
					return errReplicaMarkUnsaved
				}
			}
			if _, err := change("releasing"); err != nil {
				// Before the command's exec: nothing ran (#511 F11).
				return stepError(err)
			}
			releasing = true
			if a.MarkReplicaRelease != nil {
				notStarted = true
				// Started is written just before the exec. What fails after
				// it, before the exec, reads as unknown: the safe side.
				if err := a.MarkReplicaRelease(identity, replicas.ReleaseMark{ID: deployID, Term: term, Started: true}); err != nil {
					return errReplicaMarkUnsaved
				}
				notStarted = false
			}
			return nil
		})
	}
	_, runErr := run()
	phase := "released"
	if runErr != nil {
		phase = "unknown"
		var failed *ReleaseError
		if errors.As(runErr, &failed) || errors.Is(runErr, release.ErrStagedDigestMismatch) {
			phase = "failed"
		} else if !releasing {
			return deployID, runErr
		}
	}
	if valid() != nil {
		if notStarted {
			// The record still says releasing; the next wake closes it.
			return deployID, errReplicaTermLost
		}
		return deployID, ErrReplicaReleaseUnknown
	}
	_, err = change(phase)
	if err != nil {
		// Replay the same transition: the observation carrier is frozen
		// before this attempt and cannot reveal a committed success.
		if phase == "released" {
			if _, retryErr := change(phase); retryErr == nil {
				return deployID, nil
			}
		}
		if notStarted {
			return deployID, stepError(err)
		}
		return deployID, ErrReplicaReleaseUnknown
	}
	if phase == "unknown" {
		if notStarted {
			a.noteClosedNotStarted(identity, deployID, term)
			return deployID, errReplicaReleaseNotStarted
		}
		return deployID, ErrReplicaReleaseUnknown
	}
	return deployID, runErr
}

// ReplicaReleaseBusy reports whether a release operation of host is in
// flight on this box: a release command running or not proven stopped, or
// a release step holding the host's release lock. The coordinator's tick
// asks it before it resolves anything (ReplicaRelease), so a release that
// is being driven costs the tick nothing.
func (a *Service) ReplicaReleaseBusy(host string) bool {
	if a.releaseOpen(host) {
		return true
	}
	lock, ok := a.replicaReleaseLocks.Load(host)
	if !ok {
		return false
	}
	mu := lock.(*sync.Mutex)
	if !mu.TryLock() {
		return true
	}
	mu.Unlock()
	return false
}

// ReplicaRelease drives the release of at.Build for a copy of an assigned
// instance with no process swap (#511 final wave, item 2): the
// coordinator's tick duty for a durable release intent whose initiating
// operation is gone, and for an unconsumed explicit retry. It is
// prepareStatelessRelease, the one release path, on the record's
// observation: a pending attempt is retaken (or replayed under this
// box's own term), a releasing one is closed as unknown, and a requested
// retry is consumed by a new attempt whose release runs once. It never
// starts, stops or switches a generation, so a coordinator that already
// serves the target consumes a retry without a swap; the permits that
// follow a passed release do the switching.
func (a *Service) ReplicaRelease(ctx context.Context, at Attempt) error {
	if a.Routes == nil || a.ReplicaDeployID == nil {
		return replicas.ErrFenced
	}
	rt, err := a.Routes.Get(at.Host)
	if err != nil {
		return err
	}
	if rt == nil || rt.FleetBoxes == "" || !rt.Stateless {
		return replicas.ErrFenced
	}
	id := release.StagedIdentity{Version: at.Build, StagedPath: at.StagedPath, Digest: at.Digest, Demand: at.Demand}
	if at.Declaration != nil {
		ctx = withDeclarations(ctx, *rt, []release.RuntimeSelection{*at.Declaration})
	}
	mode, err := a.storageMode(ctx, *rt, id)
	if err != nil {
		return err
	}
	if !mode.stateless || mode.digest == "" {
		return replicas.ErrFenced
	}
	observed, err := a.statelessObservation(ctx, *rt, id, mode.digest)
	if err != nil {
		return err
	}
	launch := *rt
	launch.Stateless = true
	_, err = a.prepareStatelessRelease(observed, launch, id, a.ReplicaDeployID)
	return err
}

// releaseConfigBound is how long a stateless release waits for its
// instance's config file before its attempt is held as failed (#511 drill
// 1, R20), sized against config delivery (round 1 minor): the config sync
// loop's boot pass runs a minute after the agent starts
// (configSyncBootPass; internal/host/agent.go, runConfigSync), and the
// fast-converge passes that also run config sync are at least a minute
// apart (fastConvergeSpacing; internal/host/changeindex.go). The bound is
// the boot pass plus two fast passes: three minutes. The config
// generation tick (3 s) usually writes the file within seconds.
var releaseConfigBound = configSyncBootPass + 2*fastConvergeSpacing

const (
	// configSyncBootPass is the delay of the agent's first config sync pass.
	configSyncBootPass = time.Minute
	// fastConvergeSpacing is the least spacing of two fast-converge passes.
	fastConvergeSpacing = time.Minute
	// releaseConfigStale: a wait seen again only after this long is a new
	// wait, so a clock left by a wait that ended some other way (a row
	// change, an adopted attempt) is not carried over (Fable M1). An
	// always-on copy asks every releaseConfigPace.
	releaseConfigStale = time.Minute
)

// releaseConfigClock is one host's config wait: its start and when it was
// last seen.
type releaseConfigClock struct{ since, last time.Time }

// errReleaseConfigHeld is the answer of the attempt held as failed past
// releaseConfigBound: the release command never ran. It is the attempt's
// failed release to every classifier (errReplicaReleaseFailed).
var errReleaseConfigHeld error = releaseConfigHeld{}

type releaseConfigHeld struct{}

// copy SR-4-C90
func (releaseConfigHeld) Error() string {
	return "the release did not run: this instance's configuration was not written on this box in time, so the release is held as failed. retry it once the configuration is there"
}
func (releaseConfigHeld) Unwrap() error { return errReplicaReleaseFailed }

// releaseConfigExpired notes host's config wait and reports whether it
// has lasted releaseConfigBound and may be held (holdable: the
// configuration is known to render an environment). A wait not seen for
// releaseConfigStale starts again.
func (a *Service) releaseConfigExpired(host string, holdable bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	c, ok := a.releaseConfigWaits[host]
	if !ok || now.Sub(c.last) > releaseConfigStale {
		c = releaseConfigClock{since: now}
	}
	c.last = now
	if a.releaseConfigWaits == nil {
		a.releaseConfigWaits = make(map[string]releaseConfigClock)
	}
	a.releaseConfigWaits[host] = c
	return holdable && !now.Before(c.since.Add(releaseConfigBound))
}

// releaseConfigDone ends host's config wait.
func (a *Service) releaseConfigDone(host string) {
	a.mu.Lock()
	delete(a.releaseConfigWaits, host)
	a.mu.Unlock()
}
