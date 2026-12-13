package console

import (
	"context"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

// writeDemoPolicy runs under the caller's app lifecycle lock (withDemoLocked).
// The policy lock, writer lease, revision log, audit and publication are the
// same ones the operator policy door uses. A retry never reduces a revision.
// announce says the policy object changed, or may have: the caller moves
// the app-policy token (bumpSerialAppPolicy, #1357) once its policy attempt
// is released, as every other policy writer does, whatever the error.
func (s *Server) writeDemoPolicy(ctx context.Context, d DemoRow, life AppLife) (announce bool, err error) {
	if s.cfg.HostClaim || !demoLifeValid(d, &life, time.Now()) {
		return false, demo.ErrPolicy
	}
	current, err := s.store.AppLife(d.AccountID, d.App)
	if err != nil {
		return false, err
	}
	if current == nil || *current != life {
		return false, demo.ErrPolicy
	}
	descriptor := demo.Descriptor{ID: d.ID, Host: d.Host, Lifetime: life.Lifetime, ExpiresAt: life.ExpiresAt}
	if err := s.cfg.Demo.ValidateBinding(descriptor, d.AccountSqid, d.App, d.Host, life.Lifetime, d.Fleet); err != nil {
		return false, err
	}
	acct, err := s.store.AccountBySqid(d.AccountSqid)
	if err != nil {
		return false, err
	}
	if acct == nil || acct.ID != d.AccountID {
		return false, demo.ErrPolicy
	}
	mu := s.policyLock(acct.ID, d.App)
	mu.Lock()
	defer mu.Unlock()
	hold, ref := s.policyWriter(ctx)
	if ref != nil {
		return false, demoPublishRefusal(ref)
	}
	base, etag, next, row, err := s.policyBase(ctx, acct, d.App, hold, true)
	if err != nil {
		return false, err
	}
	if base.Demo != nil && *base.Demo != descriptor {
		return false, demo.ErrPolicy
	}
	base.Demo = &descriptor
	base.EgressMode = "deny-all"
	base.DefaultSize = "small"
	base.EgressAllow, base.EgressNames = nil, nil
	base.Sizes = nil
	_, announce, ref = s.writePolicy(ctx, acct, d.App, "demo", hold, base, next, etag, "demo deny-all small policy", row.ProcessSizesTracked)
	if ref != nil {
		return announce, demoPublishRefusal(ref)
	}
	return announce, nil
}
