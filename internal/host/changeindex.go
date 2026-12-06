package host

// The box agent's reads through the S3 change index (S3 change-index design
// §4.3-§4.5, discussion #336). Armed only by CARLOS_CHANGE_INDEX=read; unset,
// every pointer below stays nil and every loop reads the bucket exactly as
// before.

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// changeIndexArmed reports whether this process reads through the change
// index. Only the exact value "read" arms it (spec §7).
func changeIndexArmed(getenv func(string) string) bool {
	return getenv("CARLOS_CHANGE_INDEX") == "read"
}

// armedChangeWatch is the process's one watch on the change index, and
// armedRecordView the record view that follows it. RunAgent sets both once
// at start-up when armed; nil means today's behaviour everywhere.
var (
	armedChangeWatch atomic.Pointer[release.ChangeWatch]
	armedRecordView  atomic.Pointer[provision.RecordView]
)

// armedOverlayIndex is the process's one cache of instances-config/
// listings over armedChangeWatch (S3 polling 5 design §3.2), handed to every
// agent SyncExec pass (syncExecLocked). RunAgent sets it with the watch when
// armed; nil, every pass lists as before. The root adopt Sync never sees it.
var armedOverlayIndex atomic.Pointer[appconfig.OverlayIndex]

// backstopFullDue is the backstop's request for the unrestricted full pass:
// set after each Rebuild, taken by fastTick on the fast converge loop's own
// goroutine (fastDeps' maps are single-goroutine by construction).
var backstopFullDue atomic.Bool

// armChangeIndex arms the change index for this process: a watch on the
// deployment store, and a record view over the same store. A fleet box
// stays disarmed with the variable set: its store door has no conditional
// read, so its watch would be unusable and every Refresh would walk anyway
// (spec §3.4). The view's store must take no agent lock on any read path
// (RecordView.mu is a leaf, spec §4.3): open hands back the plain deployment
// store the other loops use.
func armChangeIndex(ctx context.Context, getenv func(string) string, open func(context.Context) (release.Store, error)) *provision.RecordView {
	if !changeIndexArmed(getenv) {
		return nil
	}
	if shouldSkipPublisherElection(getenv) {
		log.Printf("agent: change index: CARLOS_CHANGE_INDEX=read is ignored on a fleet box; record reads stay on the walk")
		return nil
	}
	store, err := open(ctx)
	if err != nil {
		log.Printf("agent: change index: not armed: %v", err)
		return nil
	}
	watch := release.NewChangeWatch(store)
	v := provision.NewRecordView(store, watch)
	armedChangeWatch.Store(watch)
	armedRecordView.Store(v)
	armedOverlayIndex.Store(appconfig.NewOverlayIndex(watch, release.ChangeIndexBackstop))
	log.Printf("agent: change index armed: record walks read the record view (backstop %s)", release.ChangeIndexBackstop)
	return v
}

// newChangeGate is a read gate over the armed watch, built by a loop when it
// starts: RunAgent arms the index before it starts any loop, so the watch a
// gate is built over is the one the process keeps. Disarmed, the watch is nil
// and every read is due, as before the index (spec §5).
func newChangeGate() *release.ReadGate { return newChangeGateOver(armedChangeWatch.Load()) }

// newChangeGateOver is the one place the gated reads' maximum age is set: a
// successful read stands in for the next one for at most the backstop.
func newChangeGateOver(w *release.ChangeWatch) *release.ReadGate {
	return release.NewReadGate(w, release.ChangeIndexBackstop)
}

// viewUse remembers whether the last viewStore call used the view, so the
// switch is logged once per change of state, never per tick.
var viewUse struct {
	mu   sync.Mutex
	last int // 0 none yet, 1 using the view, 2 walking
}

func noteViewUse(ok bool, why string) {
	state := 2
	if ok {
		state = 1
	}
	viewUse.mu.Lock()
	changed := viewUse.last != state
	viewUse.last = state
	viewUse.mu.Unlock()
	if !changed {
		return
	}
	if ok {
		log.Printf("agent: record view: record walks read the view")
		return
	}
	log.Printf("agent: record view: %s; record walks read the bucket until it can vouch again", why)
}

// viewStore is the store a record-family walker reads: the armed view's
// current snapshot over live, refreshed first, when the refresh returned nil
// and the snapshot is Complete. Otherwise ok is false and s is live, so the
// caller walks the bucket as before the index (spec §3.4).
//
// Only record-family walkers take it (Reconcile, ReconcileSidecars,
// steering), and the moves pass, which asks it only whether there is any
// move work and acts on its own walk of the bucket (movesIdle). Its ListDirs of
// apps/<a>/ names only apps with record-family state, so app enumerators
// (hostops.Apps, purge and activation sweeps, mail, economics) must never
// get it.
//
// live must take no agent lock on any read path: RecordView.mu is a leaf
// (lock order w.pass -> reconcileMu -> RecordView.mu).
func viewStore(ctx context.Context, live release.Store) (s release.Store, epoch uint64, ok bool) {
	v := armedRecordView.Load()
	if v == nil || live == nil {
		return live, 0, false
	}
	err := v.Refresh(ctx)
	sn := v.Snapshot()
	publishHAIngressSnapshot(sn, err)
	switch {
	case err != nil:
		noteViewUse(false, fmt.Sprintf("refresh failed (%v)", err))
		return live, 0, false
	case sn == nil || !sn.Complete:
		noteViewUse(false, "the snapshot is incomplete")
		return live, 0, false
	}
	noteViewUse(true, "")
	return sn.Store(live), sn.Epoch, true
}

// requestBootFullPass asks the fast converge loop for one full pass at boot
// when no record view is armed (every fleet box; any box with the index
// off). An armed box gets that request from recordViewBackstop's first
// rebuild; an unarmed one has no rebuild, and the fast loop's first tick only
// seeds a present serial, so without this the first reconcile after a restart
// was instancesLoop's, a minute away (#1008 T9, P3). It is a convergence
// pass, not a replay: the serial's restart, wake and schedule legs still
// treat the bumps behind the seed as history.
func requestBootFullPass(v *provision.RecordView, due *atomic.Bool) {
	if v == nil {
		due.Store(true)
	}
}

// recordViewBackstopLoop is the backstop (spec §4.4): Rebuild at start and
// every release.ChangeIndexBackstop, jittered by +-10%, each followed by the
// unrestricted full pass, so every leg is re-run over everything at least
// that often. The full pass runs on the fast converge loop's goroutine
// (backstopFullDue); on a box where that loop is not armed only the
// rebuild runs. With no view, only early requests run; the existing live-store
// reconcile loops retain their normal cadence.
func recordViewBackstopLoop(ctx context.Context, v *provision.RecordView) {
	var timer *time.Timer
	var tick <-chan time.Time
	if v != nil {
		recordViewBackstop(ctx, v, &backstopFullDue)
		timer = time.NewTimer(backstopEvery())
		defer timer.Stop()
		tick = timer.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-departureInventoryNudges.wake:
			if ctx.Err() == nil && departureInventoryNudges.begin() {
				recordViewBackstop(ctx, v, &backstopFullDue)
			}
		case <-tick:
			recordViewBackstop(ctx, v, &backstopFullDue)
			timer.Reset(backstopEvery())
		}
	}
}

// recordViewBackstop is one backstop round: the rebuild, then the request
// for a full pass, whether or not the rebuild succeeded. Without an index,
// the full pass walks the live store and publishes the departure inventory.
func recordViewBackstop(ctx context.Context, v *provision.RecordView, due *atomic.Bool) {
	if v != nil {
		err := v.Rebuild(ctx)
		publishHAIngressSnapshot(v.Snapshot(), err)
		if err != nil {
			log.Printf("agent: record view backstop: %v", err)
		}
	}
	due.Store(true)
}

// Three start times cover every departure observed before those rounds began.
// Keeping only those times bounds memory even when another path abandons or
// acknowledges a departure. A new controller does not reset the process budget.
// A request inside the 60 s spacing is kept and started when the spacing ends
// (DR-5), so departure evidence arriving just after a round still gets one;
// the spacing and the three-round limit are unchanged.
type inventoryNudger struct {
	mu      sync.Mutex
	wake    chan struct{}
	now     func() time.Time
	after   func(time.Duration, func())
	starts  [3]time.Time
	pending time.Time
	armed   bool
}

func newInventoryNudger(now func() time.Time) *inventoryNudger {
	return &inventoryNudger{wake: make(chan struct{}, 1), now: now, after: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
}

var departureInventoryNudges = newInventoryNudger(time.Now)

func (n *inventoryNudger) eligible(observed, now time.Time) bool {
	return now.After(observed) && !n.starts[0].After(observed) && (n.starts[2].IsZero() || now.Sub(n.starts[2]) >= time.Minute)
}

// spaced reports a request refused only by the 60 s spacing.
func (n *inventoryNudger) spaced(observed, now time.Time) bool {
	return now.After(observed) && !n.starts[0].After(observed) && !n.starts[2].IsZero() && now.Sub(n.starts[2]) < time.Minute
}

func (n *inventoryNudger) signal() {
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// deferLocked arms one timer for the end of the spacing. Callers hold mu.
func (n *inventoryNudger) deferLocked(now time.Time) {
	if n.armed {
		return
	}
	n.armed = true
	n.after(n.starts[2].Add(time.Minute).Sub(now), func() {
		n.mu.Lock()
		n.armed = false
		n.mu.Unlock()
		n.signal()
	})
}

func (n *inventoryNudger) request(observed time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	eligible := n.eligible(observed, now)
	if !eligible && !n.spaced(observed, now) {
		return
	}
	if observed.After(n.pending) {
		n.pending = observed
	}
	if eligible {
		n.signal()
		return
	}
	n.deferLocked(now)
}

func (n *inventoryNudger) begin() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	observed := n.pending
	if observed.IsZero() {
		return false
	}
	if !n.eligible(observed, now) {
		if n.spaced(observed, now) {
			n.deferLocked(now)
			return false
		}
		n.pending = time.Time{}
		return false
	}
	n.pending = time.Time{}
	n.starts[0], n.starts[1], n.starts[2] = n.starts[1], n.starts[2], now
	return true
}

// requestDepartureInventory only signals the agent-lifetime backstop loop.
// Early rounds are globally spaced by at least 60 s, with at most three after
// any given departure evidence. One round serves all evidence predating its
// start, even departures not scanned yet. Exhausted evidence waits for the
// regular backstop; early rounds do not postpone that backstop.
// Each indexed round costs one index GET and a full record walk: paginated
// LISTs of accounts, apps, instances and sidecars, account and app metadata
// GETs, and GETs for changed record bodies. Unchanged ETags reuse bodies.
// The requested full converge pass has its usual additional reads. Without
// an index, only that live-store full pass is requested.
func requestDepartureInventory(_ context.Context, observed time.Time) {
	departureInventoryNudges.request(observed)
}

// backstopEvery is release.ChangeIndexBackstop jittered by +-10%.
func backstopEvery() time.Duration {
	b := release.ChangeIndexBackstop
	return b - b/10 + rand.N(b/5)
}

// indexScopes is the scopes of obs whose generation differs from acted's,
// sorted, kept to the scopes a pass acts on (apps/<a>/<b> and accounts/<a>).
// The control/ scopes belong to other readers, including demoMovedReader
// on the same fast tick. They must not trigger app reconciliation.
func indexScopes(acted, obs map[string]uint64) []string {
	var moved []string
	for scope, gen := range obs {
		if have, ok := acted[scope]; ok && have == gen {
			continue
		}
		if _, _, ok := provision.ScopeApp(scope); ok {
			moved = append(moved, scope)
			continue
		}
		if a, ok := strings.CutPrefix(scope, "accounts/"); ok && a != "" && !strings.Contains(a, "/") {
			moved = append(moved, scope)
		}
	}
	sort.Strings(moved)
	return moved
}

// movedAppSet is the (account, app) pairs of a scoped pass's moved app
// scopes: the one set both the route legs (route) and the policy reads
// (policy, ReconcileConfig.PolicyScope) are restricted to, so they cannot
// drift apart.
type movedAppSet map[[2]string]bool

func (m movedAppSet) route(rt registry.Route) bool {
	return m[[2]string{release.RouteAccount(rt), rt.App}]
}

func (m movedAppSet) policy(acct, app string) bool { return m[[2]string{acct, app}] }

// movedApps is the moved app set of moved's app scopes.
func movedApps(moved []string) movedAppSet {
	apps := movedAppSet{}
	for _, scope := range moved {
		if a, b, ok := provision.ScopeApp(scope); ok {
			apps[[2]string{a, b}] = true
		}
	}
	return apps
}

// passLegs is the serial-triggered pass set's inputs (fastConvergeLoop),
// shared by the full pass and the scoped one so the two run the same legs
// in the same order and cannot drift.
type passLegs struct {
	store   release.Store
	reg     *registry.Registry
	pub     ed25519.PublicKey
	optDir  string
	restart func(string) error
	opts    []release.PassOption
	priv    *ecdh.PrivateKey // nil: no config leg (no CARLOS_SECRETS_KEY)
	dd      string
	svc     *activator.Service
	writes  hostwrite.Config
	bs      *buildStates
	cfg     func() provision.ReconcileConfig // read per pass, as provisionTickConfig always was

	// startup, when set, times the first run's stages, one line each with
	// the store ops each made
	// (startuptiming.go). Later runs log only when slow, as before.
	startup  *startupLog
	firstRan atomic.Bool
}

// aliasSources is the hosts of reg's rows an alias pass can derive a name
// from: provisioned, not a sidecar, not a replica (deriveInstanceAliases'
// own test). nil when the registry cannot be listed.
func aliasSources(reg *registry.Registry) map[string]bool {
	routes, err := reg.List()
	if err != nil {
		log.Printf("agent: fast converge: list routes for the alias leg: %v", err)
		return nil
	}
	out := make(map[string]bool, len(routes))
	for _, rt := range routes {
		if rt.Provisioned && !rt.IsSidecar() && !rt.Replica {
			out[rt.Host] = true
		}
	}
	return out
}

// gainedAliasSource reports whether reg now holds an alias source that
// before (aliasSources' answer from before a reconcile) did not: a route
// minted, or adopted into Provisioned. A nil before, or a registry that
// cannot be listed now, answers false, and the scoped pass stays as it was.
func gainedAliasSource(before map[string]bool, reg *registry.Registry) bool {
	if before == nil {
		return false
	}
	for host := range aliasSources(reg) {
		if !before[host] {
			return true
		}
	}
	return false
}

// passAfterReconcileHook, when set, runs in every pass right after its
// reconcile leg. Tests only.
var passAfterReconcileHook func()

// full is the serial-triggered pass set, in spec order: mint routes
// (reconcile), then reconcile aliases, then stage them (adopt), then deliver
// their config, over every hosted route.
func (l *passLegs) full(ctx context.Context) { l.run(ctx, "serial pass stages", nil, nil) }

// scoped is the pass an index-only change runs (spec §4.5, codex 10): the
// same legs, with build states, adopt and config sync restricted to the
// hosted routes whose app scope moved, and without the box-wide alias and
// plans legs, so changing one app re-reads that app only. The one exception
// is a scoped pass whose reconcile left this box a route the alias pass
// derives from (gainedAliasSource): it runs the alias leg too, in its usual
// place and removing nothing (aliasPassAdding), so a new instance's
// catch-all name follows its route in the same pass (#1653). Reconcile and the moves pass
// run whole, over the record view. Telemetry resolves every hosted app (its
// sink takes a whole map), but its reads are gated on their own scopes
// (telemetryReads), so only the moved apps' files are read. Reconcile's
// app policy reads are scoped too (ReconcileConfig.PolicyScope): only the
// moved apps' policies, and never the policy backstop's listing of every
// app's, which the next full pass runs.
func (l *passLegs) scoped(ctx context.Context, moved []string) {
	apps := movedApps(moved)
	l.run(ctx, "scoped pass stages", apps.route, apps.policy)
}

// run is one pass set; keep nil is the unrestricted full pass, and
// policyScope is the scoped pass's ReconcileConfig.PolicyScope (nil on a
// full pass). Each error is one log line, never fatal: the hourly floors
// stand underneath every leg.
func (l *passLegs) run(ctx context.Context, what string, keep func(registry.Route) bool, policyScope func(acct, app string) bool) {
	// Each stage's time, logged together when the set is slow, so the
	// journal says WHICH stage held a promote back.
	var took []string
	t := time.Now()
	// The first run after start reads through a counting wrapper and logs
	// every stage; store is l.store on every other run.
	store := l.store
	var stages *startupSteps
	if l.startup != nil && l.firstRan.CompareAndSwap(false, true) {
		var ops *storeCounter
		store, ops = countStore(l.store)
		stages = l.startup.steps("first pass: ", ops)
		defer stages.total("total")
	}
	mark := func(name string) {
		took = append(took, fmt.Sprintf("%s %s", name, time.Since(t).Round(100*time.Millisecond)))
		t = time.Now()
		stages.done(name)
	}
	defer func(start time.Time) { logSlow(what, start, strings.Join(took, ", ")) }(time.Now())

	cfg := l.cfg()
	cfg.PolicyScope = policyScope
	// The hosts on the box before the reconcile, so the routes it mints
	// have their config before any other leg runs (#1653, confignew.go).
	// A scoped pass delivers them too, whatever app they belong to.
	before := l.hostsBefore()
	// A scoped pass notes the routes the alias pass derives from before its
	// reconcile, to know afterwards whether it minted or adopted one.
	var sources map[string]bool
	if keep != nil {
		sources = aliasSources(l.reg)
	}
	if err := reconcileSerialized(ctx, store, l.reg, cfg); err != nil {
		log.Printf("agent: fast converge reconcile: %v", err)
	}
	mark("reconcile")
	aliases := keep == nil
	if !aliases && gainedAliasSource(sources, l.reg) {
		log.Printf("agent: fast converge: the scoped pass gave this box a new route; its alias leg runs too")
		aliases = true
	}
	if hook := passAfterReconcileHook; hook != nil {
		hook()
	}
	if l.newConfigFirst(ctx, store, before) {
		mark("new config")
	}
	// The plans pass is box-wide (the marker, then every served account's
	// limits record, published as one whole snapshot), so a scoped pass
	// leaves it out: the full pass, the instances floor and the backstop's
	// full pass run it. Before runs and sessions: it publishes the
	// disabled-host snapshot the activator checks before a wake (#1682 M2,
	// Astra R3).
	if keep == nil {
		plansPass(ctx, store, l.reg, os.Getenv)
		mark("plans")
	}
	// Runs and console sessions next, on reconcile's notes (#1682 M2): on
	// Tito's IE they waited ~9 s of a 13 s pass behind build states,
	// telemetry and moves, none of which they read. After the new routes'
	// config, which a run on a new route needs, and the plans snapshot.
	runRunsPass(ctx)
	mark("runs")
	runInteractivePass(ctx)
	mark("interactive")
	// The registry's build-state copies, refreshed at every reconcile
	// (settings spec §4.2), before adopt reads them; refreshAll keeps
	// to its own budget, and the stage is timed apart from reconcile.
	// A scoped pass refreshes only the moved apps' hosts.
	if l.bs != nil {
		l.bs.refreshKept(ctx, keep)
		mark("build states")
	}
	// App edge rules (#1689, edgerules_pass.go): every app this box routes
	// gets its row, the armed edge's precondition for serving it.
	edgeRulesPass(ctx, store, l.reg)
	mark("edge rules")
	telemetryPass(ctx, store, l.reg)
	mark("telemetry")
	// The moves pass takes its own snapshot inside w.pass (spec §4.3): it
	// is handed the plain store, never this pass's reconcile snapshot.
	runMovesPass(ctx, store)
	mark("moves")
	// A serial move may be a forwarded db read: list the queue now. The
	// scoped pass nudges too: a request written through an indexed store
	// may move only the index. The nudge is a non-blocking channel send.
	nudgeDBReads()
	// Aliases are box-wide (every domain claim, every edges file), so the
	// scoped pass leaves them out: the serial-triggered full pass, the
	// instances floor and the backstop's full pass run them. A scoped pass
	// that gave this box a new route runs them as well (#1653): an instance
	// create moves the change index before the console's serial bump lands,
	// so the scoped pass mints the route, and the full pass the bump asks
	// for waits out fastFullClamp behind it. The catch-all name (and any
	// exact alias naming the route) used to wait for that full pass, ten to
	// fifteen seconds after the route. It is the same leg and the same
	// derivation rules, through the same writer, but it removes nothing
	// (aliasPassAdding); the scoped pass shares the full pass's clamp, so it
	// adds at most one alias pass per fastFullClamp, and only when a route
	// arrived.
	if aliases {
		// The deployment's routes are folded once per pass
		// (aliasPassReporting) and handed in, never re-read inside the
		// loop: this leg runs on every serial bump (a seconds cadence),
		// and the fold is a LoadBoxes plus a List plus one Get per edges
		// file. On a fleet of under a dozen boxes that is a handful of
		// Gets per bump, which is accepted here rather than cached — a
		// cache would need its own staleness rule, and a STALE route set
		// is the one thing a security guard must not have. Aliases read
		// the domain claims, not the record families, so they read the
		// bucket. The pass's report feeds the box's domain confirmed time
		// (edge asset cache design §4.2).
		pass := aliasPassReporting
		if keep != nil {
			// The scoped pass's run adds and never removes, and an
			// incomplete one leaves the last pass's publication standing
			// (aliasPassAdding): removal stays with the full passes.
			pass = aliasPassAdding
		}
		if err := pass(ctx, store, l.reg, &aliasClaimCache, boxAssetAuthority, cfg.Region); err != nil {
			log.Printf("agent: fast converge alias pass: %v", err)
		}
		mark("aliases")
	}
	if err := release.PassFilter(ctx, l.reg, store, l.pub, l.optDir, l.restart, keep, l.opts...); err != nil {
		log.Printf("agent: fast converge adopt pass: %v", err)
	}
	mark("adopt")
	if l.priv != nil {
		if err := syncExecSerializedFiltered(ctx, keep, l.reg, store, l.priv, l.dd, l.svc, l.writes); err != nil {
			log.Printf("agent: fast converge config sync: %v", err)
		}
		mark("config")
	}
}
