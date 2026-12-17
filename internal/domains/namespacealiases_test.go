package domains

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Account subdomains, Task 3 (spec 2026-11-11-account-subdomains-design.md
// §4.4, §4.7): every box derives <prefix>.<name>.<apps> beside each of the
// account's <prefix>.<sqid>.<apps> routes, records the held names in
// account_namespaces, and keeps both through a failed read.

const nsApps = "apps.test"

// reconcileNS runs one alias pass the way the agent does: with a report that
// carries the apps domain, the deployment's routes known (so completeness
// means something) and a claim cache, so the claim fold reads through
// ListMod and per-key Get, the methods production calls.
func reconcileNS(t *testing.T, s release.Store, reg *registry.Registry, appsDomain string) *AliasReport {
	t.Helper()
	return reconcileNSWith(t, s, reg, appsDomain, map[string]bool{})
}

func reconcileNSWith(t *testing.T, s release.Store, reg *registry.Registry, appsDomain string, deploymentRoutes map[string]bool) *AliasReport {
	t.Helper()
	rep := &AliasReport{AppsDomain: appsDomain}
	if err := ReconcileAliasesReport(context.Background(), s, reg, aliasNow(), deploymentRoutes, &ClaimCache{}, rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

// holdNamespace writes name's namespace claim for account through Task 2's
// writer, the one the console door uses.
func holdNamespace(t *testing.T, s release.Store, name, account string) {
	t.Helper()
	_, created, err := AttachAccountNamespace(context.Background(), s, name, nsApps, account, "2026-11-11T00:00:00Z", "ops@example.com")
	if err != nil || !created {
		t.Fatalf("hold %s for %s: created=%v err=%v", name, account, created, err)
	}
}

// addPlatformRoute upserts a minted app URL: Platform, not Provisioned
// (mintedRoute's shape).
func addPlatformRoute(t *testing.T, reg *registry.Registry, host, account, app string) {
	t.Helper()
	if err := reg.Upsert(registry.Route{
		Host: host, App: app, Account: account, Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Platform: true,
	}); err != nil {
		t.Fatal(err)
	}
}

func namespaces(t *testing.T, reg *registry.Registry) map[string]string {
	t.Helper()
	m, err := reg.ListAccountNamespaces()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// wantAliases fails unless reg's alias rows are exactly want (alias ->
// target host), each held by account.
func wantAliases(t *testing.T, reg *registry.Registry, account string, want map[string]string) {
	t.Helper()
	got := aliasMap(t, reg)
	if len(got) != len(want) {
		t.Fatalf("aliases = %v; want %v", aliasTargets(got), want)
	}
	for alias, target := range want {
		a, ok := got[alias]
		if !ok || a.Host != target || a.Account != account {
			t.Fatalf("alias %s = %+v (present %v); want -> %s for %s (all: %v)", alias, a, ok, target, account, aliasTargets(got))
		}
	}
}

func aliasTargets(m map[string]registry.RouteAlias) map[string]string {
	out := map[string]string{}
	for k, a := range m {
		out[k] = a.Host
	}
	return out
}

// claimListFailStore fails every listing of the claims prefix, by both
// methods the claim fold can use.
type claimListFailStore struct{ *release.DirStore }

func (f claimListFailStore) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, ClaimsPrefix) {
		return nil, errors.New("synthetic list failure")
	}
	return f.DirStore.List(ctx, prefix)
}

func (f claimListFailStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	if strings.HasPrefix(prefix, ClaimsPrefix) {
		return nil, errors.New("synthetic list failure")
	}
	return f.DirStore.ListMod(ctx, prefix)
}

func TestNamespaceDerivesEveryAccountRoute(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, s, "harbour", "bdq")
	addInstance(t, reg, "shop.bdq.apps.test", "shop", "bdq", "shop")
	addPlatformRoute(t, reg, "site.bdq.apps.test", "bdq", "site")
	addInstance(t, reg, "team1.bdq.apps.test", "team1", "bdq", "teams")
	rep := reconcileNS(t, s, reg, nsApps)
	if !rep.Complete {
		t.Fatal("a clean pass is incomplete")
	}
	wantAliases(t, reg, "bdq", map[string]string{
		"shop.harbour.apps.test":  "shop.bdq.apps.test",
		"site.harbour.apps.test":  "site.bdq.apps.test",
		"team1.harbour.apps.test": "team1.bdq.apps.test",
	})
	if a := aliasMap(t, reg)["site.harbour.apps.test"]; a.App != "site" {
		t.Errorf("derived row app = %q; want the route's, site", a.App)
	}
	if got := namespaces(t, reg); fmt.Sprint(got) != fmt.Sprint(map[string]string{"harbour": "bdq"}) {
		t.Errorf("account_namespaces = %v; want harbour:bdq", got)
	}
	// A second pass over the same input changes nothing.
	before := aliasMap(t, reg)
	if rep := reconcileNS(t, s, reg, nsApps); !rep.Complete {
		t.Fatal("second pass incomplete")
	}
	if fmt.Sprint(aliasMap(t, reg)) != fmt.Sprint(before) {
		t.Errorf("second pass rewrote rows: %v -> %v", before, aliasMap(t, reg))
	}
}

func TestNamespaceSkipsOtherAccountsSidecarsReplicas(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, s, "harbour", "bdq")
	addInstance(t, reg, "ok.bdq.apps.test", "ok", "bdq", "shop")
	// Another account's route, under its own sqid and under bdq's label.
	addInstance(t, reg, "shop.bcd.apps.test", "shop", "bcd", "shop")
	addInstance(t, reg, "odd.bdq.apps.test", "odd", "bcd", "shop")
	// A sidecar and a replica row of bdq's.
	if err := reg.Upsert(registry.Route{Host: "side.bdq.apps.test", App: "shop", Account: "bdq", Kind: "sidecar", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	addInstance(t, reg, "copy.bdq.apps.test", "copy", "bdq", "shop")
	if err := reg.SetReplica("copy.bdq.apps.test", true); err != nil {
		t.Fatal(err)
	}
	// A hand-added row (neither Provisioned nor Platform), and the sqid's
	// own apex (no prefix).
	addRoute(t, reg, "hand.bdq.apps.test", "bdq", "shop")
	addPlatformRoute(t, reg, "bdq.apps.test", "bdq", "site")
	// A route under the apps domain's sibling that merely ends in the sqid.
	addPlatformRoute(t, reg, "shop.xbdq.apps.test", "bdq", "shop")
	if rt, err := reg.Get("copy.bdq.apps.test"); err != nil || rt == nil || !rt.Replica {
		t.Fatalf("setup: replica row = %+v, %v", rt, err)
	}
	if rep := reconcileNS(t, s, reg, nsApps); !rep.Complete {
		t.Fatal("pass incomplete")
	}
	wantAliases(t, reg, "bdq", map[string]string{"ok.harbour.apps.test": "ok.bdq.apps.test"})
}

func TestNamespaceExactClaimAndRoutesWin(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, s, "harbour", "bdq")
	for _, p := range []string{"shop", "blog", "api", "www", "docs", "free"} {
		addInstance(t, reg, p+".bdq.apps.test", p, "bdq", "shop")
	}
	// bdq attached blog.harbour by hand to another of its routes: the exact
	// claim's row stands.
	putClaim(t, s, Claim{Host: "blog.harbour.apps.test", Account: "bdq", App: "shop", Route: "shop.bdq.apps.test"})
	// A claim on api.harbour that this box cannot use (another account's):
	// the listing alone reserves the name.
	putClaim(t, s, Claim{Host: "api.harbour.apps.test", Account: "bcd", App: "other", Route: "x.bcd.apps.test"})
	// A real route on this box, and one another box publishes.
	addRoute(t, reg, "www.harbour.apps.test", "bdq", "hand")
	rep := reconcileNSWith(t, s, reg, nsApps, map[string]bool{"docs.harbour.apps.test": true})
	if !rep.Complete {
		t.Fatal("pass incomplete")
	}
	wantAliases(t, reg, "bdq", map[string]string{
		"blog.harbour.apps.test": "shop.bdq.apps.test", // the exact claim's target
		"shop.harbour.apps.test": "shop.bdq.apps.test",
		"free.harbour.apps.test": "free.bdq.apps.test",
	})
}

func TestNamespaceNoRoutesThenFirstRoute(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, s, "harbour", "bdq")
	if rep := reconcileNS(t, s, reg, nsApps); !rep.Complete {
		t.Fatal("pass with no routes incomplete")
	}
	wantAliases(t, reg, "bdq", map[string]string{})
	if got := namespaces(t, reg); got["harbour"] != "bdq" {
		t.Fatalf("account_namespaces = %v; a name with no routes here is still held", got)
	}
	addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
	if rep := reconcileNS(t, s, reg, nsApps); !rep.Complete {
		t.Fatal("pass incomplete")
	}
	wantAliases(t, reg, "bdq", map[string]string{"shop.harbour.apps.test": "shop.bdq.apps.test"})
}

func TestNamespaceWithoutAppsDomain(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, s, "harbour", "bdq")
	addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
	if err := reg.SetAccountNamespaces(map[string]string{"cove": "bcd"}); err != nil {
		t.Fatal(err)
	}
	rep := reconcileNS(t, s, reg, "")
	if !rep.Complete {
		t.Fatal("a box with no apps domain reported incomplete")
	}
	wantAliases(t, reg, "bdq", map[string]string{})
	if got := namespaces(t, reg); fmt.Sprint(got) != fmt.Sprint(map[string]string{"cove": "bcd"}) {
		t.Errorf("account_namespaces = %v; with no apps domain the pass writes nothing", got)
	}
}

func TestNamespaceRemovedDropsRows(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, s, "harbour", "bdq")
	addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
	reconcileNS(t, s, reg, nsApps)
	wantAliases(t, reg, "bdq", map[string]string{"shop.harbour.apps.test": "shop.bdq.apps.test"})
	deleteClaim(t, s, NamespaceHost("harbour", nsApps))
	if rep := reconcileNS(t, s, reg, nsApps); !rep.Complete {
		t.Fatal("pass incomplete")
	}
	wantAliases(t, reg, "bdq", map[string]string{})
	if got := namespaces(t, reg); len(got) != 0 {
		t.Errorf("account_namespaces = %v; want empty after the claim went", got)
	}
}

func TestNamespaceKeepsRowsWhenListingFails(t *testing.T) {
	for leg, cache := range map[string]*ClaimCache{"uncached": nil, "cached": {}} {
		t.Run(leg, func(t *testing.T) {
			dir := release.NewDirStore(t.TempDir())
			reg := aliasRegWith(t)
			holdNamespace(t, dir, "harbour", "bdq")
			addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
			reconcileNS(t, dir, reg, nsApps)
			before := aliasMap(t, reg)
			rep := &AliasReport{AppsDomain: nsApps}
			err := ReconcileAliasesReport(context.Background(), claimListFailStore{dir}, reg, aliasNow(), map[string]bool{}, cache, rep)
			if err == nil || rep.Complete {
				t.Fatalf("listing failure: err=%v complete=%v; want an error and incomplete", err, rep.Complete)
			}
			if fmt.Sprint(aliasMap(t, reg)) != fmt.Sprint(before) {
				t.Errorf("rows changed on a failed listing: %v -> %v", before, aliasMap(t, reg))
			}
			if got := namespaces(t, reg); got["harbour"] != "bdq" {
				t.Errorf("account_namespaces = %v; want harbour:bdq kept", got)
			}
		})
	}
}

func TestNamespaceKeepsRowsWhenClaimBodyUnread(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, dir, "harbour", "bdq")
	addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
	addPlatformRoute(t, reg, "site.bdq.apps.test", "bdq", "site")
	reconcileNS(t, dir, reg, nsApps)
	// Rows under the name that are not the sqid twin of their target, or
	// are another account's, are not kept.
	for _, a := range []registry.RouteAlias{
		{Alias: "blog.harbour.apps.test", Host: "shop.bdq.apps.test", Account: "bdq", App: "shop"},
		{Alias: "x.harbour.apps.test", Host: "x.bcd.apps.test", Account: "bcd", App: "shop"},
	} {
		if err := reg.UpsertAlias(a); err != nil {
			t.Fatal(err)
		}
	}
	unread := getFailStore{dir, ClaimKey(NamespaceHost("harbour", nsApps))}
	rep := reconcileNS(t, unread, reg, nsApps)
	if rep.Complete {
		t.Fatal("a namespace claim whose body failed to read left the pass complete")
	}
	wantAliases(t, reg, "bdq", map[string]string{
		"shop.harbour.apps.test": "shop.bdq.apps.test",
		"site.harbour.apps.test": "site.bdq.apps.test",
	})
	if got := namespaces(t, reg); fmt.Sprint(got) != fmt.Sprint(map[string]string{"harbour": "bdq"}) {
		t.Errorf("account_namespaces = %v; want harbour:bdq kept", got)
	}
	// With nothing recorded for the name, nothing is kept.
	fresh := aliasRegWith(t)
	addPlatformRoute(t, fresh, "shop.bdq.apps.test", "bdq", "shop")
	if rep := reconcileNS(t, unread, fresh, nsApps); rep.Complete {
		t.Fatal("unread body on a fresh box left the pass complete")
	}
	wantAliases(t, fresh, "bdq", map[string]string{})
	if got := namespaces(t, fresh); len(got) != 0 {
		t.Errorf("account_namespaces = %v; nothing to keep on a fresh box", got)
	}
}

func TestForeignNamespaceOnFleetBoxIsComplete(t *testing.T) {
	t.Run("foreign name", func(t *testing.T) {
		dir := release.NewDirStore(t.TempDir())
		reg := aliasRegWith(t)
		holdNamespace(t, dir, "cove", "bcd")
		addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
		fleet := withholdStore{dir, map[string]bool{ClaimKey(NamespaceHost("cove", nsApps)): true}}
		if rep := reconcileNS(t, fleet, reg, nsApps); !rep.Complete {
			t.Fatal("a foreign namespace the door withholds left the pass incomplete")
		}
		wantAliases(t, reg, "bdq", map[string]string{})
		if got := namespaces(t, reg); len(got) != 0 {
			t.Errorf("account_namespaces = %v; want empty", got)
		}
	})
	t.Run("reassigned away", func(t *testing.T) {
		dir := release.NewDirStore(t.TempDir())
		reg := aliasRegWith(t)
		holdNamespace(t, dir, "harbour", "bdq")
		addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
		reconcileNS(t, dir, reg, nsApps)
		wantAliases(t, reg, "bdq", map[string]string{"shop.harbour.apps.test": "shop.bdq.apps.test"})
		// The operator removes harbour from bdq and gives it to bcd. bdq's
		// fleet box now gets the door's 404 for the body.
		deleteClaim(t, dir, NamespaceHost("harbour", nsApps))
		holdNamespace(t, dir, "harbour", "bcd")
		fleet := withholdStore{dir, map[string]bool{ClaimKey(NamespaceHost("harbour", nsApps)): true}}
		if rep := reconcileNS(t, fleet, reg, nsApps); !rep.Complete {
			t.Fatal("a name reassigned away left the pass incomplete")
		}
		wantAliases(t, reg, "bdq", map[string]string{})
		if got := namespaces(t, reg); len(got) != 0 {
			t.Errorf("account_namespaces = %v; want harbour dropped", got)
		}
	})
}

func TestDerivedRowStatusSurvivesStamp(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, s, "harbour", "bdq")
	addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
	addPlatformRoute(t, reg, "site.bdq.apps.test", "bdq", "site")
	addPlatformRoute(t, reg, "mail.bdq.apps.test", "bdq", "mail")
	addPlatformRoute(t, reg, "blog.bdq.apps.test", "bdq", "blog")
	if err := reg.SetDNSStatus("shop.bdq.apps.test", "pointing", 100); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetDNSStatus("mail.bdq.apps.test", "elsewhere", 100); err != nil {
		t.Fatal(err)
	}
	// An exact custom-domain alias beside them, the stamp's control.
	putClaim(t, s, Claim{Host: "www.example.com", Account: "bdq", App: "shop", Route: "shop.bdq.apps.test"})
	// An exact claim in the derived shape (Astra I-1, Fable m-1): it wins the
	// name, and its row must be published like a derived one.
	putClaim(t, s, Claim{Host: "blog.harbour.apps.test", Account: "bdq", App: "blog", Route: "blog.bdq.apps.test"})
	reconcileNS(t, s, reg, nsApps)
	status := func() map[string]string {
		out := map[string]string{}
		for k, a := range aliasMap(t, reg) {
			out[k] = a.DNSStatus
		}
		return out
	}
	// Every derived row is "pointing" whatever its twin's stamp: the edges
	// file publishes the twin's route whatever its stamp, and withholds an
	// alias that is not "pointing" (fix round 1 ruling).
	want := map[string]string{
		"shop.harbour.apps.test": "pointing",
		"site.harbour.apps.test": "pointing", // twin unstamped
		"mail.harbour.apps.test": "pointing", // twin "elsewhere"
		"blog.harbour.apps.test": "pointing", // the exact claim's row, fresh this pass
		"www.example.com":        "",
	}
	if got := status(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("first pass dns_status = %v; want %v", got, want)
	}
	gone := Config{AppsDomain: nsApps, EdgeIPs: func() []string { return []string{"203.0.113.7"} },
		Resolve: func(string) ([]string, error) { return nil, &net.DNSError{Err: "no such host", IsNotFound: true} },
		Now:     func() time.Time { return time.Unix(3000, 0) }}
	if err := reg.SetAliasDNSStatus("www.example.com", "pointing", 100); err != nil {
		t.Fatal(err)
	}
	if err := StampHealth(context.Background(), reg, gone, nil); err != nil {
		t.Fatal(err)
	}
	want["www.example.com"] = "" // the control was stamped
	if got := status(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("after a not-found stamp dns_status = %v; want %v", got, want)
	}
	// A derived-shape row found not "pointing" (an exact claim's row from
	// before this fix, a derived row from before it) is repaired by the pass.
	for _, a := range []string{"blog.harbour.apps.test", "mail.harbour.apps.test"} {
		if err := reg.SetAliasDNSStatus(a, "elsewhere", 100); err != nil {
			t.Fatal(err)
		}
	}
	if rep := reconcileNS(t, s, reg, nsApps); !rep.Complete {
		t.Fatal("repair pass incomplete")
	}
	if got := status(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("after the repair pass dns_status = %v; want %v", got, want)
	}
}

// setMaxInstanceAliases lowers the shared per-box cap for one test. No test
// in this package calls t.Parallel, so a package var with a cleanup is safe;
// a test that goes parallel must not use this.
func setMaxInstanceAliases(t *testing.T, n int) {
	t.Helper()
	old := maxInstanceAliases
	maxInstanceAliases = n
	t.Cleanup(func() { maxInstanceAliases = old })
}

func TestNamespaceSharesInstanceCap(t *testing.T) {
	setMaxInstanceAliases(t, 3)
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	putClaim(t, s, Claim{Host: "example.com", Account: "bdq", App: "site"})
	putClaim(t, s, Claim{Host: "*.example.com", Account: "bdq", App: "shop", Instances: true})
	holdNamespace(t, s, "harbour", "bdq")
	addInstance(t, reg, "a1.bdq.apps.test", "a1", "bdq", "shop")
	addInstance(t, reg, "a2.bdq.apps.test", "a2", "bdq", "shop")
	addPlatformRoute(t, reg, "site.bdq.apps.test", "bdq", "site")
	reconcileNS(t, s, reg, nsApps)
	check := func(when string) {
		t.Helper()
		got := aliasMap(t, reg)
		if len(got) != 3 {
			t.Fatalf("%s: aliases = %v; want the shared cap of 3", when, aliasTargets(got))
		}
		for _, name := range []string{"a1.example.com", "a2.example.com", "a1.harbour.apps.test"} {
			if _, ok := got[name]; !ok {
				t.Errorf("%s: %s missing from %v: instance names first, then namespace names in host order", when, name, aliasTargets(got))
			}
		}
	}
	check("healthy listing")
	// The app's instance records cannot be listed (Astra I-2): the catch-all
	// keeps its two names as they are, and they still take the budget, so the
	// namespace pass that follows cannot carry the box past the cap.
	failing := listFailStore{s, instanceRecordsPrefix("bdq", "shop")}
	if rep := reconcileNS(t, failing, reg, nsApps); rep.Complete {
		t.Fatal("a pass that could not list the app's instances reported complete")
	}
	check("instance listing failed")
}

// Kept rows win the budget (Fable m-2): at the cap, a namespace whose body
// did not read keeps its rows, and a newly held name derives none.
func TestNamespaceKeptRowsWinTheCap(t *testing.T) {
	setMaxInstanceAliases(t, 2)
	dir := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, dir, "harbour", "bdq")
	addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
	addPlatformRoute(t, reg, "site.bdq.apps.test", "bdq", "site")
	reconcileNS(t, dir, reg, nsApps)
	wantAliases(t, reg, "bdq", map[string]string{
		"shop.harbour.apps.test": "shop.bdq.apps.test",
		"site.harbour.apps.test": "site.bdq.apps.test",
	})
	// bcd gets a name that sorts first and has a route here; harbour's body
	// stops reading.
	holdNamespace(t, dir, "cove", "bcd")
	addPlatformRoute(t, reg, "app.bcd.apps.test", "bcd", "app")
	unread := getFailStore{dir, ClaimKey(NamespaceHost("harbour", nsApps))}
	if rep := reconcileNS(t, unread, reg, nsApps); rep.Complete {
		t.Fatal("unread body left the pass complete")
	}
	got := aliasMap(t, reg)
	if len(got) != 2 || got["shop.harbour.apps.test"].Host == "" || got["site.harbour.apps.test"].Host == "" {
		t.Fatalf("aliases = %v; want harbour's two kept rows, and cove's name left out at the cap", aliasTargets(got))
	}
}

// Rule 6 under StartupNoRemoval (Fable m-3): the startup pass leaves the
// table as it was, as it leaves the alias rows, and says it is incomplete.
func TestStartupPassKeepsAccountNamespaces(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, s, "harbour", "bdq")
	addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
	reconcileNS(t, s, reg, nsApps)
	deleteClaim(t, s, NamespaceHost("harbour", nsApps))
	rep := &AliasReport{AppsDomain: nsApps, StartupNoRemoval: true}
	if err := ReconcileAliasesReport(context.Background(), s, reg, aliasNow(), map[string]bool{}, &ClaimCache{}, rep); err != nil {
		t.Fatal(err)
	}
	if rep.Complete {
		t.Fatal("a startup pass that left a name it would drop reported complete")
	}
	if got := namespaces(t, reg); got["harbour"] != "bdq" {
		t.Fatalf("account_namespaces = %v; the startup pass must not shrink it", got)
	}
	wantAliases(t, reg, "bdq", map[string]string{"shop.harbour.apps.test": "shop.bdq.apps.test"})
	// The next ordinary pass applies the removal.
	if rep := reconcileNS(t, s, reg, nsApps); !rep.Complete {
		t.Fatal("ordinary pass incomplete")
	}
	if got := namespaces(t, reg); len(got) != 0 {
		t.Fatalf("account_namespaces = %v; want empty after the ordinary pass", got)
	}
}

// The overflow is logged once per process, not once per pass (Fable m-4).
func TestNamespaceCapLoggedOnce(t *testing.T) {
	setMaxInstanceAliases(t, 1)
	namespaceSaid = sync.Map{}
	t.Cleanup(func() { namespaceSaid = sync.Map{} })
	var buf strings.Builder
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, s, "harbour", "bdq")
	addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
	addPlatformRoute(t, reg, "site.bdq.apps.test", "bdq", "site")
	for range 3 {
		reconcileNS(t, s, reg, nsApps)
	}
	if n := strings.Count(buf.String(), "account namespaces: this box is at its cap of 1 derived names"); n != 1 {
		t.Fatalf("cap line logged %d times over 3 passes; want 1:\n%s", n, buf.String())
	}
	if got := aliasMap(t, reg); len(got) != 1 {
		t.Fatalf("aliases = %v; want the cap of 1", aliasTargets(got))
	}
}

// StampHealth without the held names (Fable m-5, controller ruling): it logs,
// leaves DNS alone on aliases two or more labels under the apps domain, and
// stamps every other alias, every route and all TLS expiry.
func TestStampHealthWithoutNamespaceTable(t *testing.T) {
	e := newAliasEnv(t)
	addPlatformRoute(t, e.reg, "shop.bdq.apps.test", "bdq", "shop")
	for _, a := range []registry.RouteAlias{
		{Alias: "shop.harbour.apps.test", Host: "shop.bdq.apps.test", Account: "bdq", App: "shop", DNSStatus: "pointing"},
		{Alias: "www.example.com", Host: "shop.bdq.apps.test", Account: "bdq", App: "shop", DNSStatus: "pointing"},
	} {
		if err := e.reg.UpsertAlias(a); err != nil {
			t.Fatal(err)
		}
		if err := e.reg.SetAliasCertExpiresAt(a.Alias, 123); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.reg.SetDNSStatus("shop.bdq.apps.test", "pointing", 100); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", e.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE account_namespaces"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := e.reg.ListAccountNamespaces(); err == nil {
		t.Fatal("setup: the held names still read")
	}
	var buf strings.Builder
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	cfg := Config{AppsDomain: nsApps, AcmeDir: t.TempDir(), EdgeIPs: func() []string { return []string{"203.0.113.7"} },
		Resolve: func(string) ([]string, error) { return nil, &net.DNSError{Err: "no such host", IsNotFound: true} },
		Now:     func() time.Time { return time.Unix(3000, 0) }}
	if err := StampHealth(context.Background(), e.reg, cfg, nil); err != nil {
		t.Fatalf("StampHealth = %v; a table read failure must not stop the pass", err)
	}
	if !strings.Contains(buf.String(), "list account namespaces") {
		t.Errorf("the read failure was not logged:\n%s", buf.String())
	}
	got := aliasMap(t, e.reg)
	if a := got["shop.harbour.apps.test"]; a.DNSStatus != "pointing" || a.CertExpiresAt != 0 {
		t.Errorf("under the apps domain: %+v; want DNS left at pointing, TLS stamped (0, no cert)", a)
	}
	if a := got["www.example.com"]; a.DNSStatus != "" || a.CertExpiresAt != 0 {
		t.Errorf("custom name: %+v; want DNS stamped \"\" and TLS stamped", a)
	}
	if rt, err := e.reg.Get("shop.bdq.apps.test"); err != nil || rt.DNSStatus != "" {
		t.Errorf("route = %+v, %v; want stamped \"\"", rt, err)
	}
}

func TestCanaryHostIsMirrored(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, s, "harbour", "bdq")
	addPlatformRoute(t, reg, "c1.shop.bdq.apps.test", "bdq", "shop")
	if rep := reconcileNS(t, s, reg, nsApps); !rep.Complete {
		t.Fatal("pass incomplete")
	}
	wantAliases(t, reg, "bdq", map[string]string{"c1.shop.harbour.apps.test": "c1.shop.bdq.apps.test"})
}

// An exact claim in the derived shape under a name kept because its
// namespace body did not read (Astra re-review, fix round 2): the table keeps
// the name, so StampHealth skips the claim's row, and the pass must still
// make it "pointing" while the read fails.
func TestExactClaimUnderKeptNameIsPointing(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	holdNamespace(t, dir, "harbour", "bdq")
	addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
	reconcileNS(t, dir, reg, nsApps)
	// A new route and bdq's exact claim on its derived-shape name arrive
	// while harbour's body stops reading.
	addPlatformRoute(t, reg, "blog.bdq.apps.test", "bdq", "blog")
	putClaim(t, dir, Claim{Host: "blog.harbour.apps.test", Account: "bdq", App: "blog", Route: "blog.bdq.apps.test"})
	unread := getFailStore{dir, ClaimKey(NamespaceHost("harbour", nsApps))}
	if rep := reconcileNS(t, unread, reg, nsApps); rep.Complete {
		t.Fatal("unread body left the pass complete")
	}
	if got := namespaces(t, reg); got["harbour"] != "bdq" {
		t.Fatalf("account_namespaces = %v; want harbour kept", got)
	}
	got := aliasMap(t, reg)
	if a := got["blog.harbour.apps.test"]; a.Host != "blog.bdq.apps.test" || a.DNSStatus != "pointing" {
		t.Fatalf("exact claim row = %+v; want -> blog.bdq.apps.test, pointing", a)
	}
	if a := got["shop.harbour.apps.test"]; a.DNSStatus != "pointing" {
		t.Fatalf("kept row = %+v; want pointing", a)
	}
}

// TestNamespaceClaimOnRefusedLabelDerivesNothing (Task 5 round 1): a
// namespace claim written straight to the bucket at *.bdq.apps.test or
// *.www.apps.test, held by bcd, derives no alias and records no name: bcd's
// apps never answer inside bdq's sqid namespace or under a platform label.
func TestNamespaceClaimOnRefusedLabelDerivesNothing(t *testing.T) {
	for _, label := range []string{"bdq", "www"} {
		t.Run(label, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			reg := aliasRegWith(t)
			// AttachAccountNamespace checks shape only, as a direct write would.
			holdNamespace(t, s, label, "bcd")
			addInstance(t, reg, "shop.bcd.apps.test", "shop", "bcd", "shop")
			addPlatformRoute(t, reg, "site.bcd.apps.test", "bcd", "site")
			if rep := reconcileNS(t, s, reg, nsApps); !rep.Complete {
				t.Fatal("pass incomplete")
			}
			if got := aliasMap(t, reg); len(got) != 0 {
				t.Errorf("aliases = %v; want none", aliasTargets(got))
			}
			if got := namespaces(t, reg); len(got) != 0 {
				t.Errorf("account_namespaces = %v; want none", got)
			}
		})
	}
}

// #1091 Task 3 (D4): on a region HA group member the HA route is a local
// registry row (Provisioned, HA) and the HA ingress projection names it too.
// With the apps domain set and the account's name held, the member's alias
// pass writes the derived <prefix>.<name>.<apps> row on that route's host,
// "pointing" by the pass itself (no DNS stamp is involved: members never
// arm the domains loop), and also records the name in the HA ingress alias
// projection, so the member's edge and every fixed box agree on it.
func TestNamespaceAliasForLocalHARoute(t *testing.T) {
	const apps = "apps.example.test"
	sq := Sqid(2)
	host := "a." + sq + "." + apps
	derived := "a.shopname." + apps
	s := release.NewDirStore(t.TempDir())
	if _, created, err := AttachAccountNamespace(context.Background(), s, "shopname", apps, sq, "2026-12-11T00:00:00Z", "ops@example.test"); err != nil || !created {
		t.Fatalf("hold shopname: created=%v err=%v", created, err)
	}
	reg := aliasRegWith(t, registry.Route{Host: host, Slug: "a", App: "a", Account: sq, Kind: "instance", Status: "ready", Pool: "ha"})
	if err := reg.SetProvisioned(host, true); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetHA(host); err != nil {
		t.Fatal(err)
	}
	rt, err := reg.Get(host)
	if err != nil || rt == nil || !rt.Provisioned || !rt.HA {
		t.Fatalf("setup: route = %+v, %v; want a provisioned HA route", rt, err)
	}
	rep := &AliasReport{AppsDomain: apps, HAIngressRoutes: map[string]registry.Route{host: *rt}}
	if err := ReconcileAliasesReport(context.Background(), s, reg, aliasNow(), map[string]bool{}, &ClaimCache{}, rep); err != nil {
		t.Fatal(err)
	}
	if !rep.Complete {
		t.Fatal("pass incomplete")
	}
	a, ok := aliasMap(t, reg)[derived]
	if !ok {
		t.Fatalf("no derived row %s; rows %v", derived, aliasTargets(aliasMap(t, reg)))
	}
	if a.Host != host || a.Account != sq || a.App != "a" {
		t.Errorf("derived row = %+v; want -> %s owned by %s/a", a, host, sq)
	}
	if a.DNSStatus != "pointing" {
		t.Errorf("derived row dns_status = %q; want pointing", a.DNSStatus)
	}
	if got, ok := rep.AliasIngress[derived]; !ok || got != *rt {
		t.Errorf("AliasIngress[%s] = %+v (present %v); want the HA route %+v", derived, got, ok, *rt)
	}
	if got := namespaces(t, reg); fmt.Sprint(got) != fmt.Sprint(map[string]string{"shopname": sq}) {
		t.Errorf("account_namespaces = %v; want shopname:%s", got, sq)
	}

	// Without the apps domain nothing is derived, in either place.
	reg2 := aliasRegWith(t, *rt)
	rep2 := &AliasReport{AppsDomain: "", HAIngressRoutes: map[string]registry.Route{host: *rt}}
	if err := ReconcileAliasesReport(context.Background(), s, reg2, aliasNow(), map[string]bool{}, &ClaimCache{}, rep2); err != nil {
		t.Fatal(err)
	}
	if _, ok := aliasMap(t, reg2)[derived]; ok {
		t.Error("no apps domain: derived row written")
	}
	if _, ok := rep2.AliasIngress[derived]; ok {
		t.Error("no apps domain: derived name in AliasIngress")
	}
}
