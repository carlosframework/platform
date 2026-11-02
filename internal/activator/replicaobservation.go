package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// RecordFacts carries the lifetime and replica state from the same record read.
// It is an observation, never coordinator authority.
type RecordFacts struct {
	provision.LifetimeEntry
	Identity      replicas.Identity
	Coordinator   *replicas.Coordinator
	ReplicaDeploy *replicas.Deploy
}

func RecordFactsOf(rec provision.Record) (RecordFacts, error) {
	entry, err := provision.LifetimeEntryOf(rec)
	if err != nil {
		return RecordFacts{}, err
	}
	return RecordFacts{LifetimeEntry: entry,
		Identity:    replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: entry.ID},
		Coordinator: rec.Coordinator, ReplicaDeploy: rec.ReplicaDeploy}, nil
}

type replicaObservationKey struct{}
type replicaObservation struct {
	record    RecordFacts
	target    replicas.Build
	stateless bool
}

// WithReplicaReleaseObservation carries the wake/planner's existing record and
// canonical manifest observations into PrepareStatelessRelease. Callers pass the
// verdict and digest from release.CanonicalStatelessDigest; errors must refuse
// preparation. No observation is retained between attempts or read from a store.
func WithReplicaReleaseObservation(ctx context.Context, record RecordFacts, target replicas.Build, stateless bool) context.Context {
	// Freeze the pointed-to record state for this attempt.
	if record.Coordinator != nil {
		c := *record.Coordinator
		record.Coordinator = &c
	}
	if record.ReplicaDeploy != nil {
		d := *record.ReplicaDeploy
		record.ReplicaDeploy = &d
	}
	return context.WithValue(ctx, replicaObservationKey{}, replicaObservation{record, target, stateless})
}

// ObservedReplicaRelease is the production Service callback. An absent or
// incomplete carrier refuses execution rather than performing another read.
func ObservedReplicaRelease(ctx context.Context, rt registry.Route) (replicas.Identity, replicas.Build, *replicas.Deploy, error) {
	o, ok := ctx.Value(replicaObservationKey{}).(replicaObservation)
	id := o.record.Identity
	if !ok || ctx.Err() != nil || !o.stateless || id.Account != rt.Account || id.App != rt.App || id.Host != rt.Host ||
		id.Account == "" || id.App == "" || id.Host == "" || id.Incarnation == "" || id.Incarnation != o.record.ID ||
		o.target.Version == "" || o.target.Digest == "" {
		return replicas.Identity{}, replicas.Build{}, nil, replicas.ErrFenced
	}
	var deploy *replicas.Deploy
	if o.record.ReplicaDeploy != nil {
		d := *o.record.ReplicaDeploy
		if d.Incarnation != id.Incarnation {
			return replicas.Identity{}, replicas.Build{}, nil, replicas.ErrFenced
		}
		deploy = &d
	}
	return id, o.target, deploy, nil
}
