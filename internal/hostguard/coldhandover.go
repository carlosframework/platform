package hostguard

import (
	"context"
	"github.com/carlosframework/platform/internal/hostclaim"
)

func (g Guard) BeginColdHandover(ctx context.Context, prior, barrier FenceTarget, check func(*hostclaim.Claim) error) error {
	return g.locked(ctx, prior.Host, func(d *recordDir) error {
		if prior.validate(prior.Host) != nil || barrier.validate(prior.Host) != nil || prior.Host != barrier.Host || prior.Incarnation != barrier.Incarnation || barrier.Stamp <= prior.Stamp || barrier.Session <= prior.Session || barrier.Stamp != barrier.Session || check == nil {
			return ErrInvalidInput
		}
		claim, err := g.fresh(ctx, prior.Host)
		if err != nil {
			return err
		}
		if err = check(claim); err != nil {
			return err
		}
		if !barrier.matchesSession(claim, Captured{Incarnation: barrier.Incarnation, Stamp: barrier.Stamp}) {
			return ErrFenceTarget
		}
		r, err := d.read(prior.Host)
		if err != nil {
			return err
		}
		found := false
		for _, receipt := range r.FenceJournal {
			if receipt.Target == prior {
				found = true
			}
		}
		if !found {
			return ErrNoFenceReceipt
		}
		if r.ActiveFence != nil && *r.ActiveFence == barrier {
			return d.sync(prior.Host)
		}
		if r.Incarnation != prior.Incarnation || (r.ActiveStamp != 0 && r.ActiveStamp != prior.Stamp) {
			return ErrStampMismatch
		}
		if r.ActiveFence != nil && *r.ActiveFence != prior {
			return ErrFenceActive
		}
		copied := barrier
		r.ActiveFence = &copied
		return d.write(r)
	})
}
func (g Guard) CompleteColdHandover(ctx context.Context, barrier FenceTarget, alreadyComplete bool, check func(*hostclaim.Claim) error, fn func() error) error {
	return g.locked(ctx, barrier.Host, func(d *recordDir) error {
		claim, err := g.fresh(ctx, barrier.Host)
		if err != nil {
			return err
		}
		if check == nil || fn == nil {
			return ErrInvalidInput
		}
		if err = check(claim); err != nil {
			return err
		}
		r, err := d.read(barrier.Host)
		if err != nil {
			return err
		}
		if alreadyComplete && r.Incarnation == barrier.Incarnation && r.ActiveStamp == barrier.Stamp && r.ActiveFence == nil {
			return d.sync(barrier.Host)
		}
		if r.ActiveFence == nil || *r.ActiveFence != barrier || r.Incarnation != barrier.Incarnation {
			return ErrFenceTarget
		}
		if err = fn(); err != nil {
			return err
		}
		if r.ActiveStamp != barrier.Stamp {
			r.retire()
			r.ActiveStamp = barrier.Stamp
		}
		r.ActiveFence = nil
		return d.write(r)
	})
}

func (g Guard) CompletedColdPredecessor(ctx context.Context, host string, captured Captured, session uint64, op, phase string) (FenceReceipt, error) {
	var found FenceReceipt
	err := g.locked(ctx, host, func(d *recordDir) error {
		r, err := d.read(host)
		if err != nil {
			return err
		}
		for _, receipt := range r.FenceJournal {
			t := receipt.Target
			if t.Host == host && t.Incarnation == captured.Incarnation && t.Stamp == captured.Stamp && t.Session == session && t.Op == op && t.Phase == phase {
				if found.Target.FenceID != "" && found.Target != t {
					return ErrFenceTarget
				}
				found = receipt
			}
		}
		if found.Target.FenceID == "" {
			return ErrNoFenceReceipt
		}
		return nil
	})
	return found, err
}
