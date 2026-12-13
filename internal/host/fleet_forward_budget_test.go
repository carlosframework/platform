package host

// Fleet public routes, Task 12: the hub's instance pass runs the forward
// phase (spec §4.3), and what that costs the bucket (spec §6).
//
// Accounts as in edgesfile_forward_test.go: fpOwner (domains.Sqid(7), "bah")
// owns fleet home, fpOther (domains.Sqid(8), "baj") owns no fleet and runs
// the hub's one platform app.

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

// TestBoxProvisionConfigArmsForwardingOnTheHubOnly: the hub's pass config
// carries FleetOwners, read from the hub's own fleets table on each call,
// the same owners the edge's fleet arm judges by (fleetArmInputs); every
// other box's config leaves it nil, so its forward phase only retires.
func TestBoxProvisionConfigArmsForwardingOnTheHubOnly(t *testing.T) {
	reg := testRegistry(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: "home", Account: fpOwner, Bucket: "home-data"}); err != nil {
		t.Fatal(err)
	}
	hub := envOf(map[string]string{"CARLOS_TUNNEL_HOST": fpTunnel})
	cfg := BoxProvisionConfig(reg, hub, nil, nil)
	if cfg.FleetOwners == nil {
		t.Fatal("the hub's pass config has no FleetOwners: the forward phase is dormant on the hub")
	}
	got, err := cfg.FleetOwners()
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"home": fpOwner}; !reflect.DeepEqual(got, want) {
		t.Fatalf("FleetOwners() = %v, want %v", got, want)
	}

	// Read on each call, not once when the config is built: instancesLoop
	// builds its config once and runs it for the life of the agent.
	if err := reg.UpsertFleet(registry.Fleet{Name: "away", Account: fpOther, Bucket: "away-data"}); err != nil {
		t.Fatal(err)
	}
	got, err = cfg.FleetOwners()
	if err != nil {
		t.Fatal(err)
	}
	// Parity: the owners the edges file and the alias pass judge by on this
	// box (fleetArmInputs) are the phase's own read. The edge's Reload reads
	// the fleets table itself, so it can trail them by one pass; it
	// converges on its next reload and fails closed meanwhile, serving a
	// forward row only on its own read of the owner (hubFleetOwners).
	edgeOwners, edgeHub, tunnels, err := fleetArmInputs(reg, hub)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"home": fpOwner, "away": fpOther}; !reflect.DeepEqual(got, want) || !reflect.DeepEqual(edgeOwners.Fleets, want) {
		t.Fatalf("after a fleet is added: FleetOwners() = %v, the edge's fleet owners %v, want both %v", got, edgeOwners.Fleets, want)
	}
	if !edgeHub || !tunnels {
		t.Fatalf("fleetArmInputs on the hub's environment: hub %v, tunnels %v", edgeHub, tunnels)
	}

	for name, env := range map[string]map[string]string{
		"a fleet box":                      {"CARLOS_TUNNEL_HOST": fpTunnel, "CARLOS_FLEET": "home"},
		"neither variable":                 {},
		"a fleet box with no tunnel host":  {"CARLOS_FLEET": "home"},
		"a blank tunnel host":              {"CARLOS_TUNNEL_HOST": "  "},
		"the hub's region, no tunnel host": {"CARLOS_REGION": "uk"},
	} {
		if cfg := BoxProvisionConfig(reg, envOf(env), nil, nil); cfg.FleetOwners != nil {
			t.Errorf("%s: FleetOwners set; only the hub forwards", name)
		}
	}

	// The environment the config is built from is the one it reads, the
	// provisioning half included.
	if cfg := BoxProvisionConfig(reg, envOf(map[string]string{"CARLOS_REGION": "uk"}), nil, nil); cfg.Region != "uk" {
		t.Fatalf("Region = %q, want uk from the getenv given", cfg.Region)
	}
}

// budgetStore counts every call made through it by operation and key while
// counting is on. It embeds release.Store, so it hides every optional
// interface the DirStore below has (release.ConditionalGetter, ETagLister,
// ModLister, SizeLister, PageLister and Opener among them): each reader
// that asks for one takes its fallback path here, on both hubs alike.
type budgetStore struct {
	release.Store
	mu    sync.Mutex
	on    bool
	calls map[string]int
}

func (s *budgetStore) note(op, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.on {
		s.calls[op+" "+key]++
	}
}

func (s *budgetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.note("GET", key)
	return s.Store.Get(ctx, key)
}

func (s *budgetStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.note("PUT", key)
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *budgetStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.note("LIST", prefix)
	return s.Store.List(ctx, prefix)
}

func (s *budgetStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.note("LISTDIRS", prefix)
	return s.Store.ListDirs(ctx, prefix)
}

func (s *budgetStore) Delete(ctx context.Context, key string) error {
	s.note("DELETE", key)
	return s.Store.Delete(ctx, key)
}

// count runs fn with counting on and returns what it called.
func (s *budgetStore) count(fn func()) map[string]int {
	s.mu.Lock()
	s.on, s.calls = true, map[string]int{}
	s.mu.Unlock()
	fn()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.on = false
	return s.calls
}

// budgetCase is what one comparison's bucket holds besides the baseline.
// Both hubs of the comparison, dormant and armed, hold the same.
type budgetCase struct {
	// shopHosts are the forward app's instance records, each fleet placed
	// on home, owned by its owner, on channel canary/x.
	shopHosts []string
	// catchall attaches an instance catch-all claim for shop (*.<parent>,
	// the parent claimed by the owner).
	catchall bool
}

const budgetCatchallParent = "shops.example.com"

// budgetWorld is one hub: its bucket, registry and the per-process state
// the production loops keep between passes.
type budgetWorld struct {
	s     *budgetStore
	reg   *registry.Registry
	judge *provision.LifetimeJudge
	bs    *buildStates
	cache domains.ClaimCache
	auth  *assetAuthority
	pub   ed25519.PublicKey
	last  []byte
}

// newBudgetWorld is the baseline hub: fleet home owned by fpOwner in its
// fleets table (no binding objects: the bindings pass reads the same on
// both hubs); one platform app of fpOther (blog,
// one instance on the hub) with a retention object; plans on; every object
// of the fleet app (records, manifest, retention, channel pointer) in the
// bucket, so a read of any of them would be counted.
func newBudgetWorld(t *testing.T, c budgetCase) *budgetWorld {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	s := &budgetStore{Store: release.NewDirStore(filepath.Join(dir, "bucket")), calls: map[string]int{}}
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.UpsertFleet(registry.Fleet{Name: "home", Account: fpOwner, Bucket: "home-data"}); err != nil {
		t.Fatal(err)
	}
	priv, pub := testCanaryKeys(t)
	put := func(key string, v any) {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, key, body, ""); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	for id, sqid := range map[int64]string{7: fpOwner, 8: fpOther} {
		if _, err := s.Put(ctx, "accounts/"+sqid+"/account.json",
			[]byte(fmt.Sprintf(`{"id":%d,"sqid":%q,"name":"Account %d","created_at":"2026-08-02T09:00:00Z"}`, id, sqid, id)), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := plans.PutMarker(ctx, s, &plans.Marker{Schema: plans.MarkerSchema, Enabled: true}, ""); err != nil {
		t.Fatal(err)
	}
	for _, acct := range []string{fpOwner, fpOther} {
		for _, app := range []string{"shop", "blog"} {
			if err := provision.PutManifest(ctx, s, acct, app, provision.Manifest{Schema: 1, App: app, Domain: "example.com"}); err != nil {
				t.Fatal(err)
			}
			put(release.RetentionKey(acct, app), release.Retention{Schema: 1, App: app, Keep: release.KeepFloor, SetAt: time.Now().UTC()})
		}
	}

	// The platform app the hub runs.
	blog := "blog.example.com"
	if err := provision.CreateRecord(ctx, s, provision.Record{Schema: 1, Host: blog, Slug: "blog", App: "blog",
		Account: fpOther, Channel: "stable", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}

	// The fleet app: its records are in the bucket on every hub, forwarded
	// or not (spec §6 "instance pass, record bodies: same").
	for _, h := range c.shopHosts {
		if err := provision.CreateRecord(ctx, s, provision.Record{Schema: 1, Host: h, Slug: "shop", App: "shop",
			Account: fpOwner, Region: registry.PlacementTarget("home"), Channel: "canary/x", CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	writeBackdatedPointer(t, s, priv, fpOwner, "shop", "canary/x", "v1", time.Now())
	if c.catchall {
		put(domains.ClaimKey(budgetCatchallParent), domains.Claim{Schema: 1, Host: budgetCatchallParent, Account: fpOwner, App: "site"})
		put(domains.ClaimKey("*."+budgetCatchallParent), domains.Claim{Schema: 1, Host: "*." + budgetCatchallParent,
			Account: fpOwner, App: "shop", Instances: true})
	}

	w := &budgetWorld{s: s, reg: reg, judge: provision.NewLifetimeJudge(), auth: newAssetAuthority(time.Now), pub: pub}
	w.bs = &buildStates{hibBucket: "hib", prefix: func(h string) string { return "inst/" + h },
		storeFor: storesOf(map[string]release.Store{"hib": s}), reg: reg, optDir: filepath.Join(dir, "opt"),
		bakeDir: filepath.Join(dir, "bake"), now: time.Now}
	return w
}

// passSet is the production pass set once, as instancesLoop and the status
// tick run it on the hub, with cfg as the instance pass's config.
func (w *budgetWorld) passSet(t *testing.T, cfg provision.ReconcileConfig) {
	t.Helper()
	t.Setenv("CARLOS_DATA_DIR", t.TempDir()) // the plans pass writes its plan-copies file there
	ctx := provision.WithLifetimes(context.Background(), w.judge)
	if err := provision.Reconcile(ctx, w.s, w.reg, cfg); err != nil {
		t.Fatalf("instance pass: %v", err)
	}
	w.bs.refreshAll(ctx)
	telemetryPass(ctx, w.s, w.reg)
	plansPass(ctx, w.s, w.reg, nil)
	if err := retentionPass(ctx, w.s, &boxReports{status: w.s}, w.pub, w.reg); err != nil {
		t.Fatalf("retention: %v", err)
	}
	if err := aliasPassReporting(ctx, w.s, w.reg, &w.cache, w.auth, cfg.Region); err != nil {
		t.Fatalf("alias pass: %v", err)
	}
	if err := ReconcileFleetBindings(ctx, w.s, w.reg); err != nil {
		t.Fatalf("bindings: %v", err)
	}
	if err := edgesFilePass(ctx, w.s, w.reg, edgesFile{Box: "box-1"}, "", &w.last); err != nil {
		t.Fatalf("edges file: %v", err)
	}
	routes, err := w.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	countExpiredCanaries(ctx, routes, w.s, w.pub, time.Now())
	if err := domains.Reconcile(ctx, w.s, w.reg, domains.Config{AppsDomain: "example.com", ReleasePub: w.pub}); err != nil {
		t.Fatalf("domains pass: %v", err)
	}
}

// budgetRun is one world's pass sets: dormant ones until a pass set writes
// nothing (the hub as it is today, settled), then two with the forward
// phase as armed says. It returns the calls of the first of those (where a
// forward row first appears) and of the second (steady state: nothing
// changing). Then it deletes the fleet app's records and returns the calls
// of one more pass set (gone: where the armed hub retires the rows). On an
// armed world it checks a forward row stands at each host before the
// deletion and none after.
func budgetRun(t *testing.T, c budgetCase, armed bool) (first, steady, gone map[string]int) {
	t.Helper()
	w := newBudgetWorld(t, c)
	cfg := BoxProvisionConfig(w.reg, func(k string) string {
		if k == "CARLOS_DATA_DIR" {
			return filepath.Join(t.TempDir(), "data")
		}
		return envOfHub(k)
	}, w.judge, nil)
	if cfg.FleetOwners == nil {
		t.Fatal("BoxProvisionConfig on the hub's environment armed no forward phase")
	}
	dormant := cfg
	dormant.FleetOwners = nil
	if !armed {
		cfg = dormant
	}
	for settled := 0; ; settled++ {
		if settled == 4 {
			t.Fatal("the dormant hub never settles: every pass set writes")
		}
		if writes(w.s.count(func() { w.passSet(t, dormant) })) == 0 {
			break
		}
	}
	first = w.s.count(func() { w.passSet(t, cfg) })
	steady = w.s.count(func() { w.passSet(t, cfg) })
	if armed {
		for _, h := range c.shopHosts {
			rt, err := w.reg.Get(h)
			if err != nil || rt == nil || !rt.IsForward() {
				t.Fatalf("the armed hub holds no forward row at %s (%+v, %v): the comparison measures nothing", h, rt, err)
			}
		}
	}
	for _, h := range c.shopHosts {
		if err := provision.DeleteRecord(context.Background(), w.s, fpOwner, "shop", h); err != nil {
			t.Fatalf("delete record %s: %v", h, err)
		}
	}
	gone = w.s.count(func() { w.passSet(t, cfg) })
	for _, h := range c.shopHosts {
		if rt, err := w.reg.Get(h); err != nil || rt != nil {
			t.Fatalf("after the records went the hub still holds %+v at %s (%v)", rt, h, err)
		}
	}
	return first, steady, gone
}

// writes is how many PUTs and DELETEs calls holds.
func writes(calls map[string]int) int {
	n := 0
	for k, c := range calls {
		if strings.HasPrefix(k, "PUT ") || strings.HasPrefix(k, "DELETE ") {
			n += c
		}
	}
	return n
}

// envOfHub is the hub's environment as the test sets it for the passes
// that read os.Getenv (the alias pass, the edges file).
func envOfHub(k string) string {
	switch k {
	case "CARLOS_TUNNEL_HOST":
		return fpTunnel
	}
	return ""
}

// callDiff is after minus before, per call, nonzero entries only.
func callDiff(before, after map[string]int) map[string]int {
	out := map[string]int{}
	for k, n := range after {
		if d := n - before[k]; d != 0 {
			out[k] = d
		}
	}
	for k, n := range before {
		if _, ok := after[k]; !ok {
			out[k] = -n
		}
	}
	return out
}

func showCalls(m map[string]int) string {
	keys := slices.Sorted(maps.Keys(m))
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "\n  %+d %s", m[k], k)
	}
	return b.String()
}

// TestForwardRequestBudget is spec §6's comparative test. Two hubs over
// identical buckets and registries run the production pass set: one with the
// forward phase dormant (today's hub, which skips a fleet-placed record at
// the fleet boundary), one armed by BoxProvisionConfig, which mints shop's
// forward row on fleet home (channel canary/x). The difference per call, in
// steady state, must be exactly the table's A = 1, C = 1 rows: the app's
// trash marker (nothing else of the app's: no manifest, seed, policy,
// retention or channel pointer), the telemetry pair with the index off (the
// account's and the app's objects, 2 x A per pass), and the account's limits
// (C = 1: no other row of the owner's is on the hub). Bindings, build
// states, retention, canary status, the domains pass and the alias pass
// without a catch-all: unchanged. The edges file: one PUT when the row
// appears, none in steady state, and one when the row goes (the app's
// records deleted, the phase retires the row).
//
// The numbers hold for the store this test counts through, as the telemetry
// rows hold for the index off: budgetStore hides the store's optional
// interfaces, so every reader that would use one (a conditional GET, an
// ETag or modification-time listing, a paged listing) runs its fallback, on
// the dormant hub and the armed one alike. A production store that has them
// can make other calls than these on both hubs; the difference between the
// two is what this test pins.
//
// Two more cases (R3-2): an instance catch-all claim for shop adds one List
// of the app's instance records per alias pass (K = 1); two of shop's
// instances sharing a label add both hosts' lifetime observations, the
// record and its incarnation slot each (D = 2).
func TestForwardRequestBudget(t *testing.T) {
	setHubEnv(t, fpTunnel, "")
	prevSink, prevPlans := analyticsSink.Load(), planLimits.Load()
	t.Cleanup(func() {
		analyticsSink.Store(prevSink)
		planLimits.Store(prevPlans)
	})
	setAnalyticsSink(func(map[string]bool) {})

	marker := "GET " + release.AppTombstoneKey(fpOwner, "shop")
	perPass := map[string]int{
		marker:                                 1, // A x P: the trash-only prefetch, the marker alone
		"GET " + telemetry.AccountKey(fpOwner): 1, // telemetry, index off: 2 x A per pass
		"GET " + telemetry.AppKey(fpOwner, "shop"): 1,
		"GET " + plans.LimitsKey(fpOwner):          1, // plans on: + C per pass
	}
	with := func(extra map[string]int) map[string]int {
		out := maps.Clone(perPass)
		maps.Copy(out, extra)
		return out
	}
	list := "LIST apps/" + fpOwner + "/shop/instances/"
	observe := func(host string) map[string]int {
		return map[string]int{
			"GET " + provision.RecordKey(fpOwner, "shop", host): 1,
			"GET " + provision.HostIncarnationKey(host):         1,
		}
	}
	twoHosts := with(map[string]int{list: 1})
	maps.Copy(twoHosts, observe("shop.example.com"))
	maps.Copy(twoHosts, observe("shop.example.net"))

	for _, tc := range []struct {
		name string
		c    budgetCase
		want map[string]int
	}{
		{"one fleet app on a canary channel", budgetCase{shopHosts: []string{"shop.example.com"}}, perPass},
		{"with an instance catch-all claim", budgetCase{shopHosts: []string{"shop.example.com"}, catchall: true},
			with(map[string]int{list: 1})},
		{"two instances sharing a label", budgetCase{shopHosts: []string{"shop.example.com", "shop.example.net"}, catchall: true},
			twoHosts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			beforeFirst, before, beforeGone := budgetRun(t, tc.c, false)
			afterFirst, after, afterGone := budgetRun(t, tc.c, true)
			if got := callDiff(before, after); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("steady-state difference per pass set:%s\nwant:%s", showCalls(got), showCalls(tc.want))
			}
			if writes(before) != 0 || writes(after) != 0 {
				t.Errorf("steady state writes: dormant%s\narmed%s", showCalls(before), showCalls(after))
			}
			// The pass where the forward row appears: the edges file gains
			// exactly one PUT.
			edgesPuts := func(m map[string]int) int {
				n := 0
				for k, c := range m {
					if strings.HasPrefix(k, "PUT ") && strings.Contains(k, "edges") {
						n += c
					}
				}
				return n
			}
			if b, a := edgesPuts(beforeFirst), edgesPuts(afterFirst); a != b+1 {
				t.Errorf("edges file PUTs on the pass the forward row appears: %d, want %d (one more than the dormant hub's)%s", a, b+1, showCalls(callDiff(beforeFirst, afterFirst)))
			}
			// The pass where the forward row goes: one more PUT again.
			if b, a := edgesPuts(beforeGone), edgesPuts(afterGone); a != b+1 {
				t.Errorf("edges file PUTs on the pass the forward row goes: %d, want %d (one more than the dormant hub's)%s", a, b+1, showCalls(callDiff(beforeGone, afterGone)))
			}
		})
	}
}
