package domains

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// writeCountStore counts every bucket write that reaches the store under it.
type writeCountStore struct {
	release.Store
	puts, deletes atomic.Int64
}

func (c *writeCountStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	c.puts.Add(1)
	return c.Store.Put(ctx, key, body, ifMatch)
}

func (c *writeCountStore) Delete(ctx context.Context, key string) error {
	c.deletes.Add(1)
	return c.Store.Delete(ctx, key)
}

// planScene is one domains pass's inputs, read the way Reconcile reads
// them: the accounts materialised, the apps listing, the registry's rows.
type planScene struct {
	s      *writeCountStore
	reg    *registry.Registry
	cfg    Config
	sqid   string
	keys   []string
	known  map[string]bool
	routes []registry.Route
}

const planNow = int64(1754000000)

func planCfg(pub []byte) Config {
	return Config{
		AppsDomain: "oncarlos.test",
		HostClaim:  true,
		ReleasePub: pub,
		Now:        func() time.Time { return time.Unix(planNow, 0) },
	}
}

func planPut(t *testing.T, s release.Store, key, body string) {
	t.Helper()
	if _, err := s.Put(context.Background(), key, []byte(body), ""); err != nil {
		t.Fatal(err)
	}
}

func planReleasePub(t *testing.T) []byte {
	t.Helper()
	_, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// read takes the pass's inputs afresh, as Reconcile does at its top.
func (sc *planScene) read(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	acctKeys, err := sc.s.List(ctx, "accounts/")
	if err != nil {
		t.Fatal(err)
	}
	if sc.keys, err = sc.s.List(ctx, "apps/"); err != nil {
		t.Fatal(err)
	}
	if sc.routes, err = sc.reg.List(); err != nil {
		t.Fatal(err)
	}
	sc.known, _ = materializeAccounts(ctx, sc.s, acctKeys, sc.reg)
}

// regSnapshot is every registry table the apps steps can write, encoded.
func regSnapshot(t *testing.T, reg *registry.Registry) string {
	t.Helper()
	routes, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	js, err := reg.ImportJournals()
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(struct {
		Routes   []registry.Route
		Journals []registry.ImportJournal
	}{routes, js})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// newPlanScene is an empty account "Shop" on a fresh bucket and registry.
func newPlanScene(t *testing.T, cfg Config) *planScene {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	s := &writeCountStore{Store: release.NewDirStore(t.TempDir())}
	sqid := Sqid(793481920157)
	planPut(t, s, "accounts/"+sqid+"/account.json", `{"id":793481920157,"sqid":"`+sqid+`","name":"Shop","created_at":"2026-08-02T09:00:00Z"}`)
	return &planScene{s: s, reg: reg, cfg: cfg, sqid: sqid}
}

func (sc *planScene) upsert(t *testing.T, rts ...registry.Route) {
	t.Helper()
	for _, rt := range rts {
		if err := sc.reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
}

func (sc *planScene) trash(t *testing.T, app string, at time.Time) {
	t.Helper()
	if err := release.TrashApp(context.Background(), sc.s, sc.sqid, app, "owner@example.com", at); err != nil {
		t.Fatal(err)
	}
}

// addEligible adds "derp", trashed past the cooloff with an open admission:
// the pass asks for its purge.
func (sc *planScene) addEligible(t *testing.T) {
	t.Helper()
	planPut(t, sc.s, "apps/"+sc.sqid+"/derp/channels/stable.json", "{}")
	planPut(t, sc.s, "apps/"+sc.sqid+"/derp/admission.json", `{"v":1,"app_id":"app-derp","state":"open","op":null}`)
	sc.trash(t, "derp", time.Unix(planNow, 0).Add(-31*24*time.Hour))
}

// blogHost is addConvergeable's unstamped route.
func (sc *planScene) blogHost() string { return "www.blog." + sc.sqid + ".oncarlos.test" }

// addConvergeable adds what one live pass settles for good: "blog", a static
// app with an unstamped route on a hostname that names its account, a canary
// pointer and a retired canary host; and "gone", trashed inside the cooloff with one ordinary route.
func (sc *planScene) addConvergeable(t *testing.T) {
	t.Helper()
	sq := sc.sqid
	planPut(t, sc.s, "apps/"+sq+"/blog/channels/stable.json", "{}")
	planPut(t, sc.s, "apps/"+sq+"/blog/channels/canary/beta.json", "{}")
	planPut(t, sc.s, "apps/"+sq+"/gone/channels/stable.json", "{}")
	sc.upsert(t,
		registry.Route{Host: sc.blogHost(), Kind: "static", App: "blog", Status: "ready", Channel: "stable"},
		registry.Route{Host: "old.blog." + sq + ".oncarlos.test", Kind: "static", App: "blog", Account: sq,
			Status: "ready", Channel: "canary/old", Platform: true, Canary: true},
		registry.Route{Host: "gone.example.com", Kind: "service", App: "gone", Account: sq,
			Status: "ready", Addr: "127.0.0.1:8403"},
	)
	sc.trash(t, "gone", time.Unix(planNow, 0).Add(-time.Hour))
}

// addJournaled adds "shop", trashed inside the cooloff, with two routes:
// a.shop.example.com swapped for an uncommitted import (journaled) and
// b.shop.example.com, an ordinary one.
func (sc *planScene) addJournaled(t *testing.T) {
	t.Helper()
	sq := sc.sqid
	planPut(t, sc.s, "apps/"+sq+"/shop/channels/stable.json", "{}")
	legacy := registry.Route{Host: "a.shop.example.com", Kind: "service", Addr: "127.0.0.1:8401", App: "shop",
		Account: sq, Status: "ready", Channel: "stable", CreatedAt: 1700000000}
	plain := legacy
	plain.Host, plain.Addr = "b.shop.example.com", "127.0.0.1:8402"
	sc.upsert(t, legacy, plain)
	original, err := sc.reg.Get(legacy.Host)
	if err != nil || original == nil {
		t.Fatalf("get %s: %v %v", legacy.Host, original, err)
	}
	next := registry.Route{Host: legacy.Host, Kind: "instance", Socket: "/run/carlos/instances/a/app.sock",
		DBPath: "/data/instances/a/a.shop.example.com.db", App: "shop", Account: sq, Status: "ready", Channel: "stable",
		Hibernate: true, Provisioned: true, ImportGate: "abc123",
		SeedSource: `{"id":"` + importSeed + `","kind":"import","state":"swapped"}`}
	if err := sc.reg.SwapForImport(registry.ImportJournal{Host: legacy.Host, SeedID: importSeed, Original: *original,
		RecordKey: "apps/" + sq + "/shop/instances/a.shop.example.com.json", At: 1}, next); err != nil {
		t.Fatal(err)
	}
	sc.trash(t, "shop", time.Unix(planNow, 0).Add(-time.Hour))
}

// plan runs planApps over the scene's inputs and checks it changed nothing:
// not the registry, not the bucket, not the caller's routes.
func (sc *planScene) plan(t *testing.T) []string {
	t.Helper()
	before := regSnapshot(t, sc.reg)
	routesBefore := slices.Clone(sc.routes)
	puts, deletes := sc.s.puts.Load(), sc.s.deletes.Load()
	muts, stop, err := planApps(context.Background(), sc.s, sc.reg, sc.cfg, sc.keys, sc.known, sc.routes)
	if err != nil || stop != nil {
		t.Fatal(stop, err)
	}
	if after := regSnapshot(t, sc.reg); after != before {
		t.Errorf("the plan wrote the registry:\nbefore %s\nafter  %s", before, after)
	}
	if !reflect.DeepEqual(sc.routes, routesBefore) {
		t.Errorf("the plan changed the caller's routes:\nbefore %+v\nafter  %+v", routesBefore, sc.routes)
	}
	if p, d := sc.s.puts.Load()-puts, sc.s.deletes.Load()-deletes; p != 0 || d != 0 {
		t.Errorf("the plan wrote the bucket: %d PutObject, %d DeleteObject", p, d)
	}
	return muts
}

func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

// A plan over a fixture that exercises every apps step records one mutation
// per change the live pass would make, and makes none of them. The live
// pass that follows then makes exactly those changes.
func TestPlanAppsMakesNoWrites(t *testing.T) {
	sc := newPlanScene(t, planCfg(planReleasePub(t)))
	sc.addEligible(t)
	sc.addConvergeable(t)
	sc.addJournaled(t)
	sc.read(t)
	sq := sc.sqid

	got := sc.plan(t)
	want := []string{
		"set-account " + sc.blogHost() + " " + sq,               // 1b: an unstamped route
		"delete-if-unchanged gone.example.com",                  // 1c: a trashed app's route
		"delete-if-unchanged b.shop.example.com",                // 1c: unjournaled; a.shop is journaled, kept
		"purge " + sq + "/derp",                                 // 1d: past the cooloff
		"add blog." + sq + ".oncarlos.test",                     // 2: a static app's platform domain; shop is trashed and gets none
		"add beta.blog." + sq + ".oncarlos.test",                // 3: a canary pointer's host
		"delete-if-unchanged old.blog." + sq + ".oncarlos.test", // 3: a retired canary host
	}
	if !reflect.DeepEqual(sortedCopy(got), sortedCopy(want)) {
		t.Fatalf("plan mutations:\n got %q\nwant %q", sortedCopy(got), sortedCopy(want))
	}

	// The live pass makes those changes and no others.
	before, err := sc.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
		t.Fatal(err)
	}
	after, err := sc.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	var live []string
	b, a := map[string]registry.Route{}, map[string]registry.Route{}
	for _, rt := range before {
		b[rt.Host] = rt
	}
	for _, rt := range after {
		a[rt.Host] = rt
		if old, ok := b[rt.Host]; !ok {
			live = append(live, "add "+rt.Host)
		} else if old.Account != rt.Account {
			live = append(live, "set-account "+rt.Host+" "+rt.Account)
		}
	}
	for _, rt := range before {
		if _, ok := a[rt.Host]; !ok {
			live = append(live, "delete "+rt.Host)
		}
	}
	if keys, err := sc.s.List(context.Background(), "apps/"+sq+"/derp/purge-request.json"); err != nil || len(keys) != 1 {
		t.Errorf("the live pass made no purge request: %v %v", keys, err)
	} else {
		live = append(live, "purge "+sq+"/derp")
	}
	var planned []string
	for _, m := range got {
		planned = append(planned, strings.Replace(m, "delete-if-unchanged ", "delete ", 1))
	}
	if !reflect.DeepEqual(sortedCopy(live), sortedCopy(planned)) {
		t.Errorf("the live pass's changes differ from the plan:\nlive %q\nplan %q", sortedCopy(live), sortedCopy(planned))
	}
}

// After a live pass has converged a fixture with no purge-eligible app, the
// plan holds nothing: "nothing to do" is what lets a caller skip the pass.
func TestPlanAppsNothingToDo(t *testing.T) {
	sc := newPlanScene(t, planCfg(planReleasePub(t)))
	sc.addConvergeable(t)
	if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
		t.Fatal(err)
	}
	sc.read(t)
	if got := sc.plan(t); len(got) != 0 {
		t.Fatalf("a converged scene planned %q, want nothing", got)
	}
}

// An app past its cooloff records its purge request on every plan, before
// and after a live pass has written one: today's pass requests it every
// pass, until the purge removes the app.
func TestPlanAppsPurgeEligibleEveryPass(t *testing.T) {
	sc := newPlanScene(t, planCfg(planReleasePub(t)))
	sc.addEligible(t)
	want := []string{"purge " + sc.sqid + "/derp"}
	for pass := 1; pass <= 2; pass++ {
		sc.read(t)
		if got := sc.plan(t); !reflect.DeepEqual(got, want) {
			t.Fatalf("pass %d: plan %q, want %q", pass, got, want)
		}
		if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
			t.Fatal(err)
		}
	}
}
