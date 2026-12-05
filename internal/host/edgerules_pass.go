package host

// App edge rules on the box (#1689, spec 2026-12-04-edge-reserved-rules §3,
// §5): the pass beside telemetryPass copies each app's edge-rules object from
// the bucket into the registry's app_edge_rules table, and the fetcher reads
// one app's object at once when the armed edge finds a route with no row.
// The edge loads the table on every reload (internal/edge/edgerules.go).
//
// Two things matter most. A read that fails, is refused or returns an object
// that does not parse never clears or weakens a row: only a valid object or
// a confirmed absence replaces one. And every app the edge serves gets a
// row, since an armed edge answers 503 for an app it has none for: every
// routed app, and every app the far asset catch serves without a route.
//
// The pass and the fetcher share one per-app operation (edgeRulesSync). It
// holds the app's lock across the gate's Due, the read, the row write and
// the gate's Mark, so an older read can never land after a newer one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgerules"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const (
	// edgeRulesFetchTimeout bounds one on-demand read by the fetcher, and
	// one attempt to open the deploy store.
	edgeRulesFetchTimeout = 10 * time.Second
	// edgeRulesObjectMax bounds one read of an app's rules object. A valid
	// object is far smaller (48 entries of at most 128 bytes); a larger one
	// is invalid and the row stands.
	edgeRulesObjectMax = 64 << 10
	// edgeRulesOpenBackoff and edgeRulesOpenBackoffMax bound the fetcher's
	// retries to open the deploy store when no loop has published one.
	edgeRulesOpenBackoff    = 30 * time.Second
	edgeRulesOpenBackoffMax = 5 * time.Minute
)

// edgeRulesReadTimeout bounds one read of an app's rules object, its open
// and its body, in a pass or a fetch (Astra R2 P1-6). A var so tests can
// shorten it.
var edgeRulesReadTimeout = 10 * time.Second

// edgeRulesReads is each app's outstanding object read, by its key: a
// channel closed when the reading goroutine exits (Astra R3 P2).
var edgeRulesReads struct {
	sync.Mutex
	m map[string]chan struct{}
}

// errEdgeRulesInvalid marks a definitive invalid result: an object that is
// over edgeRulesObjectMax, does not parse, has another schema, or is not
// valid once normalized. The gate remembers it for its generation.
var errEdgeRulesInvalid = errors.New("edge rules object is not valid")

// edgeRulesPassMu serializes passes: the fast loop's pass set, the instances
// floor and the arming seed may run at once, and each lists the rows, reads
// and deletes as one. A pass takes it before any app's lock.
var edgeRulesPassMu sync.Mutex

// edgeRulesGate is the process's read gate for the edge-rules objects over
// the armed watch. It is rebuilt whenever the armed watch differs from the
// one it was built over, so a pass that ran before arming never pins a nil
// watch (as currentTelemetryReads does).
var edgeRulesGate struct {
	mu sync.Mutex
	w  *release.ChangeWatch
	g  *release.ReadGate
}

// currentEdgeRulesGate is the gate a pass uses: edgeRulesGate's while a
// watch is armed, a fresh one otherwise, over which every read is due.
func currentEdgeRulesGate() *release.ReadGate {
	w := armedChangeWatch.Load()
	if w == nil {
		return newChangeGateOver(nil)
	}
	edgeRulesGate.mu.Lock()
	defer edgeRulesGate.mu.Unlock()
	if edgeRulesGate.g == nil || edgeRulesGate.w != w {
		edgeRulesGate.w, edgeRulesGate.g = w, newChangeGateOver(w)
	}
	return edgeRulesGate.g
}

// edgeRulesStoreRef is the deploy store the passes use, published where the
// fast loop (or the instances loop, or the fetcher's own retry) opens it,
// for the fetcher. Nil until then.
var edgeRulesStoreRef atomic.Pointer[release.Store]

// publishEdgeRulesStore makes s the fetcher's store; the first one wins.
func publishEdgeRulesStore(s release.Store) {
	if s != nil {
		edgeRulesStoreRef.CompareAndSwap(nil, &s)
	}
}

// edgeRulesStore is the published store, nil before any loop opened one.
func edgeRulesStore() release.Store {
	if p := edgeRulesStoreRef.Load(); p != nil {
		return *p
	}
	return nil
}

// edgeRulesFleetBox reports whether this box is on a fleet by role or
// placement (boxOnFleet), whatever its deploy store: the door, a bucket or
// a directory (#1689 R3 P1-4). Fleet boxes are out of edge rules v1 (R2
// C2): such a box never arms its edge and runs no seed, pass or fetcher,
// so its edge enforces no rules and holds no app pending. The console
// refuses rules for an app with instances on a fleet. Region boxes and
// link homes are unaffected.
func edgeRulesFleetBox() bool {
	_, err := resolveFleetIdentity(os.Getenv)
	return boxOnFleet(os.Getenv, err)
}

// seedEdgeRules publishes store for the fetcher and fills the rows of the
// apps already routed here, on a goroutine of its own: an edge armed
// before the store opened found them pending and had no store to read them
// with. fastConvergeLoop calls it as soon as its store opens. The channel
// closes when the seed pass is done. A fleet box seeds nothing
// (edgeRulesFleetBox).
func seedEdgeRules(ctx context.Context, store release.Store, reg *registry.Registry) <-chan struct{} {
	done := make(chan struct{})
	if edgeRulesFleetBox() {
		close(done)
		return done
	}
	publishEdgeRulesStore(store)
	go func() {
		defer close(done)
		edgeRulesPass(ctx, store, reg)
	}()
	return done
}

// armEdgeRules arms app edge rules on e (#1689, spec §3): from here e
// strips each app's reserved headers, answers its private paths 404, and
// answers 503 for an app with no row yet, whose object the fetcher then
// reads at once. EnableEdgeRules reloads before it returns, so the map e
// serves already carries the rows the registry holds. The ready hook calls
// it first, before the tunnel and link loops start and before anything
// else is handed e, so no request reaches e unarmed (Astra R1 P1-2). A
// fleet box leaves e unarmed and starts no fetcher (edgeRulesFleetBox).
func armEdgeRules(ctx context.Context, e *edge.Edge, reg *registry.Registry) {
	if edgeRulesFleetBox() {
		log.Printf("agent: edge rules: not armed on a fleet box (out of v1); this edge enforces no app's rules")
		return
	}
	e.EnableEdgeRules(newEdgeRulesFetcher(ctx, reg).Missing)
}

// edgeRulesPair is one app's row key.
type edgeRulesPair struct{ acct, app string }

// scope is the change-index scope of the pair's object: its app scope.
func (p edgeRulesPair) scope() string {
	scope, _ := release.ChangeScope(edgerules.Key(p.acct, p.app))
	return scope
}

// edgeRulesPairs is the distinct (account, app) pairs among routes whose
// requests the edge checks: every route with an app, whatever its kind
// (internal/edge/edgerules.go, edgeRulesApply).
func edgeRulesPairs(routes []registry.Route) []edgeRulesPair {
	seen := map[edgeRulesPair]bool{}
	var out []edgeRulesPair
	for _, rt := range routes {
		if rt.App == "" {
			continue
		}
		p := edgeRulesPair{release.RouteAccount(rt), rt.App}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// edgeRulesOwners is the apps the edge's far asset catch serves without a
// route (the edge's AssetOwners, the source telemetryPass reads), nil
// before the agent wires it. The catch serves an owner from its store only
// once that owner's row is loaded, so the pass keeps a row for each.
func edgeRulesOwners() []registry.Route {
	if src := assetOwnersSource.Load(); src != nil {
		return (*src)()
	}
	return nil
}

// edgeRulesServed is the pass's input: the box's routes and the asset
// owners, one slice.
func edgeRulesServed(reg *registry.Registry) ([]registry.Route, error) {
	routes, err := reg.List()
	if err != nil {
		return nil, err
	}
	return append(routes, edgeRulesOwners()...), nil
}

// edgeRulesPass keeps app_edge_rules in step with the bucket for every app
// the box serves (spec §3): see edgeRulesPassAt. On a fleet box it does
// nothing (edgeRulesFleetBox).
func edgeRulesPass(ctx context.Context, s release.Store, reg *registry.Registry) {
	if edgeRulesFleetBox() {
		return
	}
	edgeRulesPassAt(ctx, s, reg, time.Now())
}

// edgeRulesPassAt is the pass at now. Each app the box routes, and each app
// the far asset catch serves without a route, is synced (edgeRulesSync):
// read when the gate says its app scope moved, its last read failed or the
// backstop aged it, or when it has no row and nothing remembered for its
// generation. Then rows whose app is neither routed nor an owner are
// deleted. A pass that cannot list the routes or the rows changes nothing.
//
// Request budget (§5): armed, an app's object is read once per app-scope
// generation plus the gate's backstop, a definitive invalid result
// included; disarmed, once per app per pass.
func edgeRulesPassAt(ctx context.Context, s release.Store, reg *registry.Registry, now time.Time) {
	if s == nil || reg == nil {
		return
	}
	edgeRulesPassMu.Lock()
	defer edgeRulesPassMu.Unlock()
	served, err := edgeRulesServed(reg)
	if err != nil {
		log.Printf("agent: edge rules pass: %v (no row changed)", err)
		return
	}
	rows, err := reg.ListEdgeRules()
	if err != nil {
		log.Printf("agent: edge rules pass: %v (no row changed)", err)
		return
	}
	have := make(map[edgeRulesPair]bool, len(rows))
	for _, row := range rows {
		have[edgeRulesPair{row.Account, row.App}] = true
	}
	gate := currentEdgeRulesGate()
	for _, p := range edgeRulesPairs(served) {
		_ = edgeRulesSync(ctx, s, reg, gate, p, now, have[p])
	}
	// Rows whose app is served no longer, judged against a fresh list: a
	// route that arrived during the reads above, and the row the fetcher
	// wrote for it, are kept.
	served, err = edgeRulesServed(reg)
	if err != nil {
		log.Printf("agent: edge rules pass: %v (no row deleted)", err)
		return
	}
	keep := map[edgeRulesPair]bool{}
	for _, p := range edgeRulesPairs(served) {
		keep[p] = true
	}
	for p := range have {
		if !keep[p] {
			edgeRulesForget(ctx, reg, gate, p, now)
		}
	}
}

// edgeRulesApps holds one lock per app being synced, and what each app's
// last definitive invalid read was (its generation), under mu.
var edgeRulesApps = struct {
	mu      sync.Mutex
	locks   map[edgeRulesPair]*edgeRulesAppLock
	invalid map[edgeRulesPair]uint64
}{locks: map[edgeRulesPair]*edgeRulesAppLock{}, invalid: map[edgeRulesPair]uint64{}}

type edgeRulesAppLock struct {
	mu   sync.Mutex
	refs int
}

// edgeRulesAppLockWait, when set, is called when a caller finds p's lock
// held and is about to wait for it. Tests only.
var edgeRulesAppLockWait func(p edgeRulesPair)

// lockEdgeRulesApp takes p's lock and returns its unlock. Locks are made on
// demand and dropped when nobody holds or waits for them.
func lockEdgeRulesApp(p edgeRulesPair) (unlock func()) {
	edgeRulesApps.mu.Lock()
	l := edgeRulesApps.locks[p]
	if l == nil {
		l = &edgeRulesAppLock{}
		edgeRulesApps.locks[p] = l
	}
	l.refs++
	edgeRulesApps.mu.Unlock()
	if !l.mu.TryLock() {
		if hook := edgeRulesAppLockWait; hook != nil {
			hook(p)
		}
		l.mu.Lock()
	}
	return func() {
		l.mu.Unlock()
		edgeRulesApps.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(edgeRulesApps.locks, p)
		}
		edgeRulesApps.mu.Unlock()
	}
}

// rememberEdgeRulesInvalid records (ok true) or clears p's definitive
// invalid read at gen. Called under p's lock.
func rememberEdgeRulesInvalid(p edgeRulesPair, gen uint64, ok bool) {
	edgeRulesApps.mu.Lock()
	defer edgeRulesApps.mu.Unlock()
	if ok {
		edgeRulesApps.invalid[p] = gen
	} else {
		delete(edgeRulesApps.invalid, p)
	}
}

// edgeRulesInvalidAt reports whether p's last definitive read was invalid
// at gen. Called under p's lock.
func edgeRulesInvalidAt(p edgeRulesPair, gen uint64) bool {
	edgeRulesApps.mu.Lock()
	defer edgeRulesApps.mu.Unlock()
	g, ok := edgeRulesApps.invalid[p]
	return ok && g == gen
}

// edgeRulesSync is the one per-app operation the pass and the fetcher
// share. Under p's lock it captures the gate's generation (Due, before the
// read), decides, reads, keeps the row in step (readEdgeRules) and marks
// the gate with the outcome, so a newer read always lands after an older
// one, and a refusal's "no row yet" check and its unconfirmed insert are
// one step.
//
// A scope the gate does not hold due is skipped when the app has a row, or
// when the generation's read was definitively invalid (remembered, so an
// unchanged invalid object is not fetched again). rowKnown is the caller's
// word that a row exists; without it the row is looked up under the lock.
// A valid object, a confirmed absence and a definitive invalid object all
// mark the gate good; a refusal or any other error leaves it due.
func edgeRulesSync(ctx context.Context, s release.Store, reg *registry.Registry, gate *release.ReadGate, p edgeRulesPair, now time.Time, rowKnown bool) error {
	unlock := lockEdgeRulesApp(p)
	defer unlock()
	scope := p.scope()
	gen, due := gate.Due(scope, now)
	if !due {
		if rowKnown || edgeRulesInvalidAt(p, gen) {
			return nil
		}
		if _, found, err := edgeRulesRowFor(reg, p.acct, p.app); err == nil && found {
			return nil
		}
	}
	err := readEdgeRules(ctx, s, reg, p.acct, p.app)
	invalid := errors.Is(err, errEdgeRulesInvalid)
	rememberEdgeRulesInvalid(p, gen, invalid)
	gate.Mark(scope, gen, now, err == nil || invalid)
	return err
}

// edgeRulesForget deletes p's row (its app is served here no longer) under
// p's lock, and leaves its scope due, so a route that brings the app back
// reads it again rather than trusting a mark made while it had a row.
func edgeRulesForget(ctx context.Context, reg *registry.Registry, gate *release.ReadGate, p edgeRulesPair, now time.Time) {
	unlock := lockEdgeRulesApp(p)
	defer unlock()
	if err := reg.DeleteEdgeRules(ctx, p.acct, p.app); err != nil {
		log.Printf("agent: edge rules %s/%s: delete the row of an app this box no longer serves: %v", p.acct, p.app, err)
		return
	}
	rememberEdgeRulesInvalid(p, 0, false)
	gate.Mark(p.scope(), 0, now, false)
}

// edgeRulesDoorMarks is the capability a fleet box's store door client
// reports (internal/fleetapi): whether its door has said it marks the
// absence of edge-rules keys. A store without the method is never a
// current door's.
type edgeRulesDoorMarks interface{ StoreMarksEdgeRules() bool }

// storeMarksEdgeRules reports whether s's door is known to mark edge-rules
// absence, so an unmarked 404 from it is a refusal and never an old hub's.
func storeMarksEdgeRules(s release.Store) bool {
	m, ok := s.(edgeRulesDoorMarks)
	return ok && m.StoreMarksEdgeRules()
}

// readEdgeRulesObject reads key through Open with at most
// edgeRulesObjectMax bytes buffered. Oversize is errEdgeRulesInvalid. It
// never falls back to Get, which buffers the whole object (Astra R2 P2): a
// store that cannot stream answers errors.ErrUnsupported, an ordinary
// error, so the row stands. Every deploy store the agent opens streams
// (S3, the directory store, the fleet door), and so do the counting
// wrappers around them. The host keeps no ETag, so none is computed.
//
// The read, its open and its body, has its own edgeRulesReadTimeout (Astra
// R2 P1-6), so one stalled app cannot hold the pass, and the pass lock,
// from the apps after it. The body is read on a goroutine of its own and
// closed at the deadline, so a body that ignores its context cannot hold
// the caller either. A timeout is an ordinary error: the row stands and
// the app stays due. A body whose Close does not end its Read leaves that
// goroutine running, so each app has at most one (claimEdgeRulesRead):
// until it exits, the app's next read opens nothing and fails the same
// ordinary way (Astra R3 P2 reader lifetime).
func readEdgeRulesObject(ctx context.Context, s release.Store, key string) ([]byte, error) {
	exited, ok := claimEdgeRulesRead(key)
	if !ok {
		return nil, fmt.Errorf("read %s: an earlier read is still running", key)
	}
	ctx, cancel := context.WithTimeout(ctx, edgeRulesReadTimeout)
	defer cancel()
	rc, _, err := release.OpenObjectStreaming(ctx, s, key)
	if err != nil {
		exited()
		return nil, err
	}
	type read struct {
		body []byte
		err  error
	}
	done := make(chan read, 1)
	go func() {
		body, err := io.ReadAll(io.LimitReader(rc, edgeRulesObjectMax+1))
		exited() // before the send, so a caller that has the body finds the slot free
		done <- read{body, err}
	}()
	var body []byte
	select {
	case r := <-done:
		rc.Close()
		body, err = r.body, r.err
	case <-ctx.Done():
		rc.Close()
		return nil, fmt.Errorf("read %s: %w", key, ctx.Err())
	}
	if err != nil {
		return nil, err
	}
	if len(body) > edgeRulesObjectMax {
		return nil, fmt.Errorf("%w: over %d bytes", errEdgeRulesInvalid, edgeRulesObjectMax)
	}
	return body, nil
}

// claimEdgeRulesRead takes key's read slot, false while an earlier read of
// key is still running. exited frees it; call it once, when the read ends.
func claimEdgeRulesRead(key string) (exited func(), ok bool) {
	edgeRulesReads.Lock()
	defer edgeRulesReads.Unlock()
	if _, busy := edgeRulesReads.m[key]; busy {
		return nil, false
	}
	if edgeRulesReads.m == nil {
		edgeRulesReads.m = map[string]chan struct{}{}
	}
	ch := make(chan struct{})
	edgeRulesReads.m[key] = ch
	return func() {
		edgeRulesReads.Lock()
		delete(edgeRulesReads.m, key)
		edgeRulesReads.Unlock()
		close(ch)
	}, true
}

// readEdgeRules reads acct/app's edge-rules object and keeps its row in step
// (spec §3). Called under the app's lock (edgeRulesSync):
//
//   - a valid object (an empty one included) replaces the row with its
//     normalized rules, when that exact stored form is valid too;
//   - an absent object replaces it with empty rules;
//   - a refused read keeps a row there is. With none, a door known to mark
//     absence (edgeRulesDoorMarks) has refused for real, so the app stays
//     pending; any other store's refusal writes empty rules marked
//     unconfirmed, so the app is served without rules until a read can
//     confirm (the one bounded fail-open case, §3 version skew);
//   - an object over edgeRulesObjectMax, one that does not parse, has a
//     schema other than 1 or is invalid once normalized keeps the row and
//     returns errEdgeRulesInvalid;
//   - any other error keeps the row as it is.
//
// Every case but the first two returns the error, logged here.
func readEdgeRules(ctx context.Context, s release.Store, reg *registry.Registry, acct, app string) error {
	body, err := readEdgeRulesObject(ctx, s, edgerules.Key(acct, app))
	switch {
	case err == nil:
		rules, perr := edgerules.Parse(body)
		if perr == nil {
			rules, perr = edgerules.NormalizeValid(rules)
		}
		if perr != nil {
			// %q: the error holds a stored entry as written, control
			// bytes and all.
			log.Printf("agent: edge rules %s/%s: %q (the row stands; read again when the object changes)", acct, app, perr)
			return fmt.Errorf("%w: %w", errEdgeRulesInvalid, perr)
		}
		return writeEdgeRules(ctx, reg, acct, app, rules, false)
	case errors.Is(err, errEdgeRulesInvalid):
		log.Printf("agent: edge rules %s/%s: %v (the row stands; read again when the object changes)", acct, app, err)
		return err
	// Before ErrNotExist: a refusal is never read as an absence.
	case errors.Is(err, release.ErrRefused):
		_, found, lerr := edgeRulesRowFor(reg, acct, app)
		switch {
		case lerr != nil:
			log.Printf("agent: edge rules %s/%s: %v, and the rows will not list: %v (nothing written)", acct, app, err, lerr)
			return errors.Join(err, lerr)
		case found:
			log.Printf("agent: edge rules %s/%s: %v (the row stands; read again next pass)", acct, app, err)
		case storeMarksEdgeRules(s):
			log.Printf("agent: edge rules %s/%s: %v (the store door refused; the app stays pending until a read succeeds)", acct, app, err)
		default:
			if werr := writeEdgeRules(ctx, reg, acct, app, edgerules.Rules{}, true); werr != nil {
				return errors.Join(err, werr)
			}
			log.Printf("agent: edge rules %s/%s: store door cannot confirm absence; serving without rules until it can", acct, app)
		}
		return err
	case errors.Is(err, os.ErrNotExist):
		return writeEdgeRules(ctx, reg, acct, app, edgerules.Rules{}, false)
	default:
		log.Printf("agent: edge rules %s/%s: %v (the row stands; read again next pass)", acct, app, err)
		return err
	}
}

// writeEdgeRules stores rules, normalized, as acct/app's row.
func writeEdgeRules(ctx context.Context, reg *registry.Registry, acct, app string, rules edgerules.Rules, unconfirmed bool) error {
	body, err := json.Marshal(edgerules.Normalize(rules))
	if err == nil {
		err = reg.SetEdgeRules(ctx, registry.EdgeRulesRow{Account: acct, App: app, Rules: body, Unconfirmed: unconfirmed})
	}
	if err != nil {
		log.Printf("agent: edge rules %s/%s: write the row: %v", acct, app, err)
	}
	return err
}

// edgeRulesRowFor is acct/app's row, and whether there is one.
func edgeRulesRowFor(reg *registry.Registry, acct, app string) (registry.EdgeRulesRow, bool, error) {
	rows, err := reg.ListEdgeRules()
	if err != nil {
		return registry.EdgeRulesRow{}, false, err
	}
	for _, row := range rows {
		if row.Account == acct && row.App == app {
			return row, true, nil
		}
	}
	return registry.EdgeRulesRow{}, false, nil
}

// edgeRulesFetcher is the armed edge's missing-rules hook: it reads an
// app's object at once, outside the pass, so an app's first route on the
// box waits one store read rather than a pass. Its reads go through
// edgeRulesSync, so they take the app's lock and mark the gate like the
// pass's: a successful read leaves the next pass nothing to read.
type edgeRulesFetcher struct {
	ctx     context.Context                              // the agent's lifetime
	store   func() release.Store                         // the published store, nil before one opens
	publish func(release.Store)                          // publishes a store the fetcher opened
	open    func(context.Context) (release.Store, error) // opens the deploy store; nil: never retry
	after   func(time.Duration) <-chan time.Time
	reg     *registry.Registry
	// fetched, when set, is called after each fetch. Tests only.
	fetched func(account, app string, err error)

	mu       sync.Mutex
	inFlight map[edgeRulesPair]bool
	waiting  map[edgeRulesPair]bool // apps missed while no store was open
	retrying bool
}

// newEdgeRulesFetcher is the agent's fetcher: over the store the loops
// publish, retrying openDeployStore itself while none has.
func newEdgeRulesFetcher(ctx context.Context, reg *registry.Registry) *edgeRulesFetcher {
	return &edgeRulesFetcher{ctx: ctx, store: edgeRulesStore, publish: publishEdgeRulesStore, open: openDeployStore, after: time.After, reg: reg}
}

// Missing reads account/app's object on a goroutine of its own, within
// edgeRulesFetchTimeout, and returns at once. The edge calls it after every
// reload that finds the app without a row, so a call for an app already
// being read does nothing. With no store open yet, the app waits for the
// fetcher's own retry (retryOpen).
func (f *edgeRulesFetcher) Missing(account, app string) {
	if f.store == nil || account == "" || app == "" {
		return
	}
	p := edgeRulesPair{account, app}
	if s := f.store(); s != nil {
		f.fetch(s, p)
		return
	}
	f.wait(p)
}

// fetch reads p through s on a goroutine of its own, unless p is already
// being read.
func (f *edgeRulesFetcher) fetch(s release.Store, p edgeRulesPair) {
	f.mu.Lock()
	if f.inFlight == nil {
		f.inFlight = map[edgeRulesPair]bool{}
	}
	if f.inFlight[p] {
		f.mu.Unlock()
		return
	}
	f.inFlight[p] = true
	f.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(f.ctx, edgeRulesFetchTimeout)
		err := edgeRulesSync(ctx, s, f.reg, currentEdgeRulesGate(), p, time.Now(), false)
		cancel()
		f.mu.Lock()
		delete(f.inFlight, p)
		f.mu.Unlock()
		if f.fetched != nil {
			f.fetched(p.acct, p.app, err)
		}
	}()
}

// wait notes p for when a store opens, and starts the retry if none runs.
func (f *edgeRulesFetcher) wait(p edgeRulesPair) {
	if f.open == nil {
		return
	}
	f.mu.Lock()
	if f.waiting == nil {
		f.waiting = map[edgeRulesPair]bool{}
	}
	f.waiting[p] = true
	start := !f.retrying
	f.retrying = true
	f.mu.Unlock()
	if start {
		go f.retryOpen()
	}
}

// retryOpen waits, then takes the published store or opens the deploy
// store itself, backing off from edgeRulesOpenBackoff to
// edgeRulesOpenBackoffMax while it will not open. On success it publishes
// the store and reads every app that waited. It never answers for an app
// while no store is open: those stay pending (fail closed).
func (f *edgeRulesFetcher) retryOpen() {
	for backoff := edgeRulesOpenBackoff; ; backoff = min(2*backoff, edgeRulesOpenBackoffMax) {
		select {
		case <-f.ctx.Done():
			return
		case <-f.after(backoff):
		}
		s := f.store()
		if s == nil {
			ctx, cancel := context.WithTimeout(f.ctx, edgeRulesFetchTimeout)
			opened, err := f.open(ctx)
			cancel()
			if err != nil || opened == nil {
				log.Printf("agent: edge rules: no deploy store to read missing apps with: %v (retrying)", err)
				continue
			}
			f.publish(opened)
			if s = f.store(); s == nil {
				s = opened
			}
		}
		f.mu.Lock()
		waiting := f.waiting
		f.waiting, f.retrying = nil, false
		f.mu.Unlock()
		for p := range waiting {
			f.fetch(s, p)
		}
		return
	}
}
