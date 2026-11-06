package console

import (
	"context"
	"crypto/ed25519"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/release"
)

type demoClaimAdmissionCache struct {
	demoAdmissionCache
	failures      string
	prerequisites string
}

type demoClaimGates []string

func (g *demoClaimGates) check(name string, ready bool) {
	if !ready {
		*g = append(*g, name)
	}
}

func (g demoClaimGates) names() string {
	g = slices.Clone(g)
	slices.Sort(g)
	return strings.Join(slices.Compact(g), ",")
}

func (g demoClaimGates) err() error {
	if len(g) != 0 {
		return errors.New(demoClaimUnavailable)
	}
	return nil
}

// Older writers do not declare pool membership, so they still count.
func demoClaimEdge(f edgesFilePlacementView) bool {
	return f.ServesSharedPool == nil || *f.ServesSharedPool
}

// Readiness shares one bounded verdict across callers, including failures.
// Switching off bypasses the cache and performs no deployment reads.
func (s *Server) demoClaimReady(ctx context.Context) error {
	refuse := func() error { return errors.New(demoClaimUnavailable) }
	if !s.cfg.Demo.ClaimEnabled {
		return refuse()
	}
	c := &s.demoClaimAdmission
	c.mu.Lock()
	defer c.mu.Unlock()
	var gates demoClaimGates
	gates.check("demo-enabled", s.cfg.Demo.Enabled)
	gates.check("host-claim", !s.cfg.HostClaim)
	gates.check("claim-gated", s.store == nil || !s.store.claimGated())
	prerequisites := gates.names()
	if c.checked && prerequisites == c.prerequisites && time.Now().Before(c.expiresAt) {
		return c.err
	}
	err := gates.err()
	if err == nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		gates, err = s.demoClaimReadinessGates(ctx)
	}
	failures := gates.names()
	if failures != c.failures {
		if failures == "" {
			log.Printf("console: demo claim readiness: ready")
		} else {
			log.Printf("console: demo claim readiness: refusing: %s", failures)
		}
	}
	c.failures = failures
	c.prerequisites = prerequisites
	c.err = err
	c.checked = true
	c.expiresAt = time.Now().Add(demoAdmissionTTL)
	return c.err
}

func (s *Server) checkDemoClaimReady(ctx context.Context) error {
	_, err := s.demoClaimReadinessGates(ctx)
	return err
}

func (s *Server) demoClaimReadinessGates(ctx context.Context) (demoClaimGates, error) {
	var gates demoClaimGates
	// Readiness means the browser Keymail path can complete. Email-code starts
	// are refused per request when no mailer is ready.
	gates.check("keymail", s.km != nil && s.km.Host() != "")
	gates.check("apps-domain", s.cfg.AppsDomain != "")
	gates.check("signing-key", len(s.cfg.Key) == ed25519.PrivateKeySize)
	gates.check("release-pub", len(s.cfg.ReleasePub) == ed25519.PublicKeySize)
	gates.check("releases", s.cfg.Releases != nil)
	gates.check("seed-data", s.cfg.SeedData != nil)
	gates.check("leftover-check", s.leftoverCheckApplies(s.cfg.Region, ""))
	if s.cfg.SeedData != nil {
		_, ok := s.cfg.SeedData.(release.PutStreamer)
		gates.check("seed-stream", ok)
	}
	// Delivery uses the existing shared watch. Reading its index checks access
	// without mutating control state or adding a watch per claim or per box.
	gates.check("record-watch", s.recordView != nil && s.recordView.Watch() != nil)
	if s.cfg.Releases != nil {
		_, tag, err := release.ReadChangeIndex(ctx, s.cfg.Releases)
		gates.check("change-index", err == nil && tag != "")
	}
	found := false
	for _, p := range s.demoEligiblePeers() {
		if p.ready.ClaimCapability == democlaim.Capability && p.ready.MovedCapability == democlaim.MovedCapability {
			found = true
			break
		}
	}
	gates.check("worker-peer", found)
	gates.check("publish", s.demoPublishReady(ctx, "") == nil)
	gates = append(gates, s.demoClaimSeedGates(ctx, s.cfg.Region)...)
	if s.cfg.Releases != nil {
		moved, _ := s.demoClaimMovedGates(ctx)
		gates = append(gates, moved...)
	}
	if err := gates.err(); err != nil {
		gates.check("context", ctx.Err() == nil)
		return gates, err
	}
	gates.check("context", ctx.Err() == nil)
	return gates, ctx.Err()
}
