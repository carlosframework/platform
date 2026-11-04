package activator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

var errReplicaReleaseFailed = fmt.Errorf("release: %w", errReleaseNotPassed)
var errReplicaReleaseUnknown = fmt.Errorf("release: %w", ErrReplicaReleaseUnknown)

func (a *Service) PrepareStatelessRelease(ctx context.Context, rt registry.Route, id release.StagedIdentity, deployID string) error {
	ctx, end := a.attemptCtx(ctx)
	defer end()
	lock, _ := a.replicaReleaseLocks.LoadOrStore(rt.Host, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	if !mu.TryLock() {
		return errSwapBusy
	}
	defer mu.Unlock()
	if a.ObserveReplicaRelease == nil || deployID == "" {
		return replicas.ErrFenced
	}
	identity, target, old, err := a.ObserveReplicaRelease(ctx, rt)
	if err != nil {
		return err
	}
	if identity.Account != rt.Account || identity.App != rt.App || identity.Host != rt.Host || identity.Incarnation == "" || target.Version != id.Version || target.Digest == "" {
		return replicas.ErrFenced
	}
	matches := func(d *replicas.Deploy) bool {
		return d != nil && d.ID == deployID && d.Incarnation == identity.Incarnation && d.Target == target
	}
	if old != nil && old.ID == deployID {
		if !matches(old) {
			return replicas.ErrFenced
		}
		if old.Phase == "released" {
			if escrow, ok := a.backend.(statelessEscrowInitializer); ok {
				return escrow.prepareStatelessEscrow(ctx, rt, identity)
			}
			return nil
		}
		if old.Phase == "unknown" {
			return errReplicaReleaseUnknown
		}
		if old.Phase == "failed" {
			return errReplicaReleaseFailed
		}
	}
	if a.releaseOpen(rt.Host) {
		return ErrReplicaReleaseUnknown
	}
	if a.Coordinator == nil {
		return replicas.ErrFenced
	}
	held, err := a.Coordinator.Acquire(ctx, identity)
	if err != nil {
		return err
	}
	if held == nil {
		return replicas.ErrFenced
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
		return err
	}
	revision := uint64(0)
	if old != nil {
		revision = old.Revision
	}
	term := ""
	change := func(op string) (replicas.Deploy, error) {
		d, err := a.Coordinator.ReleaseState(ctx, identity, replicas.ReleaseChange{Op: op, ID: deployID, Target: target, Revision: revision, Term: term})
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
		if closeErr != nil || old.ID == deployID {
			return ErrReplicaReleaseUnknown
		}
		revision = closed.Revision
	}
	if old != nil && old.ID == deployID && old.Phase != "pending" {
		return ErrReplicaReleaseUnknown
	}
	if _, err := change("begin"); err != nil {
		return ErrReplicaReleaseUnknown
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
	run := func() (bool, error) {
		if !rt.Rootfs() {
			if err := release.VerifyStaged(id); err != nil {
				return false, err
			}
			return false, gate()
		}
		return a.runReleaseAdmitted(ctx, e, rt, id, watchOf(held), gate, func() error {
			if _, err := change("releasing"); err != nil {
				return ErrReplicaReleaseUnknown
			}
			releasing = true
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
			return runErr
		}
	}
	if valid() != nil {
		return ErrReplicaReleaseUnknown
	}
	_, err = change(phase)
	if err != nil {
		// Replay the same transition: the observation carrier is frozen
		// before this attempt and cannot reveal a committed success.
		if phase == "released" {
			if _, retryErr := change(phase); retryErr == nil {
				return nil
			}
		}
		return ErrReplicaReleaseUnknown
	}
	if phase == "unknown" {
		return ErrReplicaReleaseUnknown
	}
	return runErr
}
