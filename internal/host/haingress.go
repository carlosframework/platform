package host

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type haIngressProjection struct {
	routes   atomic.Pointer[map[string]registry.Route]
	regional atomic.Pointer[map[string]registry.RegionalDomain]
	aliases  atomic.Pointer[map[string]registry.Route]
	mu       sync.Mutex
	epoch    uint64
}

func (p *haIngressProjection) lookup(host string) (registry.Route, bool) {
	m := p.routes.Load()
	if m != nil {
		if rt, ok := (*m)[host]; ok {
			return rt, true
		}
	}
	if names := p.aliases.Load(); names != nil {
		if bound, known := (*names)[host]; known {
			if m != nil {
				rt, ok := (*m)[bound.Host]
				if ok && rt.HA && rt.Host == bound.Host && rt.Account == bound.Account && rt.App == bound.App && rt.Region == bound.Region && rt.Pool == bound.Pool && rt.Incarnation == bound.Incarnation && rt.ServingSeq == bound.ServingSeq {
					return rt, true
				}
			}
			return registry.Route{}, true
		}
	}
	names := p.regional.Load()
	if names == nil {
		return registry.Route{}, false
	}
	name, known := (*names)[host]
	if !known {
		return registry.Route{}, false
	}
	if name.Host == "" {
		return registry.Route{}, true
	}
	if m != nil {
		if rt, ok := (*m)[name.Target]; ok {
			if rt.HA && rt.Account == name.Account && rt.App == name.App && rt.Region == name.Region {
				return rt, true
			}
			return registry.Route{}, true
		}
	}
	return registry.Route{}, false
}

func (p *haIngressProjection) publishRegional(names map[string]registry.RegionalDomain, complete bool) {
	next := map[string]registry.RegionalDomain{}
	if !complete {
		if old := p.regional.Load(); old != nil {
			for name := range *old {
				if _, known := p.lookup(name); known {
					next[name] = registry.RegionalDomain{}
				}
			}
		}
		if routes := p.routes.Load(); routes != nil {
			for name, row := range names {
				if _, known := (*routes)[row.Target]; known {
					next[name] = registry.RegionalDomain{}
				}
			}
		}
	} else {
		for name, row := range names {
			next[name] = row
		}
	}
	p.regional.Store(&next)
}

func (p *haIngressProjection) publish(routes map[string]registry.Route, err error) {
	next := make(map[string]registry.Route, len(routes))
	if err != nil {
		if old := p.routes.Load(); old != nil {
			for host := range *old {
				next[host] = registry.Route{}
			}
		}
		for host := range routes {
			next[host] = registry.Route{}
		}
	} else {
		for host, rt := range routes {
			next[host] = rt
		}
	}
	p.routes.Store(&next)
}

var boxHAIngress haIngressProjection

func publishHAIngressSnapshot(sn *provision.ViewSnapshot, err error) {
	boxHAIngress.mu.Lock()
	defer boxHAIngress.mu.Unlock()
	if sn != nil {
		if sn.Epoch < boxHAIngress.epoch {
			return
		}
		boxHAIngress.epoch = sn.Epoch
	}
	if err != nil {
		boxHAIngress.publish(nil, err)
		return
	}
	routes, err := haIngressRoutesOf(sn, provisionTickConfig(os.Getenv).Region)
	boxHAIngress.publish(routes, err)
}

// haIngressRoutesOf is sn.HAIngressRoutes with a net: it runs only on an
// armed box, after the view's own Refresh or Rebuild has returned, so a
// panic in it (forEach raises a worker's here) would end the process that
// an unarmed box keeps. It becomes the publication's error instead.
func haIngressRoutesOf(sn *provision.ViewSnapshot, region string) (routes map[string]registry.Route, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("agent: HA ingress: reading the record view panicked: %v\n%s", r, debug.Stack())
			routes, err = nil, fmt.Errorf("agent: HA ingress: reading the record view panicked: %v", r)
		}
	}()
	return sn.HAIngressRoutes(region)
}

func wireHAIngressScan(ctx context.Context, s release.Store, cfg *provision.ReconcileConfig) {
	cfg.HAIngress = func(records []provision.Record, err error) {
		if err != nil {
			boxHAIngress.publish(nil, err)
			return
		}
		routes, err := provision.HAIngressRoutesFromRecords(ctx, s, records, cfg.Region)
		boxHAIngress.publish(routes, err)
	}
}

// haIngressStartupAttempt is the base budget, including the alias pass.
const haIngressStartupAttempt = 5 * time.Second

func haIngressStartupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	start := time.Now()
	scopes := 0
	if v := armedRecordView.Load(); v != nil {
		watch := v.Watch()
		observed, usable := watch.Observed()
		if !usable {
			// A cold watch has no count yet. Charge this bounded index read
			// to the attempt, before taking reconcileMu.
			poll, cancel := context.WithTimeout(ctx, haIngressStartupAttempt)
			_, _ = watch.Poll(poll)
			cancel()
			observed, _ = watch.Observed()
		}
		for scope := range observed {
			_, _, app := provision.ScopeApp(scope)
			account, acct := strings.CutPrefix(scope, "accounts/")
			if app || (acct && account != "" && !strings.Contains(account, "/")) {
				scopes++
			}
		}
	}
	// At 300 scopes the budget reaches its 20-second cap.
	budget := haIngressStartupAttempt + time.Duration(min(scopes, 300))*50*time.Millisecond
	return context.WithDeadline(ctx, start.Add(budget))
}

// runHAIngressStartup finishes after success or three retries. The existing
// instances and record-view loops own every later refresh.
func runHAIngressStartup(ctx context.Context, open func(context.Context) (release.Store, error), judge *provision.LifetimeJudge, reg *registry.Registry) {
	for _, delay := range []time.Duration{0, 2 * time.Second, 5 * time.Second, 10 * time.Second} {
		if delay != 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		if ctx.Err() != nil {
			return
		}
		attempt, cancel := haIngressStartupContext(ctx)
		attempt = provision.WithLifetimes(attempt, judge)
		err := refreshHAIngressAtStart(attempt, open, judge)
		if err == nil {
			var store release.Store
			store, err = open(attempt)
			if err == nil {
				var complete bool
				complete, err = aliasPassReportingComplete(attempt, store, reg, &aliasClaimCache, boxAssetAuthority, provisionTickConfig(os.Getenv).Region, true)
				if !complete {
					err = errors.Join(err, errors.New("HA ingress: incomplete startup alias pass"))
				}
			}
		}
		cancel()
		if err == nil {
			return
		}
		log.Printf("agent: startup HA ingress: %v", err)
	}
}

func refreshHAIngressAtStart(ctx context.Context, open func(context.Context) (release.Store, error), judge *provision.LifetimeJudge) error {
	// A fleet box (its region a fleet placement) never forwards: the routes
	// HAIngressRoutesFromRecords builds leave out every record placed on a
	// fleet, so the startup scan could only list and read the account's
	// records for nothing (#964). The alias pass still runs. It publishes
	// the empty projection only where none exists yet: a pass may already
	// have published refusal markers (retired HA records get one before the
	// fleet check), and those must stand (Astra review, P2).
	if _, fleet := registry.FleetPlacement(provisionTickConfig(os.Getenv).Region); fleet {
		boxHAIngress.routes.CompareAndSwap(nil, &map[string]registry.Route{})
		return nil
	}
	// Share the instance pass's publication order without waiting beyond the
	// startup attempt's deadline for a pass already in flight.
	for !reconcileMu.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer reconcileMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if v := armedRecordView.Load(); v != nil {
		err := v.Refresh(ctx)
		sn := v.Snapshot()
		if sn == nil || !sn.Complete {
			err = errors.Join(err, errors.New("HA ingress: incomplete record view"))
		}
		publishHAIngressSnapshot(sn, err)
		return err
	}
	s, err := open(ctx)
	if err != nil {
		boxHAIngress.publish(nil, err)
		return err
	}
	cfg := provisionTickConfig(os.Getenv)
	cfg.Judge = judge
	records, err := provision.ScanHAIngress(ctx, s, cfg)
	if err != nil {
		boxHAIngress.publish(nil, err)
		return err
	}
	routes, err := provision.HAIngressRoutesFromRecords(ctx, s, records, cfg.Region)
	err = errors.Join(err, ctx.Err())
	boxHAIngress.publish(routes, err)
	return err
}

func (p *haIngressProjection) publishAliases(names map[string]registry.Route, complete bool) {
	next := make(map[string]registry.Route, len(names))
	if !complete {
		if old := p.aliases.Load(); old != nil {
			for name := range *old {
				next[name] = registry.Route{}
			}
		}
	}
	for name, rt := range names {
		if !complete {
			rt = registry.Route{}
		}
		next[name] = rt
	}
	p.aliases.Store(&next)
}
