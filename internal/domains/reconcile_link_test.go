package domains_test

// Linked deployments slice 1, Task 2 (spec §6.2): the domains pass leaves a
// link-placed forward row ("link/<id>") alone, as it does a fleet's. It
// mints no platform name or alias from it (the row has no socket, address
// or static channel to copy), and the trash loop never removes it: only the
// link's own doors do.

import (
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const domainsLinkID = "0123456789ab"

func TestDomainsReconcileSkipsLinkRows(t *testing.T) {
	for _, trashed := range []bool{false, true} {
		name := "live"
		if trashed {
			name = "trashed"
		}
		t.Run(name, func(t *testing.T) {
			s := dirStore(t)
			acct := writeAccountManifest(t, s, 7, "Bah")
			reg := regWith(t, registry.Route{Host: "blog.example.org", Kind: "instance", App: "blog",
				Account: acct, Status: "ready", Addr: "127.0.0.1:9000"})
			if _, err := reg.PutLinkChannel(registry.LinkChannel{LinkID: domainsLinkID, Account: acct,
				TokenHash: strings.Repeat("a", 64), Status: "active", Generation: 1}); err != nil {
				t.Fatal(err)
			}
			putFwd(t, reg, registry.Route{Host: "shop.example.org", Kind: registry.KindForward, Slug: "shop",
				App: "shop", Account: acct, Region: registry.LinkPlacementPrefix + domainsLinkID, Channel: "production"})
			before := *mustGet(t, reg, "shop.example.org")
			putKey(t, s, "apps/"+acct+"/blog/channels/stable.json")
			putKey(t, s, "apps/"+acct+"/shop/channels/production.json")
			putKey(t, s, "apps/"+acct+"/shop/channels/canary/x.json")
			if trashed {
				if err := release.TrashApp(ctx, s, acct, "shop", "owner@example.com", time.Unix(1753900000, 0)); err != nil {
					t.Fatal(err)
				}
			}
			aliasesBefore, err := reg.ListAliases()
			if err != nil {
				t.Fatal(err)
			}
			count := routeCount(t, reg)
			c := cfg(t)
			c.AppsDomain = "example.com"
			logged := captureLog(t)

			if err := domains.Reconcile(ctx, s, reg, c); err != nil {
				t.Fatal(err)
			}

			if after := mustGet(t, reg, "shop.example.org"); *after != before {
				t.Errorf("the link row changed:\nbefore %+v\nafter  %+v", before, *after)
			}
			shop := routesFor(t, reg, "shop")
			if len(shop) != 1 {
				t.Errorf("shop's rows = %+v, want the link row only", shop)
			}
			for _, line := range strings.Split(logged.String(), "\n") {
				if strings.Contains(line, "shop") {
					t.Errorf("the pass acted on the link row: %s", line)
				}
			}
			aliasesAfter, err := reg.ListAliases()
			if err != nil {
				t.Fatal(err)
			}
			if len(aliasesAfter) != len(aliasesBefore) {
				t.Errorf("aliases %v -> %v, want none minted", aliasesBefore, aliasesAfter)
			}
			// The positive control: blog, an instance with an address, gets
			// its apex in the same pass, so the count grows by that row only.
			apex := mustGet(t, reg, "blog."+acct+".example.com")
			if !apex.Platform || apex.Addr != "127.0.0.1:9000" {
				t.Errorf("control: blog's apex = %+v", apex)
			}
			if got := routeCount(t, reg); got != count+1 {
				t.Errorf("route count %d -> %d, want +1 (blog's apex only)", count, got)
			}
		})
	}
}
