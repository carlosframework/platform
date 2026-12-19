package host

import (
	"context"
	"log"
	"os"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Config before the first process (production, 2026-11-24). A new instance's
// first generation started without its app config and was swapped for a
// configured one about twelve seconds later ("config change"): requests in
// between reached a process that had none of its settings.
//
// Two things made that window. A nested row's <host>.config.env lives in its
// instance directory, which the activator makes at the first wake (prepare),
// so the config pass that ran before the wake had nowhere to write and only
// came back once the directory was there (configDirsPending), after the
// spawn had read the file. And a wake that beats the first config pass to a
// new route, nested or flat, finds no file at all.
//
// So the wake asks first. The activator calls configBeforeWake before it
// plans a wake (activator.Service.ConfigBeforeWake). A route whose file is
// already there costs one Lstat, and one a config pass has already settled
// with no file (an app with no settings) one map read more. Any other gets
// a config pass of its own, narrowed to that host, which makes the instance
// directory if the bundle needs it (appconfig.MakeInstanceDir). The planner
// then snapshots the revision that pass delivered and the spawn reads the
// file, so the first generation is the configured one and its healthy event
// activates the revision: nothing is left to restart for.
//
// This is not the fetch-at-spawn the exec config delivery design turned
// down (2026-08-02-exec-config-delivery-design.md §6: bucket latency and
// availability in the wake path, no file on disk to debug). The file on
// disk stays the one thing a spawn reads; the bucket is read inside a wake
// only when no pass has yet settled that host's file, which is a new
// instance's first wake, and a read that fails or runs long costs that wake
// nothing but the old behaviour.
//
// A wake with host writes on is not asked (the activator's claim wake
// leaves before the step), so such a box keeps the old first wake.
//
// Best effort, on purpose. The hook cannot refuse a wake. A pass that fails,
// or does not get the config lock inside its budget, leaves the wake exactly
// as it was before the hook existed, and the config loops deliver and
// restart as they always have. The gate that does refuse a wake whose
// config this box cannot provide is the config guard (configguard.go), asked
// later, at the lease.

// passLock is a mutex a caller can stop waiting for: Lock, Unlock and
// TryLock as sync.Mutex has them, for the config passes, and lockContext
// for a wake's own pass, which gives up when its budget ends rather than
// hold a request behind a long pass. It is made with make(passLock, 1):
// the zero value blocks for ever. Unlock of a lock nobody holds blocks
// too, where sync.Mutex would panic; every use here is Lock with a
// deferred Unlock.
type passLock chan struct{}

func (l passLock) Lock()   { l <- struct{}{} }
func (l passLock) Unlock() { <-l }

func (l passLock) TryLock() bool {
	select {
	case l <- struct{}{}:
		return true
	default:
		return false
	}
}

// lockContext takes the lock, or returns ctx's error once ctx is done. A
// ctx that is already done never takes it, free or not.
func (l passLock) lockContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case l <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// configBeforeWakeBudget bounds what a wake spends on its config: the wait
// for the config lock and the narrowed pass's reads together. A narrowed
// pass is a few bucket reads; the wait is as long as a full pass that
// happens to be running. Past the budget the wake goes on without waiting.
const configBeforeWakeBudget = 5 * time.Second

// configBeforeWakeAckBudget bounds the config ack a wake's pass writes
// after it has written the file. It is a budget of its own, not what the
// reads left of the wake's: the ack is the pass's last step, no later pass
// writes one for a file that is by then up to date, and so an ack cut off
// by a budget the lock wait had spent would be lost for good. The config
// loops write theirs under no deadline at all.
//
// So the two budgets add up. With the scheduler armed the ack is written
// later, when the revision is active, and the hook holds a wake for
// configBeforeWakeBudget at most. Without it the pass writes the ack
// in line, and the most a wake can be held is the two together: about ten
// seconds, when the lock wait or the reads use up the first and the ack
// then runs to the end of its own.
const configBeforeWakeAckBudget = 5 * time.Second

// configBeforeWakeRetry is how long a wake's pass that left a host
// unsettled is not run again for it: a host whose bundle will not read, or
// which the config guard refuses, is asked for again by every retried
// request, and each pass is a set of bucket reads. The config guard's own
// refusals are remembered for as long (configGuardRefuseTTL).
//
// Only an attempt that ran starts the window: one that reached the store
// and could not open it, or one that took the config lock. A wake that
// gave up waiting for the lock read nothing and found nothing out, so it
// starts none, and the next wake of that host asks again. Creating an
// instance starts a config pass of its own at about the time of the first
// wake, so the first wake is the likeliest to find the lock held; had it
// started the window, the wake that follows seconds later (eighteen, in
// the production trace above) would not have asked, and the first
// generation would have started without its config after all.
const configBeforeWakeRetry = configGuardRefuseTTL

// wakeConfigLegs are the restart legs of a wake's own config pass. The
// instance is inside the wake that asked, so nothing is restarted and
// nothing counts as awake: the wake about to spawn is what reads the file,
// which is exactly "delivered on wake". A managed instance does not come
// through these: the scheduler hears the delivery (ConfigDelivered) and the
// wake's own healthy event activates it.
var wakeConfigLegs = configLegs{
	awake:   func(string) bool { return false },
	restart: func(string) error { return appconfig.ErrDeliveredOnWake },
}

// configSettled is the hosts whose config file the last pass to name them
// left as it resolved it: written, up to date, or rightly absent
// (appconfig.WithHostOutcome). A wake of one of them has nothing to ask the
// bucket. A host a pass left undone (its instance directory not made yet,
// its bundle unread) is not in it, nor is one no pass has named: those are
// the wakes that run a pass of their own.
//
// A host is settled AT the config path the pass resolved for it, from the
// row the pass delivered by (appconfig.WithHostPathOutcome). A row whose
// shape changes under the same name, as an import's swap makes an
// address-backed route nested, has a new path, and is not settled there
// until a pass names it again (#2040).
var configSettled settledHosts

type settledHosts struct {
	mu    sync.Mutex
	hosts map[string]string
	// asked is when a wake last ran a pass of its own for a host
	// (configBeforeWakeRetry). now is the clock; nil is time.Now.
	asked map[string]time.Time
	now   func() time.Time
}

// due reports whether a wake may run a pass for host now, and records
// that it does: false while the last one is younger than
// configBeforeWakeRetry. Entries older than that are dropped as it goes,
// so the map holds only the hosts asked about in the last window.
func (s *settledHosts) due(host string) bool {
	return s.dueAt(host, true)
}

// askedLately is due's answer turned round, with nothing recorded: the
// check a wake makes before it has an attempt to record.
func (s *settledHosts) askedLately(host string) bool {
	return !s.dueAt(host, false)
}

func (s *settledHosts) dueAt(host string, record bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	for h, at := range s.asked {
		if now.Sub(at) >= configBeforeWakeRetry {
			delete(s.asked, h)
		}
	}
	if _, recent := s.asked[host]; recent {
		return false
	}
	if !record {
		return true
	}
	if s.asked == nil {
		s.asked = map[string]time.Time{}
	}
	s.asked[host] = now
	return true
}

// record keeps one pass's outcomes. A complete pass named every host that
// takes a config file, so a host it did not name is gone (its row deleted,
// or no longer a shape that takes one) and is forgotten: a host created
// again under the same name is asked about afresh. A narrowed or failed
// pass only updates the hosts it named.
//
// Each outcome carries the path the pass resolved for the host; one with
// no path is recorded undone: settled nowhere.
func (s *settledHosts) record(outcomes map[string]pathOutcome, complete bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if complete || s.hosts == nil {
		s.hosts = map[string]string{}
	}
	for host, o := range outcomes {
		if o.done && o.path != "" {
			s.hosts[host] = o.path
		} else {
			delete(s.hosts, host)
		}
	}
}

// pathOutcome is one host's outcome from a pass: where its config is, and
// whether the pass left it as resolved.
type pathOutcome struct {
	path string
	done bool
}

// has reports whether host is settled at path.
func (s *settledHosts) has(host, path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.hosts[host]
	return ok && at == path
}

// syncExecLocked is one SyncExec pass under configSyncMu, which the caller
// holds. legs are the pass's restart legs: the activator's for the config
// loops, a wake's own for the pass it runs before it plans
// (configBeforeWake). ackCtx is the context its config acks are written
// under: the pass's own for the config loops, a budget of its own for a
// wake's pass (configBeforeWakeAckBudget). more are that caller's further
// options.
func syncExecLocked(ctx, ackCtx context.Context, keep func(registry.Route) bool, reg *registry.Registry, store release.Store, keys appconfig.Keys, dd string, legs configLegs, more []appconfig.SyncOption, writes ...hostwrite.Config) error {
	pending := map[string]string{}
	outcomes := map[string]bool{}
	delivered := map[string]pathOutcome{}
	opts := []appconfig.SyncOption{
		appconfig.SkipFenced(func(host string) bool { return layout.JournalPresent(dd, host) }),
		appconfig.WhenInstanceDirAbsent(func(host, dir string) { pending[host] = dir }),
		appconfig.WithHostOutcome(func(host string, done bool) { outcomes[host] = done }),
		appconfig.WithHostPathOutcome(func(host, path string, done bool) { delivered[host] = pathOutcome{path: path, done: done} }),
	}
	if keep != nil {
		opts = append(opts, appconfig.WithRouteFilter(keep))
	}
	// Armed (CARLOS_CHANGE_INDEX=read), every pass the agent runs (fast,
	// hourly and wake) serves the instance overlay listings from the one
	// index; disarmed, no option and every pass lists as before.
	if ix := armedOverlayIndex.Load(); ix != nil {
		opts = append(opts, appconfig.WithOverlayIndex(ix))
	}
	opts = append(opts, more...)
	for _, cfg := range writes {
		opts = append(opts, appconfig.WithHostWrite(cfg))
	}
	// CARLOS_SWAP=overlap: the scheduler restarts, paced, and acknowledges a
	// revision once it is active; refusing: no restart. configSyncMu, which
	// the caller holds, is what makes ConfigDelivered serial per host.
	var err error
	if cb, ok := rolloutConfigCallbacks(ackCtx, store, legs); ok {
		err = appconfig.SyncExecWithCallbacks(ctx, reg, store, keys, dd, os.Getenv("PLATFORM_APPS_DOMAIN"), cb, opts...)
	} else {
		err = appconfig.SyncExec(ctx, reg, store, keys, dd, legs.restart, os.Getenv("PLATFORM_APPS_DOMAIN"), configAckFunc(ackCtx, store, "agent"), opts...)
	}
	// A filtered pass names only the routes it kept, so it is never
	// complete: a host it left out keeps its wait (pendingDirs.record).
	configDirsPending.record(pending, outcomes, err == nil && keep == nil)
	configSettled.record(delivered, err == nil && keep == nil)
	return err
}

// configBeforeWake is the agent's activator.Service.ConfigBeforeWake. The
// key and the store are the armed config guard's: the guard read
// CARLOS_SECRETS_KEY once and keeps the deploy store it opened, and it is
// asked about this same wake at the lease. A box with no guard, no usable
// key or no store has no config to deliver, and the hook does nothing.
func configBeforeWake(reg *registry.Registry, dd string, writes hostwrite.Config) func(context.Context, registry.Route) {
	return func(ctx context.Context, rt registry.Route) {
		g := armedConfigGuard.Load()
		if g == nil || g.keys.P256() == nil {
			return
		}
		deliverConfigBeforeWake(ctx, rt, reg, g.deployStore, g.keys, dd, writes)
	}
}

// deliverConfigBeforeWake is configBeforeWake's body, with the store and
// the key handed in. A route config sync delivers no file to
// (appconfig.ExecSpawned: no pass would name it), one whose file is already
// there, and one a pass has settled with no file (configSettled) are left
// alone: the config loops own every later change to them. So is one a
// wake's pass was run for inside the last configBeforeWakeRetry and left
// unsettled. That window starts only once an attempt has run: at a store
// that will not open, or with the config lock in hand, never at a wait for
// the lock that timed out. Lstat only: a nested row's file is on ground its
// tenant can write, and nothing here follows or opens it.
func deliverConfigBeforeWake(wake context.Context, rt registry.Route, reg *registry.Registry, openStore func(context.Context) (release.Store, error), keys appconfig.Keys, dd string, writes hostwrite.Config) {
	if !appconfig.ExecSpawned(rt) {
		return
	}
	if _, err := os.Lstat(appconfig.ConfigEnvPath(dd, rt)); err == nil || configSettled.has(rt.Host, appconfig.ConfigEnvPath(dd, rt)) || configSettled.askedLately(rt.Host) {
		return
	}
	ctx, cancel := context.WithTimeout(wake, configBeforeWakeBudget)
	defer cancel()
	// The ack outlives the reads' budget and the request that began the
	// wake (configBeforeWakeAckBudget): the file it reports is written.
	ackCtx, cancelAck := context.WithTimeout(context.WithoutCancel(wake), configBeforeWakeAckBudget)
	defer cancelAck()
	store, err := openStore(ctx)
	if err != nil {
		// The config guard refuses this wake at the lease if the store
		// stays unreadable, and says so; nothing to add here. The store
		// was asked, so this attempt starts the retry window.
		configSettled.due(rt.Host)
		return
	}
	if err := configSyncMu.lockContext(ctx); err != nil {
		log.Printf("agent: %s: its config was not checked before its wake (a config pass held the lock past the wake's budget of %s); config sync delivers it", rt.Host, configBeforeWakeBudget)
		return
	}
	defer configSyncMu.Unlock()
	host := rt.Host
	// The lock is this wake's, so its attempt runs and the retry window
	// starts here. The pass it waited behind may have settled the host, and
	// another wake of it may have run this pass in the meantime: either
	// leaves nothing to ask.
	if configSettled.has(host, appconfig.ConfigEnvPath(dd, rt)) || !configSettled.due(host) {
		return
	}
	only := func(r registry.Route) bool { return r.Host == host }
	if err := syncExecLocked(ctx, ackCtx, only, reg, store, keys, dd, wakeConfigLegs, []appconfig.SyncOption{appconfig.MakeInstanceDir()}, writes); err != nil {
		log.Printf("agent: %s: config before its wake: %v; config sync delivers it", host, err)
	}
}
