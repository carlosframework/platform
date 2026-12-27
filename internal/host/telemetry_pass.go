// The analytics switch pass (spec 2026-09-07 §3.3): resolve
// telemetry.json app → account → default for every (account, app) this
// box serves and hand the edge a fresh switch map. The same reads give the
// edge each app's protection switches (probe-burst spec §5a and §5b), app
// level only.
// Rides the serial-triggered full pass and the five-minute instances loop,
// so a console write lands within seconds and the hourly floor stands
// underneath.
package host

import (
	"context"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

var analyticsSink atomic.Pointer[func(map[string]bool)]

// setAnalyticsSink registers where a resolved switch map goes (the edge's
// SetAnalyticsOn), the way setUpstreamSource publishes the prober table.
func setAnalyticsSink(fn func(map[string]bool)) { analyticsSink.Store(&fn) }

// protectionSink is where the protection switches go (the edge's
// SetProtectionSwitches, probe-burst spec §5a and §5b): the same pass, the
// same keys, one map holding both of each app's switches.
var protectionSink atomic.Pointer[func(map[string]edge.ProtectionSwitches)]

func setProtectionSink(fn func(map[string]edge.ProtectionSwitches)) { protectionSink.Store(&fn) }

// assetOwnersSource lists the apps the edge's far asset catch serves without
// a local route (the edge's AssetOwners). The pass resolves their
// protection switches too, so an edge serving only an app's declared assets
// never refuses for an app whose owner turned refusals off, and refuses its
// probes when its owner asked for that.
var assetOwnersSource atomic.Pointer[func() []registry.Route]

func setAssetOwnersSource(fn func() []registry.Route) { assetOwnersSource.Store(&fn) }

// protectionLast is the last known protection switches per app, across
// passes, armed or not: an app whose settings cannot be read keeps it, so a
// failed read never turns refusals on or off. The armed gate's last good
// object covers most of this; this covers the disarmed pass and an app the
// gate has no good object for yet.
var protectionLast = &protectionMemory{}

var telemetryPassMu sync.Mutex

type protectionMemory struct {
	mu sync.Mutex
	m  map[string]edge.ProtectionSwitches
}

// settle is the switch map to push: read's values, and the last known value
// (both off when there is none) for each key in unread. Keys in neither are
// forgotten, so an app that returns starts from what is read for it. An app
// with both switches off is left out.
func (rm *protectionMemory) settle(read map[string]edge.ProtectionSwitches, unread []string) map[string]edge.ProtectionSwitches {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	next := make(map[string]edge.ProtectionSwitches, len(read)+len(unread))
	for k, v := range read {
		next[k] = v
	}
	for _, k := range unread {
		next[k] = rm.m[k]
	}
	rm.m = next
	on := map[string]edge.ProtectionSwitches{}
	for k, v := range next {
		if v != (edge.ProtectionSwitches{}) {
			on[k] = v
		}
	}
	return on
}

func (rm *protectionMemory) reset() {
	rm.mu.Lock()
	rm.m = nil
	rm.mu.Unlock()
}

// telemetrySwitchSet is one pass's answer: the analytics switch map, the
// protection switches of every app whose app-level settings were read (or
// stood in for by the gate's last good object), and the apps whose settings
// could not be had at all.
type telemetrySwitchSet struct {
	analytics  map[string]bool
	protection map[string]edge.ProtectionSwitches
	unread     []string
}

// telemetryReads is what the switch pass remembers between passes while the
// change index is armed (S3 change-index design §5): a gate over the app and
// account scopes, and the last good settings object per key, so a read the
// gate skips, or one that fails, reuses the last good value. A failed read
// marks its scope failed, so the next pass reads it again.
//
// Disarmed, each pass gets a fresh one over a nil watch, and the pass is
// main's (telemetrySwitchesResolve): every app resolves both levels on its
// own, nothing is remembered within or across passes, and a failed read
// leaves only that app off, as before the index.
type telemetryReads struct {
	// Direct resolver calls also use this state without telemetryPassMu;
	// mu protects their gate and last good settings across reads.
	mu   sync.Mutex
	w    *release.ChangeWatch
	gate *release.ReadGate
	last map[string]telemetry.Settings // telemetry.AccountKey / AppKey -> last good object
}

func newTelemetryReads(w *release.ChangeWatch) *telemetryReads {
	return &telemetryReads{w: w, gate: newChangeGateOver(w), last: map[string]telemetry.Settings{}}
}

// telemetryGate is the process's telemetryReads for the armed watch. It is
// rebuilt whenever the armed watch differs from the one it was built over,
// so a pass that ran before arming never pins a nil watch.
var telemetryGate struct {
	mu sync.Mutex
	r  *telemetryReads
}

// currentTelemetryReads is the state a pass uses: telemetryGate's while a
// watch is armed, a fresh one otherwise.
func currentTelemetryReads() *telemetryReads {
	w := armedChangeWatch.Load()
	if w == nil {
		return newTelemetryReads(nil)
	}
	telemetryGate.mu.Lock()
	defer telemetryGate.mu.Unlock()
	if telemetryGate.r == nil || telemetryGate.r.w != w {
		telemetryGate.r = newTelemetryReads(w)
	}
	return telemetryGate.r
}

// telemetrySwitches resolves the count switch for each distinct
// (account, app) among the box's routes. Status routes carry no app and
// are skipped.
func telemetrySwitches(ctx context.Context, s release.Store, reg *registry.Registry) (map[string]bool, error) {
	return telemetrySwitchesWith(ctx, s, reg, currentTelemetryReads(), time.Now())
}

// telemetrySwitchesWith is the analytics half of telemetrySettle over the
// box's routes alone.
func telemetrySwitchesWith(ctx context.Context, s release.Store, reg *registry.Registry, r *telemetryReads, now time.Time) (map[string]bool, error) {
	set, err := telemetrySettle(ctx, s, reg, r, now, nil)
	return set.analytics, err
}

// telemetrySettle is the pass over r at now: the analytics switch and the
// protection switches for each distinct (account, app) among the box's
// routes, and the protection switches for each of owners (the far asset
// catch's apps) that no route already names.
//
// Over a watch, each account's telemetry.json is read at most once per pass,
// however many of its apps the box serves, and each app's at most once; a
// read is skipped when r's gate says its scope has not moved and r holds a
// last good value. A pair with no good value at either level is left OFF for
// analytics and logged: off is the safe side of that switch. The protection
// switches read the app level only, so an app's own read decides them, and an
// app with no good value is reported unread for the caller's last known
// values. Without a watch (disarmed), it is main's pass.
//
// Request budget: the owners add one app-level read per far asset app per
// pass, behind the same gate (none while the app's scope is quiet), and
// never an account read.
func telemetrySettle(ctx context.Context, s release.Store, reg *registry.Registry, r *telemetryReads, now time.Time, owners []registry.Route) (telemetrySwitchSet, error) {
	if r == nil || r.w == nil {
		return telemetrySettleResolve(ctx, s, reg, owners)
	}
	routes, err := reg.List()
	if err != nil {
		return telemetrySwitchSet{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	pass := map[string]error{} // keys this pass has settled, and the error when there is no good value
	set := telemetrySwitchSet{analytics: map[string]bool{}, protection: map[string]edge.ProtectionSwitches{}}
	seen := map[string]bool{}
	for _, rt := range routes {
		if rt.Kind == "status" || rt.App == "" {
			continue
		}
		sqid := release.RouteAccount(rt)
		key := sqid + "/" + rt.App
		if seen[key] {
			continue
		}
		seen[key] = true
		acct, errAcct := r.read(ctx, s, telemetry.AccountKey(sqid), now, pass)
		app, errApp := r.read(ctx, s, telemetry.AppKey(sqid, rt.App), now, pass)
		set.noteProtection(key, app, errApp)
		if err := errors.Join(errAcct, errApp); err != nil {
			log.Printf("agent: telemetry resolve %s: %v (analytics stays off; protection keeps its last known switches if the app level failed)", key, err)
			continue
		}
		if telemetry.Fold(acct, app).Count == telemetry.CountEdge {
			set.analytics[key] = true
		}
	}
	for _, rt := range owners {
		sqid := release.RouteAccount(rt)
		key := sqid + "/" + rt.App
		if rt.App == "" || seen[key] {
			continue
		}
		seen[key] = true
		app, err := r.read(ctx, s, telemetry.AppKey(sqid, rt.App), now, pass)
		if err != nil {
			log.Printf("agent: telemetry resolve %s (assets): %v (protection keeps its last known switches)", key, err)
		}
		set.noteProtection(key, app, err)
	}
	// Objects no route or owner needs any more are forgotten, so a returning
	// app is read afresh.
	for k := range r.last {
		if _, used := pass[k]; !used {
			delete(r.last, k)
		}
	}
	return set, nil
}

// noteProtection files key's protection switches from its app-level
// settings, or marks it unread when there are none to be had.
func (set *telemetrySwitchSet) noteProtection(key string, app telemetry.Settings, err error) {
	if err != nil {
		set.unread = append(set.unread, key)
		return
	}
	sw := edge.ProtectionSwitches{RecordOnly: telemetry.RecordOnly(app), BlockProbes: telemetry.BlockProbes(app)}
	if sw.BlockProbes {
		sw.ProbesExcept = telemetry.ProbesExcept(app)
	}
	set.protection[key] = sw
}

// telemetrySettleResolve is the pass with no change index armed, as before
// the index: each (account, app) reads both of its levels on its own, and a
// pair that fails to resolve is left OFF for analytics and logged, and no
// other pair is. Each owner reads its app level alone.
func telemetrySettleResolve(ctx context.Context, s release.Store, reg *registry.Registry, owners []registry.Route) (telemetrySwitchSet, error) {
	routes, err := reg.List()
	if err != nil {
		return telemetrySwitchSet{}, err
	}
	set := telemetrySwitchSet{analytics: map[string]bool{}, protection: map[string]edge.ProtectionSwitches{}}
	// No store is every default, as telemetry.Resolve answers it: nothing
	// counted, every protection switch off.
	if s == nil {
		return set, nil
	}
	seen := map[string]bool{}
	for _, rt := range routes {
		if rt.Kind == "status" || rt.App == "" {
			continue
		}
		sqid := release.RouteAccount(rt)
		key := sqid + "/" + rt.App
		if seen[key] {
			continue
		}
		seen[key] = true
		acct, _, errAcct := telemetry.Read(ctx, s, telemetry.AccountKey(sqid))
		app, _, errApp := telemetry.Read(ctx, s, telemetry.AppKey(sqid, rt.App))
		set.noteProtection(key, app, errApp)
		if err := errors.Join(errAcct, errApp); err != nil {
			log.Printf("agent: telemetry resolve %s: %v (analytics stays off; protection keeps its last known switches if the app level failed)", key, err)
			continue
		}
		if telemetry.Fold(acct, app).Count == telemetry.CountEdge {
			set.analytics[key] = true
		}
	}
	for _, rt := range owners {
		sqid := release.RouteAccount(rt)
		key := sqid + "/" + rt.App
		if rt.App == "" || seen[key] {
			continue
		}
		seen[key] = true
		app, _, err := telemetry.Read(ctx, s, telemetry.AppKey(sqid, rt.App))
		if err != nil {
			log.Printf("agent: telemetry resolve %s (assets): %v (protection keeps its last known switches)", key, err)
		}
		set.noteProtection(key, app, err)
	}
	return set, nil
}

// read is key's settings for this pass: settled once per pass in pass. The
// last good value stands in when the gate says the key's scope has not moved;
// otherwise the object is read. A failed read keeps the last good value, logs
// it and marks the scope failed; with no last good value it returns the
// error.
func (r *telemetryReads) read(ctx context.Context, s release.Store, key string, now time.Time, pass map[string]error) (telemetry.Settings, error) {
	if err, done := pass[key]; done {
		return r.last[key], err
	}
	scope, gated := release.ChangeScope(key)
	gen, due := r.gate.Due(scope, now)
	if prev, ok := r.last[key]; ok && gated && !due {
		pass[key] = nil
		return prev, nil
	}
	st, _, err := telemetry.Read(ctx, s, key)
	if gated {
		r.gate.Mark(scope, gen, now, err == nil)
	}
	if err == nil {
		r.last[key] = st
		pass[key] = nil
		return st, nil
	}
	if prev, ok := r.last[key]; ok {
		log.Printf("agent: telemetry read %s: %v (the last good value stands; retried next pass)", key, err)
		pass[key] = nil
		return prev, nil
	}
	pass[key] = err
	return telemetry.Settings{}, err
}

// telemetryPass resolves and pushes both switch maps; errors are one log
// line each. A pass that cannot list the routes pushes nothing, so the edge
// keeps the maps it has.
func telemetryPass(ctx context.Context, s release.Store, reg *registry.Registry) {
	// Armed and disarmed passes take turns from the first read through both
	// sinks and the remembered values, so the last read always publishes last.
	telemetryPassMu.Lock()
	defer telemetryPassMu.Unlock()
	aSink, pSink := analyticsSink.Load(), protectionSink.Load()
	if aSink == nil && pSink == nil {
		return
	}
	var owners []registry.Route
	if src := assetOwnersSource.Load(); src != nil && pSink != nil {
		owners = (*src)()
	}
	set, err := telemetrySettle(ctx, s, reg, currentTelemetryReads(), time.Now(), owners)
	if err != nil {
		log.Printf("agent: telemetry pass: %v", err)
		return
	}
	if aSink != nil {
		(*aSink)(set.analytics)
	}
	if pSink != nil {
		(*pSink)(protectionLast.settle(set.protection, set.unread))
	}
}
