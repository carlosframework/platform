package host

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// #338 follow-up, Astra r1 P2s: the edges file and the asset policy read
// platform aliases by the edge's own rule (edge.PlatformAliasFold). A
// served alias publishes its instance's asset block, naming the instance
// as its primary, as the edge's folded entry does; a refused alias
// (another account's socket, or an instance that is not ready) is neither
// advertised nor given assets, so no other edge forwards to it or orders a
// certificate for it.
func TestPlatformAliasPublicationFollowsTheEdgesRule(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	const inst = "shop-a.abc.example.com"
	w.instance(inst, assetGen1, "v1")
	sock := "/run/carlos/" + inst + ".sock"
	for _, rt := range []registry.Route{
		// The alias row carries a build and generation of its own, so a hostname
		// attached to it would be given one if it resolved to this row.
		{Host: "shop.abc.example.com", Kind: "instance", Account: "abc", App: "shop", Platform: true, Status: "ready", Socket: sock, AssetGen: assetGen1, Version: "v1"},
		{Host: "shop.xyz.example.com", Kind: "instance", Account: "xyz", App: "shop", Platform: true, Status: "ready", Socket: sock},
	} {
		if err := w.reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	w.confirm()
	hosts := w.hosts()
	wantAssets(t, hosts, "shop.abc.example.com", []string{"/assets/"}, assetGen1, assetT0)
	if got := hosts["shop.abc.example.com"].Assets.Primary; got != inst {
		t.Errorf("alias published primary %q, want %s", got, inst)
	}
	if got, ok := w.policy.For("shop.abc.example.com"); !ok || got.Primary != inst || got.Gen != assetGen1 {
		t.Errorf("For(alias) = %+v %v, want the instance's block", got, ok)
	}
	if _, ok := hosts["shop.xyz.example.com"]; ok {
		t.Error("another account's alias on the socket was advertised")
	}
	if _, ok := w.policy.For("shop.xyz.example.com"); ok {
		t.Error("another account's alias was given assets")
	}
	// A hostname attached to the platform alias is refused, not cached
	// through it (Astra r2 P2, refused up front).
	if err := w.reg.UpsertAlias(registry.RouteAlias{Alias: "www.shop.example", Host: "shop.abc.example.com", Account: "abc", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := w.reg.SetAliasDNSStatus("www.shop.example", "pointing", assetT0.Unix()); err != nil {
		t.Fatal(err)
	}
	hosts = w.hosts()
	wantNoAssets(t, hosts, "www.shop.example")
	if _, ok := w.policy.For("www.shop.example"); ok {
		t.Error("a hostname attached to a platform alias was given assets")
	}

	// The instance leaves ready: its alias stops being advertised with it.
	if err := w.reg.SetStatus(inst, "moving"); err != nil {
		t.Fatal(err)
	}
	hosts = w.hosts()
	if _, ok := hosts["shop.abc.example.com"]; ok {
		t.Error("the alias of a moving instance is still advertised")
	}
}
