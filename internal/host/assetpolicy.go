package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The home box's publication rule for the edge asset cache (design §3.3,
// §4.1, §4.2).

// edgeAssets is a host's "assets" block in the edges file:
//
//	"assets": {"paths": ["/assets/"], "gen": "9f2c41d07a3be516", "at": 1792828800, "primary": "shop.example.com"}
//
// At is the host's authority time in Unix seconds (assetAuthority.hostAt).
// Primary is the route hostname the block was decided for: the host itself,
// or an alias's target (plan 3 drift D4). Additive: a reader that predates it
// ignores it.
type edgeAssets struct {
	Paths   []string `json:"paths"`
	Gen     string   `json:"gen"`
	At      int64    `json:"at"`
	Primary string   `json:"primary,omitempty"`
}

const (
	// assetFreshFor: a host whose authority time is older than this catches
	// nothing, on any edge, the home included (design §4.2).
	assetFreshFor = time.Hour
	// assetRewriteAfter: the edges file is rewritten when a published at
	// would advance by this much, so a healthy host's published at stays
	// well inside assetFreshFor without a write on every pass.
	assetRewriteAfter = 20 * time.Minute
)

// assetCacheArmed is the arming switch: CARLOS_ASSET_CACHE=1 exactly. Only an
// armed box publishes assets blocks, so far edges catch a host only when its
// home is armed (design §4.1, astra B3).
func assetCacheArmed(getenv func(string) string) bool {
	return getenv("CARLOS_ASSET_CACHE") == "1"
}

// servingBuild answers the build host's current generation runs, when the
// box has generations and the host has one: the activator's
// ServingGen(host).Build. False otherwise, which includes a sleeping
// instance. The edges file writer has no activator handle, so the agent hands
// it this.
type servingBuild func(host string) (build string, ok bool)

// noServingBuild is servingBuild on a box without generations.
func noServingBuild(string) (string, bool) { return "", false }

// servingBuildsDigest hashes every local route's serving build. The edges file
// loop folds it into its change key beside the registry Fingerprint, so a
// generation switch, which changes no registry row, republishes within one
// watch interval (astra P1-13).
func servingBuildsDigest(routes []registry.Route, sb servingBuild) string {
	if sb == nil {
		sb = noServingBuild
	}
	h := sha256.New()
	hosts := make([]string, 0, len(routes))
	for _, r := range routes {
		hosts = append(hosts, r.Host)
	}
	slices.Sort(hosts)
	for _, host := range hosts {
		if b, ok := sb(host); ok {
			fmt.Fprintf(h, "%s\x1f%s\x1e", host, b)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// edgesChangeKey is the edges file loop's change key on an armed box: the
// registry fingerprint and the serving-build digest together.
func edgesChangeKey(fp, servingDigest string) string {
	return fp + "\x1dserving\x1e" + servingDigest
}

// assetPolicy decides, for each hostname this box serves, whether it catches
// assets and with what block. It holds the registry, the authority clocks,
// the manifest cache and the serving-build function. Publish is the edges
// file's rule; For and Declared are what plan 3's edge consumes through
// edge.LocalAssets. The writer's own state (written, knownAt) is touched only
// by the edges file loop's goroutine.
type assetPolicy struct {
	reg  *registry.Registry
	auth *assetAuthority
	// manifests is the manifest cache, published once by bindManifests (or
	// at construction). Nil until then: the agent hands the policy to the
	// edge before the edges file loop has opened its store, so requests may
	// ask DeclaresPrefix before the bind (R3-6).
	manifests atomic.Pointer[assetManifestCache]
	serving   servingBuild

	// written is the block this process last wrote for each host, with the
	// owner it was decided for: rewriteDue's input, and what a pass that
	// overlapped a records or alias pass publishes instead of deciding.
	written map[string]writtenAssets
	// knownAt is auth.known as of the last settled pass.
	knownAt uint64
	// torn is set when the last writer pass overlapped a records or alias
	// pass and so decided nothing; the loop runs another pass on the next
	// tick (rewriteDue).
	torn bool
	// lastDigest is the serving-build digest of the last read that worked.
	lastDigest string

	// betweenReads, when set, runs between a decision's path-rows read and
	// its aliases read, the window a concurrent pass can tear. Tests only.
	betweenReads func()

	// snap is the last settled decision For and Declared answer from, stored
	// only by the edges file writer.
	snap atomic.Pointer[assetSnapshot]

	// The page cache's background declaration reads (DeclaresPrefix,
	// WantDeclarations): the builds waiting to be read, keyed by
	// assetManifestKey; when each failed read may be tried again; and
	// whether the loader goroutine is running. All under wantMu.
	wantMu      sync.Mutex
	wantQueue   map[string]wantedBuild
	wantFailed  map[string]time.Time
	wantRunning bool

	// publishing gates the whole policy for the writer (active): false until
	// the ready hook has opened this box's asset store and armed its edge
	// (armEdgeAssetCache), so an edges file never advertises a home that
	// cannot answer or acknowledge a fill. Set by the ready hook, read by
	// the writer's goroutine.
	publishing atomic.Bool
}

type writtenAssets struct {
	account, app string
	block        edgeAssets
}

var _ edge.LocalAssets = (*assetPolicy)(nil)

// armAssetPolicy builds the box's policy, or nil when the box is not armed:
// the writer then publishes no assets blocks and reads no manifests.
func armAssetPolicy(getenv func(string) string, reg *registry.Registry, auth *assetAuthority, manifests *assetManifestCache, sb servingBuild) *assetPolicy {
	if !assetCacheArmed(getenv) {
		return nil
	}
	if sb == nil {
		sb = noServingBuild
	}
	p := &assetPolicy{reg: reg, auth: auth, serving: sb, written: map[string]writtenAssets{}}
	if manifests != nil {
		p.manifests.Store(manifests)
	}
	return p
}

// allowPublication opens the writer's gate (active): the box's asset store
// is open and its edge armed, so the edges file may carry assets blocks.
func (p *assetPolicy) allowPublication() {
	if p != nil {
		p.publishing.Store(true)
	}
}

// active is the policy the edges file writer works with: p once publication
// is allowed, else nil, which the writer treats exactly as an unarmed box
// (no assets blocks, no manifest reads, no snapshot, no rewrite due). An
// armed box whose store failed to open, and every armed box in the moment
// before its ready hook runs, so publishes nothing (Task 7 review fix 1).
func (p *assetPolicy) active() *assetPolicy {
	if p == nil || !p.publishing.Load() {
		return nil
	}
	return p
}

// bindManifests gives a policy built without a manifest cache the one the
// edges file loop reads through its own store handle. The agent builds the
// one policy before that loop has opened the store, and hands it to both the
// loop and the edge (drift D12); the loop binds it once, before its first
// pass. For, Declared and AssetsReady never touch it; DeclaresPrefix and
// the background declaration loader read it through the atomic pointer, so
// the edge may already be calling them, and answers unknown until the bind
// (R3-6). A policy that already has a cache keeps it.
func (p *assetPolicy) bindManifests(c *assetManifestCache) {
	if p != nil && c != nil {
		p.manifests.CompareAndSwap(nil, c)
	}
}

// AssetsReady reports whether the writer has stored its first settled
// snapshot. Until it has, For answers false for every host because nothing
// has been decided yet, not because a host stopped catching, and the edge's
// sweep keeps the entries it would otherwise judge (§7). Safe for concurrent
// calls.
func (p *assetPolicy) AssetsReady() bool { return p.current() != nil }

// assetInputs is the registry state one decision reads.
type assetInputs struct {
	byHost map[string]registry.Route
	// aliasOf maps each exact alias name (never "*.") to its primary.
	aliasOf map[string]string
	// pathHosts holds every hostname with a route_paths row. Since path
	// routes across boxes (#186) every box holds the rows of every
	// path-routed host, served here or not, so the refusal below is the same
	// answer on every box.
	pathHosts map[string]bool
	// owners is servedOwners over the served rows.
	owners map[string]*hostOwner
	// platformOf maps a platform alias the edge serves with its instance's
	// entry to that instance's host; platformRefused holds the ones the edge
	// does not serve (edge.PlatformAliasFold).
	platformOf      map[string]string
	platformRefused map[string]bool
}

func newAssetInputs(routes []registry.Route, served map[string]edgeHost, paths []registry.RoutePath, aliases []registry.RouteAlias, owners map[string]*hostOwner) assetInputs {
	in := assetInputs{byHost: make(map[string]registry.Route, len(routes)), aliasOf: map[string]string{},
		pathHosts: map[string]bool{}, owners: owners}
	// Platform aliases resolve as the edge resolves them (#338 follow-up),
	// so the policy names the primary the edge serves the alias with.
	in.platformOf, in.platformRefused = edge.PlatformAliasFold(routes)
	for _, r := range routes {
		in.byHost[r.Host] = r
	}
	for _, p := range paths {
		in.pathHosts[p.Host] = true
	}
	for _, a := range aliases {
		if a.Alias == "" || strings.HasPrefix(a.Alias, "*.") {
			continue
		}
		in.aliasOf[a.Alias] = a.Host
	}
	if in.owners == nil {
		in.owners = servedOwners(routes, served, paths)
	}
	return in
}

// readAssetInputs reads the inputs fresh from the registry, with the served
// set the writer would start from (ready, never a sidecar).
func (p *assetPolicy) readAssetInputs() (assetInputs, error) {
	routes, err := p.reg.List()
	if err != nil {
		return assetInputs{}, err
	}
	paths, err := p.reg.ListPaths()
	if err != nil {
		return assetInputs{}, err
	}
	if p.betweenReads != nil {
		p.betweenReads()
	}
	aliases, err := p.reg.ListAliases()
	if err != nil {
		return assetInputs{}, err
	}
	served := make(map[string]edgeHost, len(routes))
	for _, r := range routes {
		if r.Status == "ready" && !r.IsSidecar() {
			served[r.Host] = edgeHost{}
		}
	}
	return newAssetInputs(routes, served, paths, aliases, nil), nil
}

// primary resolves host to the route the edge serves it with: its own row,
// or for an exact alias its primary's (a real route beats an alias).
func (in assetInputs) primary(host string) (registry.Route, bool) {
	if in.platformRefused[host] {
		return registry.Route{}, false
	}
	if src, ok := in.platformOf[host]; ok {
		r, ok := in.byHost[src]
		return r, ok
	}
	if r, ok := in.byHost[host]; ok {
		return r, true
	}
	if ph, ok := in.aliasOf[host]; ok {
		// A hostname attached to a platform alias is refused, not resolved
		// through it: the cache never holds it (Astra r2 P2, stopping rule 2:
		// refused up front rather than a third resolution fix). The minted
		// apex row carries no asset generation, so this is what it got
		// before platform aliases were folded.
		if _, viaPlatform := in.platformOf[ph]; viaPlatform || in.platformRefused[ph] {
			return registry.Route{}, false
		}
		r, ok := in.byHost[ph]
		return r, ok
	}
	return registry.Route{}, false
}

// decide is the publication rule for one hostname. pooledOK drops the pooled
// exclusion (For: a pooled route still catches on the boxes that serve it).
// It reads a build's manifest from the bucket the first time it needs it, so
// it runs on the writer's schedule (and in Publish), never per request.
func (p *assetPolicy) decide(ctx context.Context, in assetInputs, clocks assetClocks, host string, pooledOK bool) (edge.HostAssets, bool) {
	if p == nil || host == "" || strings.HasPrefix(host, "*.") {
		return edge.HostAssets{}, false
	}
	r, ok := in.primary(host)
	if !ok || r.Status != "ready" || r.IsSidecar() {
		return edge.HostAssets{}, false
	}
	// The record's opt-out and generation, a gate of either kind
	// (Route.Gated), and the import gate of the row the hostname resolves to
	// (an alias resolves to its primary's row, and a hostname with path rows
	// is refused below).
	if r.AssetsOff || r.AssetGen == "" || r.Gated() || r.ImportGate != "" {
		return edge.HostAssets{}, false
	}
	// A plan throttle in force on the row's account, or a lapse that turned
	// off the hostname or the primary it resolves to (plans 4c, 4d), as the
	// plans snapshot this box already holds says (plansPass; no read of its
	// own). Nothing is published or caught for it, so a far edge forwards an
	// ordinary hop and this box throttles it or answers the disabled page
	// (final review F2, F3).
	if _, throttled := planThrottleFor(r); throttled || planDisabledFor(r, host) {
		return edge.HostAssets{}, false
	}
	// Any path-prefix row at all, on the name or on the primary it is served
	// with: one hostname-wide declaration cannot describe what different
	// targets serve.
	if in.pathHosts[host] || in.pathHosts[r.Host] {
		return edge.HostAssets{}, false
	}
	o := in.owners[r.Host]
	if o == nil {
		return edge.HostAssets{}, false
	}
	acct, app := o.owner()
	if acct == "" || app == "" {
		return edge.HostAssets{}, false
	}
	at, ok := clocks.hostAt(acct, app)
	if !ok {
		return edge.HostAssets{}, false
	}
	builds := []string{r.Version}
	if b, ok := p.serving(r.Host); ok && b != "" {
		builds = append(builds, b)
	}
	var paths []string
	var sizes []int
	for _, b := range builds {
		d, ok := p.manifests.Load().declared(ctx, acct, app, b)
		if !ok {
			continue // that build publishes no paths until it can be read
		}
		paths = append(paths, d.Paths...)
		sizes = append(sizes, d.Sizes...)
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	if len(paths) == 0 {
		return edge.HostAssets{}, false
	}
	slices.Sort(sizes)
	sizes = slices.Compact(sizes)
	// Pooled last, after the manifests are read: the writer's pass is what
	// fills the cache For answers from, and a pooled route still catches on
	// the boxes that serve it.
	if r.Pool != "" && !pooledOK {
		return edge.HostAssets{}, false
	}
	return edge.HostAssets{Account: acct, App: app, Paths: paths, Sizes: sizes, Gen: r.AssetGen, At: at, Primary: r.Host}, true
}

// Publish is the edges file's rule for host, over the registry as it is now.
// The writer applies the same rule to the rows it has already read. Neither
// publishes the sizes: only a box with the route resizes (edge image resize
// spec §6), and it reads them from its own policy.
func (p *assetPolicy) Publish(host string) (edgeAssets, bool) {
	if p == nil {
		return edgeAssets{}, false
	}
	clocks := p.auth.snapshot() // before the registry reads: see assetClocks
	in, err := p.readAssetInputs()
	if err != nil || !p.auth.settled(clocks) {
		return edgeAssets{}, false
	}
	a, ok := p.decide(context.Background(), in, clocks, host, false)
	if !ok {
		return edgeAssets{}, false
	}
	return edgeAssets{Paths: a.Paths, Gen: a.Gen, At: a.At.Unix(), Primary: a.Primary}, true
}

// For is the home's own catch for host (edge.LocalAssets): the rule without
// the pooled exclusion, answered only while the authority time is within
// assetFreshFor.
//
// It answers from the last settled decision (assetSnapshot), never by
// reading the registry or the bucket, and false until the writer has stored
// the first one: while a records or alias pass
// runs, the previous snapshot keeps answering with its own at, so the home
// keeps serving cached assets and never wakes a hibernating instance for a
// hit (design G4). The freshness rule applies to that at, so a box whose
// passes never settle stops catching within the hour. Safe for concurrent
// calls.
func (p *assetPolicy) For(host string) (edge.HostAssets, bool) {
	s := p.current()
	if s == nil {
		return edge.HostAssets{}, false
	}
	a, ok := s.hosts[host]
	if !ok || p.auth.now().Sub(a.At) > assetFreshFor {
		return edge.HostAssets{}, false
	}
	a.Paths = slices.Clone(a.Paths)
	a.Sizes = slices.Clone(a.Sizes)
	return a, true
}

// Declared reports whether build, of the app host catches for, declares a
// prefix of path (edge.LocalAssets). It answers from the same snapshot as
// For: a host the snapshot does not catch, or a build whose manifest had not
// been read when the snapshot was taken, declares nothing.
func (p *assetPolicy) Declared(host, build, path string) bool {
	if build == "" {
		return false
	}
	s := p.current()
	if s == nil {
		return false
	}
	a, ok := s.hosts[host]
	if !ok {
		return false
	}
	paths := s.builds[assetManifestKey(a.Account, a.App, build)]
	return slices.ContainsFunc(paths, func(prefix string) bool { return strings.HasPrefix(path, prefix) })
}

// assetDeclarationsQueueMax bounds the builds waiting for a background
// declaration read; a build asked for while it is full is asked again by a
// later request.
const assetDeclarationsQueueMax = 64

// assetDeclarationsRetry is how long a build whose declaration read failed
// waits before a request may queue it again, so a missing manifest is not
// read at the request rate.
const assetDeclarationsRetry = time.Minute

// assetDeclarationsReadTimeout bounds one background manifest read.
const assetDeclarationsReadTimeout = 30 * time.Second

// wantedBuild is one build waiting for a background declaration read.
type wantedBuild struct{ acct, app, build string }

var _ interface {
	DeclaresPrefix(account, app, build, path string) (declared, known bool)
} = (*assetPolicy)(nil)

// DeclaresPrefix reports whether build of account/app, the serving route's
// own owner and build as the edge holds them, declares an asset prefix of
// path (the page cache's rule, edge page cache plan 1 Task 7, P2-9 and
// R2-5): declared prefixes belong to the asset cache, so a page under one is
// never stored. The owner comes from the caller, never from a snapshot, so
// the answer is always the serving app's manifest, even just after a route
// changed owner. known is false when the answer is not held: the manifest
// cache is not bound yet (R3-6), an argument is empty, or the build's
// manifest has not been read. In the last case it queues a background read
// (WantDeclarations), so a later request knows. It reads only the manifest
// cache, never the bucket, and AssetsOff does not change its answer. Safe
// for concurrent calls.
func (p *assetPolicy) DeclaresPrefix(account, app, build, path string) (declared, known bool) {
	if p == nil || account == "" || app == "" || build == "" {
		return false, false
	}
	c := p.manifests.Load()
	if c == nil {
		return false, false
	}
	paths, ok := c.cached(account, app, build)
	if !ok {
		p.WantDeclarations(account, app, build)
		return false, false
	}
	return slices.ContainsFunc(paths, func(prefix string) bool { return prefix != "" && strings.HasPrefix(path, prefix) }), true
}

// WantDeclarations queues a background read of acct/app build's manifest
// into the manifest cache, on the policy's own goroutine, never the caller's.
// A build already held, already queued, or whose last read failed within
// assetDeclarationsRetry is not queued again, and the queue holds at most
// assetDeclarationsQueueMax builds.
func (p *assetPolicy) WantDeclarations(acct, app, build string) {
	if p == nil || acct == "" || app == "" || build == "" {
		return
	}
	c := p.manifests.Load()
	if c == nil {
		return
	}
	if _, ok := c.cached(acct, app, build); ok {
		return
	}
	k := assetManifestKey(acct, app, build)
	now := time.Now()
	p.wantMu.Lock()
	defer p.wantMu.Unlock()
	if until, ok := p.wantFailed[k]; ok {
		if now.Before(until) {
			return
		}
		delete(p.wantFailed, k)
	}
	if _, ok := p.wantQueue[k]; ok || len(p.wantQueue) >= assetDeclarationsQueueMax {
		return
	}
	if p.wantQueue == nil {
		p.wantQueue = map[string]wantedBuild{}
	}
	p.wantQueue[k] = wantedBuild{acct: acct, app: app, build: build}
	if !p.wantRunning {
		p.wantRunning = true
		go p.loadDeclarations(c)
	}
}

// loadDeclarations reads the queued builds' manifests into c one at a time,
// and returns when the queue is empty. A build stays in the queue while it
// is read, so it is not queued twice; a failed read is remembered for
// assetDeclarationsRetry.
func (p *assetPolicy) loadDeclarations(c *assetManifestCache) {
	for {
		p.wantMu.Lock()
		var k string
		var w wantedBuild
		for k, w = range p.wantQueue {
			break
		}
		if k == "" {
			p.wantRunning = false
			p.wantMu.Unlock()
			return
		}
		p.wantMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), assetDeclarationsReadTimeout)
		_, ok := c.paths(ctx, w.acct, w.app, w.build)
		cancel()

		now := time.Now()
		p.wantMu.Lock()
		delete(p.wantQueue, k)
		if !ok {
			if p.wantFailed == nil {
				p.wantFailed = map[string]time.Time{}
			}
			for fk, until := range p.wantFailed {
				if !now.Before(until) {
					delete(p.wantFailed, fk)
				}
			}
			p.wantFailed[k] = now.Add(assetDeclarationsRetry)
		}
		p.wantMu.Unlock()
		if !ok {
			log.Printf("agent: page cache: could not read the asset declarations of %s %s build %s; its pages are not cached until a later read works", w.acct, w.app, w.build)
		}
	}
}

// assetSnapshot is one settled decision for every hostname this box could
// catch for itself: For's answers (pooled routes included, aliases whatever
// their DNS) and the declared paths of every build the manifest cache held.
// It is immutable once published.
type assetSnapshot struct {
	hosts  map[string]edge.HostAssets
	builds map[string][]string
}

// current is the snapshot For and Declared answer from: the writer's last
// settled decision. Nil until the edges file writer has stored its first one,
// and until then the home catches nothing (design §4.2, "after a restart";
// §7: no entry is served before the first read). Nothing here reads the
// registry or the bucket.
func (p *assetPolicy) current() *assetSnapshot {
	if p == nil {
		return nil
	}
	return p.snap.Load()
}

// buildSnapshot decides every route host and exact alias in in, on the
// writer's schedule. The caller has checked that in was read settled against
// clocks.
func (p *assetPolicy) buildSnapshot(ctx context.Context, in assetInputs, clocks assetClocks) *assetSnapshot {
	s := &assetSnapshot{hosts: map[string]edge.HostAssets{}}
	consider := func(host string) {
		if _, done := s.hosts[host]; done {
			return
		}
		if a, ok := p.decide(ctx, in, clocks, host, true); ok {
			s.hosts[host] = a
		}
	}
	for host := range in.byHost {
		consider(host)
	}
	for alias := range in.aliasOf {
		consider(alias)
	}
	s.builds = p.manifests.Load().all()
	return s
}

// publishSnapshot replaces the snapshot with one decided by the writer from
// reads that did not overlap a pass. routes, paths and aliases are the
// writer's own reads; the owners are recomputed over every served row,
// because the home serves a host the claims withhold from the file.
func (p *assetPolicy) publishSnapshot(ctx context.Context, routes []registry.Route, paths []registry.RoutePath, aliases []registry.RouteAlias, clocks assetClocks) {
	served := make(map[string]edgeHost, len(routes))
	for _, r := range routes {
		if r.Status == "ready" && !r.IsSidecar() {
			served[r.Host] = edgeHost{}
		}
	}
	p.snap.Store(p.buildSnapshot(ctx, newAssetInputs(routes, served, paths, aliases, nil), clocks))
}

// keepBuilds is the manifest cache's keep set: the installed and serving
// builds of every local route (design §4.1, R5-1).
func (p *assetPolicy) keepBuilds(routes []registry.Route) map[string]bool {
	keep := make(map[string]bool, 2*len(routes))
	for _, r := range routes {
		acct := release.RouteAccount(r)
		if r.Version != "" {
			keep[assetManifestKey(acct, r.App, r.Version)] = true
		}
		if b, ok := p.serving(r.Host); ok && b != "" {
			keep[assetManifestKey(acct, r.App, b)] = true
		}
	}
	return keep
}

// servingDigest is servingBuildsDigest over the registry's routes now; a
// failed read answers the last digest, so a read error never looks like a
// change.
func (p *assetPolicy) servingDigest() string {
	routes, err := p.reg.List()
	if err != nil {
		return p.lastDigest
	}
	p.lastDigest = servingBuildsDigest(routes, p.serving)
	return p.lastDigest
}

// rewriteDue reports whether the edges file loop should run a pass for the
// assets alone: a clock has become known since the last pass (the first
// complete convergence after a restart), or some published at would advance
// by assetRewriteAfter or more.
func (p *assetPolicy) rewriteDue() bool {
	if p == nil {
		return false
	}
	if p.torn || p.auth.knownCount() != p.knownAt {
		return true
	}
	for _, w := range p.written {
		if at, ok := p.auth.hostAt(w.account, w.app); ok && at.Unix()-w.block.At >= int64(assetRewriteAfter/time.Second) {
			return true
		}
	}
	return false
}

// withheld is what a writer pass that overlapped a records or alias pass
// publishes for host: the block this process last wrote for it, byte for
// byte with its old at, when the host's entry still names the owner it was
// decided for. Nothing otherwise. The old at only ages; the next settled
// pass decides afresh.
func (p *assetPolicy) withheld(host string, h edgeHost) (*edgeAssets, bool) {
	w, ok := p.written[host]
	if !ok || w.account != h.Account || w.app != h.App {
		return nil, false
	}
	b := w.block
	b.Paths = slices.Clone(b.Paths)
	return &b, true
}

// passDone records a successful writer pass: whether it was settled, the
// clocks it used, and, when it wrote, what it published.
func (p *assetPolicy) passDone(clocks assetClocks, settled, wrote bool, hosts map[string]edgeHost) {
	p.torn = !settled
	if settled {
		p.knownAt = clocks.known
	}
	if !wrote {
		return
	}
	p.written = map[string]writtenAssets{}
	for host, h := range hosts {
		if h.Assets != nil {
			b := *h.Assets
			b.Paths = slices.Clone(b.Paths)
			p.written[host] = writtenAssets{account: h.Account, app: h.App, block: b}
		}
	}
}

// heldAssetAts is hosts as the change gate compares them: a host whose
// published at would advance by less than assetRewriteAfter over the at in
// the last written file (last, the gate body) is compared with that older at,
// so the advance alone is not a reason to write. Any other change to the
// block, or an at that went back, still differs. hosts is not modified.
func heldAssetAts(hosts map[string]edgeHost, last []byte) map[string]edgeHost {
	var prior struct {
		Hosts map[string]edgeHost `json:"hosts"`
	}
	if len(last) == 0 || json.Unmarshal(last, &prior) != nil {
		return hosts
	}
	out := make(map[string]edgeHost, len(hosts))
	for host, h := range hosts {
		if was, ok := prior.Hosts[host]; ok && h.Assets != nil && was.Assets != nil {
			if d := h.Assets.At - was.Assets.At; d >= 0 && d < int64(assetRewriteAfter/time.Second) {
				held := *h.Assets
				held.At = was.Assets.At
				h.Assets = &held
			}
		}
		out[host] = h
	}
	return out
}
