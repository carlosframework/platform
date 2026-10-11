package host

import (
	"context"
	"errors"
	"log"
	"sync"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rollout"
)

// rolloutBookHonoured is RolloutReport.FailureBook's code for a box that
// declined CARLOS_SWAP=overlap and honours the failure records an earlier
// armed run left (honourDeclinedFailures). A code, not member-facing text.
const rolloutBookHonoured = "honoured"

// refuseNoSwaps is the wake refusal for a managed instance whose build needs
// the scheduler this box cannot run: refuseManaged's text for a reason it has
// no words for, and a declined box's for a build a failure record holds.
const refuseNoSwaps = "this box cannot run two builds side by side, which this instance's build needs"

// failureHolds is the failure book a box that declined CARLOS_SWAP=overlap
// still honours (final review F6, which replaced PF15's "today's paths"). An
// earlier armed run recorded these failures, and losing the delegation the
// scheduler needs is not an operator clearing them: a hold build whose
// migration failed must not run again on the live link. So, with generations
// off and no scheduler, the box keeps today's paths except that a managed
// wake onto a build the book holds for that instance is refused (Planner),
// and the converge leg, the adopt bounce, the restart leg and config sync's
// restart leave such an instance running rather than stop it into a refused
// wake.
//
// The book is read once, at arming, and never written: nothing on a declined
// box records, retries or prunes, so what was read stays the truth until the
// agent restarts.
type failureHolds struct {
	book *rollout.FailureBook
	// get reads a route by host, for the legs that are handed only a host.
	get func(host string) (*registry.Route, error)
	// optDir is where the live links are: a wake execs the build
	// live/<host> names, which root repoints before it stamps the row.
	optDir string
	// said is the (leg, host, build) triples already logged, so a leg that
	// runs every two seconds says once that it is leaving a host alone.
	said sync.Map
}

// declinedHolds is set by honourDeclinedFailures, before any leg is built,
// and only when the book holds at least one record. Nil: the flag is off,
// armed, refusing, or declined with no records, and every leg is as its own
// branch says.
var declinedHolds atomic.Pointer[failureHolds]

// heldHolds is declinedHolds' value.
func heldHolds() *failureHolds { return declinedHolds.Load() }

// honourDeclinedFailures is armRollout's branch for a box that declined the
// flag (spec §§6.4, 8.4; final review F6). An absent book, or one with no
// records, leaves everything exactly as today: no hook, no leg changed. An
// unreadable one fails closed as refuseManaged does for an armed box, since
// any record in it could be a hold-down. A readable one with records is
// honoured, read-only, through the Planner and the legs (failureHolds).
func honourDeclinedFailures(svc *activator.Service, reg *registry.Registry, dd, optDir string) {
	book, err := rollout.OpenFailureBook(dd)
	if err != nil {
		log.Printf("agent: %s=overlap declined, and the failure book is unreadable: %v", rollout.SwapEnv, err)
		refuseManaged(svc, rolloutBookUnreadable)
		return
	}
	recs := book.List()
	if len(recs) == 0 {
		return
	}
	h := &failureHolds{book: book, get: reg.Get, optDir: optDir}
	declinedHolds.Store(h)
	svc.Planner = h.plan
	log.Printf("agent: %s=overlap declined, but %d failure record(s) from an armed run are honoured: "+
		"no managed instance wakes, or is stopped, onto a build they hold for it", rollout.SwapEnv, len(recs))
}

// heldBuild is the build a failure record holds rt off, and whether that
// instance is held down after a failed hold attempt; "" when nothing holds
// it. Only a managed route can be held: the scheduler records nothing else.
// Both the installed build (root's stamp) and the build live/<host> names
// are asked, because a wake execs the live link and root repoints it before
// it stamps the row; an unreadable link is left to the stamp.
//
// The rule is the armed planner's (rollout.decideWake, spec §8.5), with the
// one difference that a declined box cannot boot the good build instead, so
// it refuses where the armed box would recover. A hold-down holds whatever
// the instance served. A plain record holds a build only when the instance
// has a good build to fall back to (a build it has served is never held by a
// record alone); an instance with none boots its installed build as today,
// because refusing it would turn one sibling's failure into an outage for
// every sleeping sibling.
func (h *failureHolds) heldBuild(rt registry.Route) (build string, heldDown bool) {
	if !rollout.Managed(rt) {
		return "", false
	}
	builds := []string{rt.Version}
	if live, err := release.LiveVersion(h.optDir, rt.Host); err == nil && live != "" && live != rt.Version {
		builds = append(builds, live)
	}
	acct := release.RouteAccount(rt)
	hasGood := rt.GoodVersion != ""
	for _, b := range builds {
		if b == "" {
			continue
		}
		if h.book.HeldDown(acct, rt.App, b, rt.Host) {
			return b, true
		}
		if hasGood && h.book.Blocks(acct, rt.App, b, rt.Host, b == rt.GoodVersion) {
			return b, false
		}
	}
	return "", false
}

// plan is the declined box's Planner: a managed wake onto a held build is
// refused with fixed text that names the build at most, never an error; any
// other wake gets the zero plan, which is today's wake from the live link.
// rt is the row doWake has just re-read (Service.Routes).
func (h *failureHolds) plan(_ context.Context, rt registry.Route) activator.WakePlan {
	build, heldDown := h.heldBuild(rt)
	switch {
	case build == "":
		return activator.WakePlan{}
	case heldDown:
		return activator.WakePlan{Refuse: rollout.HeldDownRefusal(build)}
	default:
		return activator.WakePlan{Refuse: refuseNoSwaps}
	}
}

// heldRoute reports whether rt is held, logging it once per leg and build.
func (h *failureHolds) heldRoute(leg string, rt registry.Route) bool {
	build, _ := h.heldBuild(rt)
	if build == "" {
		return false
	}
	if _, said := h.said.LoadOrStore(leg+"\x00"+rt.Host+"\x00"+build, true); !said {
		log.Printf("agent: %s: leaving %s running: a failure record from an armed run holds build %s for it, and %s=overlap is declined on this box",
			leg, rt.Host, build, rollout.SwapEnv)
	}
	return true
}

// heldHost is heldRoute for a leg handed only a host. A row that cannot be
// read counts as held: the leg leaves the instance running, which is what
// makeRestartRoute does with such a row anyway.
func (h *failureHolds) heldHost(leg, host string) bool {
	rt, err := h.get(host)
	if err != nil {
		return true
	}
	return rt != nil && h.heldRoute(leg, *rt)
}

// skipGet wraps the converge leg's row read: a held row reads as no row, so
// convergeAdopted passes the host by.
func (h *failureHolds) skipGet(get func(string) (*registry.Route, error)) func(string) (*registry.Route, error) {
	return func(host string) (*registry.Route, error) {
		rt, err := get(host)
		if err == nil && rt != nil && h.heldRoute("converge", *rt) {
			return nil, nil
		}
		return rt, err
	}
}

// skipHost wraps a bounce handed only a host (the adopt bounce): a held host
// is not stopped, which its caller reads as nothing running to cycle.
func (h *failureHolds) skipHost(leg string, bounce func(string) bool) func(string) bool {
	return func(host string) bool {
		if h.heldHost(leg, host) {
			return false
		}
		return bounce(host)
	}
}

// skipRoutes wraps the restart leg's bounce over the routes it was handed,
// so it reads no row of its own.
func (h *failureHolds) skipRoutes(routes []registry.Route, bounce func(string) bool) func(string) bool {
	if bounce == nil {
		return nil
	}
	byHost := make(map[string]registry.Route, len(routes))
	for _, rt := range routes {
		byHost[rt.Host] = rt
	}
	return func(host string) bool {
		if rt, ok := byHost[host]; ok && h.heldRoute("restart", rt) {
			return false
		}
		return bounce(host)
	}
}

// configCallbacks is config sync's callbacks on a declined box that honours
// records: today's restart and ack for every host but a held one, which is
// not stopped into a refused wake. Its ack must not claim a restart: an
// awake held instance still runs its old config, so the restart answers
// rolloutRestartRefused (the ack's RestartError); a sleeping one reads the
// file when it next wakes, so its ack says delivered on wake.
func (h *failureHolds) configCallbacks(ack func(appconfig.ConfigAck), legs configLegs) appconfig.Callbacks {
	restart := func(host string) error {
		if h.heldHost("config sync", host) {
			if legs.awake != nil && legs.awake(host) {
				return errors.New(rolloutRestartRefused)
			}
			return appconfig.ErrDeliveredOnWake
		}
		if legs.restart == nil {
			return nil
		}
		return legs.restart(host)
	}
	return appconfig.Callbacks{Restart: restart, Ack: ack}
}
