package provision

import (
	"encoding/json"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/registry"
)

func validateDemoRecord(rec Record) error {
	if rec.DemoClaim != nil && (rec.Demo == nil || !demobuild.ValidJobID(rec.DemoClaim.ID) || rec.DemoClaim.Generation == 0) {
		return democlaim.ErrWork
	}
	if rec.Demo == nil {
		return nil
	}
	if rec.ReplicaAssignment != nil {
		return demo.ErrPolicy
	}
	if rec.Retired {
		return demo.ValidateBinding(*rec.Demo, rec.Account, rec.App, rec.Host, rec.Demo.Lifetime, "retired")
	}
	fleet, ok := registry.FleetPlacement(rec.Region)
	if !ok || rec.FleetBox == "" || rec.FleetBoxMoved || rec.Move != nil || rec.Runtime != "" || rec.KindOrDefault() != "instance" || rec.Unit != "" || rec.Role != "" || len(rec.Replicas) != 0 || rec.Pool != "" || rec.Seed != nil || len(rec.AddrsOrDefault()) != 0 || !rec.HibernateOrDefault() {
		return demo.ErrPolicy
	}
	return demo.ValidateBinding(*rec.Demo, rec.Account, rec.App, rec.Host, rec.Demo.Lifetime, fleet)
}

// demoFixed protects identity through the common sequenced record writer.
// Ordinary read/modify/write operations must retain it, including tombstones.
func demoFixed(before, after []byte) error {
	var oldMark, newMark struct {
		Demo      *demo.Descriptor `json:"demo"`
		DemoClaim *democlaim.Hold  `json:"demo_claim"`
	}
	if err := json.Unmarshal(before, &oldMark); err != nil {
		return err
	}
	if err := json.Unmarshal(after, &newMark); err != nil {
		return err
	}
	if (oldMark.DemoClaim == nil) != (newMark.DemoClaim == nil) || (oldMark.DemoClaim != nil && *oldMark.DemoClaim != *newMark.DemoClaim) {
		return democlaim.ErrWork
	}
	if oldMark.Demo == nil && newMark.Demo == nil {
		return nil
	}
	var a, b Record
	if len(before) > 0 {
		if err := json.Unmarshal(before, &a); err != nil {
			return err
		}
	}
	if err := json.Unmarshal(after, &b); err != nil {
		return err
	}
	if a.Demo != nil {
		if b.Demo == nil || *a.Demo != *b.Demo {
			return demo.ErrPolicy
		}
		next, _, err := RecordSequence(after)
		if err != nil {
			return err
		}
		if isTombstoneOf(before, next) {
			return nil
		}
		if a.Retired || a.Account != b.Account || a.App != b.App || a.Host != b.Host || a.Region != b.Region || a.FleetBox != b.FleetBox {
			return demo.ErrPolicy
		}
	}
	return validateDemoRecord(b)
}

func stampDemoRoute(rt *registry.Route, rec Record) {
	if rec.Demo == nil {
		return
	}
	// Assigned is the assignment timestamp, not the box label. Retain the
	// label as well so serving and retirement can verify the local owner.
	rt.FleetBox = rec.FleetBox
	rt.DemoID, rt.DemoHost, rt.DemoLifetime, rt.DemoExpiresAt = rec.Demo.ID, rec.Demo.Host, rec.Demo.Lifetime, rec.Demo.ExpiresAt
}

// AssertDemoRoute is the agent's before-exec gate over the existing verified
// cache. Root independently caps every instance on a configured demo box.
func (c *PolicyCache) AssertDemoRoute(cfg demo.Config, rt registry.Route, claims bool, now time.Time) error {
	if !cfg.BoxMode() && !rt.IsDemo() {
		return nil
	}
	if !cfg.BoxMode() || claims || rt.HoldOp != "" || registry.IsHold(rt.Status) || !rt.IsDemo() || rt.Runtime != "" || rt.Kind != "instance" || rt.Unit != "" || rt.Replica || rt.Replicas != "" || rt.Seed != "" || rt.SeedSource != "" || rt.Socket != NestedSocket(rt.Host) || rt.Moved {
		return demo.ErrPolicy
	}
	fleet, ok := registry.FleetPlacement(rt.Region)
	if !ok {
		return demo.ErrPolicy
	}
	d := demo.Descriptor{ID: rt.DemoID, Host: rt.DemoHost, Lifetime: rt.DemoLifetime, ExpiresAt: rt.DemoExpiresAt}
	if err := cfg.ValidateBinding(d, rt.Account, rt.App, rt.Host, rt.DemoLifetime, fleet); err != nil {
		return err
	}
	if now.Unix() >= d.ExpiresAt || c == nil {
		return demo.ErrPolicy
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[[2]string{rt.Account, rt.App}]
	if e == nil || e.read.state != policyAbsentKnown || e.read.p == nil {
		return demo.ErrPolicy
	}
	p := e.read.p
	if p.Expired(now) || p.Revision == 0 || p.Demo == nil || *p.Demo != d || p.EgressMode != "deny-all" || p.Validate() != nil {
		return demo.ErrPolicy
	}
	return nil
}

// A record hold is always considered, including on a box without move workers.
// Removing it from the record never releases a local hold: abort must do that.
func withDemoClaimHolds(cfg ReconcileConfig) ReconcileConfig {
	prior := cfg.Hold
	cfg.Hold = func(rec Record) (string, string, bool) {
		if rec.Demo != nil && rec.DemoClaim != nil {
			return "moving", "demo-claim/" + rec.DemoClaim.ID, true
		}
		if prior != nil {
			return prior(rec)
		}
		return "", "", false
	}
	return cfg
}
