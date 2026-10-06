package hostbox

import (
	"context"
	"errors"
	"sort"

	"github.com/carlosframework/platform/internal/park"
)

// LeaseSet resolves every lock which can write a retirement scope. Production
// must include the replica location and any moves staging location able to
// write it; returning an empty set is a refusal, not permission.
type LeaseSet func(context.Context, string, string) ([]string, error)

// AggregateLeases adapts a renewing lease implementation to park.Leases.
// Constituents are acquired in lexical order so competing workers cannot
// deadlock by discovering the same set in a different order.
type AggregateLeases struct {
	Leases  park.Leases
	Resolve LeaseSet
}

func (a AggregateLeases) Acquire(ctx context.Context, bucket, scope string) (park.HeldLease, error) {
	if ctx == nil || a.Leases == nil || a.Resolve == nil || bucket == "" || scope == "" {
		return nil, ErrUnsupported
	}
	names, err := a.Resolve(ctx, bucket, scope)
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	uniq := names[:0]
	hasScope := false
	for _, name := range names {
		if name == "" {
			return nil, ErrUnsupported
		}
		if len(uniq) == 0 || uniq[len(uniq)-1] != name {
			uniq = append(uniq, name)
		}
		if name == scope {
			hasScope = true
		}
	}
	if len(uniq) == 0 || !hasScope {
		return nil, ErrUnsupported
	}
	held := &aggregateHeld{}
	for _, name := range uniq {
		h, acquireErr := a.Leases.Acquire(ctx, bucket, name)
		if acquireErr != nil {
			return nil, errors.Join(acquireErr, held.releaseAndClose(ctx))
		}
		if h == nil {
			return nil, errors.Join(ErrUnsupported, held.releaseAndClose(ctx))
		}
		held.leases = append(held.leases, h)
	}
	return held, nil
}

type aggregateHeld struct {
	leases []park.HeldLease
	closed bool
}

func (h *aggregateHeld) Check(ctx context.Context) error {
	if h == nil || h.closed || len(h.leases) == 0 {
		return ErrChanged
	}
	var errs []error
	for _, lease := range h.leases {
		errs = append(errs, lease.Check(ctx))
	}
	return errors.Join(errs...)
}

func (h *aggregateHeld) Release(ctx context.Context) error {
	if h == nil || h.closed || len(h.leases) == 0 {
		return ErrChanged
	}
	var errs []error
	for i := len(h.leases) - 1; i >= 0; i-- {
		errs = append(errs, h.leases[i].Release(ctx))
	}
	return errors.Join(errs...)
}

func (h *aggregateHeld) Close() {
	if h == nil || h.closed {
		return
	}
	h.closed = true
	for i := len(h.leases) - 1; i >= 0; i-- {
		h.leases[i].Close()
	}
}

func (h *aggregateHeld) releaseAndClose(ctx context.Context) error {
	var errs []error
	for i := len(h.leases) - 1; i >= 0; i-- {
		errs = append(errs, h.leases[i].Release(ctx))
		h.leases[i].Close()
	}
	h.closed = true
	return errors.Join(errs...)
}
