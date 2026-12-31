package host

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The edge asset cache's publication on the home box (design §3.3, §4.1,
// §4.2). The writer tests drive the real edgesFileWriteClaims over a DirStore
// and read the written object back; the authority table drives the real
// reconcile pass, the real alias pass and the real writer together.

var assetT0 = time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)

const (
	assetGen1 = "0123456789abcdef"
	assetGen2 = "fedcba9876543210"
)

// assetClock is a settable clock shared by a test's authority and policy.
type assetClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *assetClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *assetClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func armedAssetEnv(k string) string {
	if k == "CARLOS_ASSET_CACHE" {
		return "1"
	}
	return ""
}

// assetFaultStore fails chosen reads and nothing else: GETs of named keys
// and listings under named prefixes, with an error that is not
// os.ErrNotExist, the way a transient bucket error reads. It counts GETs.
type assetFaultStore struct {
	release.Store
	mu       sync.Mutex
	getFail  map[string]bool
	listFail []string
	gets     map[string]int
}

func newAssetFaultStore(s release.Store) *assetFaultStore {
	return &assetFaultStore{Store: s, getFail: map[string]bool{}, gets: map[string]int{}}
}

func (f *assetFaultStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	f.mu.Lock()
	f.gets[key]++
	fail := f.getFail[key]
	f.mu.Unlock()
	if fail {
		return nil, "", errors.New("synthetic read failure")
	}
	return f.Store.Get(ctx, key)
}

func (f *assetFaultStore) List(ctx context.Context, prefix string) ([]string, error) {
	f.mu.Lock()
	fail := slices.ContainsFunc(f.listFail, func(p string) bool { return strings.HasPrefix(prefix, p) })
	f.mu.Unlock()
	if fail {
		return nil, errors.New("synthetic list failure")
	}
	return f.Store.List(ctx, prefix)
}

func (f *assetFaultStore) failGet(key string, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getFail[key] = on
}

func (f *assetFaultStore) failList(prefix string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listFail = append(f.listFail, prefix)
}

func (f *assetFaultStore) getsOf(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets[key]
}

// assetShip ships app shop version v for acct into s, declaring paths.
func assetShip(t *testing.T, s release.Store, acct, version string, paths ...string) {
	t.Helper()
	m := release.Manifest{App: "shop", Version: version, Kind: "binary",
		Artifacts: map[string]release.Artifact{"linux-arm64": {}}}
	if len(paths) > 0 {
		m.Assets = &release.Assets{Paths: paths}
	}
	if err := release.Ship(context.Background(), s, acct, m, map[string][]byte{"linux-arm64": []byte("build " + version)}); err != nil {
		t.Fatalf("ship %s: %v", version, err)
	}
}

// ---- the asset world: registry rows written directly, account abc --------

type assetWorld struct {
	t      *testing.T
	store  *assetFaultStore // manifests are read through it
	writes *putCountingStore
	reg    *registry.Registry
	clock  *assetClock
	auth   *assetAuthority
	cache  *assetManifestCache
	policy *assetPolicy
	last   []byte

	mu      sync.Mutex
	serving map[string]string
}

func newAssetWorld(t *testing.T) *assetWorld {
	t.Helper()
	dir := release.NewDirStore(t.TempDir())
	w := &assetWorld{t: t, store: newAssetFaultStore(dir), writes: &putCountingStore{Store: dir},
		reg: edgesTestRegistry(t), clock: &assetClock{t: assetT0}, serving: map[string]string{}}
	w.auth = newAssetAuthority(w.clock.now)
	w.cache = newAssetManifestCache(w.store)
	w.policy = armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
	if w.policy == nil {
		t.Fatal("an armed environment built no policy")
	}
	w.policy.allowPublication() // the store opened (armEdgeAssetCache)
	return w
}

func (w *assetWorld) servingBuild(host string) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	b, ok := w.serving[host]
	return b, ok
}

func (w *assetWorld) setServing(host, build string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if build == "" {
		delete(w.serving, host)
		return
	}
	w.serving[host] = build
}

func (w *assetWorld) ship(version string, paths ...string) {
	w.t.Helper()
	assetShip(w.t, w.store.Store, "abc", version, paths...)
}

// instance upserts a ready instance route of abc/shop.
func (w *assetWorld) instance(host, gen, version string, mod ...func(*registry.Route)) {
	w.t.Helper()
	r := registry.Route{Host: host, Kind: "instance", Socket: "/run/carlos/" + host + ".sock", Status: "ready",
		Account: "abc", App: "shop", AssetGen: gen, Version: version}
	for _, m := range mod {
		m(&r)
	}
	if err := w.reg.Upsert(r); err != nil {
		w.t.Fatal(err)
	}
}

// confirm records a complete records pass for abc/shop and a complete alias
// pass, both starting now.
func (w *assetWorld) confirm() {
	now := w.clock.now()
	w.auth.recordsPass(now, provision.ReconcileReport{Complete: map[string]bool{"abc/shop": true}})
	w.auth.aliasPass(now, domains.AliasReport{Complete: true})
}

func (w *assetWorld) pass() {
	w.t.Helper()
	if err := edgesFileWriteClaims(context.Background(), w.writes, w.reg, edgesFile{Box: "annie"}, "1.2.3.4", &w.last, false, nil, false, w.policy, nil); err != nil {
		w.t.Fatal(err)
	}
}

// raw is the written file's host entries, unparsed.
func (w *assetWorld) raw() map[string]json.RawMessage {
	w.t.Helper()
	body, _, err := w.writes.Get(context.Background(), edgesFileKey("annie"))
	if err != nil {
		w.t.Fatal(err)
	}
	var f struct {
		Hosts map[string]json.RawMessage `json:"hosts"`
	}
	if err := json.Unmarshal(body, &f); err != nil {
		w.t.Fatal(err)
	}
	return f.Hosts
}

// hosts runs one pass and reads the written hosts back.
func (w *assetWorld) hosts() map[string]edgesfile.Host {
	w.t.Helper()
	w.pass()
	return w.written()
}

// written reads the written object back through the production reader,
// internal/edgesfile, never the writer's own type.
func (w *assetWorld) written() map[string]edgesfile.Host {
	w.t.Helper()
	return parseWrittenHosts(w.t, w.writes)
}

func parseWrittenHosts(t *testing.T, s release.Store) map[string]edgesfile.Host {
	t.Helper()
	body, _, err := s.Get(context.Background(), edgesfile.Key("annie"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := edgesfile.Parse(body)
	if err != nil {
		t.Fatalf("the written file does not parse: %v", err)
	}
	return f.Hosts
}

func wantNoAssets(t *testing.T, hosts map[string]edgesfile.Host, host string) {
	t.Helper()
	h, ok := hosts[host]
	if !ok {
		t.Fatalf("%s not published at all: %+v", host, hosts)
	}
	if h.Assets != nil {
		t.Fatalf("%s published assets %+v, want none", host, *h.Assets)
	}
}

func wantAssets(t *testing.T, hosts map[string]edgesfile.Host, host string, paths []string, gen string, at time.Time) {
	t.Helper()
	h, ok := hosts[host]
	if !ok {
		t.Fatalf("%s not published: %+v", host, hosts)
	}
	if h.Assets == nil {
		t.Fatalf("%s published no assets: %+v", host, h)
	}
	if !slices.Equal(h.Assets.Paths, paths) || h.Assets.Gen != gen || h.Assets.At != at.Unix() {
		t.Fatalf("%s assets = %+v, want paths %v gen %s at %d", host, *h.Assets, paths, gen, at.Unix())
	}
}

// ---- the clocks -----------------------------------------------------------

// Not acceptance: a unit test of the clocks, with no written object.
func TestAssetAuthorityHostAtIsTheOlderClock(t *testing.T) {
	t.Parallel()
	a := newAssetAuthority(nil)
	t1, t2 := assetT0, assetT0.Add(10*time.Minute)
	a.recordsPass(t2, provision.ReconcileReport{Complete: map[string]bool{"abc/shop": true}})
	a.aliasPass(t1, domains.AliasReport{Complete: true})
	if got, ok := a.hostAt("abc", "shop"); !ok || !got.Equal(t1) {
		t.Fatalf("hostAt = %v %v, want the domain clock %v", got, ok, t1)
	}
	a.aliasPass(t2.Add(5*time.Minute), domains.AliasReport{Complete: true})
	if got, ok := a.hostAt("abc", "shop"); !ok || !got.Equal(t2) {
		t.Fatalf("hostAt = %v %v, want the records clock %v", got, ok, t2)
	}
}

// Not acceptance: a unit test of the clocks, with no written object.
func TestAssetAuthorityIncompletePassDoesNotAdvance(t *testing.T) {
	t.Parallel()
	a := newAssetAuthority(nil)
	a.recordsPass(assetT0, provision.ReconcileReport{Complete: map[string]bool{"abc/shop": true}})
	a.aliasPass(assetT0, domains.AliasReport{Complete: true})
	later := assetT0.Add(time.Hour)
	// The records pass left the app out; the alias pass was incomplete.
	a.recordsPass(later, provision.ReconcileReport{Complete: map[string]bool{"abc/other": true}})
	a.aliasPass(later, domains.AliasReport{Complete: false})
	if got, ok := a.hostAt("abc", "shop"); !ok || !got.Equal(assetT0) {
		t.Fatalf("hostAt = %v %v, want it held at %v", got, ok, assetT0)
	}
	// Each clock alone: a complete alias pass does not move the records
	// clock, and an app marked false does not count.
	a.aliasPass(later, domains.AliasReport{Complete: true})
	a.recordsPass(later, provision.ReconcileReport{Complete: map[string]bool{"abc/shop": false}})
	if got, _ := a.hostAt("abc", "shop"); !got.Equal(assetT0) {
		t.Fatalf("hostAt = %v, want the records clock still at %v", got, assetT0)
	}
	// A pass that started earlier than the time already held moves nothing.
	a.recordsPass(assetT0.Add(-time.Minute), provision.ReconcileReport{Complete: map[string]bool{"abc/shop": true}})
	if got, _ := a.hostAt("abc", "shop"); !got.Equal(assetT0) {
		t.Fatalf("hostAt = %v, want %v: the clock went backwards", got, assetT0)
	}
}

// Not acceptance: a unit test of the clocks, with no written object.
func TestAssetAuthorityUnknownUntilBothClocks(t *testing.T) {
	t.Parallel()
	a := newAssetAuthority(nil)
	if _, ok := a.hostAt("abc", "shop"); ok {
		t.Fatal("a fresh authority answered")
	}
	a.recordsPass(assetT0, provision.ReconcileReport{Complete: map[string]bool{"abc/shop": true}})
	if _, ok := a.hostAt("abc", "shop"); ok {
		t.Fatal("answered with the records clock alone")
	}
	b := newAssetAuthority(nil)
	b.aliasPass(assetT0, domains.AliasReport{Complete: true})
	if _, ok := b.hostAt("abc", "shop"); ok {
		t.Fatal("answered with the domain clock alone")
	}
	a.aliasPass(assetT0, domains.AliasReport{Complete: true})
	if _, ok := a.hostAt("abc", "shop"); !ok {
		t.Fatal("both clocks known and still no answer")
	}
	if _, ok := a.hostAt("abc", "cafe"); ok {
		t.Fatal("answered for an app no pass ever confirmed")
	}
}

// TestAssetAuthorityRecordsTheStartTime runs the agent's own reconcile and
// alias wiring with a clock that moves an hour on every read after the
// first: a pass that took its time at the end, or read it twice, records a
// later time than the one it started at.
//
// Not acceptance: a unit test of the clocks over the real pass wiring, with
// no written object.
func TestAssetAuthorityRecordsTheStartTime(t *testing.T) {
	t.Parallel()
	b := newAuthorityBox(t)
	var mu sync.Mutex
	reads := 0
	stepping := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		reads++
		return assetT0.Add(time.Duration(reads-1) * time.Hour)
	}
	auth := newAssetAuthority(stepping)
	if err := reconcileSerializedAuth(context.Background(), b.recs, b.reg, b.reconcileConfig(), nil, auth); err != nil {
		t.Fatal(err)
	}
	if err := aliasPassReporting(context.Background(), b.doms, b.reg, nil, auth, ""); err != nil {
		t.Fatal(err)
	}
	// Records started at T0 (read 1), aliases at T0+1h (read 2): hostAt is
	// the older, T0, until the records clock is moved past the domain's.
	got, ok := auth.hostAt(b.acct, "shop")
	if !ok || !got.Equal(assetT0) {
		t.Fatalf("hostAt = %v %v, want the records pass start %v", got, ok, assetT0)
	}
	auth.recordsPass(assetT0.Add(5*time.Hour), provision.ReconcileReport{Complete: map[string]bool{b.acct + "/shop": true}})
	if got, _ := auth.hostAt(b.acct, "shop"); !got.Equal(assetT0.Add(time.Hour)) {
		t.Fatalf("hostAt = %v, want the alias pass start %v", got, assetT0.Add(time.Hour))
	}
	mu.Lock()
	n := reads
	mu.Unlock()
	if n != 2 {
		t.Fatalf("the two passes read the clock %d times, want once each", n)
	}
}

// ---- the manifest cache ---------------------------------------------------

// Not acceptance: a unit test of the manifest cache, with no written object.
func TestAssetManifestCacheReadsTheBucketOnce(t *testing.T) {
	t.Parallel()
	s := newAssetFaultStore(release.NewDirStore(t.TempDir()))
	assetShip(t, s.Store, "abc", "v1", "/assets/", "/static/")
	c := newAssetManifestCache(s)
	for range 3 {
		got, ok := c.paths(context.Background(), "abc", "shop", "v1")
		if !ok || !slices.Equal(got, []string{"/assets/", "/static/"}) {
			t.Fatalf("paths = %v %v", got, ok)
		}
	}
	if n := s.getsOf(release.ManifestKey("abc", "shop", "v1")); n != 1 {
		t.Fatalf("the manifest was read %d times, want once", n)
	}
	// A build that declares nothing is cached too, as no paths.
	assetShip(t, s.Store, "abc", "v2")
	for range 2 {
		if got, ok := c.paths(context.Background(), "abc", "shop", "v2"); !ok || len(got) != 0 {
			t.Fatalf("v2 paths = %v %v, want none, read", got, ok)
		}
	}
	if n := s.getsOf(release.ManifestKey("abc", "shop", "v2")); n != 1 {
		t.Fatalf("the undeclared manifest was read %d times, want once", n)
	}
}

// Not acceptance: a unit test of the manifest cache, with no written object.
func TestAssetManifestCacheDoesNotCacheAFailure(t *testing.T) {
	t.Parallel()
	s := newAssetFaultStore(release.NewDirStore(t.TempDir()))
	assetShip(t, s.Store, "abc", "v1", "/assets/")
	key := release.ManifestKey("abc", "shop", "v1")
	c := newAssetManifestCache(s)
	s.failGet(key, true)
	if got, ok := c.paths(context.Background(), "abc", "shop", "v1"); ok || got != nil {
		t.Fatalf("a failed read answered %v %v", got, ok)
	}
	if _, ok := c.cached("abc", "shop", "v1"); ok {
		t.Fatal("a failed read was cached")
	}
	if got, ok := c.paths(context.Background(), "abc", "shop", "v2-never-shipped"); ok || got != nil {
		t.Fatalf("a missing manifest answered %v %v", got, ok)
	}
	s.failGet(key, false)
	if got, ok := c.paths(context.Background(), "abc", "shop", "v1"); !ok || !slices.Equal(got, []string{"/assets/"}) {
		t.Fatalf("after recovery paths = %v %v", got, ok)
	}
	if n := s.getsOf(key); n != 2 {
		t.Fatalf("reads = %d, want the failed one and one more", n)
	}
}

// One route deployed through 50 versions, with the serving build one behind
// the installed one, keeps at most the two builds it references, and a
// rollback to a version the cache dropped reads the bucket again.
//
// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestAssetManifestCacheStaysBoundedAcrossDeploys(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.confirm()
	ver := func(i int) string { return fmt.Sprintf("v%d", i) }
	for i := 1; i <= 50; i++ {
		w.ship(ver(i), fmt.Sprintf("/b%d/", i))
	}
	w.instance("shop.example.com", assetGen1, ver(1))
	w.pass()
	for i := 2; i <= 50; i++ {
		if err := w.reg.SetVersions("shop.example.com", ver(i), ver(i-1)); err != nil {
			t.Fatal(err)
		}
		w.setServing("shop.example.com", ver(i-1))
		hosts := w.hosts()
		if n := w.cache.size(); n > 2 {
			t.Fatalf("after deploy %d the cache holds %d builds, want at most 2", i, n)
		}
		want := []string{fmt.Sprintf("/b%d/", i-1), fmt.Sprintf("/b%d/", i)}
		slices.Sort(want)
		wantAssets(t, hosts, "shop.example.com", want, assetGen1, assetT0)
	}
	before := w.store.getsOf(release.ManifestKey("abc", "shop", ver(3)))
	if err := w.reg.SetVersions("shop.example.com", ver(3), ver(50)); err != nil {
		t.Fatal(err)
	}
	w.setServing("shop.example.com", "")
	wantAssets(t, w.hosts(), "shop.example.com", []string{"/b3/"}, assetGen1, assetT0)
	if after := w.store.getsOf(release.ManifestKey("abc", "shop", ver(3))); after != before+1 {
		t.Fatalf("the rollback read v3's manifest %d more times, want 1", after-before)
	}
	if n := w.cache.size(); n != 1 {
		t.Fatalf("after the rollback the cache holds %d builds, want 1", n)
	}
}

// ---- publication ----------------------------------------------------------

// TestPublishesAssetsForAnArmedHome: an armed home's
// instance publishes paths, gen and at, the file still parses through
// internal/edgesfile, and the host entry equals the golden file Task 9's
// readers are tested against.
//
// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestPublishesAssetsForAnArmedHome(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/", "/_app/immutable/")
	w.instance("shop.example.com", assetGen1, "v1")
	w.confirm()
	hosts := w.hosts()
	wantAssets(t, hosts, "shop.example.com", []string{"/_app/immutable/", "/assets/"}, assetGen1, assetT0)

	golden, err := os.ReadFile(filepath.Join("..", "edgesfile", "testdata", "assets-host.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	if err := json.Compact(&want, golden); err != nil {
		t.Fatal(err)
	}
	if got := w.raw()["shop.example.com"]; !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("host entry =\n%s\nwant (golden)\n%s", got, want.Bytes())
	}
	body, _, err := w.writes.Get(context.Background(), edgesFileKey("annie"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := edgesfile.Parse(body)
	if err != nil {
		t.Fatalf("the file no longer parses: %v", err)
	}
	if h, ok := f.Hosts["shop.example.com"]; !ok || h.Role != edgesfile.RoleHome {
		t.Fatalf("parsed entry = %+v %v", h, ok)
	}
}

// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestUnarmedBoxPublishesNoAssets(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{"1": true, "": false, "0": false, "true": false, " 1": false, "yes": false} {
		if got := assetCacheArmed(func(k string) string {
			if k == "CARLOS_ASSET_CACHE" {
				return v
			}
			return ""
		}); got != want {
			t.Errorf("CARLOS_ASSET_CACHE=%q armed = %v, want %v", v, got, want)
		}
	}
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	w.confirm()
	if p := armAssetPolicy(func(string) string { return "" }, w.reg, w.auth, w.cache, w.servingBuild); p != nil {
		t.Fatal("an unarmed environment built a policy")
	}
	w.policy = nil // what the loop hands the writer on an unarmed box
	before := w.store.getsOf(release.ManifestKey("abc", "shop", "v1"))
	hosts := w.hosts()
	wantNoAssets(t, hosts, "shop.example.com")
	if n := w.store.getsOf(release.ManifestKey("abc", "shop", "v1")); n != before {
		t.Fatal("an unarmed box read a release manifest")
	}
	if bytes.Contains(w.raw()["shop.example.com"], []byte(`"assets"`)) {
		t.Fatal("an unarmed box wrote an assets key")
	}
}

// Each §3.3 exclusion, alone, on a host that otherwise publishes.
//
// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestPublishesNothingUnderAnExclusion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(w *assetWorld)
	}{
		{"opted out", func(w *assetWorld) {
			if err := w.reg.SetAssets("shop.example.com", true, assetGen1); err != nil {
				w.t.Fatal(err)
			}
		}},
		{"no generation", func(w *assetWorld) {
			if err := w.reg.SetAssets("shop.example.com", false, ""); err != nil {
				w.t.Fatal(err)
			}
		}},
		{"gated", func(w *assetWorld) {
			if err := w.reg.SetGate("shop.example.com", "$2a$10$abcdefghijklmnopqrstuv", ""); err != nil {
				w.t.Fatal(err)
			}
		}},
		{"import-gated", func(w *assetWorld) {
			if err := w.reg.Delete("shop.example.com"); err != nil {
				w.t.Fatal(err)
			}
			w.instance("shop.example.com", assetGen1, "v1", func(r *registry.Route) { r.ImportGate = registry.ImportGateClosed })
			if rt, err := w.reg.Get("shop.example.com"); err != nil || rt == nil || rt.ImportGate == "" {
				w.t.Fatalf("the fixture did not set the import gate: %+v %v", rt, err)
			}
		}},
		{"pooled", func(w *assetWorld) {
			w.instance("shop.example.com", assetGen1, "v1", func(r *registry.Route) { r.Pool = "team" })
		}},
		{"a path row under the host", func(w *assetWorld) {
			w.instance("api.shop.example.com", assetGen2, "v1")
			if err := w.reg.UpsertPath(registry.RoutePath{Host: "shop.example.com", Prefix: "api", Target: "api.shop.example.com", Account: "abc", App: "shop"}); err != nil {
				w.t.Fatal(err)
			}
		}},
		{"split owners", func(w *assetWorld) {
			w.instance("blog.shop.example.com", assetGen2, "v1", func(r *registry.Route) { r.App = "blog" })
			if err := w.reg.UpsertPath(registry.RoutePath{Host: "shop.example.com", Prefix: "blog", Target: "blog.shop.example.com", Account: "abc", App: "blog"}); err != nil {
				w.t.Fatal(err)
			}
		}},
		{"no owner", func(w *assetWorld) {
			w.instance("shop.example.com", assetGen1, "v1", func(r *registry.Route) { r.App = "" })
		}},
		{"a manifest read failing", func(w *assetWorld) {
			w.store.failGet(release.ManifestKey("abc", "shop", "v1"), true)
		}},
		{"no authority yet", func(w *assetWorld) {
			w.auth = newAssetAuthority(w.clock.now)
			w.policy = armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
			w.policy.allowPublication()
			w.auth.recordsPass(assetT0, provision.ReconcileReport{Complete: map[string]bool{"abc/shop": true}})
		}},
		{"a build that declares nothing", func(w *assetWorld) {
			w.ship("v2")
			if err := w.reg.SetVersions("shop.example.com", "v2", "v1"); err != nil {
				w.t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// Control: the same world without the exclusion publishes.
			ctl := newAssetWorld(t)
			ctl.ship("v1", "/assets/")
			ctl.instance("shop.example.com", assetGen1, "v1")
			ctl.confirm()
			wantAssets(t, ctl.hosts(), "shop.example.com", []string{"/assets/"}, assetGen1, assetT0)

			w := newAssetWorld(t)
			w.ship("v1", "/assets/")
			w.instance("shop.example.com", assetGen1, "v1")
			w.confirm()
			c.setup(w)
			hosts := w.hosts()
			if h, ok := hosts["shop.example.com"]; ok && h.Assets != nil {
				t.Fatalf("published %+v under the exclusion", *h.Assets)
			}
			if _, ok := w.policy.Publish("shop.example.com"); ok {
				t.Fatal("Publish answered under the exclusion")
			}
			if c.name != "pooled" {
				if _, ok := w.policy.For("shop.example.com"); ok {
					t.Fatal("For answered under the exclusion")
				}
			}
		})
	}
}

// A pooled route publishes nothing for far edges but still catches on the
// boxes that serve it (§3.3), so For answers and Publish does not.
//
// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestPooledRouteCatchesLocallyOnly(t *testing.T) {
	t.Setenv("CARLOS_POOLS", "team")
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1", func(r *registry.Route) { r.Pool = "team" })
	w.confirm()
	wantNoAssets(t, w.hosts(), "shop.example.com")
	got, ok := w.policy.For("shop.example.com")
	if !ok || got.Gen != assetGen1 || !slices.Equal(got.Paths, []string{"/assets/"}) || got.Account != "abc" || got.App != "shop" || !got.At.Equal(assetT0) {
		t.Fatalf("For = %+v %v", got, ok)
	}
}

// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestPublishesTheUnionOfInstalledAndServingBuilds(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/b/")
	w.ship("v2", "/a/")
	w.instance("shop.example.com", assetGen1, "v2") // installed declares /a/
	w.setServing("shop.example.com", "v1")          // serving declares /b/
	w.confirm()
	wantAssets(t, w.hosts(), "shop.example.com", []string{"/a/", "/b/"}, assetGen1, assetT0)
	got, ok := w.policy.For("shop.example.com")
	if !ok || !slices.Equal(got.Paths, []string{"/a/", "/b/"}) {
		t.Fatalf("For = %+v %v", got, ok)
	}
	// Declared answers per build, by prefix, from the cache alone.
	for _, c := range []struct {
		build, path string
		want        bool
	}{
		{"v2", "/a/app.js", true}, {"v2", "/b/app.js", false},
		{"v1", "/b/x/y.css", true}, {"v1", "/a/app.js", false},
		{"v1", "/", false}, {"v9", "/a/app.js", false},
	} {
		if got := w.policy.Declared("shop.example.com", c.build, c.path); got != c.want {
			t.Errorf("Declared(%s, %s) = %v, want %v", c.build, c.path, got, c.want)
		}
	}
	// One build failing to read publishes the other's paths.
	w2 := newAssetWorld(t)
	w2.ship("v1", "/b/")
	w2.ship("v2", "/a/")
	w2.instance("shop.example.com", assetGen1, "v2")
	w2.setServing("shop.example.com", "v1")
	w2.confirm()
	w2.store.failGet(release.ManifestKey("abc", "shop", "v1"), true)
	wantAssets(t, w2.hosts(), "shop.example.com", []string{"/a/"}, assetGen1, assetT0)
}

// A sleeping instance has no serving generation; it keeps the installed
// build's paths, the build a wake would start.
//
// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestSleepingInstanceKeepsTheInstalledBuildsPaths(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1", func(r *registry.Route) { r.Hibernate = true })
	w.confirm()
	wantAssets(t, w.hosts(), "shop.example.com", []string{"/assets/"}, assetGen1, assetT0)
}

// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestAliasPublishesItsPrimarysBlock(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	for _, a := range []string{"www.shop.example.com", "pending.shop.example.com"} {
		if err := w.reg.UpsertAlias(registry.RouteAlias{Alias: a, Host: "shop.example.com", Account: "abc", App: "shop"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.reg.SetAliasDNSStatus("www.shop.example.com", "pointing", assetT0.Unix()); err != nil {
		t.Fatal(err)
	}
	w.confirm()
	hosts := w.hosts()
	wantAssets(t, hosts, "shop.example.com", []string{"/assets/"}, assetGen1, assetT0)
	wantAssets(t, hosts, "www.shop.example.com", []string{"/assets/"}, assetGen1, assetT0)
	if _, ok := hosts["pending.shop.example.com"]; ok {
		t.Fatal("an alias whose DNS is not pointing was published")
	}
	for _, h := range []string{"shop.example.com", "www.shop.example.com", "pending.shop.example.com"} {
		got, ok := w.policy.For(h)
		if !ok || got.Gen != assetGen1 || got.App != "shop" || got.Primary != "shop.example.com" {
			t.Fatalf("For(%s) = %+v %v, want the primary's block, decided for shop.example.com", h, got, ok)
		}
	}
	// The published block names the primary route too (drift D4): the
	// alias's is its target's, the primary's its own.
	for _, h := range []string{"shop.example.com", "www.shop.example.com"} {
		if got := hosts[h].Assets.Primary; got != "shop.example.com" {
			t.Fatalf("%s published primary %q, want shop.example.com", h, got)
		}
	}
	// The primary gated: its aliases stop with it.
	if err := w.reg.SetGate("shop.example.com", "$2a$10$abcdefghijklmnopqrstuv", ""); err != nil {
		t.Fatal(err)
	}
	hosts = w.hosts()
	wantNoAssets(t, hosts, "www.shop.example.com")
	if _, ok := w.policy.For("www.shop.example.com"); ok {
		t.Fatal("For answered for an alias of a gated primary")
	}
}

// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestCatchallAliasNeverPublishes(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	if err := w.reg.UpsertAlias(registry.RouteAlias{Alias: "*.shop.example.com", Host: "shop.example.com", Account: "abc", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := w.reg.UpsertWildcardDomain(registry.WildcardDomain{Host: "shop.example.com", Account: "abc", App: "shop", CreatedAt: assetT0.Unix()}); err != nil {
		t.Fatal(err)
	}
	// A route row keyed on a catch-all name publishes nothing either.
	w.instance("*.example.com", assetGen2, "v1")
	w.confirm()
	hosts := w.hosts()
	wantAssets(t, hosts, "shop.example.com", []string{"/assets/"}, assetGen1, assetT0)
	if h, ok := hosts["*.shop.example.com"]; !ok || h.Role != "home" {
		t.Fatalf("the catch-all was not published as served: %+v", hosts)
	}
	wantNoAssets(t, hosts, "*.shop.example.com")
	wantNoAssets(t, hosts, "*.example.com")
	for _, h := range []string{"*.shop.example.com", "*.example.com", "any.shop.example.com"} {
		if _, ok := w.policy.For(h); ok {
			t.Fatalf("For(%s) answered", h)
		}
	}
}

// Review Focus 4: the console box homes the console's own route beside
// instances; only the instance route publishes.
//
// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestConsoleClassRouteDoesNotPublish(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	for host, minted := range map[string]bool{"console.example.com": false, "console.bab.example.com": true} {
		if err := w.reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: "127.0.0.1:8090", Status: "ready",
			Platform: minted, Account: release.OpsAccount, App: "console", Version: "v1"}); err != nil {
			t.Fatal(err)
		}
	}
	w.auth.recordsPass(assetT0, provision.ReconcileReport{Complete: map[string]bool{release.OpsAccount + "/console": true}})
	w.confirm()
	hosts := w.hosts()
	wantAssets(t, hosts, "shop.example.com", []string{"/assets/"}, assetGen1, assetT0)
	for _, h := range []string{"console.example.com", "console.bab.example.com"} {
		wantNoAssets(t, hosts, h)
		if _, ok := w.policy.For(h); ok {
			t.Fatalf("For answered for the console route %s", h)
		}
	}
}

// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestRewritesWhenAtAdvancesTwentyMinutes(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	w.confirm()
	w.pass()
	if w.writes.puts != 1 {
		t.Fatalf("first pass puts = %d", w.writes.puts)
	}
	if w.policy.rewriteDue() {
		t.Fatal("a rewrite was due straight after a write")
	}
	w.clock.advance(20 * time.Minute)
	w.confirm()
	if !w.policy.rewriteDue() {
		t.Fatal("no rewrite due after a 20-minute advance")
	}
	w.pass()
	if w.writes.puts != 2 {
		t.Fatalf("puts = %d, want a rewrite at a 20-minute advance", w.writes.puts)
	}
	wantAssets(t, w.written(), "shop.example.com", []string{"/assets/"}, assetGen1, assetT0.Add(20*time.Minute))
	if w.policy.rewriteDue() {
		t.Fatal("a rewrite still due after it was written")
	}
}

// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestDoesNotRewriteForASmallerAdvance(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	w.confirm()
	w.pass()
	for range 3 {
		w.clock.advance(6 * time.Minute)
		w.confirm()
		if w.policy.rewriteDue() {
			t.Fatal("a rewrite was due under 20 minutes")
		}
		w.pass()
	}
	w.clock.advance(time.Minute + 59*time.Second) // 19m59s in all
	w.confirm()
	w.pass()
	if w.writes.puts != 1 {
		t.Fatalf("puts = %d, want 1: an advance under 20 minutes rewrote", w.writes.puts)
	}
	wantAssets(t, w.written(), "shop.example.com", []string{"/assets/"}, assetGen1, assetT0)
	// A real change still writes at once, with the current at.
	if err := w.reg.SetAssets("shop.example.com", false, assetGen2); err != nil {
		t.Fatal(err)
	}
	w.pass()
	if w.writes.puts != 2 {
		t.Fatalf("puts = %d, want the generation change written", w.writes.puts)
	}
	wantAssets(t, w.written(), "shop.example.com", []string{"/assets/"}, assetGen2, w.clock.now())
}

// A host that becomes publishable when the clocks first become known (after
// a restart) does not wait for the timer.
//
// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestRewriteDueWhenTheAuthorityFirstBecomesKnown(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	wantNoAssets(t, w.hosts(), "shop.example.com")
	if w.policy.rewriteDue() {
		t.Fatal("due with nothing known")
	}
	w.confirm()
	if !w.policy.rewriteDue() {
		t.Fatal("not due when the clocks became known")
	}
	wantAssets(t, w.hosts(), "shop.example.com", []string{"/assets/"}, assetGen1, assetT0)
	if w.policy.rewriteDue() {
		t.Fatal("still due after the pass")
	}
}

// A generation switch changes what the route answers with but not the
// registry: the loop's change key moves with the serving build, so the
// schedule runs a pass and the new build's paths are published.
//
// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestServingBuildSwitchRepublishesWithAnUnchangedFingerprint(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/a/")
	w.ship("v2", "/b/")
	w.instance("shop.example.com", assetGen1, "v1")
	w.setServing("shop.example.com", "v1")
	w.confirm()
	wantAssets(t, w.hosts(), "shop.example.com", []string{"/a/"}, assetGen1, assetT0)

	fp1, err := w.reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	routes, err := w.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	d1 := servingBuildsDigest(routes, w.servingBuild)
	state := &edgesLoopState{sched: newEdgesFileSchedule(assetT0, func() time.Duration { return 5 * time.Minute })}
	now := assetT0.Add(2 * time.Second)
	if state.dueWith(now, edgesChangeKey(fp1, d1), true, false) {
		t.Fatal("the first key only baselines")
	}
	state.done(now, true)

	w.setServing("shop.example.com", "v2") // the swap: a new generation, same row
	fp2, err := w.reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp2 != fp1 {
		t.Fatal("the fixture changed the registry")
	}
	d2 := servingBuildsDigest(routes, w.servingBuild)
	if d2 == d1 {
		t.Fatal("the serving-build digest did not move with the generation")
	}
	now = now.Add(2 * time.Second)
	if !state.dueWith(now, edgesChangeKey(fp2, d2), true, false) {
		t.Fatal("a generation switch did not make a pass due")
	}
	wantAssets(t, w.hosts(), "shop.example.com", []string{"/a/", "/b/"}, assetGen1, assetT0)
	state.done(now, true)
	now = now.Add(2 * time.Second)
	if state.dueWith(now, edgesChangeKey(fp2, d2), true, false) {
		t.Fatal("due again with nothing changed")
	}
	// The digest covers every local route, and a route with no serving
	// build contributes nothing.
	if servingBuildsDigest(routes, noServingBuild) != servingBuildsDigest(nil, noServingBuild) {
		t.Fatal("routes with no serving build moved the digest")
	}
	// A due rewrite runs a pass through the same schedule.
	if !state.dueWith(now, edgesChangeKey(fp2, d2), true, true) {
		t.Fatal("a due rewrite did not make a pass due")
	}
}

// TestFailedRecordReadsStopAtFromAdvancing: with the reconcile report
// leaving the app out for 61 minutes while alias passes and edges-file
// writes succeed, the published at stays at the last complete pass.
//
// Not acceptance: the clocks are fed reports directly (the authority table
// runs the real passes); the writer and the reader are the production ones.
func TestFailedRecordReadsStopAtFromAdvancing(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	w.confirm()
	w.pass()
	for range 61 {
		w.clock.advance(time.Minute)
		w.auth.recordsPass(w.clock.now(), provision.ReconcileReport{Complete: map[string]bool{}})
		w.auth.aliasPass(w.clock.now(), domains.AliasReport{Complete: true})
		w.pass()
	}
	wantAssets(t, w.written(), "shop.example.com", []string{"/assets/"}, assetGen1, assetT0)
	if _, ok := w.policy.For("shop.example.com"); ok {
		t.Fatal("For answered with an authority time over an hour old")
	}
	got, ok := w.policy.Publish("shop.example.com")
	if !ok || got.At != assetT0.Unix() {
		t.Fatalf("Publish = %+v %v, want the old at still published", got, ok)
	}
}

// ---- the authority table: real reconcile, real alias pass, real writer -----

// authorityBox is one home box: its records, claims and edges file in one
// DirStore; the reconcile pass reads through recs and the alias pass through
// doms, so a fault can be put on exactly one input; the edges file is
// written to the base store, healthy throughout.
type authorityBox struct {
	t       *testing.T
	acct    string
	base    *release.DirStore
	recs    *assetFaultStore
	doms    *assetFaultStore
	reg     *registry.Registry
	regPath string
	dataDir string
	clock   *assetClock
	auth    *assetAuthority
	policy  *assetPolicy
	last    []byte
}

func newAuthorityBox(t *testing.T) *authorityBox {
	t.Helper()
	ctx := context.Background()
	base := release.NewDirStore(t.TempDir())
	regPath := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	// A record-driven fixture needs an account manifest whose sqid matches
	// its id, which "abc" cannot; Sqid(2) is the package's usual stand-in.
	acct := domains.Sqid(2)
	b := &authorityBox{t: t, acct: acct, base: base, recs: newAssetFaultStore(base), doms: newAssetFaultStore(base),
		reg: reg, regPath: regPath, dataDir: t.TempDir(), clock: &assetClock{t: assetT0}}
	b.auth = newAssetAuthority(b.clock.now)
	b.policy = armAssetPolicy(armedAssetEnv, reg, b.auth, newAssetManifestCache(base), noServingBuild)
	b.policy.allowPublication()
	manifest, err := json.Marshal(map[string]any{"id": 2, "sqid": acct, "name": "fixture", "created_at": assetT0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.Put(ctx, "accounts/"+acct+"/account.json", manifest, ""); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, base, acct, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "example.com"}); err != nil {
		t.Fatal(err)
	}
	b.record("shop.example.com", "shop")
	assetShip(t, base, acct, "v1", "/assets/")
	// The reconcile pass mints the row; adopt would install the build.
	if err := reconcileSerializedAuth(ctx, b.recs, reg, b.reconcileConfig(), nil, newAssetAuthority(nil)); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetVersions("shop.example.com", "v1", ""); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *authorityBox) record(host, slug string) {
	b.t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: slug, Account: b.acct, App: "shop", Channel: "stable",
		CreatedAt: assetT0, AssetGen: assetGen1}
	if err := provision.CreateRecord(context.Background(), b.base, rec); err != nil {
		b.t.Fatal(err)
	}
}

func (b *authorityBox) reconcileConfig() provision.ReconcileConfig {
	return provision.ReconcileConfig{DataDir: b.dataDir, Layout: flatLayout}
}

// route upserts a plain ready route of the box's account and app, which no
// reconcile pass owns.
func (b *authorityBox) route(host string, mod ...func(*registry.Route)) {
	b.t.Helper()
	r := registry.Route{Host: host, Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Account: b.acct, App: "shop"}
	for _, m := range mod {
		m(&r)
	}
	if err := b.reg.Upsert(r); err != nil {
		b.t.Fatal(err)
	}
}

func (b *authorityBox) claim(c domains.Claim) {
	b.t.Helper()
	c.Schema = 1
	if c.Account == "" {
		c.Account = b.acct
	}
	body, err := json.Marshal(c)
	if err != nil {
		b.t.Fatal(err)
	}
	if _, err := b.base.Put(context.Background(), domains.ClaimKey(c.Host), body, ""); err != nil {
		b.t.Fatal(err)
	}
}

func (b *authorityBox) unclaim(host string) {
	b.t.Helper()
	if err := b.base.Delete(context.Background(), domains.ClaimKey(host)); err != nil {
		b.t.Fatal(err)
	}
}

// failWhen makes one registry write fail and nothing else: a BEFORE trigger
// on table, created through a second handle on the registry's database file,
// raising when cond holds. Reads still succeed.
func (b *authorityBox) failWhen(event, table, cond string) {
	b.t.Helper()
	db, err := sql.Open("sqlite", b.regPath)
	if err != nil {
		b.t.Fatal(err)
	}
	defer db.Close()
	name := fmt.Sprintf("inject_%s_%s_%d", strings.ToLower(event), table, time.Now().UnixNano())
	for _, q := range []string{
		"PRAGMA busy_timeout=5000",
		fmt.Sprintf("CREATE TRIGGER %s BEFORE %s ON %s WHEN %s BEGIN SELECT RAISE(FAIL, 'injected'); END", name, event, table, cond),
	} {
		if _, err := db.Exec(q); err != nil {
			b.t.Fatalf("%s: %v", q, err)
		}
	}
}

func (b *authorityBox) failUpsert(table, cond string) {
	b.failWhen("INSERT", table, "NEW."+cond)
	b.failWhen("UPDATE", table, "NEW."+cond)
}

func (b *authorityBox) failDelete(table, cond string) { b.failWhen("DELETE", table, "OLD."+cond) }

// cycle is one round of the box's passes at the current fake time: records,
// aliases, then the edges file, which must write without error.
func (b *authorityBox) cycle() {
	b.t.Helper()
	ctx := context.Background()
	if err := reconcileSerializedAuth(ctx, b.recs, b.reg, b.reconcileConfig(), nil, b.auth); err != nil {
		b.t.Logf("records pass: %v", err)
	}
	if err := aliasPassReporting(ctx, b.doms, b.reg, nil, b.auth, ""); err != nil {
		b.t.Logf("alias pass: %v", err)
	}
	if err := edgesFileWriteClaims(ctx, b.base, b.reg, edgesFile{Box: "annie"}, "1.2.3.4", &b.last, false, nil, false, b.policy, nil); err != nil {
		b.t.Fatalf("edges file write: %v", err)
	}
}

// run cycles every five minutes of fake time for d.
func (b *authorityBox) run(d time.Duration) {
	b.t.Helper()
	for end := b.clock.now().Add(d); b.clock.now().Before(end); {
		b.clock.advance(5 * time.Minute)
		b.cycle()
	}
}

// published is host's block in the written object, read through the
// production reader (internal/edgesfile).
func (b *authorityBox) published(host string) (edgesfile.HostAssets, bool) {
	b.t.Helper()
	h, ok := parseWrittenHosts(b.t, b.base)[host]
	if !ok || h.Assets == nil {
		return edgesfile.HostAssets{}, false
	}
	return *h.Assets, true
}

// otherBoxStatus is the status snapshot key of otherLiveBox's box.
const otherBoxStatus = "status/boxes/bert.json"

// otherLiveBox gives the deployment a second box, bert, with a fresh status
// snapshot (judged on the wall clock, as aliasPassReporting's fold is) and an
// edges file homing a route of its own. The fold reads both on every alias
// pass.
func otherLiveBox(b *authorityBox) {
	b.t.Helper()
	ctx := context.Background()
	if err := status.WriteBox(ctx, b.base, status.Box{Label: "bert", GeneratedAt: time.Now()}); err != nil {
		b.t.Fatal(err)
	}
	body := `{"v":1,"box":"bert","eip":"2.2.2.2","hosts":{"api.example.net":{"role":"home"}}}`
	if _, err := b.base.Put(ctx, edgesfile.Key("bert"), []byte(body), ""); err != nil {
		b.t.Fatal(err)
	}
}

// TestAuthorityTable is spec §12's authority table: each input of §4.2's
// invariant held failing for 61 minutes of fake time, with every other input
// and the edges-file writes healthy, stops the published at advancing (so it
// is over an hour old) and the home's own catch (For). Each case has a
// control on the identical fixture with nothing injected, which must keep
// catching, so a stop is the injection's doing.
func TestAuthorityTable(t *testing.T) {
	t.Parallel()
	const observed = "shop.example.com"
	instanceCatchall := func(b *authorityBox) {
		b.claim(domains.Claim{Host: "example.org", App: "shop-site"})
		b.claim(domains.Claim{Host: "*.example.org", App: "shop", Instances: true})
	}
	pathClaim := func(b *authorityBox, paths map[string]string) {
		b.claim(domains.Claim{Host: "blog.example.com", App: "shop", Route: "blog.example.com", Paths: paths})
	}
	pathRoutes := func(b *authorityBox) {
		b.route("blog.example.com")
		b.route("api.example.com")
	}
	cases := []struct {
		name   string
		setup  func(b *authorityBox) // before the healthy hour
		inject func(b *authorityBox) // then held for 61 minutes
	}{
		{"record scope incomplete", nil, func(b *authorityBox) {
			b.recs.failGet(provision.RecordKey(b.acct, "shop", observed), true)
		}},
		{"claim listing failing", nil, func(b *authorityBox) { b.doms.failList(domains.ClaimsPrefix) }},
		{"catch-all label count failing", instanceCatchall, func(b *authorityBox) {
			b.doms.failList("apps/" + b.acct + "/shop/instances/")
		}},
		{"instance alias upsert failing", nil, func(b *authorityBox) {
			b.failUpsert("route_aliases", "alias = 'shop.example.org'")
			instanceCatchall(b)
		}},
		{"alias upsert failing", func(b *authorityBox) {
			b.claim(domains.Claim{Host: "www.example.com", App: "shop", Route: observed})
		}, func(b *authorityBox) { b.failUpsert("route_aliases", "alias = 'www.example.com'") }},
		{"catch-all upsert failing", func(b *authorityBox) {
			b.claim(domains.Claim{Host: "wild.example.com", App: "shop", Route: observed, Wildcard: true, Catchall: true})
		}, func(b *authorityBox) { b.failUpsert("route_aliases", "alias = '*.wild.example.com'") }},
		{"alias delete failing", func(b *authorityBox) {
			b.claim(domains.Claim{Host: "www.example.com", App: "shop", Route: observed})
		}, func(b *authorityBox) {
			b.failDelete("route_aliases", "alias = 'www.example.com'")
			b.unclaim("www.example.com")
		}},
		{"wildcard upsert failing", nil, func(b *authorityBox) {
			b.failUpsert("wildcard_domains", "host = 'wild.example.com'")
			b.claim(domains.Claim{Host: "wild.example.com", App: "shop", Route: observed, Wildcard: true})
		}},
		{"wildcard delete failing", func(b *authorityBox) {
			b.claim(domains.Claim{Host: "wild.example.com", App: "shop", Route: observed, Wildcard: true})
		}, func(b *authorityBox) {
			b.failDelete("wildcard_domains", "host = 'wild.example.com'")
			b.unclaim("wild.example.com")
		}},
		// The pass writes only the path rows that differ (spec §6: an
		// unchanged republish writes none), so the fault is held over a
		// map that needs a row written, as the delete case below is.
		{"path upsert failing", func(b *authorityBox) {
			pathRoutes(b)
			pathClaim(b, map[string]string{"api": "api.example.com"})
		}, func(b *authorityBox) {
			b.failUpsert("route_paths", "host = 'blog.example.com'")
			b.unclaim("blog.example.com")
			pathClaim(b, map[string]string{"api": "api.example.com", "docs": "api.example.com"})
		}},
		{"path delete failing", func(b *authorityBox) {
			pathRoutes(b)
			pathClaim(b, map[string]string{"api": "api.example.com"})
		}, func(b *authorityBox) {
			b.failDelete("route_paths", "host = 'blog.example.com'")
			b.unclaim("blog.example.com")
			pathClaim(b, nil)
		}},
		{"an unreadable claim body", func(b *authorityBox) {
			b.claim(domains.Claim{Host: "www.example.com", App: "shop", Route: observed})
		}, func(b *authorityBox) { b.doms.failGet(domains.ClaimKey("www.example.com"), true) }},
		{"deploymentRoutes nil", nil, func(b *authorityBox) { b.doms.failList(edgesfile.Prefix) }},
		// A second live box whose evidence goes bad: its routes drop out of
		// the deployment route set, which must then be reported partial.
		{"another box's edges file unreadable", otherLiveBox, func(b *authorityBox) {
			b.doms.failGet(edgesfile.Key("bert"), true)
		}},
		{"a status snapshot read failing", otherLiveBox, func(b *authorityBox) {
			b.doms.failGet(otherBoxStatus, true)
		}},
		{"a status snapshot corrupt", otherLiveBox, func(b *authorityBox) {
			if err := b.base.Delete(context.Background(), otherBoxStatus); err != nil {
				b.t.Fatal(err)
			}
			if _, err := b.base.Put(context.Background(), otherBoxStatus, []byte(`{not json`), ""); err != nil {
				b.t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for _, injected := range []bool{false, true} {
				b := newAuthorityBox(t)
				if c.setup != nil {
					c.setup(b)
				}
				b.cycle()
				b.run(20 * time.Minute)
				healthy, ok := b.published(observed)
				if !ok {
					t.Fatalf("injected=%v: the healthy box published no assets for %s", injected, observed)
				}
				if _, ok := b.policy.For(observed); !ok {
					t.Fatalf("injected=%v: For refused on the healthy box", injected)
				}
				if injected {
					c.inject(b)
				}
				b.run(61 * time.Minute)
				now := b.clock.now()
				got, ok := b.published(observed)
				_, forOK := b.policy.For(observed)
				if !injected {
					if !ok || now.Sub(time.Unix(got.At, 0)) >= 25*time.Minute {
						t.Fatalf("control: published %+v %v at %v: the fixture stopped catching on its own", got, ok, now)
					}
					if !forOK {
						t.Fatal("control: For refused: the fixture stopped catching on its own")
					}
					continue
				}
				if ok && got.At > healthy.At {
					t.Fatalf("the published at advanced from %d to %d with %s", healthy.At, got.At, c.name)
				}
				if ok && now.Sub(time.Unix(got.At, 0)) <= time.Hour {
					t.Fatalf("the published at %d is within the hour at %v", got.At, now)
				}
				if forOK {
					t.Fatalf("For still catches %s with %s", observed, c.name)
				}
			}
		})
	}
}

// An exact claim that takes over a name an instance catch-all derived stops
// the name publishing its old primary's block: the name now resolves to the
// claim's route, here a gated one.
func TestExactClaimReplacingADerivedAliasStopsIt(t *testing.T) {
	t.Parallel()
	b := newAuthorityBox(t)
	b.route("blog.example.com", func(r *registry.Route) {
		r.Gate = "$2a$10$abcdefghijklmnopqrstuv"
		r.AssetGen = assetGen2
		r.Version = "v1"
	})
	b.claim(domains.Claim{Host: "example.org", App: "shop-site"})
	b.claim(domains.Claim{Host: "*.example.org", App: "shop", Instances: true})
	b.cycle()
	got, ok := b.policy.Publish("shop.example.org")
	if !ok || got.Gen != assetGen1 {
		t.Fatalf("the derived name did not publish its primary's block: %+v %v", got, ok)
	}
	if _, ok := b.policy.For("shop.example.org"); !ok {
		t.Fatal("For refused the derived name")
	}
	b.claim(domains.Claim{Host: "shop.example.org", App: "shop", Route: "blog.example.com"})
	b.clock.advance(5 * time.Minute)
	b.cycle()
	aliases, err := b.reg.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(aliases, func(a registry.RouteAlias) bool {
		return a.Alias == "shop.example.org" && a.Host == "blog.example.com"
	}) {
		t.Fatalf("the exact claim did not take the name: %+v", aliases)
	}
	if got, ok := b.policy.Publish("shop.example.org"); ok {
		t.Fatalf("the name still publishes %+v", got)
	}
	if _, ok := b.policy.For("shop.example.org"); ok {
		t.Fatal("For still catches the name")
	}
}

// A claim adding a path row under a primary, pointing at a gated target,
// stops the primary publishing at all.
func TestPathRowAddedUnderAPrimaryStopsIt(t *testing.T) {
	t.Parallel()
	b := newAuthorityBox(t)
	b.route("admin.example.com", func(r *registry.Route) { r.Gate = "$2a$10$abcdefghijklmnopqrstuv" })
	b.cycle()
	if _, ok := b.policy.Publish("shop.example.com"); !ok {
		t.Fatal("the primary did not publish before the path row")
	}
	b.claim(domains.Claim{Host: "shop.example.com", App: "shop", Route: "shop.example.com", Paths: map[string]string{"admin": "admin.example.com"}})
	b.clock.advance(5 * time.Minute)
	b.cycle()
	paths, err := b.reg.ListPaths()
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0].Host != "shop.example.com" {
		t.Fatalf("the path row was not derived: %+v", paths)
	}
	if got, ok := b.policy.Publish("shop.example.com"); ok {
		t.Fatalf("the primary still publishes %+v", got)
	}
	if _, ok := b.policy.For("shop.example.com"); ok {
		t.Fatal("For still catches the primary")
	}
	if _, ok := b.published("shop.example.com"); ok {
		t.Fatal("the written file still carries the primary's assets")
	}
}

// ---- overlapping passes ----------------------------------------------------

// tearBox is an authority box with an alias that can move between two
// primaries, each of which gets path rows when the alias points at it:
// www.example.com -> blog.example.com with blog's path rows, or
// www.example.com -> shop.example.com with shop's. Both settled states
// exclude the alias; only a read joining one state's alias with the other's
// path set lets it catch.
func newTearBox(t *testing.T) *authorityBox {
	t.Helper()
	b := newAuthorityBox(t)
	b.route("blog.example.com", func(r *registry.Route) { r.AssetGen = assetGen2; r.Version = "v1" })
	b.route("api.example.com")
	b.tearTo("blog.example.com")
	b.cycle()
	if err := b.reg.SetAliasDNSStatus("www.example.com", "pointing", assetT0.Unix()); err != nil {
		t.Fatal(err)
	}
	b.cycle()
	return b
}

// tearTo rewrites the claims so the alias and the path rows sit on primary
// (no pass is run).
func (b *authorityBox) tearTo(primary string) {
	b.t.Helper()
	for _, h := range []string{"www.example.com", "blog.example.com", "shop.example.com"} {
		if _, _, err := b.base.Get(context.Background(), domains.ClaimKey(h)); err == nil {
			b.unclaim(h)
		}
	}
	b.claim(domains.Claim{Host: "www.example.com", App: "shop", Route: primary})
	b.claim(domains.Claim{Host: primary, App: "shop", Route: primary, Paths: map[string]string{"api": "api.example.com"}})
}

// once runs fn the first time the policy's between-reads hook fires.
func (b *authorityBox) once(fn func()) {
	var done bool
	b.policy.betweenReads = func() {
		if !done {
			done = true
			fn()
		}
	}
}

func (b *authorityBox) write() {
	b.t.Helper()
	if err := edgesFileWriteClaims(context.Background(), b.base, b.reg, edgesFile{Box: "annie"}, "1.2.3.4", &b.last, false, nil, false, b.policy, nil); err != nil {
		b.t.Fatal(err)
	}
}

// TestAssetDecisionOverlappingAnAliasPassWithholds: a complete alias pass
// runs between a decision's path-rows read and its aliases read, moving the
// alias from blog (with path rows) to shop (with path rows). Reading the old
// path set with the new alias would let the alias catch with shop's block.
// The writer instead republishes the blocks it last wrote, with their old
// at, and retries; For and Publish answer false. Run with -race too.
func TestAssetDecisionOverlappingAnAliasPassWithholds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := newTearBox(t)
	if _, ok := b.published("www.example.com"); ok {
		t.Fatal("the alias of a primary with path rows published")
	}
	before, ok := b.published("shop.example.com")
	if !ok {
		t.Fatal("shop.example.com did not publish before the tear")
	}

	b.tearTo("shop.example.com")
	b.clock.advance(25 * time.Minute)
	b.auth.recordsPass(b.clock.now(), provision.ReconcileReport{Complete: map[string]bool{b.acct + "/shop": true}})
	b.once(func() {
		if err := aliasPassReporting(ctx, b.doms, b.reg, nil, b.auth, ""); err != nil {
			t.Error(err)
		}
	})
	b.write()
	if got, ok := b.published("www.example.com"); ok {
		t.Fatalf("the torn read published the alias with %+v", got)
	}
	got, ok := b.published("shop.example.com")
	if !ok || got.At != before.At || got.Gen != before.Gen || !slices.Equal(got.Paths, before.Paths) {
		t.Fatalf("the torn pass published shop as %+v %v, want its last block %+v unchanged", got, ok, before)
	}
	if !b.policy.rewriteDue() {
		t.Fatal("a torn pass did not ask for another")
	}
	// The next pass is settled and decides the state the alias pass left:
	// shop now has path rows, so neither name catches.
	b.policy.betweenReads = nil
	b.write()
	if _, ok := b.published("shop.example.com"); ok {
		t.Fatal("shop published with path rows under it")
	}
	if _, ok := b.published("www.example.com"); ok {
		t.Fatal("the alias published with path rows under its primary")
	}
	if b.policy.rewriteDue() {
		t.Fatal("still due after a settled pass")
	}

	// For answers from the last settled decision and reads nothing, so the
	// tear cannot reach it: the hook armed for the next read stays unfired.
	// Publish reads, overlaps the hook's pass (back to blog) and refuses.
	b.tearTo("blog.example.com")
	fired := false
	b.once(func() {
		fired = true
		if err := aliasPassReporting(ctx, b.doms, b.reg, nil, b.auth, ""); err != nil {
			t.Error(err)
		}
	})
	if _, ok := b.policy.For("www.example.com"); ok {
		t.Fatal("For caught the alias of a primary with path rows")
	}
	if _, ok := b.policy.For("blog.example.com"); !ok {
		t.Fatal("For refused blog, which the last settled decision catches")
	}
	if fired {
		t.Fatal("For read the registry")
	}
	if got, ok := b.policy.Publish("www.example.com"); ok {
		t.Fatalf("Publish answered %+v from a torn read", got)
	}
	if !fired {
		t.Fatal("Publish did not reach the hook: the fixture tested nothing")
	}
	aliases, err := b.reg.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(aliases, func(a registry.RouteAlias) bool { return a.Alias == "www.example.com" && a.Host == "blog.example.com" }) {
		t.Fatalf("the hook's pass did not move the alias: %+v", aliases)
	}
	// The next settled writer pass replaces the decision: blog now has path
	// rows and shop has none.
	b.policy.betweenReads = nil
	b.write()
	if _, ok := b.policy.For("blog.example.com"); ok {
		t.Fatal("For still caught blog after the settled pass gave it path rows")
	}
	if _, ok := b.policy.For("shop.example.com"); !ok {
		t.Fatal("control: For refused shop on a settled decision")
	}
	if _, ok := b.policy.For("www.example.com"); ok {
		t.Fatal("For caught the alias of a primary with path rows")
	}
}

// TestAssetDecisionOverlappingARecordsPassWithholds: the records pass (route
// rows, gates, generations) tears the same way and is guarded the same way.
func TestAssetDecisionOverlappingARecordsPassWithholds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := newAuthorityBox(t)
	b.cycle()
	before, ok := b.published("shop.example.com")
	if !ok {
		t.Fatal("no block before the overlap")
	}
	b.clock.advance(25 * time.Minute)
	b.auth.aliasPass(b.clock.now(), domains.AliasReport{Complete: true})
	b.once(func() {
		if err := reconcileSerializedAuth(ctx, b.recs, b.reg, b.reconcileConfig(), nil, b.auth); err != nil {
			t.Error(err)
		}
	})
	b.write()
	if got, ok := b.published("shop.example.com"); !ok || got.At != before.At {
		t.Fatalf("an overlapped pass published %+v %v, want the last block at %d", got, ok, before.At)
	}
	// For keeps answering from the last settled decision, with its at.
	if got, ok := b.policy.For("shop.example.com"); !ok || got.At.Unix() != before.At {
		t.Fatalf("For during the overlap = %+v %v, want the last settled block at %d", got, ok, before.At)
	}
	b.policy.betweenReads = nil
	b.write()
	if got, ok := b.published("shop.example.com"); !ok || got.At != b.clock.now().Unix() {
		t.Fatalf("the settled pass published %+v %v, want at %d", got, ok, b.clock.now().Unix())
	}
	if _, ok := b.policy.For("shop.example.com"); !ok {
		t.Fatal("For refused on a settled read")
	}
}

// TestAssetDecisionWithholdsWhileAPassRuns: a pass running across the whole
// decision moves no sequence number between its reads, and is caught by the
// in-flight count instead.
//
// Not acceptance: the clocks are fed reports directly; the writer and the
// reader are the production ones.
func TestAssetDecisionWithholdsWhileAPassRuns(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	w.confirm()
	wantAssets(t, w.hosts(), "shop.example.com", []string{"/assets/"}, assetGen1, assetT0)
	w.clock.advance(25 * time.Minute)
	w.confirm()
	w.auth.passBegin()
	wantAssets(t, w.hosts(), "shop.example.com", []string{"/assets/"}, assetGen1, assetT0)
	// The home's own catch keeps the last settled decision, with its at
	// (design G4: a hit must not wake the instance because a pass runs).
	if got, ok := w.policy.For("shop.example.com"); !ok || !got.At.Equal(assetT0) {
		t.Fatalf("For while a pass ran = %+v %v, want the last settled block at %v", got, ok, assetT0)
	}
	if !w.policy.Declared("shop.example.com", "v1", "/assets/a.js") {
		t.Fatal("Declared refused while a pass ran")
	}
	if _, ok := w.policy.Publish("shop.example.com"); ok {
		t.Fatal("Publish answered while a pass ran")
	}
	if !w.policy.rewriteDue() {
		t.Fatal("no retry asked for")
	}
	w.auth.passEnd()
	wantAssets(t, w.hosts(), "shop.example.com", []string{"/assets/"}, assetGen1, w.clock.now())
	if _, ok := w.policy.For("shop.example.com"); !ok {
		t.Fatal("For refused once the pass ended")
	}
	// A restart's first pass has written nothing: an overlapped pass then
	// publishes no block at all, never one from the file it found.
	w2 := newAssetWorld(t)
	w2.ship("v1", "/assets/")
	w2.instance("shop.example.com", assetGen1, "v1")
	w2.last = w.last // the previous process's file, as seedEdgesFileGate reads it
	w2.confirm()
	w2.auth.passBegin()
	wantNoAssets(t, w2.hosts(), "shop.example.com")
}

// TestForAgesOutWhenPassesNeverSettle: a box stuck mid-pass keeps its last
// settled decision, and For stops catching once that decision's at is over
// an hour old.
//
// Not acceptance: the clocks are fed reports directly; the writer and the
// reader are the production ones.
func TestForAgesOutWhenPassesNeverSettle(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	w.confirm()
	w.pass()
	w.auth.passBegin() // never ends
	for range 12 {
		w.clock.advance(5 * time.Minute)
		w.confirm()
		w.pass()
		if _, ok := w.policy.For("shop.example.com"); !ok {
			t.Fatalf("For refused at %v, inside the hour", w.clock.now())
		}
	}
	w.clock.advance(time.Minute)
	w.pass()
	if got, ok := w.policy.For("shop.example.com"); ok {
		t.Fatalf("For answered %+v with a decision over an hour old", got)
	}
	if w.policy.Declared("shop.example.com", "v1", "/assets/a.js") != true {
		t.Fatal("Declared is For's companion, not its gate: the build's declaration still reads")
	}
}

// TestForMakesNoRegistryReadPerCall: For and Declared never read the
// registry. Before the writer has stored its first decision they answer false
// (nothing is caught after a restart until the first settled pass), with or
// without a pass running; after it they answer from that decision.
//
// Not acceptance: the clocks are fed reports directly; the writer and the
// reader are the production ones.
func TestForMakesNoRegistryReadPerCall(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	w.confirm()
	reads := 0
	w.policy.betweenReads = func() { reads++ }
	calls := func(phase string, wantFor bool) {
		t.Helper()
		for range 100 {
			if _, ok := w.policy.For("shop.example.com"); ok != wantFor {
				t.Fatalf("%s: For = %v, want %v", phase, ok, wantFor)
			}
			if got := w.policy.Declared("shop.example.com", "v1", "/assets/x.js"); got != wantFor {
				t.Fatalf("%s: Declared = %v, want %v", phase, got, wantFor)
			}
		}
		if reads != 0 {
			t.Fatalf("%s: 200 calls made %d registry reads, want 0", phase, reads)
		}
	}

	calls("before the first snapshot, no pass running", false)
	w.auth.passBegin()
	calls("before the first snapshot, a pass running", false)
	w.pass() // overlapped: stores nothing
	if w.policy.snap.Load() != nil {
		t.Fatal("an overlapped writer pass stored a snapshot")
	}
	reads = 0
	calls("after an overlapped writer pass", false)
	w.auth.passEnd()
	calls("after the pass ended, before the writer ran", false)

	w.pass() // settled: the first snapshot
	if w.policy.snap.Load() == nil {
		t.Fatal("a settled writer pass stored no snapshot")
	}
	reads = 0
	calls("after the first snapshot", true)
	w.auth.passBegin()
	calls("after the first snapshot, a pass running", true)
	w.auth.passEnd()
}

// TestForIsSafeWhileTheWriterReplacesTheSnapshot runs For and Declared from
// several goroutines while the writer decides, generations change and passes
// overlap. Run with -race.
//
// Not acceptance: the clocks are fed reports directly; the writer and the
// reader are the production ones.
func TestForIsSafeWhileTheWriterReplacesTheSnapshot(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	w.confirm()
	w.pass()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if a, ok := w.policy.For("shop.example.com"); ok && a.Gen != assetGen1 && a.Gen != assetGen2 {
					t.Errorf("For answered an unknown generation %q", a.Gen)
				}
				w.policy.Declared("shop.example.com", "v1", "/assets/a.js")
			}
		}()
	}
	for i := range 40 {
		gen := assetGen1
		if i%2 == 1 {
			gen = assetGen2
		}
		if err := w.reg.SetAssets("shop.example.com", false, gen); err != nil {
			t.Fatal(err)
		}
		w.clock.advance(time.Minute)
		w.confirm()
		if i%3 == 0 {
			w.auth.passBegin()
			w.pass()
			w.auth.passEnd()
		} else {
			w.pass()
		}
	}
	close(stop)
	wg.Wait()
	// The last pass (i = 39, gen2) overlapped a pass, so the decision kept is
	// i = 38's (gen1); the next settled pass moves it to gen2.
	if got, ok := w.policy.For("shop.example.com"); !ok || got.Gen != assetGen1 {
		t.Fatalf("after an overlapped last pass For = %+v %v, want the last settled generation %s", got, ok, assetGen1)
	}
	w.pass()
	if got, ok := w.policy.For("shop.example.com"); !ok || got.Gen != assetGen2 {
		t.Fatalf("after a settled pass For = %+v %v, want %s", got, ok, assetGen2)
	}
}

// Compile-time: the policy is what plan 3's edge consumes.
var _ edge.LocalAssets = (*assetPolicy)(nil)
