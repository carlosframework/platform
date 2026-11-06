package host

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

func TestPoolWithdrawalScopeAndIngress(t *testing.T) {
	t.Setenv("CARLOS_POOLS", "new")
	reg := edgesTestRegistry(t)
	rt := registry.Route{Host: "shop.example.com", Account: "bbw", App: "shop", Kind: "instance", Status: "ready", Provisioned: true, Hibernate: true, Pool: "old"}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "www.example.com", Host: rt.Host, Account: rt.Account, App: rt.App, DNSStatus: "pointing"}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []registry.Route{rt, {Host: "eligible.example.com", Kind: "static", Status: "ready", Pool: "new"}} {
		if err := reg.Upsert(row); err != nil {
			t.Fatal(err)
		}
	}
	hosts := publishHosts(t, reg)
	for _, host := range []string{rt.Host, "www.example.com"} {
		if _, ok := hosts[host]; ok {
			t.Fatalf("withdrawn home published: %s", host)
		}
	}
	if _, ok := hosts["eligible.example.com"]; !ok {
		t.Fatal("eligible home missing")
	}
	row, err := reg.Get(rt.Host)
	if err != nil || row == nil {
		t.Fatalf("pending row lost: %v", err)
	}
	if deleted, err := reg.DeleteWithdrawnRoute(context.Background(), *row); err != nil || !deleted {
		t.Fatalf("delete: %v %v", deleted, err)
	}
	if len(publishHosts(t, reg)) != 1 {
		t.Fatal("publication did not follow deletion")
	}
}

func TestPoolWithdrawalMissingService(t *testing.T) {
	old := armedPoolWithdrawal.Swap(nil)
	defer armedPoolWithdrawal.Store(old)
	if preparePoolWithdrawal(context.Background(), registry.Route{}) == nil {
		t.Fatal("missing service granted deletion")
	}
}

func TestPoolWithdrawalPlatformAlias(t *testing.T) {
	t.Setenv("CARLOS_POOLS", "new")
	for _, pool := range []string{"old", "new"} {
		t.Run(pool, func(t *testing.T) {
			reg := edgesTestRegistry(t)
			primary := registry.Route{Host: "primary.example.com", Socket: "/run/primary.sock", Account: "bbw", App: "shop", Kind: "instance", Status: "ready", Provisioned: true, Hibernate: true, Pool: pool}
			alias := registry.Route{Host: "alias.example.com", Socket: primary.Socket, Account: primary.Account, App: primary.App, Kind: "instance", Status: "ready", Platform: true}
			for _, rt := range []registry.Route{primary, alias} {
				if err := reg.Upsert(rt); err != nil {
					t.Fatal(err)
				}
			}
			hosts := publishHosts(t, reg)
			for _, name := range []string{primary.Host, alias.Host} {
				if _, ok := hosts[name]; ok != (pool == "new") {
					t.Fatalf("pool %s: publication of %s=%v", pool, name, ok)
				}
			}
		})
	}
}
