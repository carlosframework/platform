package domains

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/release/requestwitness"
	"github.com/carlosframework/platform/internal/s3meter"
)

// topStore is a counting DirStore with the S3 store's ListTop: one delimited
// ListObjectsV2 per call, counted through the store's own ListDirs, answered
// as S3 would (requestwitness.TopLevel). failTop makes ListTop fail.
type topStore struct {
	*release.DirStore
	root    string
	failTop atomic.Bool
	// afterFlat, when set, runs once after the next flat apps/ listing
	// returns: the bucket moving between a pass's listings.
	afterFlat func()
}

func (s *topStore) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.DirStore.List(ctx, prefix)
	if f := s.afterFlat; prefix == "apps/" && f != nil {
		s.afterFlat = nil
		f()
	}
	return keys, err
}

func (s *topStore) ListTop(ctx context.Context, prefix string) (files, dirs []string, err error) {
	if _, err := s.DirStore.ListDirs(ctx, prefix); err != nil {
		return nil, nil, err
	}
	if s.failTop.Load() {
		return nil, nil, errors.New("topStore: ListTop refused")
	}
	return requestwitness.TopLevel(s.root, prefix)
}

func (s *topStore) lists(class s3meter.Class) int {
	return s.Requests.Get("ListObjectsV2", class)
}

// appsLists is every listing under apps/, flat or per app.
func (s *topStore) appsLists() int {
	return s.lists(s3meter.ClassApps) + s.lists(s3meter.ClassAppsFlat)
}

// ixScene is one bucket and registry the domains pass runs over. s counts
// and bumps the change index; lost writes the same bucket with every bump
// lost.
type ixScene struct {
	s     *topStore
	lost  *release.DirStore
	reg   *registry.Registry
	watch *release.ChangeWatch
	cfg   Config
	now   time.Time
}

var (
	ixAcctA = Sqid(793481920157)
	ixAcctB = Sqid(793481920158)
)

// newIxScene is accounts A and B on a fresh bucket and registry. indexed
// arms the app index over a polled watch; otherwise the pass walks flat.
func newIxScene(t *testing.T, indexed bool) *ixScene {
	t.Helper()
	root := t.TempDir()
	d := release.NewDirStore(root)
	d.EnableChangeIndex()
	d.Requests = &release.RequestCounter{}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	sc := &ixScene{s: &topStore{DirStore: d, root: root}, lost: release.NewDirStore(root), reg: reg, now: time.Unix(planNow, 0)}
	sc.watch = release.NewChangeWatch(sc.s)
	sc.cfg = planCfg(nil)
	sc.cfg.Now = func() time.Time { return sc.now }
	if indexed {
		sc.cfg.Index = NewAppIndex()
		sc.cfg.Watch = func() *release.ChangeWatch { return sc.watch }
	}
	for i, sq := range []string{ixAcctA, ixAcctB} {
		id := 793481920157 + int64(i)
		planPut(t, sc.s, "accounts/"+sq+"/account.json", fmt.Sprintf(`{"id":%d,"sqid":%q,"name":"Shop","created_at":"2026-08-02T09:00:00Z"}`, id, sq))
	}
	if _, err := sc.watch.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	return sc
}

// ixWorld runs every step on an indexed scene and on a flat twin, and after
// every pass requires the two registries to be equal: the index may only
// delay a change, and in these fixtures it must not even do that.
type ixWorld struct {
	ix, flat *ixScene
}

func newIxWorld(t *testing.T) *ixWorld {
	return &ixWorld{ix: newIxScene(t, true), flat: newIxScene(t, false)}
}

func (w *ixWorld) each(f func(*ixScene)) { f(w.ix); f(w.flat) }

// put writes key; lost drops its bump.
func (w *ixWorld) put(t *testing.T, key string, lost bool) {
	t.Helper()
	w.each(func(sc *ixScene) {
		var s release.Store = sc.s
		if lost {
			s = sc.lost
		}
		if _, err := s.Put(context.Background(), key, []byte("{}"), ""); err != nil {
			t.Fatal(err)
		}
	})
}

func (w *ixWorld) del(t *testing.T, key string, lost bool) {
	t.Helper()
	w.each(func(sc *ixScene) {
		var s release.Store = sc.s
		if lost {
			s = sc.lost
		}
		if err := s.Delete(context.Background(), key); err != nil {
			t.Fatal(err)
		}
	})
}

func (w *ixWorld) upsert(t *testing.T, rts ...registry.Route) {
	t.Helper()
	w.each(func(sc *ixScene) {
		for _, rt := range rts {
			if err := sc.reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func (w *ixWorld) ready(t *testing.T, host string) {
	t.Helper()
	w.each(func(sc *ixScene) {
		rt, err := sc.reg.Get(host)
		if err != nil || rt == nil {
			t.Fatalf("get %s: %v %v", host, rt, err)
		}
		rt.Status = "ready"
		if err := sc.reg.Upsert(*rt); err != nil {
			t.Fatal(err)
		}
	})
}

func (w *ixWorld) advance(d time.Duration) { w.each(func(sc *ixScene) { sc.now = sc.now.Add(d) }) }

// pass runs Reconcile on both scenes, requires equal registries and returns
// the indexed scene's apps listings during its pass.
func (w *ixWorld) pass(t *testing.T) int {
	t.Helper()
	w.ix.s.Requests.Reset()
	w.each(func(sc *ixScene) {
		if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
			t.Fatal(err)
		}
	})
	if a, b := routeSummary(t, w.ix.reg), routeSummary(t, w.flat.reg); a != b {
		t.Fatalf("the indexed pass's registry differs from the flat pass's:\nindex %s\nflat  %s", a, b)
	}
	return w.ix.s.appsLists()
}

// routeSummary is every route record, complete, ordered by host. One field
// is zeroed: CreatedAt, which Upsert stamps from the wall clock
// (time.Now().Unix()) for a row that has none, so the two scenes' minted rows
// can differ by a second for no reason of the pass's. Nothing else in a row
// the apps steps write is time- or order-dependent.
func routeSummary(t *testing.T, reg *registry.Registry) string {
	t.Helper()
	routes, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(routes, func(a, b registry.Route) int { return strings.Compare(a.Host, b.Host) })
	var rows []string
	for _, rt := range routes {
		rt.CreatedAt = 0
		rows = append(rows, fmt.Sprintf("%+v", rt))
	}
	return strings.Join(rows, "\n      ")
}

func (sc *ixScene) route(t *testing.T, host string) *registry.Route {
	t.Helper()
	rt, err := sc.reg.Get(host)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func (sc *ixScene) keys(t *testing.T) (keys []string, built bool) {
	t.Helper()
	keys, built, err := sc.cfg.Index.Keys(context.Background(), sc.s, sc.watch, sc.now, release.ChangeIndexBackstop)
	if err != nil {
		t.Fatal(err)
	}
	return keys, built
}

func appKey2(acct, app string) string { return "apps/" + acct + "/" + app + "/" }

// --- the index on its own -----------------------------------------------------

// The index holds each app's top-level objects, one marker per child
// directory and its canary pointers, for every account directory.
func TestAppIndexShape(t *testing.T) {
	sc := newIxScene(t, true)
	a := appKey2(ixAcctA, "blog")
	for _, k := range []string{a + "admission.json", a + "channels/stable.json", a + "channels/canary/beta.json",
		a + "releases/r1/manifest.json", a + "logs/2026/x.log", "apps/zzunknown/app/channels/stable.json", "apps/stray"} {
		planPut(t, sc.s, k, "{}")
	}
	got, built := sc.keys(t)
	if !built {
		t.Fatal("the first Keys did not build")
	}
	want := []string{a + "admission.json", a + "channels/", a + "channels/canary/beta.json", a + "logs/", a + "releases/",
		"apps/zzunknown/app/channels/"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("keys\n got %q\nwant %q", got, want)
	}
	// A refresh of the same app answers the same shape.
	planPut(t, sc.s, a+"tags.json", "{}")
	got, built = sc.keys(t)
	want = slices.Insert(want, 5, a+"tags.json")
	if built || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("refresh (built %v)\n got %q\nwant %q", built, got, want)
	}
}

// Warm and idle, a pass lists no apps/: one conditional GET of the change
// index, and the accounts listing as today.
func TestAppIndexWarmIdleNoAppsList(t *testing.T) {
	w := newIxWorld(t)
	w.put(t, appKey2(ixAcctA, "blog")+"channels/stable.json", false)
	w.upsert(t, registry.Route{Host: "blog.example.com", Kind: "static", App: "blog", Account: ixAcctA, Status: "ready", Channel: "stable"})
	if n := w.pass(t); n == 0 {
		t.Fatal("the cold pass listed nothing under apps/")
	}
	if n := w.ix.s.lists(s3meter.ClassAppsFlat); n != 2 {
		t.Fatalf("cold pass (mint): %d flat apps/ listings, want 2 (the build, then the live pass's fresh listing)", n)
	}
	w.pass(t) // settles; nothing left to do
	if n := w.pass(t); n != 0 {
		t.Fatalf("warm idle pass: %d apps/ listings, want 0", n)
	}
	c := w.ix.s.Requests
	if got := c.Get("GetObject", s3meter.ClassControl); got != 1 {
		t.Errorf("warm idle pass: %d control GETs, want 1 (the change index)", got)
	}
	if got := c.Get("ListObjectsV2", s3meter.ClassAccounts); got != 1 {
		t.Errorf("warm idle pass: %d accounts listings, want 1 as today", got)
	}
}

// One moved app costs its one-level listing, plus its canary pointers when
// it has channels/.
func TestAppIndexMovedAppTwoLists(t *testing.T) {
	sc := newIxScene(t, true)
	sc.keys(t)
	planPut(t, sc.s, appKey2(ixAcctA, "blog")+"channels/stable.json", "{}")
	sc.s.Requests.Reset()
	if _, built := sc.keys(t); built {
		t.Fatal("a refresh built")
	}
	if n := sc.s.appsLists(); n != 2 {
		t.Fatalf("one moved app with channels/: %d listings, want 2", n)
	}
	planPut(t, sc.s, appKey2(ixAcctA, "shop")+"admission.json", "{}")
	sc.s.Requests.Reset()
	got, _ := sc.keys(t)
	if n := sc.s.appsLists(); n != 1 {
		t.Fatalf("one moved app without channels/: %d listings, want 1", n)
	}
	if !slices.Contains(got, appKey2(ixAcctA, "shop")+"admission.json") || !slices.Contains(got, appKey2(ixAcctA, "blog")+"channels/") {
		t.Fatalf("keys after the refreshes: %q", got)
	}
}

// A scope whose listing came back empty stays applied: it is not listed
// again until its generation moves.
func TestAppIndexPurgedScopeNotRelisted(t *testing.T) {
	sc := newIxScene(t, true)
	k := appKey2(ixAcctA, "gone") + "admission.json"
	planPut(t, sc.s, k, "{}")
	sc.keys(t)
	if err := sc.s.Delete(context.Background(), k); err != nil {
		t.Fatal(err)
	}
	sc.s.Requests.Reset()
	got, _ := sc.keys(t)
	if n := sc.s.appsLists(); n != 1 || len(got) != 0 {
		t.Fatalf("the purge's refresh: %d listings, keys %q; want 1 and none", n, got)
	}
	for i := range 2 {
		sc.s.Requests.Reset()
		sc.keys(t)
		if n := sc.s.appsLists(); n != 0 {
			t.Fatalf("pass %d after the purge: %d listings, want 0", i+1, n)
		}
	}
	// An app-policy write moves the scope with no key under apps/: listed
	// once, empty, applied.
	planPut(t, sc.s, "control/app-policy/"+ixAcctA+"/policyonly.json", "{}")
	for i, want := range []int{1, 0} {
		sc.s.Requests.Reset()
		sc.keys(t)
		if n := sc.s.appsLists(); n != want {
			t.Fatalf("policy-only scope, pass %d: %d listings, want %d", i+1, n, want)
		}
	}
}

// The bucket moves between the pass's build and its live apply: a canary
// pointer the build saw is deleted while the plan runs. The plan mints its
// host; the live pass reads a fresh listing and mints none.
func TestDomainsIndexLiveListsAfterBuild(t *testing.T) {
	sc := newIxScene(t, true)
	a := appKey2(ixAcctA, "blog")
	planPut(t, sc.s, a+"channels/stable.json", "{}")
	planPut(t, sc.s, a+"channels/canary/beta.json", "{}")
	if err := sc.reg.Upsert(registry.Route{Host: "blog.example.com", Kind: "static", App: "blog", Account: ixAcctA, Status: "ready", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	sc.s.afterFlat = func() {
		if err := sc.lost.Delete(context.Background(), a+"channels/canary/beta.json"); err != nil {
			t.Error(err)
		}
	}
	sc.s.Requests.Reset()
	if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
		t.Fatal(err)
	}
	if n := sc.s.lists(s3meter.ClassAppsFlat); n != 2 {
		t.Fatalf("%d flat apps/ listings, want the build and a fresh one for the live pass", n)
	}
	if rt := sc.route(t, "beta.blog."+ixAcctA+".oncarlos.test"); rt != nil {
		t.Fatalf("the live pass minted from the build's listing, not a fresh one: %+v", rt)
	}
	if sc.route(t, "blog."+ixAcctA+".oncarlos.test") == nil {
		t.Fatal("the live pass did not mint the platform domain")
	}
	if keys, _ := sc.keys(t); slices.Contains(keys, a+"channels/canary/beta.json") {
		t.Fatalf("the index was not rebuilt from the fresh listing: %q", keys)
	}
}

// Through Reconcile: a pass just inside release.ChangeIndexBackstop of the
// build refreshes, one just past it builds (no jitter).
func TestDomainsIndexBackstopBuildsThroughReconcile(t *testing.T) {
	sc := newIxScene(t, true)
	planPut(t, sc.s, appKey2(ixAcctA, "blog")+"channels/stable.json", "{}")
	pass := func() int {
		t.Helper()
		sc.s.Requests.Reset()
		if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
			t.Fatal(err)
		}
		return sc.s.lists(s3meter.ClassAppsFlat)
	}
	if n := pass(); n != 1 {
		t.Fatalf("cold: %d flat listings, want the build", n)
	}
	start := sc.now
	sc.now = start.Add(release.ChangeIndexBackstop - time.Nanosecond)
	if n := pass(); n != 0 {
		t.Fatalf("at backstop-1ns: %d flat listings, want 0", n)
	}
	sc.now = start.Add(release.ChangeIndexBackstop + time.Nanosecond)
	if n := pass(); n != 1 {
		t.Fatalf("at backstop+1ns: %d flat listings, want the build", n)
	}
	if n := pass(); n != 0 {
		t.Fatalf("after the backstop build: %d flat listings, want 0", n)
	}
}

// An index the backstop old builds again: one flat walk.
func TestAppIndexBackstopBuild(t *testing.T) {
	sc := newIxScene(t, true)
	planPut(t, sc.s, appKey2(ixAcctA, "blog")+"channels/stable.json", "{}")
	sc.keys(t)
	sc.now = sc.now.Add(release.ChangeIndexBackstop - time.Second)
	sc.s.Requests.Reset()
	if _, built := sc.keys(t); built || sc.s.appsLists() != 0 {
		t.Fatalf("inside the backstop: built %v, %d listings", built, sc.s.appsLists())
	}
	sc.now = sc.now.Add(time.Second)
	sc.s.Requests.Reset()
	if _, built := sc.keys(t); !built || sc.s.lists(s3meter.ClassAppsFlat) != 1 || sc.s.lists(s3meter.ClassApps) != 0 {
		t.Fatalf("at the backstop: built %v, %d flat, %d per-app listings; want one flat walk", built, sc.s.lists(s3meter.ClassAppsFlat), sc.s.lists(s3meter.ClassApps))
	}
}

// A refresh that fails returns its error, and the next call builds.
func TestAppIndexRefreshFailureBuildsNext(t *testing.T) {
	sc := newIxScene(t, true)
	sc.keys(t)
	planPut(t, sc.s, appKey2(ixAcctA, "blog")+"channels/stable.json", "{}")
	sc.s.failTop.Store(true)
	if _, _, err := sc.cfg.Index.Keys(context.Background(), sc.s, sc.watch, sc.now, release.ChangeIndexBackstop); err == nil {
		t.Fatal("a failed ListTop did not fail the refresh")
	}
	sc.s.failTop.Store(false)
	sc.s.Requests.Reset()
	got, built := sc.keys(t)
	if !built || sc.s.lists(s3meter.ClassAppsFlat) != 1 {
		t.Fatalf("after a failed refresh: built %v, %d flat listings; want a build", built, sc.s.lists(s3meter.ClassAppsFlat))
	}
	if !slices.Contains(got, appKey2(ixAcctA, "blog")+"channels/") {
		t.Fatalf("the build missed the app: %q", got)
	}

	// Through Reconcile: the failing pass walks flat, the next builds.
	w := newIxWorld(t)
	w.pass(t)
	w.put(t, appKey2(ixAcctA, "blog")+"channels/stable.json", false)
	w.ix.s.failTop.Store(true)
	w.pass(t)
	if n := w.ix.s.lists(s3meter.ClassAppsFlat); n != 1 {
		t.Fatalf("the pass whose refresh failed: %d flat listings, want today's walk", n)
	}
	w.ix.s.failTop.Store(false)
	w.pass(t)
	if n := w.ix.s.lists(s3meter.ClassAppsFlat); n != 1 {
		t.Fatalf("the pass after: %d flat listings, want the build", n)
	}
	if n := w.pass(t); n != 0 {
		t.Fatalf("warm again: %d listings, want 0", n)
	}
}

// An app with only logs/ is owned, as in the flat listing: its marker parses
// to the account, so its route at that account's address is stamped with it.
func TestAppIndexDataOnlyAppOwned(t *testing.T) {
	w := newIxWorld(t)
	w.put(t, appKey2(ixAcctB, "quiet")+"logs/2026-12-01/a.log", false)
	host := "www.quiet." + ixAcctB + ".oncarlos.test"
	w.upsert(t, registry.Route{Host: host, Account: OpsSqid, Kind: "service", App: "quiet", Status: "pending", Addr: "127.0.0.1:9"})
	w.pass(t)
	if rt := w.ix.route(t, host); rt == nil || rt.Account != ixAcctB {
		t.Fatalf("the data-only app's route: %+v, want account %s", rt, ixAcctB)
	}
	if keys, _ := w.ix.keys(t); !slices.Contains(keys, appKey2(ixAcctB, "quiet")+"logs/") {
		t.Fatalf("the index has no marker for the data-only app: %q", keys)
	}
	if n := w.pass(t); n != 0 {
		t.Fatalf("warm: %d listings, want 0", n)
	}
}

// --- the index through Reconcile ----------------------------------------------

// ixFixtures is every Reconcile fixture below, run again by
// TestDomainsIndexSameRegistryAsFlat. Each checks the indexed and flat
// registries after every pass (ixWorld.pass).
var ixFixtures = []struct {
	name string
	run  func(t *testing.T, w *ixWorld)
}{
	{"RetiredPointerNoMint", ixRetiredPointerNoMint},
	{"MovedAppLeavesTheRouteAlone", ixMovedAppLeavesTheRouteAlone},
	{"NewAppNotStampedOps", ixNewAppNotStampedOps},
	{"PointerDeletedRetired", ixPointerDeletedRetired},
	{"TrashedCanaryRetired", ixTrashedCanaryRetired},
}

// codex 3: a canary pointer the index holds, deleted with its bump lost,
// then a static upstream becomes ready. The plan mints the canary host from
// the stale pointer, so the pass goes live, and the live pass mints none.
func ixRetiredPointerNoMint(t *testing.T, w *ixWorld) {
	a := appKey2(ixAcctA, "blog")
	w.put(t, a+"channels/stable.json", false)
	w.put(t, a+"channels/canary/beta.json", false)
	w.upsert(t, registry.Route{Host: "blog.example.com", Kind: "static", App: "blog", Account: ixAcctA, Status: "pending", Channel: "stable"})
	w.pass(t)
	if keys, _ := w.ix.keys(t); !slices.Contains(keys, a+"channels/canary/beta.json") {
		t.Fatalf("fixture: the index does not hold the pointer: %q", keys)
	}
	w.del(t, a+"channels/canary/beta.json", true)
	w.ready(t, "blog.example.com")
	w.pass(t)
	if n := w.ix.s.lists(s3meter.ClassAppsFlat); n != 1 {
		t.Fatalf("the pass with a planned mint: %d flat listings, want the live walk", n)
	}
	if rt := w.ix.route(t, "beta.blog."+ixAcctA+".oncarlos.test"); rt != nil {
		t.Fatalf("minted a canary host for a retired pointer: %+v", rt)
	}
	if rt := w.ix.route(t, "blog."+ixAcctA+".oncarlos.test"); rt == nil {
		t.Fatal("the live pass did not mint the platform domain")
	}
}

func TestDomainsIndexRetiredPointerNoMint(t *testing.T) { ixRetiredPointerNoMint(t, newIxWorld(t)) }

// codex 2: an app moved from A to B with its bumps lost, while its route is
// stamped A. Neither the plan nor the live pass gives the route to B because
// B holds the app now. Once something else has given B every route of the app,
// A's platform address with them, the pass mints B no second address.
func ixMovedAppLeavesTheRouteAlone(t *testing.T, w *ixWorld) {
	w.put(t, appKey2(ixAcctA, "blog")+"channels/stable.json", false)
	w.upsert(t, registry.Route{Host: "blog.example.com", Kind: "static", App: "blog", Account: ixAcctA, Status: "ready", Channel: "stable"})
	w.pass(t)
	w.put(t, appKey2(ixAcctB, "blog")+"channels/stable.json", true)
	w.del(t, appKey2(ixAcctA, "blog")+"channels/stable.json", true)
	check := func(when, acct string) {
		t.Helper()
		if rt := w.ix.route(t, "blog.example.com"); rt == nil || rt.Account != acct {
			t.Fatalf("%s: the route is %+v, want account %s", when, rt, acct)
		}
		if rt := w.ix.route(t, "blog."+ixAcctA+".oncarlos.test"); rt == nil || rt.Account != acct {
			t.Fatalf("%s: the platform domain is %+v, want account %s", when, rt, acct)
		}
		if rt := w.ix.route(t, "blog."+ixAcctB+".oncarlos.test"); rt != nil {
			t.Fatalf("%s: a second platform domain: %+v", when, rt)
		}
	}
	w.pass(t)
	check("after the pass", ixAcctA)
	w.advance(release.ChangeIndexBackstop * 2)
	w.pass(t)
	check("after the backstop", ixAcctA)
	w.each(func(sc *ixScene) {
		for _, host := range []string{"blog.example.com", "blog." + ixAcctA + ".oncarlos.test"} {
			moveRoute(t, sc.reg, host, ixAcctB)
		}
	})
	w.pass(t)
	check("after B was given both routes", ixAcctB)
}

func TestDomainsIndexMovedAppLeavesTheRouteAlone(t *testing.T) {
	ixMovedAppLeavesTheRouteAlone(t, newIxWorld(t))
}

// A new app's first keys with the bump lost: the index has no owner for its
// routes, which the plan would stamp ops. The live pass stamps the one at the
// owner's address with the owner, and leaves the other alone.
func ixNewAppNotStampedOps(t *testing.T, w *ixWorld) {
	w.pass(t)
	w.put(t, appKey2(ixAcctA, "fresh")+"channels/stable.json", true)
	hosts := map[string]string{"www.fresh." + ixAcctA + ".oncarlos.test": ixAcctA, "fresh.example.com": ""}
	for host := range hosts {
		w.upsert(t, registry.Route{Host: host, Kind: "service", App: "fresh", Status: "pending", Addr: "127.0.0.1:9"})
	}
	said := captureLog(t, func() { w.pass(t) })
	passes := 0
	w.each(func(*ixScene) { passes++ })
	if n := strings.Count(said, "route fresh.example.com of app fresh is in no customer's account"); n != passes {
		t.Fatalf("%d of %d passes named the route they left alone:\n%s", n, passes, said)
	}
	for host, want := range hosts {
		if rt := w.ix.route(t, host); rt == nil || rt.Account != want {
			t.Fatalf("the new app's route: %+v, want account %q (not ops)", rt, want)
		}
	}
}

func TestDomainsIndexNewAppNotStampedOps(t *testing.T) { ixNewAppNotStampedOps(t, newIxWorld(t)) }

// plan codex 8: a pointer deleted with its bump delivered; the refresh sees
// it gone and the canary host is retired.
func ixPointerDeletedRetired(t *testing.T, w *ixWorld) {
	a := appKey2(ixAcctA, "blog")
	w.put(t, a+"channels/stable.json", false)
	w.put(t, a+"channels/canary/beta.json", false)
	w.upsert(t, registry.Route{Host: "blog.example.com", Kind: "static", App: "blog", Account: ixAcctA, Status: "ready", Channel: "stable"})
	w.pass(t)
	canary := "beta.blog." + ixAcctA + ".oncarlos.test"
	if w.ix.route(t, canary) == nil {
		t.Fatal("fixture: no canary host minted")
	}
	if n := w.pass(t); n != 0 {
		t.Fatalf("settled: %d listings, want 0", n)
	}
	w.del(t, a+"channels/canary/beta.json", false)
	w.pass(t)
	if rt := w.ix.route(t, canary); rt != nil {
		t.Fatalf("the retired pointer's canary host remains: %+v", rt)
	}
}

func TestDomainsIndexPointerDeletedRetired(t *testing.T) { ixPointerDeletedRetired(t, newIxWorld(t)) }

// plan codex 8: a trashed app's canary route retires as today.
func ixTrashedCanaryRetired(t *testing.T, w *ixWorld) {
	a := appKey2(ixAcctA, "blog")
	w.put(t, a+"channels/stable.json", false)
	w.put(t, a+"channels/canary/beta.json", false)
	w.upsert(t, registry.Route{Host: "blog.example.com", Kind: "static", App: "blog", Account: ixAcctA, Status: "ready", Channel: "stable"})
	w.pass(t)
	w.pass(t)
	canary := "beta.blog." + ixAcctA + ".oncarlos.test"
	if w.ix.route(t, canary) == nil {
		t.Fatal("fixture: no canary host minted")
	}
	w.each(func(sc *ixScene) {
		if err := release.TrashApp(context.Background(), sc.s, ixAcctA, "blog", "owner@example.com", sc.now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	})
	w.pass(t)
	if rt := w.ix.route(t, canary); rt != nil {
		t.Fatalf("the trashed app's canary route remains: %+v", rt)
	}
	if rt := w.ix.route(t, "blog.example.com"); rt != nil {
		t.Fatalf("the trashed app's route remains: %+v", rt)
	}
}

func TestDomainsIndexTrashedCanaryRetired(t *testing.T) { ixTrashedCanaryRetired(t, newIxWorld(t)) }

// Every fixture above leaves the indexed registry equal to today's flat
// pass's, after every pass.
func TestDomainsIndexSameRegistryAsFlat(t *testing.T) {
	for _, f := range ixFixtures {
		t.Run(f.name, func(t *testing.T) {
			w := newIxWorld(t)
			f.run(t, w)
			w.pass(t)
		})
	}
}

// Disarmed (no index), an unusable watch, or a store without ListTop: every
// pass walks apps/ flat.
func TestDomainsIndexDisarmedOrNoTopLister(t *testing.T) {
	cases := map[string]func(sc *ixScene) release.Store{
		"no index": func(sc *ixScene) release.Store { sc.cfg.Index = nil; return sc.s },
		"no watch": func(sc *ixScene) release.Store {
			sc.cfg.Watch = func() *release.ChangeWatch { return nil }
			return sc.s
		},
		"unusable watch": func(sc *ixScene) release.Store {
			unpolled := release.NewChangeWatch(sc.s)
			sc.cfg.Watch = func() *release.ChangeWatch { return unpolled }
			return sc.s
		},
		"DirStore": func(sc *ixScene) release.Store { return sc.s.DirStore },
	}
	for name, arm := range cases {
		t.Run(name, func(t *testing.T) {
			sc := newIxScene(t, true)
			planPut(t, sc.s, appKey2(ixAcctA, "blog")+"channels/stable.json", "{}")
			s := arm(sc)
			for pass := 1; pass <= 3; pass++ {
				sc.s.Requests.Reset()
				if err := Reconcile(context.Background(), s, sc.reg, sc.cfg); err != nil {
					t.Fatal(err)
				}
				if n := sc.s.lists(s3meter.ClassAppsFlat); n != 1 {
					t.Fatalf("pass %d: %d flat listings, want the walk every pass", pass, n)
				}
			}
		})
	}
}
