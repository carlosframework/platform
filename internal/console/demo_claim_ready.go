package console

import (
	"context"
	"crypto/ed25519"
	"errors"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/release"
)

// Older writers do not declare pool membership, so they still count.
func demoClaimEdge(f edgesFilePlacementView) bool {
	return f.ServesSharedPool == nil || *f.ServesSharedPool
}

// Readiness shares one bounded verdict across callers, including failures.
// Switching off bypasses the cache and performs no deployment reads.
func (s *Server) demoClaimReady(ctx context.Context) error {
	refuse := func() error { return errors.New(demoClaimUnavailable) }
	if !s.cfg.Demo.ClaimEnabled || !s.cfg.Demo.Enabled || s.cfg.HostClaim || s.store.claimGated() {
		return refuse()
	}
	c := &s.demoClaimAdmission
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.checked && time.Now().Before(c.expiresAt) {
		return c.err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	c.err = s.checkDemoClaimReady(ctx)
	c.checked = true
	c.expiresAt = time.Now().Add(demoAdmissionTTL)
	return c.err
}

func (s *Server) checkDemoClaimReady(ctx context.Context) error {
	refuse := func() error { return errors.New(demoClaimUnavailable) }
	// Readiness means the browser Keymail path can complete. Email-code starts
	// are refused per request when no mailer is ready.
	if s.km == nil || s.km.Host() == "" || s.cfg.AppsDomain == "" ||
		len(s.cfg.Key) != ed25519.PrivateKeySize || len(s.cfg.ReleasePub) != ed25519.PublicKeySize ||
		s.cfg.Releases == nil || s.cfg.SeedData == nil || !s.leftoverCheckApplies(s.cfg.Region, "") {
		return refuse()
	}
	if _, ok := s.cfg.SeedData.(release.PutStreamer); !ok {
		return refuse()
	}
	// Delivery uses the existing shared watch. Reading its index checks access
	// without mutating control state or adding a watch per claim or per box.
	if s.recordView == nil || s.recordView.Watch() == nil {
		return refuse()
	}
	if _, tag, err := release.ReadChangeIndex(ctx, s.cfg.Releases); err != nil || tag == "" {
		return refuse()
	}
	found := false
	for _, p := range s.demoEligiblePeers() {
		if p.ready.ClaimCapability == democlaim.Capability && p.ready.MovedCapability == democlaim.MovedCapability {
			found = true
			break
		}
	}
	if !found {
		return refuse()
	}
	if err := s.demoPublishReady(ctx, ""); err != nil {
		return refuse()
	}
	if err := s.demoClaimSeedReady(ctx, s.cfg.Region); err != nil {
		return refuse()
	}
	if err := s.demoClaimMovedReady(ctx); err != nil {
		return refuse()
	}
	return ctx.Err()
}
