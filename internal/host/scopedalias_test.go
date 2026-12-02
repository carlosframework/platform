package host

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// #1653: an instance create moves the change index before the console's
// serial bump lands, so the scoped pass mints the route and the full pass
// waits out fastFullClamp behind it. The scoped pass that minted the route
// derives its instance catch-all name in the same pass, and hands it to the
// early stamp; a scoped pass that minted nothing reads no claim and no edges
// file, as before.
func TestScopedPassDerivesCatchallNameForMintedRoute(t *testing.T) {
	w := newCIWorld(t)
	armView(t, w.live)
	rcfg := ciReconcileConfig(t)
	reg := restartTestRegistry(t)
	legs := &passLegs{store: w.live, reg: reg, optDir: t.TempDir(), dd: t.TempDir(),
		cfg: func() provision.ReconcileConfig { return rcfg }}
	ctx := context.Background()
	for _, c := range []domains.Claim{
		{Schema: 1, Host: "patrix.site", Account: w.acct, App: "shop"},
		{Schema: 1, Host: "*.patrix.site", Account: w.acct, App: "shop", Instances: true},
	} {
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.live.Put(ctx, domains.ClaimKey(c.Host), b, ""); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { domainStampWatch.settled([]string{"shop.patrix.site", "relcheck.patrix.site"}) })
	legs.full(ctx)
	if a := aliasNamed(t, reg, "shop.patrix.site"); a == nil || a.Host != "shop.example.com" {
		t.Fatalf("fixture: the full pass derived %+v for shop", a)
	}

	// The create: the record lands and moves shop's scope; the serial has
	// not moved yet, so the tick runs the scoped pass.
	w.record(t, "shop", "relcheck.example.com")
	w.live.reset()
	legs.scoped(ctx, []string{w.scope("shop")})
	if rt, err := reg.Get("relcheck.example.com"); err != nil || rt == nil || !rt.Provisioned {
		t.Fatalf("the scoped pass did not mint the new route: %+v %v", rt, err)
	}
	a := aliasNamed(t, reg, "relcheck.patrix.site")
	if a == nil || a.Host != "relcheck.example.com" || a.Account != w.acct || a.App != "shop" {
		t.Fatalf("the scoped pass that minted relcheck derived %+v, want relcheck.patrix.site on its route", a)
	}
	if a.DNSCheckedAt != 0 {
		t.Fatalf("fixture: the new name was stamped already: %+v", a)
	}
	domainStampWatch.mu.Lock()
	_, watched := domainStampWatch.since["relcheck.patrix.site"]
	domainStampWatch.mu.Unlock()
	if !watched {
		t.Fatal("the new name was not handed to the early stamp")
	}
	if n := w.live.count("ListMod", "domains/"); n == 0 {
		t.Fatalf("the alias leg did not run in the scoped pass: %v", w.live.got())
	}

	// A scoped pass that mints nothing keeps out of the box-wide legs.
	if err := appconfig.SetEnv(ctx, w.live, w.acct, "shop", map[string]string{"APP": "shop2"}); err != nil {
		t.Fatal(err)
	}
	w.live.reset()
	legs.scoped(ctx, []string{w.scope("shop")})
	for _, c := range w.live.got() {
		if _, key, _ := strings.Cut(c, " "); strings.HasPrefix(key, "domains/") || strings.HasPrefix(key, "control/edges") {
			t.Fatalf("a scoped pass that minted nothing ran the alias leg: read %s", c)
		}
	}
}

// Astra's round 1 on #1653: the scoped pass's alias run adds and never
// removes. With a parent claim's body unreadable, an ordinary pass deletes
// the instance names that parent lends (it is incomplete, and removes
// anyway); the scoped pass that gained a route still derives the new name,
// leaves those names alone, keeps a regional binding whose claim left the
// listing (Astra's round 2), and leaves the HA ingress projection and the
// domain confirmed time as the last pass left them.
func TestScopedPassAliasRunRemovesNothing(t *testing.T) {
	w := newCIWorld(t)
	armView(t, w.live)
	rcfg := ciReconcileConfig(t)
	reg := restartTestRegistry(t)
	legs := &passLegs{store: w.live, reg: reg, optDir: t.TempDir(), dd: t.TempDir(),
		cfg: func() provision.ReconcileConfig { return rcfg }}
	ctx := context.Background()
	put := func(key string, body []byte) {
		t.Helper()
		if _, err := w.live.Put(ctx, key, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []domains.Claim{
		{Schema: 1, Host: "patrix.site", Account: w.acct, App: "shop"},
		{Schema: 1, Host: "*.patrix.site", Account: w.acct, App: "shop", Instances: true},
		{Schema: 1, Host: "cafe.site", Account: w.acct, App: "cafe"},
		{Schema: 1, Host: "*.cafe.site", Account: w.acct, App: "cafe", Instances: true},
	} {
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		put(domains.ClaimKey(c.Host), b)
	}
	// A regional claim (#447) bound to shop's route in this box's region
	// (""): its regional_domains row is the binding Astra's round 2 found
	// the adding run could drop.
	regional := domains.Claim{Schema: 2, Host: "shop.regional.test", Account: w.acct, App: "shop",
		Route: "shop.example.com", CreatedAt: "2026-10-29T00:00:00Z", CreatedBy: "owner@example.com",
		Placements: []domains.Placement{{Region: "", Host: "shop.example.com"}}}
	if changed, err := domains.SetClaimPlacements(ctx, w.live, regional, nil, ""); err != nil || !changed {
		t.Fatalf("fixture: regional claim: changed=%v err=%v", changed, err)
	}
	t.Cleanup(func() {
		domainStampWatch.settled([]string{"shop.patrix.site", "cafe.cafe.site", "relcheck.patrix.site"})
	})
	legs.full(ctx)
	regionalRows := func() int {
		t.Helper()
		rows, err := reg.ListRegional()
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range rows {
			if r.Host == "shop.regional.test" {
				n++
			}
		}
		return n
	}
	if regionalRows() != 1 {
		t.Fatal("fixture: the full pass derived no regional binding")
	}
	for name, host := range map[string]string{"shop.patrix.site": "shop.example.com", "cafe.cafe.site": "cafe.example.com"} {
		if a := aliasNamed(t, reg, name); a == nil || a.Host != host {
			t.Fatalf("fixture: the full pass derived %+v for %s", a, name)
		}
	}

	// The cafe parent's body stops reading; the scoped pass's run must not
	// take that for the parent having gone.
	_, etag, err := w.live.Get(ctx, domains.ClaimKey("cafe.site"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.live.Put(ctx, domains.ClaimKey("cafe.site"), []byte("{not json"), etag); err != nil {
		t.Fatal(err)
	}
	// And the regional claim leaves the listing.
	if err := w.live.Delete(ctx, domains.ClaimKey("shop.regional.test")); err != nil {
		t.Fatal(err)
	}
	oldAliases, oldRegional := boxHAIngress.aliases.Load(), boxHAIngress.regional.Load()
	t.Cleanup(func() {
		boxHAIngress.aliases.Store(oldAliases)
		boxHAIngress.regional.Store(oldRegional)
	})
	published := map[string]registry.Route{"ha.cafe.site": {Host: "cafe.example.com", Account: w.acct, App: "cafe"}}
	publishedRegional := map[string]registry.RegionalDomain{"eu.cafe.site": {Host: "eu.cafe.site", Target: "cafe.example.com"}}
	boxHAIngress.aliases.Store(&published)
	boxHAIngress.regional.Store(&publishedRegional)
	domainAt := func() (time.Time, bool) {
		boxAssetAuthority.mu.Lock()
		defer boxAssetAuthority.mu.Unlock()
		return boxAssetAuthority.domain, boxAssetAuthority.domainOK
	}
	beforeAt, beforeOK := domainAt()

	w.record(t, "shop", "relcheck.example.com")
	legs.scoped(ctx, []string{w.scope("shop")})
	if a := aliasNamed(t, reg, "relcheck.patrix.site"); a == nil || a.Host != "relcheck.example.com" {
		t.Fatalf("the scoped pass did not derive the new name: %+v", a)
	}
	if a := aliasNamed(t, reg, "cafe.cafe.site"); a == nil || a.Host != "cafe.example.com" {
		t.Fatalf("the scoped pass removed cafe.cafe.site over an unreadable parent claim: %+v", a)
	}
	if a := aliasNamed(t, reg, "shop.patrix.site"); a == nil {
		t.Fatal("the scoped pass removed shop.patrix.site")
	}
	if regionalRows() != 1 {
		t.Fatal("the scoped pass removed a regional binding whose claim left the listing")
	}
	if got := boxHAIngress.aliases.Load(); got != &published {
		t.Fatalf("an incomplete scoped alias run republished the HA ingress aliases: %v", *got)
	}
	if got := boxHAIngress.regional.Load(); got != &publishedRegional {
		t.Fatalf("an incomplete scoped alias run republished the HA ingress regional names: %v", *got)
	}
	if at, ok := domainAt(); at != beforeAt || ok != beforeOK {
		t.Fatalf("an incomplete scoped alias run moved the domain confirmed time: %v %v, was %v %v", at, ok, beforeAt, beforeOK)
	}

	// The ordinary pass, for contrast: the removal this run held back.
	legs.full(ctx)
	if a := aliasNamed(t, reg, "cafe.cafe.site"); a != nil {
		t.Fatalf("fixture: the full pass kept %+v; the scoped pass's restraint is untested", a)
	}
	if regionalRows() != 0 {
		t.Fatal("fixture: the full pass kept the regional binding; the scoped pass's restraint is untested")
	}
}

// Only a row the alias pass derives from counts as gained: a sidecar, a
// replica or an unprovisioned row does not, and neither does a registry
// that could not be listed before the reconcile.
func TestGainedAliasSource(t *testing.T) {
	t.Parallel()
	reg := restartTestRegistry(t)
	put := func(rt registry.Route) {
		t.Helper()
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	put(registry.Route{Host: "a.example.com", Kind: "service", Addr: "127.0.0.1:1", Provisioned: true})
	before := aliasSources(reg)
	if len(before) != 1 || !before["a.example.com"] {
		t.Fatalf("aliasSources = %v, want a.example.com alone", before)
	}
	if gainedAliasSource(before, reg) {
		t.Fatal("gained a source with nothing new")
	}
	put(registry.Route{Host: "hand.example.com", Kind: "service", Addr: "127.0.0.1:2"})
	put(registry.Route{Host: "rep.example.com", Kind: "service", Addr: "127.0.0.1:3", Provisioned: true, Replica: true})
	put(registry.Route{Host: "side.example.com", Kind: "sidecar", Provisioned: true})
	if gainedAliasSource(before, reg) {
		t.Fatalf("a hand-added, replica or sidecar row counted as a source: %v", aliasSources(reg))
	}
	if gainedAliasSource(nil, reg) {
		t.Fatal("an unknown before counted as gained")
	}
	put(registry.Route{Host: "new.example.com", Kind: "service", Addr: "127.0.0.1:4", Provisioned: true})
	if !gainedAliasSource(before, reg) {
		t.Fatal("a minted route was not a gained source")
	}
}

func aliasNamed(t *testing.T, reg *registry.Registry, name string) *registry.RouteAlias {
	t.Helper()
	aliases, err := reg.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	for i := range aliases {
		if aliases[i].Alias == name {
			return &aliases[i]
		}
	}
	return nil
}
