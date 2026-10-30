package edge

import (
	"context"
	"net/http"
	"net/netip"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// planThrottleBucket is the one client key of an account's throttle bucket:
// the bucket is the account's, whoever is asking.
var planThrottleBucket = netip.MustParsePrefix("0.0.0.0/0")

// SetPlanThrottleFor installs the plan throttle hook (plans 4c): whether a
// route's account is slowed down for the rest of the month, and why
// (internal/host's planThrottleFor). nil, the default and every box without
// a plan catalog, throttles nothing. Safe to call while serving.
func (e *Edge) SetPlanThrottleFor(f func(registry.Route) (plans.Throttle, bool)) {
	if f == nil {
		e.planThrottle.Store(nil)
		return
	}
	e.planThrottle.Store(&f)
}

// SetPlanGovernedFor installs the hook that says whether a route's account
// is governed by plans on this box at all (internal/host's planGoverned):
// only then are its upgrades tracked for closing (Astra plans-4c finding
// 4). nil tracks nothing.
func (e *Edge) SetPlanGovernedFor(f func(registry.Route) bool) {
	if f == nil {
		e.planGoverned.Store(nil)
		return
	}
	e.planGoverned.Store(&f)
}

// notePlanThrottled counts and logs one plan-throttle refusal, apart from
// the per-instance rate limit's reasons (Astra plans-4c finding 5).
func (e *Edge) notePlanThrottled(rt registry.Route, what string) {
	if m := e.usageMeter.Load(); m != nil {
		m.RecordPlanThrottled(rt)
	}
	e.logThrottled("plan-throttle "+rt.Host, "plan throttle: refused "+what+" for "+rt.Host+" (the account is slowed down until the month ends)")
}

// planThrottleOf is the route's throttle when one applies to this request.
// An instance or a forward row (fleet public routes §4.8: the hub throttles
// a forward row's account; the fleet edge sees it only over the tunnel).
// Door, hop-door and tunnel callers are exempt, as from the rate limit.
func (e *Edge) planThrottleOf(r *http.Request, up upstream) (plans.Throttle, bool) {
	f := e.planThrottle.Load()
	if f == nil || (up.route.Kind != "instance" && !up.route.IsForward()) {
		return plans.Throttle{}, false
	}
	if _, door := doorCallerFrom(r.Context()); door || hopDoorFrom(r.Context()) || fromTunnel(r.Context()) {
		return plans.Throttle{}, false
	}
	return (*f)(up.route)
}

// planThrottleAdmit spends one token of a throttled account's shared
// bucket. It is a plan stage, not abuse protection, so it refuses whatever
// CARLOS_RATE_LIMIT says. When ok is false the 429 is written.
func (e *Edge) planThrottleAdmit(w http.ResponseWriter, r *http.Request, up upstream) bool {
	if _, on := e.planThrottleOf(r, up); !on {
		return true
	}
	eff := ratelimit.Effective{Base: plans.ThrottleRule}
	_, d, retryAfter := e.planLimiter.Admit("plan:"+release.RouteAccount(up.route), eff, planThrottleBucket, "", false, false)
	if d == ratelimit.Allow {
		return true
	}
	e.notePlanThrottled(up.route, "a request")
	writeRateLimited(w, retryAfter)
	return false
}

// planUpgradeAdmit is planThrottleAdmit for an upgrade: an awake-throttled
// account opens no new connection that would hold its apps awake.
func (e *Edge) planUpgradeAdmit(w http.ResponseWriter, r *http.Request, up upstream) bool {
	if th, on := e.planThrottleOf(r, up); on && th.Awake {
		e.notePlanThrottled(up.route, "an upgrade")
		writeRateLimited(w, 60e9)
		return false
	}
	return e.planThrottleAdmit(w, r, up)
}

// trackUpgrade makes an upgrade's connection closable by its account
// (CloseAccountUpgrades): the proxy ends an upgraded connection when its
// request context is done. Only for an account plans govern, so a box or
// account without plans keeps its request exactly as it was. The caller
// registers BEFORE asking the throttle (Astra plans-4c finding 2): the host
// publishes a throttle and then closes, so either this request sees the
// throttle, or it is registered when the close comes. An instance or a
// forward row, tracked at the hub (fleet public routes §4.8).
func (e *Edge) trackUpgrade(r *http.Request, up upstream) (*http.Request, func()) {
	g := e.planGoverned.Load()
	if g == nil || (up.route.Kind != "instance" && !up.route.IsForward()) || !(*g)(up.route) {
		return r, func() {}
	}
	acct := release.RouteAccount(up.route)
	ctx, cancel := context.WithCancel(r.Context())
	h := new(int)
	e.upgradesMu.Lock()
	if e.upgrades == nil {
		e.upgrades = map[string]map[*int]context.CancelFunc{}
	}
	if e.upgrades[acct] == nil {
		e.upgrades[acct] = map[*int]context.CancelFunc{}
	}
	e.upgrades[acct][h] = cancel
	e.upgradesMu.Unlock()
	return r.WithContext(ctx), func() {
		e.upgradesMu.Lock()
		delete(e.upgrades[acct], h)
		if len(e.upgrades[acct]) == 0 {
			delete(e.upgrades, acct)
		}
		e.upgradesMu.Unlock()
		cancel()
	}
}

// CloseAccountUpgrades ends every open upgraded connection of the account's
// routes, and says how many (plans 4c: an account becomes awake-throttled).
func (e *Edge) CloseAccountUpgrades(account string) int {
	e.upgradesMu.Lock()
	cancels := e.upgrades[account]
	delete(e.upgrades, account)
	e.upgradesMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	return len(cancels)
}
