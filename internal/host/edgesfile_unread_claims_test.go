package host

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// slowClaimStore lists every claim, but a GET of a claim in slow blocks
// until the caller's deadline, the way annie's claim reads did under the
// startup HA ingress deadline on 2026-11-07.
type slowClaimStore struct {
	*release.DirStore
	slow map[string]bool
}

func (s slowClaimStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.slow[key] {
		<-ctx.Done()
		return nil, "", ctx.Err()
	}
	return s.DirStore.Get(ctx, key)
}

func putStartupClaim(t *testing.T, s release.Store, c domains.Claim) {
	t.Helper()
	c.Schema = 1
	c.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	body, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), domains.ClaimKey(c.Host), body, ""); err != nil {
		t.Fatal(err)
	}
}

// TestStartupAliasPassRemovesNothing is the production-wired witness for
// the 2026-11-07 flagship shrink. The startup alias pass (aliasPassReportingComplete
// with startup set, as runHAIngressStartup runs it) over a cold claim cache, with some claim
// reads blocking past the startup deadline, must leave every alias row
// exactly as it was (plain, catch-all and instance names, DNS stamps
// included) and report incomplete. The ordinary pass on a healthy store
// then removes exactly the one row whose claim left the listing, so the
// startup flag did not leak into it.
func TestStartupAliasPassRemovesNothing(t *testing.T) {
	aliasClaimCache.Reset()
	oldAuthority := boxAssetAuthority
	boxAssetAuthority = newAssetAuthority(nil)
	t.Cleanup(func() {
		aliasClaimCache.Reset()
		boxAssetAuthority = oldAuthority
	})
	t.Setenv("CARLOS_REGION_HA", "")
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	for _, rt := range []registry.Route{
		{Host: "shop.example.com", Account: "abc", App: "shop", Kind: "instance", Status: "ready"},
		{Host: "acme.abc.carlos.example.net", Slug: "acme", Account: "abc", App: "shop", Kind: "instance", Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.SetProvisioned("acme.abc.carlos.example.net", true); err != nil {
		t.Fatal(err)
	}
	for _, c := range []domains.Claim{
		{Host: "www.example.org", Account: "abc", App: "shop", Route: "shop.example.com"},
		{Host: "gone.example.org", Account: "abc", App: "shop", Route: "shop.example.com"},
		{Host: "wild.example.org", Account: "abc", App: "shop", Route: "shop.example.com", Wildcard: true, Catchall: true},
		{Host: "example.net", Account: "abc", App: "shop-site"},
		{Host: "*.example.net", Account: "abc", App: "shop", Instances: true},
	} {
		putStartupClaim(t, store, c)
	}

	if ok, err := aliasPassReportingComplete(ctx, store, reg, &aliasClaimCache, boxAssetAuthority, "", false); err != nil || !ok {
		t.Fatalf("setup pass: complete=%v err=%v", ok, err)
	}
	for _, a := range []string{"www.example.org", "gone.example.org", "wild.example.org", "*.wild.example.org", "acme.example.net"} {
		if err := reg.SetAliasDNSStatus(a, "pointing", time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
	}
	before, err := reg.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 5 {
		t.Fatalf("setup: want three plain, a catch-all and an instance row, have %+v", before)
	}
	wildBefore, err := reg.ListWildcardDomains()
	if err != nil {
		t.Fatal(err)
	}

	// Restart: cold cache, the claims that derived every row blocked past
	// the startup deadline.
	aliasClaimCache.Reset()
	slow := slowClaimStore{store, map[string]bool{
		domains.ClaimKey("www.example.org"):  true,
		domains.ClaimKey("gone.example.org"): true,
		domains.ClaimKey("wild.example.org"): true,
		domains.ClaimKey("*.example.net"):    true,
	}}
	attempt, cancel := context.WithTimeout(ctx, haIngressStartupAttempt)
	ok, _ := aliasPassReportingComplete(attempt, slow, reg, &aliasClaimCache, boxAssetAuthority, "", true)
	cancel()
	if ok {
		t.Fatal("a startup pass whose claim reads timed out reported complete")
	}
	after, err := reg.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("the startup pass changed route_aliases:\nbefore %+v\nafter  %+v", before, after)
	}
	wildAfter, err := reg.ListWildcardDomains()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(wildBefore, wildAfter) {
		t.Fatalf("the startup pass changed wildcard_domains: %+v -> %+v", wildBefore, wildAfter)
	}

	// The ordinary pass, healthy store, one claim detached: that row alone goes.
	if err := store.Delete(ctx, domains.ClaimKey("gone.example.org")); err != nil {
		t.Fatal(err)
	}
	if ok, err := aliasPassReportingComplete(ctx, store, reg, &aliasClaimCache, boxAssetAuthority, "", false); err != nil || !ok {
		t.Fatalf("ordinary pass: complete=%v err=%v", ok, err)
	}
	final, err := reg.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	var want []registry.RouteAlias
	for _, a := range before {
		if a.Alias != "gone.example.org" {
			want = append(want, a)
		}
	}
	if !reflect.DeepEqual(want, final) {
		t.Fatalf("the ordinary pass must remove exactly gone.example.org:\nwant %+v\nhave %+v", want, final)
	}
}

// TestStartupUsesTheNoRemovalPass pins the wiring: runHAIngressStartup's
// alias pass has startup set, the ordinary pass does not, and the flag
// reaches the report only through aliasPassRules.noRemoval. The one other
// no-removal pass is the scoped pass's adding run (aliasPassAdding, #1653),
// which also keeps the last publication when incomplete, and only the
// scoped pass runs it.
func TestStartupUsesTheNoRemovalPass(t *testing.T) {
	src, err := readHostSource("haingress.go")
	if err != nil {
		t.Fatal(err)
	}
	body := src[strings.Index(src, "func runHAIngressStartup("):]
	body = body[:strings.Index(body, "\n}\n")]
	if strings.Count(body, "aliasPassReportingComplete(") != 1 || !strings.Contains(body, "provisionTickConfig(os.Getenv).Region, true)") {
		t.Fatal("runHAIngressStartup must run the alias pass with startup set, and only that")
	}
	agent, err := readHostSource("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	core, err := readHostSource("aliaspass.go")
	if err != nil {
		t.Fatal(err)
	}
	agent += core
	if strings.Count(agent, "StartupNoRemoval:") != 1 || strings.Count(agent, "StartupNoRemoval: rules.noRemoval") != 1 ||
		!strings.Contains(agent, "aliasPassReportingComplete(ctx, store, reg, cache, auth, region, false)") {
		t.Fatal("StartupNoRemoval must be set only through aliasPassRules.noRemoval, and the ordinary pass must pass false")
	}
	if strings.Count(agent, "aliasPassRules{") != 2 || strings.Count(agent, "aliasPassRules{noRemoval: startup}") != 1 ||
		strings.Count(agent, "aliasPassRules{noRemoval: true, keepPublished: true}") != 1 {
		t.Fatal("aliasPassRules must be built only by the startup/ordinary wrapper (noRemoval: startup) and aliasPassAdding")
	}
	ci, err := readHostSource("changeindex.go")
	if err != nil {
		t.Fatal(err)
	}
	at := strings.Index(ci, "pass = aliasPassAdding")
	if at < 0 || strings.Count(ci, "pass = aliasPassAdding") != 1 {
		t.Fatal("the scoped pass no longer runs aliasPassAdding")
	}
	guard := ci[:at]
	guard = guard[strings.LastIndex(guard, "\n\t\tif "):]
	if !strings.HasPrefix(guard, "\n\t\tif keep != nil {") || strings.Contains(guard, "}") {
		t.Fatal("only the scoped pass (keep != nil) may run aliasPassAdding")
	}
	if strings.Count(agent, "aliasPassAdding(") != 1 || strings.Contains(src, "aliasPassAdding") {
		t.Fatal("aliasPassAdding is the scoped pass's alone")
	}
}

func readHostSource(name string) (string, error) {
	b, err := os.ReadFile(name)
	return string(b), err
}
