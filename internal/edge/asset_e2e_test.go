package edge

// Task 9 of the edge asset cache's plan 3: the two-edge acceptance gate
// (design §12). The scene is the multi-region backhaul's (newBackhaulScene):
// two real Edges over one DirStore, real TLS on both doors with a test CA,
// the mesh key minted into the bucket and mirrored by each edge's home map,
// real hop auth and real backhaul. On top of it each edge is armed through
// EnableAssetCache with a real plan 2 store on its own temporary directory,
// and the home edge's edges file carries the asset host's entry as read
// from internal/edgesfile/testdata/assets-host.golden.json, the file the
// writer's own test (internal/host TestPublishesAssetsForAnArmedHome) pins.
//
// Edge A ("annie") homes shop.example.com and runs its app; edge B
// ("betty") has no route for it and learns it, and its asset block, only
// from annie's edges file. Every far request below is a real client's,
// handshaken with betty by name, and every fill is the real signed hop.
//
// Two things are fixtures rather than production code, and they are named
// so: each box's LocalAssets is e2ePolicy, a stand-in for internal/host's
// assetPolicy (which this package cannot import) that decides by the same
// rule from shipped manifests, the installed build and the serving build,
// and answers nothing before its first settled pass; and a
// generation-managed instance runs behind genActivator, Task 5's
// hand-driven GenSource. Each settled pass also republishes the home's
// edges-file entry, the golden with the decision's at (and generation or
// owner where a test changes them); a decision whose paths are not the
// golden's is a test bug.
//
// The golden's "at" is fixed. It is rebased to the test clock after the
// golden is read (plan 3 drift D14), and nothing else in it is changed
// except where a test is about changing it (a purge's generation). The
// clocks stay real: hop auth is checked by acceptHop against time.Now, so
// every signature here is made with time.Now too.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/reqrec"
)

// e2eGen2 is the generation a purge draws.
const e2eGen2 = "fedcba9876543210"

// e2eGoldenView is the golden host entry, parsed into the edge's own reading
// of an edges-file host (edgesHostView, which carries the owner: the shared
// edgesfile.Host does not), with at rebased to now.
func e2eGoldenView(t *testing.T, now time.Time) edgesHostView {
	t.Helper()
	var v edgesHostView
	if err := json.Unmarshal([]byte(assetsGolden(t)), &v); err != nil {
		t.Fatalf("parse the golden: %v", err)
	}
	if v.Assets == nil || v.Assets.At != goldenAt.Unix() || v.Assets.Primary != laHost || v.Account == "" || v.App == "" {
		t.Fatalf("test bug: the golden is not the entry this file was written for: %+v %+v", v, v.Assets)
	}
	v.Assets.At = now.Unix()
	return v
}

// e2ePolicy stands in for internal/host's assetPolicy (assetpolicy.go),
// which internal/edge cannot import. It decides the way assetPolicy.decide
// does for the one asset route: the catch is the union of the prefixes
// declared by the route's installed build (Route.Version) and by its serving
// build (the activator's ServingGen(host).Build; none for a sleeping
// instance or a route without generations), under the route's owner and
// AssetGen, and nothing when that union is empty. For and Declared answer
// only from the last settled pass's snapshot and are false until the first
// (assetPolicy.current), and AssetsReady says whether there has been one.
// The real rule is pinned in internal/host by
// TestPublishesTheUnionOfInstalledAndServingBuilds,
// TestSleepingInstanceKeepsTheInstalledBuildsPaths and
// TestForMakesNoRegistryReadPerCall.
type e2ePolicy struct {
	route   func() (registry.Route, bool) // nil: the box routes no asset host
	serving func(host string) (string, bool)
	sizes   []int // the app's declared image sizes

	mu        sync.Mutex
	manifests map[string][]string // build → the prefixes its manifest declares

	snap atomic.Pointer[e2eSnapshot]
}

type e2eSnapshot struct {
	hosts  map[string]HostAssets
	builds map[string][]string
}

var _ LocalAssets = (*e2ePolicy)(nil)

// cold is a policy of the same box after a restart: the same inputs, no
// snapshot.
func (p *e2ePolicy) cold() *e2ePolicy {
	p.mu.Lock()
	defer p.mu.Unlock()
	q := &e2ePolicy{route: p.route, serving: p.serving, manifests: map[string][]string{}}
	for b, paths := range p.manifests {
		q.manifests[b] = paths
	}
	return q
}

// decide is assetPolicy.decide for the route, now.
func (p *e2ePolicy) decide(now time.Time) (HostAssets, bool) {
	if p.route == nil {
		return HostAssets{}, false
	}
	r, ok := p.route()
	if !ok || r.AssetGen == "" || r.Account == "" || r.App == "" {
		return HostAssets{}, false
	}
	builds := []string{r.Version}
	if p.serving != nil {
		if b, ok := p.serving(r.Host); ok && b != "" {
			builds = append(builds, b)
		}
	}
	var paths []string
	p.mu.Lock()
	for _, b := range builds {
		paths = append(paths, p.manifests[b]...)
	}
	p.mu.Unlock()
	slices.Sort(paths)
	paths = slices.Compact(paths)
	if len(paths) == 0 {
		return HostAssets{}, false
	}
	return HostAssets{Account: r.Account, App: r.App, Paths: paths, Gen: r.AssetGen, At: now, Primary: r.Host, Sizes: p.sizes}, true
}

// pass is the edges-file writer's settled pass: it stores the snapshot For
// and Declared answer from and returns the decision the writer publishes.
func (p *e2ePolicy) pass(now time.Time) (HostAssets, bool) {
	a, ok := p.decide(now)
	s := &e2eSnapshot{hosts: map[string]HostAssets{}, builds: map[string][]string{}}
	if ok {
		s.hosts[a.Primary] = a
	}
	p.mu.Lock()
	for b, paths := range p.manifests {
		s.builds[b] = slices.Clone(paths)
	}
	p.mu.Unlock()
	p.snap.Store(s)
	return a, ok
}

func (p *e2ePolicy) AssetsReady() bool { return p.snap.Load() != nil }

func (p *e2ePolicy) For(host string) (HostAssets, bool) {
	s := p.snap.Load()
	if s == nil {
		return HostAssets{}, false
	}
	a, ok := s.hosts[host]
	if !ok || time.Since(a.At) > time.Hour {
		return HostAssets{}, false
	}
	a.Paths = slices.Clone(a.Paths)
	return a, true
}

func (p *e2ePolicy) Declared(host, build, path string) bool {
	s := p.snap.Load()
	if build == "" || s == nil {
		return false
	}
	if _, ok := s.hosts[host]; !ok {
		return false
	}
	return slices.ContainsFunc(s.builds[build], func(prefix string) bool { return strings.HasPrefix(path, prefix) })
}

// assetE2E is the armed two-edge scene.
type assetE2E struct {
	*backhaulScene
	app            *laBackend     // the home's app, on TCP (nil on a generation scene)
	policy         *e2ePolicy     // the home's policy
	farPolicy      *e2ePolicy     // the far box's policy: it routes no asset host
	route          registry.Route // the home's route row for laHost
	aStore, bStore *assetcache.Store
	aDir, bDir     string
	aMeter, bMeter *UsageMeter
	aTap           *e2eTap
	homeUnarmed    bool
}

type assetE2EOpts struct {
	// handler is the home's TCP app; nil when route makes the route a socket.
	handler http.HandlerFunc
	// route edits the home's route row before the edge is built.
	route func(*registry.Route)
	// act is the home edge's activator.
	act Activator
	// manifests is what each shipped build declares; nil is the golden's
	// paths for laBuild, the default route's installed build.
	manifests map[string][]string
	// serving is the home's serving build (the activator's ServingGen).
	serving func(host string) (string, bool)
	// farRoutes are routes of the far edge's own.
	farRoutes []registry.Route
	// homeUnarmed leaves the home edge's asset cache off; its edges file
	// still carries the asset block, as one written before it was disarmed.
	homeUnarmed bool
}

func newAssetE2E(t *testing.T, o assetE2EOpts) *assetE2E {
	t.Helper()
	x := &assetE2E{
		route: registry.Route{Host: laHost, Kind: "instance", Status: "ready",
			Account: "abc", App: "shop", AssetGen: laGen, Version: laBuild},
		aMeter: NewUsageMeter(), bMeter: NewUsageMeter(), aTap: &e2eTap{}, homeUnarmed: o.homeUnarmed,
	}
	if o.handler != nil {
		x.app = newLABackend(t, o.handler)
		x.route.Addr = x.app.srv.Listener.Addr().String()
	}
	if o.route != nil {
		o.route(&x.route)
	}
	golden := e2eGoldenView(t, time.Now())
	if golden.Account != x.route.Account || golden.App != x.route.App || golden.Assets.Gen != x.route.AssetGen {
		t.Fatalf("test bug: the route %+v is not the golden's owner and generation %+v", x.route, golden.Assets)
	}
	manifests := o.manifests
	if manifests == nil {
		manifests = map[string][]string{laBuild: golden.Assets.Paths}
	}
	x.policy = &e2ePolicy{route: func() (registry.Route, bool) { return x.route, true }, serving: o.serving, manifests: manifests}
	x.farPolicy = &e2ePolicy{}
	x.backhaulScene = newBackhaulSceneWith(t, backhaulSceneExtra{
		homeRoutes: []registry.Route{x.route},
		farRoutes:  o.farRoutes,
		homeAct:    o.act,
		certs:      []string{laHost},
	})
	// Both boxes' writers settle a first pass; the home's publishes its
	// entry.
	x.settle(t)
	x.farPolicy.pass(time.Now())
	x.converge(t)

	x.aDir = filepath.Join(t.TempDir(), "asset-cache")
	x.bDir = filepath.Join(t.TempDir(), "asset-cache")
	x.aStore, x.bStore = openStoreAt(t, x.aDir), openStoreAt(t, x.bDir)
	x.wire(t)

	// The premise, asserted: betty has no route for the host, and knows its
	// asset block only from annie's file.
	if _, ok := x.b.edge.lookupUpstream(laHost); ok && len(o.farRoutes) == 0 {
		t.Fatal("test bug: the far edge must not route the asset host")
	}
	if a, ok := x.b.homes.AssetsFor(laHost, time.Now()); !ok || a.Gen != laGen || a.Account != "abc" || a.App != "shop" {
		t.Fatalf("the far edge's home map holds no asset block for %s from the golden: %+v %v", laHost, a, ok)
	}
	if eip, box, ok := x.b.homes.ExactHome(laHost); !ok || box != "annie" || eip != x.aEIP {
		t.Fatalf("the far edge's map homes %s at %s %s %v, want annie", laHost, eip, box, ok)
	}
	return x
}

// wire is what each box's process arms after New, as production does: the
// shared LRU (RunWithActivator; a caught request is seen not to read or fill
// it), the asset cache over the box's store and policy (EnableAssetCache),
// and the usage meter. The home's door tap is the test's.
func (x *assetE2E) wire(t *testing.T) {
	t.Helper()
	for _, be := range []*backhaulEdge{x.a, x.b} {
		be.edge.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	}
	if !x.homeUnarmed {
		armForTest(t, x.a.edge, x.aStore, x.policy)
	}
	armForTest(t, x.b.edge, x.bStore, x.farPolicy)
	x.a.edge.EnableUsage(x.aMeter)
	x.b.edge.EnableUsage(x.bMeter)
	x.a.tap.Store(x.aTap)
}

// settle is the home box's edges-file writer pass: the policy settles a
// snapshot, and the home's file is rewritten with the decision. The entry
// is the golden with the decision's at, generation and owner; with no
// decision it is the golden's owner entry without an assets block. The far
// edge sees it at its next home-map poll (converge).
func (x *assetE2E) settle(t *testing.T) {
	t.Helper()
	a, ok := x.policy.pass(time.Now())
	v := e2eGoldenView(t, time.Now())
	v.Account, v.App = x.route.Account, x.route.App
	if ok {
		if !slices.Equal(a.Paths, v.Assets.Paths) || a.Primary != v.Assets.Primary {
			t.Fatalf("test bug: the policy decided %v for %s, the golden publishes %v for %s",
				a.Paths, a.Primary, v.Assets.Paths, v.Assets.Primary)
		}
		v.Assets.Gen, v.Assets.At = a.Gen, a.At.Unix()
	} else {
		v.Assets = nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	x.publishHomeEdgesFile(t, map[string]string{laHost: string(b)})
}

// fetch is one client request for laHost at be. Accept-Encoding defaults to
// identity, so the client's transport neither asks for gzip nor undoes it.
func (x *assetE2E) fetch(t *testing.T, be *backhaulEdge, path string, hdr ...string) (*http.Response, string) {
	t.Helper()
	return x.get(t, be, "https://"+laHost+path, e2eHeaders(hdr), true)
}

func e2eHeaders(hdr []string) map[string]string {
	h := map[string]string{"Accept-Encoding": "identity"}
	for i := 0; i+1 < len(hdr); i += 2 {
		h[hdr[i]] = hdr[i+1]
	}
	return h
}

type e2eResult struct {
	resp *http.Response
	body string
	err  error
}

// fetchAsync is fetch on its own goroutine.
func (x *assetE2E) fetchAsync(be *backhaulEdge, path string, hdr ...string) <-chan e2eResult {
	ch := make(chan e2eResult, 1)
	go func() {
		resp, err := x.try(be, "https://"+laHost+path, e2eHeaders(hdr), true)
		if err != nil {
			ch <- e2eResult{err: err}
			return
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		ch <- e2eResult{resp: resp, body: string(b), err: err}
	}()
	return ch
}

func e2eAwait(t *testing.T, ch <-chan e2eResult) e2eResult {
	t.Helper()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("request: %v", r.err)
		}
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("a request never finished")
	}
	return e2eResult{}
}

// e2eStarted waits for the app to see a held first request, failing at once
// if that request finished first (it never reached the app) and after ten
// seconds if neither happens.
func e2eStarted(t *testing.T, started <-chan struct{}, first <-chan e2eResult) {
	t.Helper()
	select {
	case <-started:
	case r := <-first:
		status := 0
		if r.resp != nil {
			status = r.resp.StatusCode
		}
		t.Fatalf("the first request finished (status %d, error %v, body %q) before the app saw it", status, r.err, r.body)
	case <-time.After(10 * time.Second):
		t.Fatal("the app never saw the first request")
	}
}

func wantE2ECache(t *testing.T, resp *http.Response, want string) {
	t.Helper()
	if got := resp.Header.Get(assetCacheHeader); got != want {
		t.Fatalf("Carlos-Cache = %q, want %q (status %d)", got, want, resp.StatusCode)
	}
	for _, h := range []string{assetFillHeader, assetAckHeader, assetExpiresHeader} {
		if v := resp.Header.Values(h); len(v) > 0 {
			t.Fatalf("the client received %s %q", h, v)
		}
	}
}

func (x *assetE2E) entryKey(path string) assetcache.Key {
	return assetcache.Key{Account: "abc", App: "shop", Gen: laGen, Host: laHost, Path: path}
}

// wantNothingStored: neither store holds an entry or a reservation.
func (x *assetE2E) wantNothingStored(t *testing.T, what string) {
	t.Helper()
	for name, st := range map[string]*assetcache.Store{"home": x.aStore, "far": x.bStore} {
		if s := st.Stats(); s.Entries != 0 || s.Reserved != 0 {
			t.Fatalf("%s: the %s store holds %+v, want nothing", what, name, s)
		}
	}
}

// rows drains both meters' rows for laHost.
// rows drains both edges' meters once every request either edge's door took
// has returned from ServeHTTP: a client holding the last body byte does not
// mean the handler's deferred Record has run (final review F7).
func (x *assetE2E) rows(t *testing.T) (home, far usageRowView) {
	t.Helper()
	laWaitFor(t, "both edges' handlers to return", func() bool {
		return x.a.served.Load() == x.a.calls.Load() && x.b.served.Load() == x.b.calls.Load()
	})
	return rowOf(x.aMeter), rowOf(x.bMeter)
}

type usageRowView struct {
	requests, bytes, hopRequests, hopBytes int64
}

func rowOf(m *UsageMeter) usageRowView {
	r := m.Drain().Rows[laHost]
	return usageRowView{r.Requests, r.BytesOut, r.HopRequests, r.HopBytesOut}
}

// wantMeteredOnce: the two edges together record exactly one request for
// laHost, on the edge named, the other recording nothing.
func (x *assetE2E) wantMeteredOnce(t *testing.T, at string) (home, far usageRowView) {
	t.Helper()
	home, far = x.rows(t)
	if home.requests+far.requests != 1 {
		t.Fatalf("metered home %+v far %+v, want one request in total", home, far)
	}
	if (at == "home") != (home.requests == 1) {
		t.Fatalf("metered home %+v far %+v, want the one request at the %s edge", home, far, at)
	}
	return home, far
}

func e2eLRULen(e *Edge) int {
	e.cache.mu.Lock()
	defer e.cache.mu.Unlock()
	return len(e.cache.entries)
}

// setHome rewrites the home's route row (edit applied to the current one)
// and reloads the edge. The home's policy moves at its writer's next pass
// (settle), and the far edge's view at the home-map poll after that
// (converge).
func (x *assetE2E) setHome(t *testing.T, edit func(*registry.Route)) {
	t.Helper()
	edit(&x.route)
	if err := x.a.edge.reg.Upsert(x.route); err != nil {
		t.Fatal(err)
	}
	if err := x.a.edge.Reload(); err != nil {
		t.Fatal(err)
	}
}

// ---- miss, hit, gzip, purge -------------------------------------------------

func TestAssetE2EFarMissThenHit(t *testing.T) {
	x := newAssetE2E(t, assetE2EOpts{handler: assetOK(laBody)})

	resp, body := x.fetch(t, x.b, "/assets/app.js")
	wantE2ECache(t, resp, "miss")
	if resp.StatusCode != http.StatusOK || body != laBody {
		t.Fatalf("miss = %d %q", resp.StatusCode, body)
	}
	// On the wire between the two edges: one signed hop carrying an
	// assertion, answered with an acknowledgement that verifies under the
	// deployment's key for the entry's expiry.
	req, out := x.aTap.last()
	assertion := req.Get(assetFillHeader)
	if req.Get(hopHeader) != "1" || req.Get(hopAuthHeader) == "" || assertion == "" {
		t.Fatalf("the fill reached the home as %v, want a signed hop with an assertion", req)
	}
	exp, err := strconv.ParseInt(out.Get(assetExpiresHeader), 10, 64)
	if err != nil || exp == 0 || !verifyAssetAck(x.key, assertion, exp, out.Get(assetAckHeader)) {
		t.Fatalf("the home's answer carried expiry %q ack %q, want a verifying acknowledgement",
			out.Get(assetExpiresHeader), out.Get(assetAckHeader))
	}

	resp, body = x.fetch(t, x.b, "/assets/app.js")
	wantE2ECache(t, resp, "hit")
	if resp.StatusCode != http.StatusOK || body != laBody {
		t.Fatalf("hit = %d %q", resp.StatusCode, body)
	}
	if n := x.app.n.Load(); n != 1 {
		t.Fatalf("the home's app saw %d requests, want exactly one", n)
	}
	if n := x.a.calls.Load(); n != 1 {
		t.Fatalf("the home edge saw %d requests, want the one fill", n)
	}
	for name, st := range map[string]*assetcache.Store{"home": x.aStore, "far": x.bStore} {
		ent, ok := st.Get(x.entryKey("/assets/app.js"))
		if !ok {
			t.Fatalf("the %s store holds no entry", name)
		}
		if ent.Meta.Expires.Unix() != exp {
			t.Fatalf("the %s entry expires at %v, want the home's acknowledged %d", name, ent.Meta.Expires, exp)
		}
	}
	// Metered once per delivery, at the far edge, under the published
	// owner; the home billed nothing for the acknowledged fill.
	home, far := x.rows(t)
	if far.requests != 2 || far.bytes != int64(2*len(laBody)) || home.requests != 0 {
		t.Fatalf("metered home %+v far %+v, want two deliveries at the far edge", home, far)
	}
	if n, m := e2eLRULen(x.a.edge), e2eLRULen(x.b.edge); n != 0 || m != 0 {
		t.Fatalf("the shared LRUs hold %d and %d entries, want none", n, m)
	}
}

func TestAssetE2EGzipFromTheFarEdge(t *testing.T) {
	const size = 5 << 20
	rule := ".bundle{color:#123456;margin:0 auto}\n"
	css := strings.Repeat(rule, size/len(rule)+1)[:size]
	x := newAssetE2E(t, assetE2EOpts{handler: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("Content-Length", strconv.Itoa(len(css)))
		io.WriteString(w, css)
	}})

	resp, body := x.fetch(t, x.b, "/assets/bundle.css", "Accept-Encoding", "gzip")
	wantE2ECache(t, resp, "miss")
	if enc := resp.Header.Get("Content-Encoding"); enc != "" || body != css {
		t.Fatalf("miss = %d bytes encoded %q, want the identity bundle as it streamed", len(body), enc)
	}

	resp, body = x.fetch(t, x.b, "/assets/bundle.css", "Accept-Encoding", "gzip")
	wantE2ECache(t, resp, "hit")
	if enc := resp.Header.Get("Content-Encoding"); enc != "gzip" {
		t.Fatalf("hit Content-Encoding = %q, want gzip", enc)
	}
	if len(body) >= size/4 {
		t.Fatalf("the gzip hit is %d bytes for a %d-byte bundle", len(body), size)
	}
	if got := string(gunzipBytes(t, []byte(body))); got != css {
		t.Fatalf("the gzip hit decompresses to %d bytes, want the %d-byte bundle", len(got), size)
	}
	if !varyNamesAcceptEncoding(resp.Header) {
		t.Fatalf("gzip hit Vary = %q, want Accept-Encoding", resp.Header.Values("Vary"))
	}
	weak := resp.Header.Get("ETag")
	if !strings.HasPrefix(weak, `W/"`) {
		t.Fatalf("gzip hit ETag = %q, want a weak validator", weak)
	}

	// The identity representation of the same entry: Vary too, and the
	// strong ETag the weak one was made from.
	resp, body = x.fetch(t, x.b, "/assets/bundle.css")
	wantE2ECache(t, resp, "hit")
	if resp.Header.Get("Content-Encoding") != "" || body != css || !varyNamesAcceptEncoding(resp.Header) {
		t.Fatalf("identity hit = %d bytes, encoding %q, Vary %q", len(body), resp.Header.Get("Content-Encoding"), resp.Header.Values("Vary"))
	}
	if strong := resp.Header.Get("ETag"); "W/"+strong != weak {
		t.Fatalf("identity ETag %q is not the strong form of %q", strong, weak)
	}
	if n := x.app.n.Load(); n != 1 {
		t.Fatalf("the home's app saw %d requests, want one", n)
	}
}

func TestAssetE2EPurgeMakesEveryEdgeMiss(t *testing.T) {
	x := newAssetE2E(t, assetE2EOpts{handler: assetOK(laBody)})
	round := func(want string) {
		t.Helper()
		for _, be := range []*backhaulEdge{x.a, x.b} {
			resp, body := x.fetch(t, be, "/assets/app.js")
			wantE2ECache(t, resp, want)
			if body != laBody {
				t.Fatalf("body = %q", body)
			}
		}
	}
	round("miss")
	round("hit")
	if n := x.app.n.Load(); n != 1 {
		t.Fatalf("the app saw %d requests warming, want 1", n)
	}

	// The purge: a fresh generation on the home's record, the home's
	// writer pass (its policy snapshot and its edges file, rewritten with
	// the generation). One home-map poll later every edge misses once.
	x.setHome(t, func(rt *registry.Route) { rt.AssetGen = e2eGen2 })
	x.settle(t)
	x.converge(t)
	if a, ok := x.b.homes.AssetsFor(laHost, time.Now()); !ok || a.Gen != e2eGen2 {
		t.Fatalf("the far edge's map holds %+v %v after the poll, want generation %s", a, ok, e2eGen2)
	}
	round("miss")
	round("hit")
	if n := x.app.n.Load(); n != 2 {
		t.Fatalf("the app saw %d requests, want one more after the purge", n)
	}
}

// ---- billing and the protocol's edges ----------------------------------------

// An old far edge forwards whatever its client sent and signs the hop. Built
// here by hand, since a new edge strips a client's marker whether or not it
// is armed: a valid hop signature under the scene's mesh key, and a forged
// assertion with a well-formed timestamp and a random MAC.
func TestAssetE2EOldFarEdgeForgedMarkerIsBilledAsAHop(t *testing.T) {
	x := newAssetE2E(t, assetE2EOpts{handler: assetOK(laBody)})
	mac := make([]byte, 32)
	if _, err := rand.Read(mac); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	forged := fmt.Sprintf("%d:%s", now.Unix(), hex.EncodeToString(mac))
	resp, body := x.get(t, x.a, "https://"+laHost+"/assets/app.js", map[string]string{
		hopHeader:         "1",
		hopAuthHeader:     signHop(x.key, laHost, now),
		assetFillHeader:   forged,
		"X-Forwarded-For": "203.0.113.9",
		"Accept-Encoding": "identity",
	}, true)
	if resp.StatusCode != http.StatusOK || body != laBody {
		t.Fatalf("the hop = %d %q", resp.StatusCode, body)
	}
	req, out := x.aTap.last()
	if req.Get(assetFillHeader) != forged || req.Get(hopHeader) != "1" {
		t.Fatalf("the home edge received %v, want the hop and its forged marker", req)
	}
	// Ruling (Task 9 review, fix round 1): a refused asserted fill gets no
	// acknowledgement, stores nothing under the asserted key and is billed
	// once as an ordinary hop; the home's own cache then treats it as any
	// ordinary request for its current key.
	for _, h := range []string{assetAckHeader, assetExpiresHeader} {
		if v := out.Values(h); len(v) > 0 {
			t.Fatalf("the home answered a forged marker with %s %q", h, v)
		}
	}
	if got := x.app.lastReq().Header.Get(assetFillHeader); got != "" {
		t.Fatalf("the forged marker reached the app: %q", got)
	}
	// Billed as an ordinary hop (TestHopServedRequestMetersOnceWithHopCounters'
	// counters): the hop verified, so the one request is annotated as
	// hopped; the marker bought no exemption.
	home, far := x.rows(t)
	if home.requests != 1 || home.hopRequests != 1 || home.bytes == 0 || home.hopBytes != home.bytes || far.requests != 0 {
		t.Fatalf("metered home %+v far %+v, want one hopped request at the home", home, far)
	}
}

func TestAssetE2EDisarmedHomeFillsNothing(t *testing.T) {
	x := newAssetE2E(t, assetE2EOpts{handler: assetOK(laBody), homeUnarmed: true})
	for i := 0; i < 2; i++ {
		resp, body := x.fetch(t, x.b, "/assets/app.js")
		wantE2ECache(t, resp, "bypass")
		if resp.StatusCode != http.StatusOK || body != laBody {
			t.Fatalf("request %d = %d %q", i, resp.StatusCode, body)
		}
		req, out := x.aTap.last()
		if req.Get(assetFillHeader) == "" {
			t.Fatal("test bug: the far edge sent no fill, so the disarmed home was never asked")
		}
		if out.Get(assetAckHeader) != "" || out.Get(assetExpiresHeader) != "" {
			t.Fatalf("a disarmed home acknowledged a fill: %v", out)
		}
		x.wantMeteredOnce(t, "home")
	}
	// An unarmed home is today's edge: its shared LRU answered the repeat.
	if n, lru := x.app.n.Load(), e2eLRULen(x.a.edge); n != 1 || lru != 1 {
		t.Fatalf("the app saw %d requests and the home's shared LRU holds %d entries, want 1 and 1", n, lru)
	}
	if n := x.a.calls.Load(); n != 2 {
		t.Fatalf("the home edge saw %d requests, want both", n)
	}
	x.wantNothingStored(t, "a disarmed home")
}

func TestAssetE2EFillCarriesNoCredentials(t *testing.T) {
	x := newAssetE2E(t, assetE2EOpts{handler: assetOK(laBody)})
	resp, _ := x.fetch(t, x.b, "/assets/app.js", "Cookie", "session=secret", "Authorization", "Bearer secret")
	wantE2ECache(t, resp, "miss")
	got := x.app.lastReq()
	for _, h := range []string{"Cookie", "Authorization", assetFillHeader, hopHeader, hopAuthHeader} {
		if v := got.Header.Values(h); len(v) > 0 {
			t.Fatalf("the home's app received %s %q", h, v)
		}
	}
	// Nor did they cross the hop at all.
	req, _ := x.aTap.last()
	if req.Get("Cookie") != "" || req.Get("Authorization") != "" {
		t.Fatalf("the fill carried the client's credentials to the home: %v", req)
	}
	resp, _ = x.fetch(t, x.b, "/assets/app.js", "Cookie", "session=secret", "Authorization", "Bearer secret")
	wantE2ECache(t, resp, "hit")
	if n := x.app.n.Load(); n != 1 {
		t.Fatalf("the app saw %d requests, want 1", n)
	}
}

// A refusing response through the far edge: served as it came, stored on
// neither edge, metered once. The home acknowledges each fill with expiry 0
// (refused at header time), so the far edge meters it; the Set-Cookie
// trailer and nothing else is admitted at header time, so it alone is
// answered miss (the header was written while it was being filled) and
// vetoed after the body, on both edges.
func TestAssetE2ERefusedFillsAreStoredNowhere(t *testing.T) {
	plain := func(status int, kv ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			for i := 0; i+1 < len(kv); i += 2 {
				w.Header().Set(kv[i], kv[i+1])
			}
			w.WriteHeader(status)
			io.WriteString(w, laBody)
		}
	}
	trailer := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Trailer", "Set-Cookie")
		io.WriteString(w, laBody)
		w.(http.Flusher).Flush()
		w.Header().Set("Set-Cookie", "late=1")
	}
	cases := []struct {
		name   string
		h      http.HandlerFunc
		status int
		cache  string
	}{
		{"set-cookie", assetOK(laBody, "Set-Cookie", "s=1"), 200, "bypass"},
		// Ruling (Task 9 review, fix round 1): a streamed response says miss
		// once an admitted fill was attempted; a later abandonment cannot
		// change a header already sent.
		{"set-cookie-trailer", trailer, 200, "miss"},
		{"vary-cookie", assetOK(laBody, "Vary", "Cookie"), 200, "bypass"},
		{"vary-origin", assetOK(laBody, "Vary", "Origin"), 200, "bypass"},
		{"private", assetOK(laBody, "Cache-Control", "private, max-age=3600"), 200, "bypass"},
		{"no-cache", assetOK(laBody, "Cache-Control", "public, no-cache, max-age=3600"), 200, "bypass"},
		{"no-store", assetOK(laBody, "Cache-Control", "no-store"), 200, "bypass"},
		{"no-cache-control", plain(200, "Content-Type", "application/javascript"), 200, "bypass"},
		{"partial", plain(206, "Content-Type", "application/javascript", "Cache-Control", "public, max-age=3600",
			"Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(laBody)-1, len(laBody)+10)), 206, "bypass"},
		{"html-fallback", plain(200, "Content-Type", "text/html; charset=utf-8", "Cache-Control", "public, max-age=31536000"), 200, "bypass"},
		{"not-found", plain(404, "Content-Type", "application/javascript", "Cache-Control", "public, max-age=3600"), 404, "bypass"},
	}
	byPath := map[string]http.HandlerFunc{}
	for _, c := range cases {
		byPath["/assets/"+c.name+".js"] = c.h
	}
	x := newAssetE2E(t, assetE2EOpts{handler: func(w http.ResponseWriter, r *http.Request) { byPath[r.URL.Path](w, r) }})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp, body := x.fetch(t, x.b, "/assets/"+c.name+".js")
			wantE2ECache(t, resp, c.cache)
			if resp.StatusCode != c.status || body != laBody {
				t.Fatalf("served %d %q, want the app's %d as it came", resp.StatusCode, body, c.status)
			}
			if c.name == "set-cookie" && resp.Header.Get("Set-Cookie") != "s=1" {
				t.Fatalf("the requester lost its own Set-Cookie: %v", resp.Header)
			}
			if c.name == "set-cookie-trailer" && resp.Trailer.Get("Set-Cookie") != "late=1" {
				t.Fatalf("the requester lost its own Set-Cookie trailer: %v", resp.Trailer)
			}
			_, out := x.aTap.last()
			if c.name != "set-cookie-trailer" && out.Get(assetExpiresHeader) != "0" {
				t.Fatalf("the home acknowledged with expiry %q, want 0 (refused at header time)", out.Get(assetExpiresHeader))
			}
			x.wantNothingStored(t, c.name)
			x.wantMeteredOnce(t, "far")
		})
	}
}

// A cold Range through the far edge is buffered (answered from the entry it
// fills); the acknowledged fill is then vetoed by a Set-Cookie trailer, so
// the client is answered by the re-forward, an ordinary backhaul the home
// meters. The fill itself was acknowledged and so billed by nobody.
func TestAssetE2ELateVetoOnABufferedRangeBillsOnce(t *testing.T) {
	x := newAssetE2E(t, assetE2EOpts{handler: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Trailer", "Set-Cookie")
		if r.Header.Get("Range") == "bytes=0-9" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-9/%d", len(laBody)))
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, laBody[:10])
		} else {
			io.WriteString(w, laBody)
		}
		w.(http.Flusher).Flush()
		w.Header().Set("Set-Cookie", "late=1")
	}})
	resp, body := x.fetch(t, x.b, "/assets/app.js", "Range", "bytes=0-9")
	wantE2ECache(t, resp, "bypass")
	if resp.StatusCode != http.StatusPartialContent || body != laBody[:10] {
		t.Fatalf("range = %d %q, want the re-forward's 206 of the first ten bytes", resp.StatusCode, body)
	}
	x.wantNothingStored(t, "a vetoed range fill")
	home, far := x.wantMeteredOnce(t, "home")
	if home.bytes+far.bytes != 10 {
		t.Fatalf("metered home %+v far %+v, want only the ten delivered bytes", home, far)
	}
	if n := x.a.calls.Load(); n != 2 {
		t.Fatalf("the home edge saw %d requests, want the fill and the re-forward", n)
	}
}

func TestAssetE2ECoalescedWaitersAndRefusals(t *testing.T) {
	const waiters = 3
	for _, tc := range []struct {
		name    string
		extra   []string
		admit   bool
		appWant int64
	}{
		{"an admitted entry is shared", nil, true, 1},
		{"a refusal reaches only its initiator", []string{"Set-Cookie", "s=1"}, false, 1 + waiters},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, started, wait, release := fillGate()
			x := newAssetE2E(t, assetE2EOpts{handler: func(w http.ResponseWriter, r *http.Request) {
				if first() {
					close(started)
					wait()
				}
				assetOK(laBody, tc.extra...)(w, r)
			}})
			t.Cleanup(release)
			lead := x.fetchAsync(x.b, "/assets/app.js")
			e2eStarted(t, started, lead)
			var rest []<-chan e2eResult
			for i := 0; i < waiters; i++ {
				rest = append(rest, x.fetchAsync(x.b, "/assets/app.js"))
			}
			laWaitFor(t, "the waiters to join the far fill", func() bool {
				return flightWaitersOf(x.b.edge, x.entryKey("/assets/app.js").ID()) == waiters
			})
			release()

			r := e2eAwait(t, lead)
			want := "miss"
			if !tc.admit {
				want = "bypass"
			}
			wantE2ECache(t, r.resp, want)
			for _, ch := range rest {
				r := e2eAwait(t, ch)
				if r.body != laBody {
					t.Fatalf("waiter body = %q", r.body)
				}
				if tc.admit {
					wantE2ECache(t, r.resp, "hit")
				} else {
					wantE2ECache(t, r.resp, "bypass")
					if r.resp.Header.Get("Set-Cookie") != "s=1" {
						t.Fatal("a waiter's own response lost its Set-Cookie")
					}
				}
			}
			if n := x.app.n.Load(); n != tc.appWant {
				t.Fatalf("the app saw %d requests, want %d", n, tc.appWant)
			}
			home, far := x.rows(t)
			if tc.admit {
				if x.a.calls.Load() != 1 || far.requests != 1+waiters || home.requests != 0 {
					t.Fatalf("home calls %d, metered home %+v far %+v; want one fill, every delivery at the far edge",
						x.a.calls.Load(), home, far)
				}
				return
			}
			// Each waiter reached the home on its own, as an ordinary hop the
			// home meters; the initiator's acknowledged fill is the far edge's.
			if x.a.calls.Load() != 1+waiters || far.requests != 1 || home.requests != waiters || home.hopRequests != waiters {
				t.Fatalf("home calls %d, metered home %+v far %+v; want each waiter forwarded and metered at the home",
					x.a.calls.Load(), home, far)
			}
			x.wantNothingStored(t, "a refused coalesced fill")
		})
	}
}

// holdFillDeadlines gives every fill a deadline the test ends: expire ends
// each fill started so far, as its 60 s deadline would. Serial: it swaps a
// package seam, put back after the scene's servers have closed.
func holdFillDeadlines(t *testing.T) (expire func()) {
	t.Helper()
	var mu sync.Mutex
	var cancels []context.CancelFunc
	old := assetFillContext
	assetFillContext = func(parent context.Context) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(parent)
		mu.Lock()
		cancels = append(cancels, cancel)
		mu.Unlock()
		return ctx, cancel
	}
	t.Cleanup(func() { assetFillContext = old })
	return func() {
		mu.Lock()
		cs := append([]context.CancelFunc(nil), cancels...)
		mu.Unlock()
		for _, cancel := range cs {
			cancel()
		}
	}
}

// The deadline is ended by the test once both edges' reservations are seen
// (final review F7), never by a clock racing that observation.
func TestAssetE2EStalledBodyIsAbandoned(t *testing.T) {
	expire := holdFillDeadlines(t)
	unstall := make(chan struct{})
	started := make(chan struct{})
	var first atomic.Bool
	x := newAssetE2E(t, assetE2EOpts{handler: func(w http.ResponseWriter, r *http.Request) {
		if !first.CompareAndSwap(false, true) {
			assetOK(laBody)(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-unstall:
		case <-r.Context().Done():
		}
		io.WriteString(w, "-rest")
	}})
	var once atomic.Bool
	free := func() {
		if once.CompareAndSwap(false, true) {
			close(unstall)
		}
	}
	t.Cleanup(free)

	res := x.fetchAsync(x.b, "/assets/app.js")
	e2eStarted(t, started, res)
	laWaitFor(t, "both edges' reservations", func() bool {
		return x.aStore.Stats().Reserved > 0 && x.bStore.Stats().Reserved > 0
	})
	expire()
	laWaitFor(t, "both reservations to go back at the deadline", func() bool {
		return x.aStore.Stats().Reserved == 0 && x.bStore.Stats().Reserved == 0
	})
	select {
	case r := <-res:
		t.Fatalf("the client finished (%v) while the app was still stalled", r.err)
	default:
	}
	free()
	r := e2eAwait(t, res)
	// Ruling (Task 9 review, fix round 1): a streamed response says miss
	// once an admitted fill was attempted; a later abandonment cannot change
	// a header already sent.
	wantE2ECache(t, r.resp, "miss")
	if r.body != "partial-rest" {
		t.Fatalf("the client got %q, want the whole stream as an ordinary response would", r.body)
	}
	x.wantNothingStored(t, "an abandoned fill")
}

// ---- generation-managed instances ------------------------------------------

// genAssetApp is one generation's process answering every path with body as
// a cacheable script, counting the requests it answered.
func genAssetApp(t *testing.T, sock, body string) (*genApp, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	a := startGenApp(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		assetOK(body)(w, r)
	}))
	return a, &n
}

// e2eWakeActivator is genActivator with a wake: a request it is handed while
// the instance has no current generation first runs wake, as the real
// activator starts the instance's process. wakes counts them.
type e2eWakeActivator struct {
	*genActivator
	wakes atomic.Int64
	wake  atomic.Pointer[func()]
}

func (a *e2eWakeActivator) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	if _, ok := a.ServingGen(rt.Host); !ok {
		if f := a.wake.Load(); f != nil {
			a.wakes.Add(1)
			(*f)()
		}
	}
	return a.genActivator.ServeHTTP(w, r, rt, proxy)
}

// genScene is the scene with laHost a generation-managed instance.
type genScene struct {
	*assetE2E
	act    *e2eWakeActivator
	dir    string
	v1, v2 *genApp
	n1, n2 *atomic.Int64
}

// newGenAssetE2E is the scene with laHost an activator-managed instance on a
// unix socket (Kind instance, Hibernate set: what selects generation routing
// at the socket arm, drift D15) in the middle of an update: the installed
// build (Route.Version) is v2, generation 1 (build v1) serves, and v2's
// process is up beside it. manifests is what each build declares; the home's
// policy catches the union of the installed and serving builds' prefixes.
func newGenAssetE2E(t *testing.T, manifests map[string][]string) *genScene {
	t.Helper()
	g := &genScene{dir: genSockDir(t)}
	// The canonical socket answers loudly: a request reaching it means the
	// edge fell back to plain socket proxying.
	startGenApp(t, filepath.Join(g.dir, "canon.sock"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "canonical", http.StatusInternalServerError)
	}))
	g.v1, g.n1 = genAssetApp(t, filepath.Join(g.dir, "v1.sock"), "v1")
	g.v2, g.n2 = genAssetApp(t, filepath.Join(g.dir, "v2.sock"), "v2")
	g.act = &e2eWakeActivator{genActivator: &genActivator{fakeGens: newFakeGens(true)}}
	g.act.switchTo(laHost, GenInfo{Socket: g.v1.sock, N: 1, Build: "v1"})
	g.assetE2E = newAssetE2E(t, assetE2EOpts{
		act:       g.act,
		manifests: manifests,
		serving: func(host string) (string, bool) {
			gi, ok := g.act.ServingGen(host)
			return gi.Build, ok
		},
		route: func(rt *registry.Route) {
			rt.Hibernate = true
			rt.Socket = filepath.Join(g.dir, "canon.sock")
			rt.Version = "v2"
		},
	})
	// A fixture that silently fell back to plain proxying would test
	// nothing here (astra P2-4).
	up, ok := g.a.edge.lookupUpstreamPath(laHost, "/assets/app.js")
	if !ok || !up.genManaged || !up.hibernating {
		t.Fatalf("the home's upstream for %s is ok=%v genManaged=%v hibernating=%v, want a generation-managed instance",
			laHost, ok, up.genManaged, up.hibernating)
	}
	return g
}

// wantPolicy checks the home policy's settled snapshot: whether it catches
// laHost (with the golden's paths), and which builds declare /assets/app.js.
func (g *genScene) wantPolicy(t *testing.T, catches bool, declares map[string]bool) {
	t.Helper()
	a, ok := g.policy.For(laHost)
	if ok != catches || (ok && !slices.Equal(a.Paths, e2eGoldenView(t, time.Now()).Assets.Paths)) {
		t.Fatalf("policy For = %+v %v, want catching %v with the golden's paths", a, ok, catches)
	}
	for build, want := range declares {
		if got := g.policy.Declared(laHost, build, "/assets/app.js"); got != want {
			t.Fatalf("policy Declared(%s) = %v, want %v", build, got, want)
		}
	}
}

func (x *assetE2E) wantStoredNowhere(t *testing.T, path, what string) {
	t.Helper()
	for name, st := range map[string]*assetcache.Store{"home": x.aStore, "far": x.bStore} {
		if _, ok := st.Get(x.entryKey(path)); ok {
			t.Fatalf("%s: the %s store holds %s", what, name, path)
		}
	}
}

func (x *assetE2E) wantStoredOnBoth(t *testing.T, path string) {
	t.Helper()
	for name, st := range map[string]*assetcache.Store{"home": x.aStore, "far": x.bStore} {
		if _, ok := st.Get(x.entryKey(path)); !ok {
			t.Fatalf("the %s store holds no entry for %s", name, path)
		}
	}
}

func TestAssetE2EUndeclaringBuildIsNotStored(t *testing.T) {
	golden := e2eGoldenView(t, time.Now()).Assets.Paths
	t.Run("only the installed build declares", func(t *testing.T) {
		g := newGenAssetE2E(t, map[string][]string{"v2": golden})
		// The installed build's prefixes are caught; the serving build
		// declares none of them.
		g.wantPolicy(t, true, map[string]bool{"v1": false, "v2": true})
		for _, be := range []*backhaulEdge{g.b, g.a} {
			resp, body := g.fetch(t, be, "/assets/app.js")
			wantE2ECache(t, resp, "bypass")
			if body != "v1" {
				t.Fatalf("body = %q, want the serving build's fallback", body)
			}
		}
		g.wantStoredNowhere(t, "/assets/app.js", "the serving build declared nothing")
		if g.n1.Load() != 2 || g.n2.Load() != 0 {
			t.Fatalf("v1 answered %d and v2 %d requests, want v1 both", g.n1.Load(), g.n2.Load())
		}

		// The update completes: v2 serves, and its answer is stored, before
		// the writer's next pass and after it.
		g.act.switchTo(laHost, GenInfo{Socket: g.v2.sock, N: 2, Build: "v2"})
		resp, body := g.fetch(t, g.a, "/assets/app.js")
		wantE2ECache(t, resp, "miss")
		if body != "v2" {
			t.Fatalf("body = %q, want the installed build's", body)
		}
		g.settle(t)
		g.converge(t)
		g.wantPolicy(t, true, map[string]bool{"v1": false, "v2": true})
		resp, _ = g.fetch(t, g.b, "/assets/app.js")
		wantE2ECache(t, resp, "miss")
		g.wantStoredOnBoth(t, "/assets/app.js")
		if n := g.n2.Load(); n != 1 {
			t.Fatalf("v2 answered %d requests, want 1", n)
		}
	})
	t.Run("only the retiring build declares", func(t *testing.T) {
		g := newGenAssetE2E(t, map[string][]string{"v1": golden})
		// The serving build's prefixes are caught; the installed build
		// declares none of them.
		g.wantPolicy(t, true, map[string]bool{"v1": true, "v2": false})
		// The control: while the declaring build serves, the fixture stores.
		resp, _ := g.fetch(t, g.b, "/assets/ctl.js")
		wantE2ECache(t, resp, "miss")
		g.wantStoredOnBoth(t, "/assets/ctl.js")

		// The switch. Until the writer's next pass the snapshot still
		// catches the retiring build's prefixes, and v2's answers are
		// refused: v2 declares none.
		g.act.switchTo(laHost, GenInfo{Socket: g.v2.sock, N: 2, Build: "v2"})
		for _, be := range []*backhaulEdge{g.b, g.a} {
			resp, body := g.fetch(t, be, "/assets/app.js")
			wantE2ECache(t, resp, "bypass")
			if body != "v2" {
				t.Fatalf("body = %q, want the installed build's answer", body)
			}
		}
		g.wantStoredNowhere(t, "/assets/app.js", "the installed build declared nothing")

		// The writer's pass after the switch: neither the installed nor the
		// serving build declares anything, so the host catches nothing on
		// any edge once the far edge has polled.
		g.settle(t)
		g.converge(t)
		g.wantPolicy(t, false, nil)
		if a, ok := g.b.homes.AssetsFor(laHost, time.Now()); ok {
			t.Fatalf("the far edge still holds an asset block %+v", a)
		}
		for _, be := range []*backhaulEdge{g.a, g.b} {
			resp, body := g.fetch(t, be, "/assets/app.js")
			wantE2ECache(t, resp, "")
			if body != "v2" {
				t.Fatalf("body = %q", body)
			}
		}
		g.wantStoredNowhere(t, "/assets/app.js", "a host that catches nothing")
	})
}

// restart is both boxes' edge processes restarting on their warm disks: new
// Edges on the same registries, buckets and listeners (backhaulEdge.restart),
// each box's policy back to no snapshot (its writer has not run yet), the
// stores reopened from the same directories, and everything armed again.
// The cert mirrors are refreshed (Part 2's subject, not this one's); the
// home maps are left unread and neither policy has settled.
func (x *assetE2E) restart(t *testing.T) {
	t.Helper()
	for _, be := range []*backhaulEdge{x.a, x.b} {
		be.edge.stopAssetSweep()
		be.restart(t)
		if err := be.mirror.Refresh(context.Background()); err != nil {
			t.Fatalf("cert mirror refresh: %v", err)
		}
	}
	x.policy, x.farPolicy = x.policy.cold(), x.farPolicy.cold()
	x.aStore, x.bStore = openStoreAt(t, x.aDir), openStoreAt(t, x.bDir)
	x.wire(t)
}

func TestAssetE2EWarmSleepRestart(t *testing.T) {
	golden := e2eGoldenView(t, time.Now()).Assets.Paths
	g := newGenAssetE2E(t, map[string][]string{"v1": golden, "v2": golden})
	for _, want := range []string{"miss", "hit"} {
		for _, be := range []*backhaulEdge{g.a, g.b} {
			resp, body := g.fetch(t, be, "/assets/app.js")
			wantE2ECache(t, resp, want)
			if body != "v1" {
				t.Fatalf("body = %q", body)
			}
		}
	}
	if n := g.n1.Load(); n != 1 {
		t.Fatalf("the generation answered %d requests warming, want 1", n)
	}

	// Sleep: the activator takes the generation away and its process exits.
	// A sleeping instance keeps its installed build's paths
	// (internal/host TestSleepingInstanceKeepsTheInstalledBuildsPaths).
	g.act.sleep(laHost)
	g.v1.stop()

	g.restart(t)
	if g.a.edge == nil || g.policy.AssetsReady() || g.farPolicy.AssetsReady() {
		t.Fatal("test bug: the restarted boxes' policies hold a snapshot")
	}
	for name, st := range map[string]*assetcache.Store{"home": g.aStore, "far": g.bStore} {
		if s := st.Stats(); s.Entries != 1 {
			t.Fatalf("the %s store reopened with %+v, want the warm entry", name, s)
		}
	}

	// Cold start, far (D13): before its first home-map read, no disk answer
	// and today's unresolved-host behaviour.
	calls := g.a.calls.Load()
	resp, _ := g.fetch(t, g.b, "/assets/app.js")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(assetCacheHeader) != "" {
		t.Fatalf("before the first read the far edge answered %d (Carlos-Cache %q), want the unknown-host 404",
			resp.StatusCode, resp.Header.Get(assetCacheHeader))
	}
	if got := g.a.calls.Load(); got != calls {
		t.Fatalf("the far edge reached the home %d time(s) before its first read", got-calls)
	}

	// Cold start, home: its policy has no snapshot, so the warm entry is not
	// served. The request is an ordinary one for a sleeping instance and
	// wakes it; the sweep keeps the warm store meanwhile.
	woken, nWoken := genAssetApp(t, filepath.Join(g.dir, "v1b.sock"), "v1")
	wake := func() { g.act.switchTo(laHost, GenInfo{Socket: woken.sock, N: 3, Build: "v1"}) }
	g.act.wake.Store(&wake)
	resp, body := g.fetch(t, g.a, "/assets/app.js")
	wantE2ECache(t, resp, "")
	if resp.StatusCode != http.StatusOK || body != "v1" || g.act.wakes.Load() != 1 || nWoken.Load() != 1 {
		t.Fatalf("before the first snapshot the home answered %d %q with %d wake(s), want the woken app's answer",
			resp.StatusCode, body, g.act.wakes.Load())
	}
	g.act.wake.Store(nil)
	if n := g.a.edge.sweepAssets(time.Now()); n != 0 || g.aStore.Stats().Entries != 1 {
		t.Fatalf("a sweep before the first snapshot dropped %d entries", n)
	}
	// Back to sleep.
	g.act.sleep(laHost)
	woken.stop()

	// The writers' first passes, then one home-map poll: both edges hit, and
	// nothing wakes.
	g.settle(t)
	g.farPolicy.pass(time.Now())
	g.converge(t)
	served, asks, wakes := g.act.served.Load(), g.act.askCount(), g.act.wakes.Load()
	for _, be := range []*backhaulEdge{g.a, g.b} {
		calls := g.a.calls.Load()
		resp, body := g.fetch(t, be, "/assets/app.js")
		wantE2ECache(t, resp, "hit")
		if body != "v1" {
			t.Fatalf("body = %q", body)
		}
		// The client's own request is the home edge's only one: the far
		// hit never crosses the hop.
		if want := map[bool]int64{true: 1, false: 0}[be == g.a]; g.a.calls.Load()-calls != want {
			t.Fatalf("the home edge saw %d request(s) for one hit, want %d", g.a.calls.Load()-calls, want)
		}
	}
	if g.act.served.Load() != served || g.act.askCount() != asks || g.act.wakes.Load() != wakes ||
		g.n1.Load() != 1 || nWoken.Load() != 1 {
		t.Fatalf("after the first snapshot the activator was entered %d times, asked for a socket %d times and woke %d times; want none",
			g.act.served.Load()-served, g.act.askCount()-asks, g.act.wakes.Load()-wakes)
	}
}

// ---- precedence, size, ownership -------------------------------------------

// The far edge has a route catch-all of its own that would serve the host,
// but annie homes it exactly: the exact-remote branch catches it. The hit is
// then answered by neither the catch-all's app nor the home, and dials
// nothing (e2eDialCounter on the backhaul port once the warm-up is done).
func TestAssetE2EFarCatchBehindALocalWildcard(t *testing.T) {
	wild := newLABackend(t, assetOK("the far box's own catch-all"))
	x := newAssetE2E(t, assetE2EOpts{handler: assetOK(laBody), farRoutes: []registry.Route{{
		Host: "*.example.com", Kind: "service", Addr: wild.srv.Listener.Addr().String(), Status: "ready",
	}}})
	if _, ok := x.b.edge.lookupUpstreamPath(laHost, "/assets/app.js"); !ok || x.b.edge.servesExactly(laHost) {
		t.Fatal("test bug: the far edge's catch-all must match the host, and not exactly")
	}
	resp, body := x.fetch(t, x.b, "/assets/app.js")
	wantE2ECache(t, resp, "miss")
	if body != laBody {
		t.Fatalf("miss body = %q, want the home's", body)
	}

	x.b.edge.backhaulTransport(x.aEIP).CloseIdleConnections()
	calls := x.a.calls.Load()
	_, dials := e2eDialCounter(t)
	resp, body = x.fetch(t, x.b, "/assets/app.js")
	wantE2ECache(t, resp, "hit")
	if body != laBody {
		t.Fatalf("hit body = %q", body)
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("the far hit dialled the backhaul port %d time(s)", n)
	}
	if got := x.a.calls.Load(); got != calls {
		t.Fatalf("the home edge saw %d request(s) for a far hit", got-calls)
	}
	if n := wild.n.Load(); n != 0 {
		t.Fatalf("the far box's catch-all app answered %d request(s) for a caught path", n)
	}
	if n := x.app.n.Load(); n != 1 {
		t.Fatalf("the home's app saw %d requests, want 1", n)
	}
}

// The cap is shortened to 1 MiB for the test: past the cap an unsized body
// has been written to disk on both edges up to the cap, and at the real
// 32 MiB that is 64 MiB of writes a loaded CI runner's disk took longer to
// absorb than the client's 30 s (main 80385b81). The paths under test are
// the production ones; only the number is smaller.
func TestAssetE2EOversizedResponseIsStoredNowhere(t *testing.T) {
	shortenAssetMaxBody(t, 1<<20)
	big := strings.Repeat("x", int(assetcache.MaxBody)+512<<10)
	x := newAssetE2E(t, assetE2EOpts{handler: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		if r.URL.Path == "/assets/sized.js" {
			w.Header().Set("Content-Length", strconv.Itoa(len(big)))
		} else {
			w.(http.Flusher).Flush()
		}
		io.WriteString(w, big)
	}})
	for _, tc := range []struct{ path, cache string }{
		// A declared length over the cap is refused at header time.
		{"/assets/sized.js", "bypass"},
		// An unknown length is reserved at the cap and discarded past it,
		// after the header (miss) went out.
		// Ruling (Task 9 review, fix round 1): a streamed response says miss
		// once an admitted fill was attempted; a later abandonment cannot
		// change a header already sent.
		{"/assets/unsized.js", "miss"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			resp, body := x.fetch(t, x.b, tc.path)
			wantE2ECache(t, resp, tc.cache)
			if resp.StatusCode != http.StatusOK || len(body) != len(big) {
				t.Fatalf("served %d with %d bytes, want the whole %d-byte body", resp.StatusCode, len(body), len(big))
			}
			x.wantNothingStored(t, tc.path)
			if _, far := x.wantMeteredOnce(t, "far"); far.bytes != int64(len(big)) {
				t.Fatalf("the far edge metered %d bytes, want %d", far.bytes, len(big))
			}
		})
	}
}

// shortenAssetMaxBody sets the store's body cap to n until the test ends.
// Call it before building a scene: cleanups run last-in first-out, so the
// cap comes back after the scene's servers have stopped reading it.
func shortenAssetMaxBody(t *testing.T, n int64) {
	t.Helper()
	old := assetcache.MaxBody
	assetcache.MaxBody = n
	t.Cleanup(func() { assetcache.MaxBody = old })
}

// The far edge's published view names a generation, then an owner, that the
// home no longer holds (the home has moved on; its edges file has not been
// republished yet). The fill's assertion fails at the home, so it is an
// ordinary hop: no acknowledgement, metered once at the home, and nothing
// stored under the key the far edge asked for, on either edge. The home's
// own local catch still answers the hop, as it answers any request it
// routes, under the home's current owner and generation.
func TestAssetE2EGenerationOrOwnerMismatchGetsNoAck(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*registry.Route)
	}{
		{"generation", func(rt *registry.Route) { rt.AssetGen = e2eGen2 }},
		{"owner", func(rt *registry.Route) { rt.App = "blog" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newAssetE2E(t, assetE2EOpts{handler: assetOK(laBody)})
			// The home's record moved and its writer has run (its policy
			// and its edges file both moved); the far edge has not polled.
			x.setHome(t, tc.edit)
			x.settle(t)
			if a, _ := x.b.homes.AssetsFor(laHost, time.Now()); a.Gen != laGen || a.App != "shop" {
				t.Fatalf("test bug: the far edge's view moved with the home: %+v", a)
			}
			resp, body := x.fetch(t, x.b, "/assets/app.js")
			wantE2ECache(t, resp, "bypass")
			if body != laBody {
				t.Fatalf("body = %q", body)
			}
			req, out := x.aTap.last()
			if req.Get(assetFillHeader) == "" {
				t.Fatal("test bug: the far edge sent no fill")
			}
			// Ruling (Task 9 review, fix round 1): a refused asserted fill
			// gets no acknowledgement, stores nothing under the asserted key
			// and is billed once as an ordinary hop; the home's own cache
			// then treats it as any ordinary request for its current key.
			if out.Get(assetAckHeader) != "" || out.Get(assetExpiresHeader) != "" {
				t.Fatalf("the home acknowledged a fill it does not hold: %v", out)
			}
			home, _ := x.wantMeteredOnce(t, "home")
			if home.hopRequests != 1 {
				t.Fatalf("metered home %+v, want the one request as a hop", home)
			}
			x.wantStoredNowhere(t, "/assets/app.js", "the asserted key")
			if s := x.bStore.Stats(); s.Entries != 0 || s.Reserved != 0 {
				t.Fatalf("the far store holds %+v", s)
			}
			// Ruling (Task 9 review, fix round 1): a refused asserted fill
			// gets no acknowledgement, stores nothing under the asserted key
			// and is billed once as an ordinary hop; the home's own cache
			// then treats it as any ordinary request for its current key.
			own := assetcache.Key{Account: x.route.Account, App: x.route.App, Gen: x.route.AssetGen, Host: laHost, Path: "/assets/app.js"}
			if _, ok := x.aStore.Get(own); !ok {
				t.Fatalf("the home's own catch did not answer the ordinary hop under its current key %+v", own)
			}
		})
	}
}

// ---- protection on far deliveries: ordinary-backhaul parity ---------------

// lockedRecorder keeps request records filed from server goroutines.
type lockedRecorder struct {
	mu    sync.Mutex
	resp  []reqrec.Response
	match []reqrec.Match
	trips []reqrec.Trip
}

func (l *lockedRecorder) Response(x reqrec.Response) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.resp = append(l.resp, x)
}

func (l *lockedRecorder) Match(x reqrec.Match) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.match = append(l.match, x)
}

// matches is the matches recorded so far.
func (l *lockedRecorder) matches() []reqrec.Match {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]reqrec.Match(nil), l.match...)
}

// Far deliveries of a cached asset path a protection rule matches
// (/assets/.env, hard tier) follow ordinary-backhaul parity (controller
// ruling, fix wave 4). The far edge judges every far request with its own
// mode before reading its store, and records only what it answers itself: a
// hit, or its own refusal. Whatever it sends to the home (a fill) is judged
// and recorded by the home under the home's own mode, exactly as an ordinary
// backhauled request is, and the far edge does not record it.
func TestAssetE2EFarDeliveriesFollowBackhaulParity(t *testing.T) {
	const p = "/assets/.env"
	scene := func(t *testing.T, far, home guardMode) (*assetE2E, *lockedRecorder, *lockedRecorder) {
		x := newAssetE2E(t, assetE2EOpts{handler: assetOK(laBody)})
		x.a.edge.guard, x.b.edge.guard = home, far
		homeRec, farRec := &lockedRecorder{}, &lockedRecorder{}
		x.a.edge.EnableRequestRecords(homeRec)
		x.b.edge.EnableRequestRecords(farRec)
		return x, homeRec, farRec
	}
	// want checks one request's recorded matches: home and far are the kinds
	// each edge recorded for it ("" for none).
	want := func(t *testing.T, step string, homeRec, farRec *lockedRecorder, homeBefore, farBefore int, home, far reqrec.Kind) {
		t.Helper()
		for _, e := range []struct {
			name   string
			rec    *lockedRecorder
			before int
			kind   reqrec.Kind
		}{{"home", homeRec, homeBefore, home}, {"far", farRec, farBefore, far}} {
			got := e.rec.matches()[e.before:]
			switch {
			case e.kind == "" && len(got) != 0:
				t.Fatalf("%s: the %s edge recorded %+v, want nothing", step, e.name, got)
			case e.kind != "" && (len(got) != 1 || got[0].Kind != e.kind || got[0].RuleID != "hard.secrets.env" || got[0].Path != p):
				t.Fatalf("%s: the %s edge recorded %+v, want one %s match", step, e.name, got, e.kind)
			}
		}
	}
	fetch := func(t *testing.T, x *assetE2E) (*http.Response, string) {
		t.Helper()
		resp, body := x.fetch(t, x.b, p)
		x.rows(t) // every handler on both edges has returned
		return resp, body
	}
	wantServed := func(t *testing.T, step string, resp *http.Response, body, cache string) {
		t.Helper()
		wantE2ECache(t, resp, cache)
		if resp.StatusCode != http.StatusOK || body != laBody {
			t.Fatalf("%s = %d %q, want the asset", step, resp.StatusCode, body)
		}
	}
	wantBlocked := func(t *testing.T, step string, resp *http.Response) {
		t.Helper()
		if resp.StatusCode != http.StatusNotFound || resp.Header.Get("X-Carlos-Ref") == "" {
			t.Fatalf("%s = %d ref %q, want the block page", step, resp.StatusCode, resp.Header.Get("X-Carlos-Ref"))
		}
	}

	t.Run("far watch, home off", func(t *testing.T) {
		x, homeRec, farRec := scene(t, guardWatch, guardOff)
		resp, body := fetch(t, x)
		wantServed(t, "cold miss", resp, body, "miss")
		// The fill went to the home, whose protection is off: nobody
		// records it, the same as an ordinary backhauled request to a home
		// with protection off.
		want(t, "cold miss", homeRec, farRec, 0, 0, "", "")
		resp, body = fetch(t, x)
		wantServed(t, "warm hit", resp, body, "hit")
		want(t, "warm hit", homeRec, farRec, 0, 0, "", reqrec.KindWatch)
	})
	t.Run("far watch, home watch", func(t *testing.T) {
		x, homeRec, farRec := scene(t, guardWatch, guardWatch)
		resp, body := fetch(t, x)
		wantServed(t, "cold miss", resp, body, "miss")
		want(t, "cold miss", homeRec, farRec, 0, 0, reqrec.KindWatch, "")
		resp, body = fetch(t, x)
		wantServed(t, "warm hit", resp, body, "hit")
		want(t, "warm hit", homeRec, farRec, 1, 0, "", reqrec.KindWatch)
	})
	t.Run("far block refuses before the store", func(t *testing.T) {
		x, homeRec, farRec := scene(t, guardWatch, guardOff)
		resp, body := fetch(t, x)
		wantServed(t, "cold miss", resp, body, "miss")
		calls := x.a.calls.Load()
		x.b.edge.guard = guardBlock
		resp, _ = fetch(t, x)
		wantBlocked(t, "far block over a warm entry", resp)
		if got := resp.Header.Get("Carlos-Cache"); got != "" {
			t.Fatalf("the block page carried Carlos-Cache %q", got)
		}
		want(t, "far block", homeRec, farRec, 0, 0, "", reqrec.KindBlock)
		if n := x.a.calls.Load(); n != calls {
			t.Fatalf("the home saw %d request(s) the far edge blocked", n-calls)
		}
		if _, ok := x.bStore.Get(x.entryKey(p)); !ok {
			t.Fatal("the far edge's warm entry went")
		}
	})
	t.Run("far watch, home block", func(t *testing.T) {
		x, homeRec, farRec := scene(t, guardWatch, guardBlock)
		resp, _ := fetch(t, x)
		wantBlocked(t, "the fill at a blocking home", resp)
		// The home's block page is its own unacknowledged answer: passed on
		// uncached, recorded by the home.
		wantE2ECache(t, resp, "bypass")
		want(t, "the fill at a blocking home", homeRec, farRec, 0, 0, reqrec.KindBlock, "")
		if n := x.app.n.Load(); n != 0 {
			t.Fatalf("the home's app saw %d request(s) its guard blocks", n)
		}
		x.wantNothingStored(t, "a fill the home blocked")
	})
}
