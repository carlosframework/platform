package rollout

import (
	"context"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// appKey names one app: one scheduler per (account, app) per box (spec §6.1).
type appKey struct{ acct, app string }

// AppPolicy is the app's swap policy as this box applies it (spec §4.1).
type AppPolicy struct {
	Swap        activator.SwapMode
	Concurrency int
}

// DefaultPolicy is §4.1's defaults: overlap, one swap at a time.
func DefaultPolicy() AppPolicy {
	return AppPolicy{Swap: activator.ModeOverlap, Concurrency: 1}
}

// PolicyFromManifest reads the policy keys of an app's default bundle. A nil
// manifest (never configured) is the defaults. A swap value this binary does
// not know is hold: missing or unverifiable policy never permits an overlap
// (spec §4.2).
func PolicyFromManifest(m *appconfig.Manifest) AppPolicy {
	p := DefaultPolicy()
	if m == nil {
		return p
	}
	switch m.Swap {
	case "", appconfig.SwapOverlap:
	default:
		p.Swap = activator.ModeHold
	}
	if m.SwapConcurrency >= 1 {
		p.Concurrency = m.SwapConcurrency
	}
	return p
}

// AttemptMode is an adoption attempt's mode (spec §4.2): hold if the app
// policy or the build's canonical demand says hold. Any demand other than ""
// is read as hold, so a future demand value cannot become an overlap here.
func AttemptMode(p AppPolicy, demand string) activator.SwapMode {
	if p.Swap == activator.ModeHold || demand != "" {
		return activator.ModeHold
	}
	return activator.ModeOverlap
}

// RecoveryMode is a recovery attempt's mode (spec §4.2): the RETAINED release
// demand, with the CURRENT app policy, so an app switched to hold after a
// build passed still gets hold on its restarts and config changes.
func RecoveryMode(p AppPolicy, retained string) activator.SwapMode {
	return AttemptMode(p, retained)
}

type policyEntry struct {
	p  AppPolicy
	at time.Time
}

// policyCache reads each app's policy at most once per ttl. A failed read
// keeps the last value it had; an app whose policy this box has never read
// gets hold, because a guess of overlap could run a migration beside a build
// that cannot share the database.
type policyCache struct {
	load func(ctx context.Context, acct, app string) (*appconfig.Manifest, error)
	ttl  time.Duration
	now  func() time.Time
	mu   sync.Mutex
	m    map[appKey]policyEntry
}

func (c *policyCache) get(ctx context.Context, acct, app string) AppPolicy {
	k := appKey{acct, app}
	c.mu.Lock()
	e, seen := c.m[k]
	c.mu.Unlock()
	if seen && c.now().Sub(e.at) < c.ttl {
		return e.p
	}
	m, err := c.load(ctx, acct, app)
	if err != nil {
		if seen {
			return e.p
		}
		return AppPolicy{Swap: activator.ModeHold, Concurrency: 1}
	}
	p := PolicyFromManifest(m)
	c.mu.Lock()
	c.m[k] = policyEntry{p: p, at: c.now()}
	c.mu.Unlock()
	return p
}

// Managed reports whether rt is an activator-managed exec route this
// scheduler moves: a hibernating exec instance or a native sidecar of a known
// app. Named-unit routes keep root's adoption and its privileged restart
// (spec §13), unit-backed routes belong to systemd, and platform routes are
// never adopted.
func Managed(rt registry.Route) bool {
	if rt.Unit != "" || rt.Backing == registry.BackingUnit {
		return false
	}
	if rt.IsSidecar() {
		return release.SidecarAdoptable(rt)
	}
	return release.Adoptable(rt) && rt.Hibernate
}
