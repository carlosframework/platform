package domains_test

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// A permanent delete can come before the pass has removed the app's routes.
// What it leaves behind stays in the customer's own account, whoever else has
// an app of that name, and is there for their next app of that name.
func TestALeftoverAddressStaysWithItsAccount(t *testing.T) {
	s, reg := dirStore(t), regWith(t)
	mine, other := writeAccountManifest(t, s, 793481920157, "Mine"), writeAccountManifest(t, s, 793481920158, "Other")
	apex, custom := "shop."+mine+".oncarlos.test", "shop.example.com"
	for _, rt := range []registry.Route{
		{Host: custom, Kind: "static", App: "shop", Account: mine, Status: "ready", Channel: "stable"},
		{Host: apex, Kind: "static", App: "shop", Account: mine, Status: "ready", Channel: "stable", Platform: true},
		{Host: "other.example.com", Kind: "static", App: "shop", Account: other, Status: "ready", Channel: "stable"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string) {
		t.Helper()
		if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
			t.Fatal(err)
		}
		for host, want := range map[string]string{custom: mine, apex: mine, "other.example.com": other} {
			if rt, err := reg.Get(host); err != nil || rt == nil || rt.Account != want {
				got := "gone"
				if rt != nil {
					got = rt.Account
				}
				t.Errorf("%s: %s is in %s (%v), want %s", when, host, got, err, want)
			}
		}
	}
	// The app's files and its marker are gone; the routes aren't.
	check("nobody has the name")
	putKey(t, s, "apps/"+other+"/shop/channels/stable.json")
	check("another account ships the name")
	putKey(t, s, "apps/"+mine+"/shop/channels/stable.json")
	check("made again in the same account")
	if err := release.TrashApp(ctx, s, other, "shop", "owner@example.com", time.Unix(1753900000, 0)); err != nil {
		t.Fatal(err)
	}
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{custom, apex} {
		if rt, err := reg.Get(host); err != nil || rt == nil {
			t.Errorf("the other account's trash took %s (%v)", host, err)
		}
	}
	if rt, _ := reg.Get("other.example.com"); rt != nil {
		t.Errorf("the other account's own route is still there: %+v", rt)
	}
}
