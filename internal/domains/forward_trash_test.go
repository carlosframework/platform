package domains_test

// Fleet public routes, Task 7 (spec §4.3, §4.11, §4.15): the domains pass
// never removes a forward row and never mints from one. A trashed fleet
// app's forward row is retired by the hub's forward phase alone, under its
// whole-scan, fresh-store and production rules (preflight 1.9); the trash
// loop here keeps it. A live forward row has no socket, no address and no
// static channel, so no platform name is minted from it.
//
// Account: domains.Sqid(7) ("bah"), a valid non-ops sqid.

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fwdRow is an inert forward row of app on fleet home for acct.
func fwdRow(host, app, acct string) registry.Route {
	return registry.Route{Host: host, Kind: registry.KindForward, Slug: app, App: app,
		Account: acct, Region: registry.PlacementTarget("home"), Channel: "production"}
}

func putFwd(t *testing.T, reg *registry.Registry, rt registry.Route) {
	t.Helper()
	if err := reg.PutForward(rt); err != nil {
		t.Fatalf("PutForward(%s): %v", rt.Host, err)
	}
}

// captureLog sends the standard logger to a buffer for the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

// TestDomainsTrashLoopKeepsForwardRows: shop (a forward row) and blog (an
// instance row) are both trashed. After Reconcile blog's row is gone and
// shop's forward row is exactly as it was: the trash loop skips it before
// DeleteIfUnchanged, and leaves it to the forward phase.
func TestDomainsTrashLoopKeepsForwardRows(t *testing.T) {
	s := dirStore(t)
	acct := writeAccountManifest(t, s, 7, "Bah")
	reg := regWith(t, registry.Route{Host: "blog.example.com", Kind: "instance", App: "blog",
		Account: acct, Status: "ready", Addr: "127.0.0.1:9000"})
	putFwd(t, reg, fwdRow("shop.example.com", "shop", acct))
	before := mustGet(t, reg, "shop.example.com")
	for _, app := range []string{"shop", "blog"} {
		putKey(t, s, "apps/"+acct+"/"+app+"/channels/stable.json")
		if err := release.TrashApp(ctx, s, acct, app, "owner@example.com", time.Unix(1753900000, 0)); err != nil {
			t.Fatal(err)
		}
	}
	logged := captureLog(t)

	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	if got := routesFor(t, reg, "blog"); len(got) != 0 {
		t.Errorf("trashed blog still routed: %+v", got)
	}
	after := mustGet(t, reg, "shop.example.com")
	if !after.InertForward() || *after != *before {
		t.Errorf("shop's forward row changed:\nbefore %+v\nafter  %+v", *before, *after)
	}
	if strings.Contains(logged.String(), "shop.example.com") {
		t.Errorf("the trash loop acted on the forward row:\n%s", logged)
	}
}

// TestDomainsMintsNoPlatformNameFromALiveForwardRow: apps domain
// example.com, account bah materialized, a live forward row for shop and
// shop's canary channel pointer present. Reconcile mints no platform name
// and no canary host for shop, and does not try to (no log line about
// minting shop: firstReadyUpstream never picks the forward row, spec
// §4.11). The positive control in the same pass: blog, an instance with an
// address, gets its apex, so the route count grows by that one row only.
func TestDomainsMintsNoPlatformNameFromALiveForwardRow(t *testing.T) {
	s := dirStore(t)
	acct := writeAccountManifest(t, s, 7, "Bah")
	reg := regWith(t, registry.Route{Host: "blog.example.org", Kind: "instance", App: "blog",
		Account: acct, Status: "ready", Addr: "127.0.0.1:9000"})
	putFwd(t, reg, fwdRow("shop-1.bah.example.com", "shop", acct))
	putKey(t, s, "apps/"+acct+"/blog/channels/stable.json")
	putKey(t, s, "apps/"+acct+"/shop/channels/production.json")
	putKey(t, s, "apps/"+acct+"/shop/channels/canary/x.json")
	before := routeCount(t, reg)
	shopBefore := routesFor(t, reg, "shop")
	c := cfg(t)
	c.AppsDomain = "example.com"
	logged := captureLog(t)

	if err := domains.Reconcile(ctx, s, reg, c); err != nil {
		t.Fatal(err)
	}

	shopAfter := routesFor(t, reg, "shop")
	if len(shopAfter) != 1 || shopAfter[0] != shopBefore[0] {
		t.Errorf("shop's rows changed:\nbefore %+v\nafter  %+v", shopBefore, shopAfter)
	}
	for _, rt := range shopAfter {
		if rt.Platform {
			t.Errorf("a platform row for shop: %+v", rt)
		}
	}
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, "mint") && strings.Contains(line, "shop") {
			t.Errorf("the pass tried to mint from the forward row: %s", line)
		}
	}
	apex := mustGet(t, reg, "blog."+acct+".example.com")
	if !apex.Platform || apex.Addr != "127.0.0.1:9000" {
		t.Errorf("control: blog's apex = %+v", apex)
	}
	if got := routeCount(t, reg); got != before+1 {
		t.Errorf("route count %d -> %d, want +1 (blog's apex only)", before, got)
	}
}
