package lease

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/termfence"
)

// TerminationProofAdapter is shared by visitor, due and finalizer acquires.
// Resolve uses verified immutable box records; Lifetime reads the authoritative
// host lifetime for this bucket/prefix. Neither callback can grant a take.
type TerminationProofAdapter struct {
	Cache     *termfence.ProofCache
	Confirmer *termfence.Confirmer
	Resolve   func(context.Context, string, string) (termfence.ProofIdentity, error)
	Lifetime  func(context.Context, string, string, string) (string, error)
	Observe   func(string, bool, error)
}
type terminationProofKey struct{}

func WithTerminationProof(ctx context.Context, p *TerminationProofAdapter) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, terminationProofKey{}, p)
}
func bindTerminationProof(ctx context.Context, client *s3.Client, bucket, prefix, region string, base hafresh.Marker, self hafresh.Self, v hafresh.View, p hafresh.Proofs) hafresh.Proofs {
	adapter, enabled := ctx.Value(terminationProofKey{}).(*TerminationProofAdapter)
	if !enabled {
		return p
	}
	// The closure belongs to this classification round. DecideAcquire invokes it
	// only for an expired foreign owner. A CAS retry gets a fresh closure.
	fallback := p.OwnerTerminated
	p.OwnerTerminated = func(iid string) (gone bool, result error) {
		defer func() {
			if adapter != nil && adapter.Observe != nil {
				adapter.Observe(iid, gone, result)
			}
		}()
		owner, ok := hafresh.ParseOwner(v.Lock.Owner)
		if !ok || !owner.HA || owner.IID != iid || iid == self.IID || v.Absent || v.Lock.Release != nil || base.Lifetime == "" || region != self.Region || adapter == nil || adapter.Cache == nil || adapter.Resolve == nil || adapter.Lifetime == nil {
			return false, termfence.ErrTerminationProof
		}
		var observedLifetime string
		currentLifetime := func() (bool, error) {
			lifetime, err := adapter.Lifetime(ctx, bucket, prefix, region)
			if err != nil {
				return false, err
			}
			observedLifetime = lifetime
			if lifetime != base.Lifetime {
				return false, termfence.ErrTerminationProof
			}
			return true, nil
		}
		if ok, err := currentLifetime(); !ok || err != nil {
			return false, err
		}
		binding, err := adapter.Resolve(ctx, owner.Ref, iid)
		if err != nil {
			if errors.Is(err, termfence.ErrProofUnbound) && fallback != nil {
				gone, err := fallback(iid)
				if !gone || err != nil {
					return false, err
				}
				return currentLifetime()
			}
			return false, err
		}
		e := binding.Evidence()
		if !TerminationAcquireBindingValid(v, self, e, bucket, binding.Bucket(), region, base.Lifetime, observedLifetime) {
			return false, termfence.ErrTerminationProof
		}
		notify := func() (bool, error) {
			if adapter.Confirmer != nil && adapter.Confirmer.OnConfirmed != nil {
				if err := adapter.Confirmer.OnConfirmed(ctx, iid); err != nil {
					return false, err
				}
			}
			return currentLifetime()
		}
		_, found, readErr := adapter.Cache.Load(ctx, termfence.NewProofStore(client), binding)
		if found && readErr == nil {
			return notify()
		}
		if adapter.Confirmer == nil {
			return false, readErr
		}
		_, err = adapter.Confirmer.PersistTermination(ctx, termfence.NewProofStore(client), binding, self.Ref, adapter.Cache)
		if err != nil {
			return false, errors.Join(readErr, err)
		}
		return notify()
	}
	return p
}

func TerminationAcquireBindingValid(v hafresh.View, self hafresh.Self, e boxid.Evidence, bucket, proofBucket, region, lifetime, currentLifetime string) bool {
	o, ok := hafresh.ParseOwner(v.Lock.Owner)
	return ok && o.HA && !v.Absent && v.Lock.Release == nil && o.IID != "" && o.IID != self.IID &&
		lifetime != "" && lifetime == currentLifetime && region == self.Region &&
		e.Box == o.Ref && e.Cloud.InstanceID == o.IID && e.Cloud.Account == self.Account && e.Cloud.Region == region && proofBucket == bucket
}
