package activator

import (
	"context"
	"log"
)

// A wake whose storage generation take lost a conditional write runs
// again, once (spec 2026-11-12 §4 step 5, §7).

// doWakeRetryingTake is doWake's first wake: doWakeOnce, and retryTake
// when its generation take raced (takeRaced).
func (a *Service) doWakeRetryingTake(ctx context.Context, e *actEntry) (*wokenInstance, error) {
	w, err := a.doWakeOnce(ctx, e)
	if takeRaced(err) {
		w, err = a.retryTake(ctx, e, w, err)
	}
	return w, err
}

// retryTake is the one retry of a wake whose storage generation take lost
// a conditional write (spec §4 step 5, §7): head.json moved under its
// switch, or the files manifest under its fence. It runs the wake again
// from the acquire, once, only when the failed wake started nothing (its
// restore failed before any spawn) and gave its lease back, as the
// wakeModeChange retry requires; otherwise the failure stands.
func (a *Service) retryTake(ctx context.Context, e *actEntry, w *wokenInstance, err error) (*wokenInstance, error) {
	if w == nil || w.proc != nil || w.pend != 0 || w.stopOutcome == nil || !w.stopOutcome.leaseReleased {
		return w, err
	}
	a.mu.Lock()
	unproven := a.unprovenWakes[e.host] != nil || len(a.straySidecars[e.host]) > 0 || a.releaseOps[e.host] != nil
	a.mu.Unlock()
	if unproven {
		return w, err
	}
	log.Printf("activator: %s: %v; the lease is back, retrying the wake once", e.host, err)
	return a.doWakeOnce(ctx, e)
}
