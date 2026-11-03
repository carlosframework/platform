package console

import (
	"context"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

// writeDemoPolicy runs under the caller's app lifecycle lock (withDemoLocked).
// The policy lock, writer lease, revision log, audit and publication are the
// same ones the operator policy door uses. A retry never reduces a revision.
func (s *Server) writeDemoPolicy(ctx context.Context, d DemoRow, life AppLife) error {
	if s.cfg.HostClaim || !demoLifeValid(d, &life, time.Now()) {
		return demo.ErrPolicy
	}
	current, err := s.store.AppLife(d.AccountID, d.App)
	if err != nil {
		return err
	}
	if current == nil || *current != life {
		return demo.ErrPolicy
	}
	descriptor := demo.Descriptor{ID: d.ID, Host: d.Host, Lifetime: life.Lifetime, ExpiresAt: life.ExpiresAt}
	if err := s.cfg.Demo.ValidateBinding(descriptor, d.AccountSqid, d.App, d.Host, life.Lifetime, d.Fleet); err != nil {
		return err
	}
	acct, err := s.store.AccountBySqid(d.AccountSqid)
	if err != nil {
		return err
	}
	if acct == nil || acct.ID != d.AccountID {
		return demo.ErrPolicy
	}
	mu := s.policyLock(acct.ID, d.App)
	mu.Lock()
	defer mu.Unlock()
	hold, ref := s.policyWriter(ctx)
	if ref != nil {
		return fmt.Errorf("%w: writer lease: %s", demo.ErrPolicy, ref.Msg)
	}
	base, etag, next, _, err := s.policyBase(ctx, acct, d.App, hold, true)
	if err != nil {
		return err
	}
	if base.Demo != nil && *base.Demo != descriptor {
		return demo.ErrPolicy
	}
	base.Demo = &descriptor
	base.EgressMode = "deny-all"
	base.DefaultSize = "small"
	base.EgressAllow = nil
	base.Sizes = nil
	_, ref = s.writePolicy(ctx, acct, d.App, "demo", hold, base, next, etag, "demo deny-all small policy")
	if ref != nil {
		return fmt.Errorf("%w: policy write: %s", demo.ErrPolicy, ref.Msg)
	}
	return nil
}
