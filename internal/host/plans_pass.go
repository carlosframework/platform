// The plans pass (plans-caps-packs spec §7, plans 2): learn whether plans are
// on for this deployment and, only if they are, read the limits record of
// every account this box serves into a last-known-good cache the activator
// asks. Rides the same passes as telemetryPass.
//
// Self-hosters are never interrupted: with no marker (no catalog on the
// console) the pass reads one object and applies nothing, a box with
// CARLOS_PLAN_LIMITS=off reads nothing at all, and an account with no record
// runs exactly as it always has.
package host

import (
	"context"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/plaincopy"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// planLimitsSnapshot is immutable once stored; nil in planLimits means plans
// are off on this box.
type planLimitsSnapshot struct {
	byAccount map[string]plans.Limits
	// throttle is each account's plan throttle as published (plans 4c);
	// readers check Active, so an expired one slows nothing.
	throttle map[string]plans.Throttle
	// disabled is each account's turned-off hosts as published (plans 4d),
	// lower case.
	disabled map[string]map[string]bool
}

var planLimits atomic.Pointer[planLimitsSnapshot]

// plansPassMu serialises whole passes: the full pass and the five-minute pass
// both run plansPass, and a stalled pass must not publish over a newer one
// (Astra plans-2 finding 2). Readers never take it.
var plansPassMu sync.Mutex

// planReads is each served account's plan as its last successful limits
// read gave it, and when, for the plan-copies file. It is kept beside
// planLimits because a pass whose read fails keeps the account's old
// limits, which must not make that read look fresh. Only plansPass touches
// it, under plansPassMu.
var planReads map[string]plaincopy.PlanAccount

// plansNow is the plans pass's clock; a test sets it.
var plansNow = time.Now

// planLimitsFailures counts consecutive failing passes for log throttling.
var planLimitsFailures atomic.Int64

// planLimitsFor is sqid's limits, or false when plans are off or the account
// has no record.
func planLimitsFor(sqid string) (plans.Limits, bool) {
	snap := planLimits.Load()
	if snap == nil {
		return plans.Limits{}, false
	}
	l, ok := snap.byAccount[sqid]
	return l, ok
}

func plansPass(ctx context.Context, s release.Store, reg *registry.Registry, getenv func(string) string) {
	plansPassMu.Lock()
	defer plansPassMu.Unlock()
	if getenv == nil {
		getenv = os.Getenv
	}
	if !plans.LimitsSwitchOn(getenv) {
		planLimits.Store(nil)
		planReads = nil
		planCopiesStop(getenv, log.Printf)
		return
	}
	// Each read is dated from before it was asked.
	stateAt := plansNow()
	marker, _, err := plans.GetMarker(ctx, s)
	if err != nil {
		planLimitsFailed("marker: %v", err)
		return // keep the last good cache
	}
	if marker == nil || !marker.Enabled {
		planLimits.Store(nil)
		planLimitsFailures.Store(0)
		planReads = nil
		planCopiesWrite(getenv, plaincopy.PlanFile{State: plaincopy.PlanOff, StateAt: stateAt})
		return
	}
	// The marker was read and says on, so every way out from here writes
	// the plan-copies file: an earlier off must not outlive it.
	defer func() {
		planCopiesWrite(getenv, plaincopy.PlanFile{State: plaincopy.PlanOn, StateAt: stateAt, Accounts: planReads})
	}()
	routes, err := reg.List()
	if err != nil {
		planLimitsFailed("routes: %v", err)
		return
	}
	prev := planLimits.Load()
	next := &planLimitsSnapshot{byAccount: map[string]plans.Limits{}, throttle: map[string]plans.Throttle{},
		disabled: map[string]map[string]bool{}}
	seen := map[string]bool{}
	reads := map[string]plaincopy.PlanAccount{}
	failed := false
	for _, rt := range routes {
		if rt.Kind == "status" {
			continue
		}
		sqid := release.RouteAccount(rt)
		if sqid == "" || seen[sqid] {
			continue
		}
		seen[sqid] = true
		readAt := plansNow()
		rec, _, err := plans.GetLimits(ctx, s, sqid)
		if last, ok := planReads[sqid]; err != nil && ok {
			reads[sqid] = last
		} else if err == nil {
			read := plaincopy.PlanAccount{ReadAt: readAt}
			if rec != nil {
				read.HistoryDays = rec.Limits.HistoryDays
			}
			reads[sqid] = read
		}
		switch {
		case err != nil:
			failed = true
			planLimitsFailed("%s: %v", sqid, err)
			if prev != nil {
				if l, ok := prev.byAccount[sqid]; ok {
					next.byAccount[sqid] = l
				}
				if th, ok := prev.throttle[sqid]; ok {
					next.throttle[sqid] = th
				}
				if d, ok := prev.disabled[sqid]; ok {
					next.disabled[sqid] = d
				}
			}
		case rec != nil:
			next.byAccount[sqid] = rec.Limits
			if rec.Throttle != nil {
				next.throttle[sqid] = *rec.Throttle
			}
			if len(rec.Disabled) > 0 {
				set := make(map[string]bool, len(rec.Disabled))
				for _, h := range rec.Disabled {
					set[strings.ToLower(h)] = true
				}
				next.disabled[sqid] = set
			}
		}
	}
	planLimits.Store(next)
	planReads = reads
	if !failed {
		planLimitsFailures.Store(0)
	}
	notifyAwakeThrottled(prev, next)
}

// writePlanFile and removePlanFile are plaincopy's; a test makes them fail.
var (
	writePlanFile  = plaincopy.WritePlanFile
	removePlanFile = plaincopy.RemovePlanFile
)

// planCopiesWrite records f, the box's plan decisions for daily copies, for
// the restore drill (plain-backup spec §4.3). A write that fails is logged
// and removes the earlier file, as boxself.Write does: f may take back what
// that one granted. A root-run agent writes nothing under <data>/monitor
// (ls284).
func planCopiesWrite(getenv func(string) string, f plaincopy.PlanFile) {
	if !drillRecordsArmed(agentEuid()) {
		return
	}
	if err := writePlanFile(dataDirFrom(getenv), f); err != nil {
		log.Printf("agent: plans pass: the plan decisions for daily copies could not be written: %v", err)
		if err := removePlanFile(dataDirFrom(getenv)); err != nil {
			log.Printf("agent: plans pass: the earlier plan decisions for daily copies could not be removed either: %v", err)
		}
	}
}

// planCopiesStop removes the plan-copies file when CARLOS_PLAN_LIMITS is
// off on this box, so what it last granted does not outlive the pass that
// keeps it true. The agent calls it at start and plansPass on every pass.
func planCopiesStop(getenv func(string) string, logf func(string, ...any)) {
	if plans.LimitsSwitchOn(getenv) || !drillRecordsArmed(agentEuid()) {
		return
	}
	if err := removePlanFile(dataDirFrom(getenv)); err != nil {
		logf("agent: the plan decisions for daily copies could not be removed: %v", err)
	}
}

// planAwakeThrottled is told each account that has just become
// awake-throttled, so the edge can close its open upgrades (plans 4c).
// Armed by the agent with the edge; nil does nothing.
var planAwakeThrottled atomic.Pointer[func(sqid string)]

// notifyAwakeThrottled calls planAwakeThrottled for each account whose
// awake throttle is in force in next and was not in prev.
func notifyAwakeThrottled(prev, next *planLimitsSnapshot) {
	f := planAwakeThrottled.Load()
	if f == nil || next == nil {
		return
	}
	now := time.Now()
	for sqid, th := range next.throttle {
		if !th.Awake || !th.Active(now) {
			continue
		}
		if prev != nil {
			if was, ok := prev.throttle[sqid]; ok && was.Awake && was.Active(now) {
				continue
			}
		}
		(*f)(sqid)
	}
}

// planLimitsFailed logs the first failure of a run and every tenth after it.
func planLimitsFailed(format string, args ...any) {
	if n := planLimitsFailures.Add(1); n == 1 || n%10 == 0 {
		log.Printf("agent: plans pass: "+format+" (keeping the last good limits)", args...)
	}
}

// planIdleFor is the activator's plans idle hook: the route's account's idle
// window from its limits, or 0 (no opinion) when plans are off or the account
// has no record.
func planIdleFor(rt registry.Route) time.Duration {
	l, ok := planLimitsFor(release.RouteAccount(rt))
	if !ok || l.IdleSeconds <= 0 {
		return 0
	}
	return time.Duration(l.IdleSeconds) * time.Second
}

// planRateCeilingFor is the edge's rate-limit ceiling hook: the most the
// route's account's plan lets an instance owner set, or the zero Ceiling (no
// ceiling) when plans are off or the account has no record.
func planRateCeilingFor(rt registry.Route) ratelimit.Ceiling {
	l, ok := planLimitsFor(release.RouteAccount(rt))
	if !ok {
		return ratelimit.Ceiling{}
	}
	return l.RateCeiling()
}

// planAwakeCeiling is the continuous-awake ceiling for an awake-throttled
// account's instances (spec §5.2).
const planAwakeCeiling = 15 * time.Minute

// planThrottleFor is the route's account's plan throttle when one is in
// force: an instance or forward route (fleet public routes §4.8: the hub
// throttles a forward row's account), plans on, a record with a throttle,
// before its Until. Anything else is (zero, false).
func planThrottleFor(rt registry.Route) (plans.Throttle, bool) {
	if rt.Kind != "instance" && !rt.IsForward() {
		return plans.Throttle{}, false
	}
	snap := planLimits.Load()
	if snap == nil {
		return plans.Throttle{}, false
	}
	th, ok := snap.throttle[release.RouteAccount(rt)]
	if !ok || !th.Active(time.Now()) {
		return plans.Throttle{}, false
	}
	return th, true
}

// planGoverned is whether plans govern the route's account on this box:
// plans on and a limits record read. The edge tracks upgrades for closing
// only then (Astra plans-4c finding 4).
func planGoverned(rt registry.Route) bool {
	_, ok := planLimitsFor(release.RouteAccount(rt))
	return ok
}

// planMaxRunFor is the activator's continuous-awake hook: 15 minutes for an
// instance of an awake-throttled account, else 0 (no ceiling).
func planMaxRunFor(rt registry.Route) time.Duration {
	if th, ok := planThrottleFor(rt); ok && th.Awake {
		return planAwakeCeiling
	}
	return 0
}

// planDisabledFor is whether a lapse turned off what a request reaches
// (plans 4d): plans on, the route's account has a record, and the route's
// own host or the request host is on its turned-off list, exactly or by
// "*."+parent(host) for a catch-all. Only the route's own account's list
// counts. Anything else is false: a box that cannot tell serves (spec §7).
func planDisabledFor(rt registry.Route, host string) bool {
	snap := planLimits.Load()
	if snap == nil {
		return false
	}
	set := snap.disabled[release.RouteAccount(rt)]
	if len(set) == 0 {
		return false
	}
	if set[strings.ToLower(rt.Host)] {
		return true
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return false
	}
	if set[host] {
		return true
	}
	if _, parent, ok := strings.Cut(host, "."); ok && strings.Contains(parent, ".") {
		return set["*."+parent]
	}
	return false
}

// planDisabledRoute is the activator's turned-off hook (plans 4d):
// planDisabledFor asked about the route's own host.
func planDisabledRoute(rt registry.Route) bool { return planDisabledFor(rt, rt.Host) }
