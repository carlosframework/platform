package activator

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// holdsEscrowAuthority separates publication from the serving lifetime.
// Stateless callers carry the selected generation's verified mode.
func (b *ExecBackend) holdsEscrowAuthority(rt registry.Route) bool {
	if !rt.Stateless {
		return b.holdsLease(rt.Host)
	}
	a := b.coordinationAuthority(rt.Host)
	if a == nil || a.Err() != nil {
		return false
	}
	select {
	case <-a.Lost():
		return false
	default:
		return true
	}
}

// followerEscrowEnv reads the published trio without opening a publisher.
// Local files can supply editable env values, but never different secrets.
func (b *ExecBackend) followerEscrowEnv(ctx context.Context, rt registry.Route) (map[string]string, instancekey.Layer, error) {
	refuse := func(err error) (map[string]string, instancekey.Layer, error) {
		return nil, instancekey.LayerNone, fmt.Errorf("%w: %w", errStatelessSecretsWaiting, err)
	}
	if err := b.escrowReady(rt); err != nil {
		return refuse(err)
	}
	if err := b.escrowConflict(rt.Host); err != nil {
		return refuse(err)
	}
	m, found, err := b.bucketManifest(ctx, rt, false)
	if err != nil {
		return refuse(err)
	}
	if !found {
		return refuse(ErrEscrowNotReady)
	}
	p := b.pathsFor(rt)
	lay, ok := pubLayout(p.layout)
	if !ok {
		return refuse(ErrEscrowNotReady)
	}
	seal, err := b.sealerFor(rt)
	if err != nil {
		return refuse(err)
	}
	var reads []escrowRead
	// Every member must be published and readable, even if it exists
	// locally, or recorded absent by the coordinator (R21b): a copy joins
	// with exactly what exists. A listed item that cannot be read refuses.
	if !escrowComplete(m, lay, rt.Host) {
		return refuse(ErrEscrowNotReady)
	}
	for _, rel := range pubclass.SealedRels(lay, rt.Host) {
		if _, ok := m.Platform[rel.Item()]; !ok {
			continue
		}
		if _, err := hostfiles.ReadSealed(ctx, b.FilesStore, b.filesPrefix(rt.Host), m, rel.Item(), nil, seal); err != nil {
			return refuse(err)
		}
	}
	if err := b.restoreEscrowIfMissing(ctx, rt, p); err != nil {
		return refuse(err)
	}
	c, err := b.captureLaunchEnv(rt)
	if err != nil {
		return refuse(err)
	}
	for _, rel := range pubclass.SealedRels(lay, rt.Host) {
		if _, ok := m.Platform[rel.Item()]; !ok {
			continue // recorded absent: nothing to hold the local copy to
		}
		plain := c.own
		if rel.Item() != hostfiles.SealedEnvItem {
			plain, err = instancefs.ReadBeneathLimit(p.dataDir, filepath.FromSlash(rel.Rel()), haEnvReadLimit)
			if err != nil {
				return refuse(err)
			}
		}
		reads = append(reads, escrowRead{rel: rel, plain: plain, stage: true})
	}
	diverged, err := b.escrowDivergence(ctx, rt, m, reads, seal)
	if err != nil {
		return refuse(err)
	}
	if len(diverged) > 0 {
		return refuse(b.escrowConflictFound(rt, p, diverged))
	}
	return c.env, c.layer, nil
}

type statelessEscrowInitializer interface {
	prepareStatelessEscrow(context.Context, registry.Route, replicas.Identity) error
}

func (b *SplitBackend) prepareStatelessEscrow(ctx context.Context, rt registry.Route, id replicas.Identity) error {
	if escrow, ok := b.pick(rt).(statelessEscrowInitializer); ok {
		return escrow.prepareStatelessEscrow(ctx, rt, id)
	}
	return replicas.ErrFenced
}

// prepareStatelessEscrow recovers initialization after a released deploy's
// first publish failed and its agent restarted. Acquisition uses the existing
// assignment/lifetime-checked coordinator adapter and its RetryAt cache.
// A published trio leaves the box a follower; launch preparation still checks
// and restores its bytes. Nothing here mints, publishes or reruns release.
func (b *ExecBackend) prepareStatelessEscrow(ctx context.Context, rt registry.Route, id replicas.Identity) error {
	refuse := func(err error) error { return fmt.Errorf("%w: %w", errStatelessSecretsWaiting, err) }
	if !rt.Stateless || id.Account != rt.Account || id.App != rt.App || id.Host != rt.Host || id.Incarnation == "" {
		return refuse(replicas.ErrFenced)
	}
	if b.Coordination != nil && b.Coordination.Held(id) != nil {
		return nil
	}
	if err := b.escrowReady(rt); err != nil {
		return refuse(err)
	}
	if err := b.escrowConflict(rt.Host); err != nil {
		return refuse(err)
	}
	lay, ok := pubLayout(b.pathsFor(rt).layout)
	if !ok {
		return refuse(ErrEscrowNotReady)
	}
	m, found, err := hostfiles.Load(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		return refuse(err)
	}
	if found && escrowComplete(m, lay, rt.Host) {
		return nil
	}
	if b.Coordination == nil {
		return refuse(replicas.ErrFenced)
	}
	held, err := b.Coordination.Acquire(ctx, id)
	if err != nil {
		return refuse(err)
	}
	if held == nil {
		return refuse(replicas.ErrFenced)
	}
	if err := held.Err(); err != nil {
		return refuse(err)
	}
	return nil
}
