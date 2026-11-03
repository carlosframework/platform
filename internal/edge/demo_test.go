package edge

import (
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"testing"
	"time"
)

func TestDemoDomainHost(t *testing.T) {
	t.Setenv("CARLOS_DEMO_DOMAIN", "demos.example.com")
	reg, err := registry.Open(t.TempDir() + "/registry.db")
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{"shop.demos.example.com": true, "demos.example.com": false, "deep.shop.demos.example.com": false, "shop.example.com": false} {
		if got := e.demoHost(host); got != want {
			t.Errorf("%s: %v", host, got)
		}
		if _, ok := e.lookupUpstream(host); ok {
			t.Errorf("suffix created route: %s", host)
		}
	}
}

func TestDemoDomainRouting(t *testing.T) {
	t.Setenv("CARLOS_DEMO_DOMAIN", "demos.example.com")
	t.Setenv("CARLOS_DEMO_ACCOUNT", "bah")
	t.Setenv("CARLOS_DEMO_FLEET", "home")
	reg := openReg(t)
	host := "bright-otter-42.demos.example.com"
	rec := provision.Record{Host: host, App: "tmp-demo-bright-otter-42", Account: "bah", Region: "fleet/home", Channel: "edge", FleetBox: "box-1", FleetBoxAt: time.Now().UTC().Format(time.RFC3339Nano), Demo: &demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: host, Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	rt := provision.RouteFor(rec, t.TempDir(), "", true, nil)
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	ordinary := registry.Route{Host: "shop.example.com", App: "shop", Account: "baj", Kind: "instance", Status: "ready", Addr: "127.0.0.1:1"}
	if err := reg.Upsert(ordinary); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertAlias(registry.RouteAlias{Host: host, Alias: "customer.example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertAlias(registry.RouteAlias{Host: ordinary.Host, Alias: "unknown.demos.example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertPath(registry.RoutePath{Host: ordinary.Host, Prefix: "demo", Target: host}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertPath(registry.RoutePath{Host: host, Prefix: "shop", Target: ordinary.Host}); err != nil {
		t.Fatal(err)
	}
	wild := ordinary
	wild.Host = "*.demos.example.com"
	if err := reg.Upsert(wild); err != nil {
		t.Fatal(err)
	}
	shadow := rt
	shadow.Host = "shadow.example.com"
	shadow.DemoID = ""
	shadow.DemoHost = ""
	shadow.DemoLifetime = ""
	shadow.DemoExpiresAt = 0
	shadow.Region = ""
	shadow.Account = "baj"
	shadow.App = "shop"
	if err := reg.Upsert(shadow); err != nil {
		t.Fatal(err)
	}
	unmarked := ordinary
	unmarked.Host = "ordinary.example.com"
	unmarked.Region = "fleet/home"
	if err := reg.Upsert(unmarked); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	for range 2 {
		if err := e.Reload(); err != nil {
			t.Fatal(err)
		}
		for _, h := range []string{host, ordinary.Host} {
			if !e.Allowed(h) {
				t.Errorf("exact route not served: %s", h)
			}
		}
		for _, h := range []string{"customer.example.com", "unknown.demos.example.com", "uncreated.demos.example.com", "shadow.example.com", "ordinary.example.com"} {
			if _, ok := e.lookupUpstream(h); ok {
				t.Errorf("forbidden alias/catch-all served %s", h)
			}
		}
		if len(e.current()[host].paths) != 0 || len(e.current()[ordinary.Host].paths) != 0 {
			t.Error("demo routing override survived")
		}
	}
	got := demoWildcardDomains(func(k string) string {
		return map[string]string{"CARLOS_DEMO_DOMAIN": "demos.example.com", "CARLOS_WILDCARD_DOMAINS": "existing.example.com"}[k]
	})
	if !containsString(got, "demos.example.com") || !containsString(got, "existing.example.com") {
		t.Fatalf("wildcards: %v", got)
	}
	pending := platformDomainsFromEnv(func(k string) string {
		return map[string]string{"CARLOS_DEMO_DOMAIN": "demos.example.com", "PLATFORM_APPS_DOMAIN": "apps.example.com"}[k]
	})
	if !containsString(pending, "demos.example.com") || !containsString(pending, "apps.example.com") {
		t.Fatalf("pending: %v", pending)
	}
}

func TestDemoDomainParentCatchallCannotServeApex(t *testing.T) {
	t.Setenv("CARLOS_DEMO_DOMAIN", "demos.example.com")
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "*.example.com", App: "shop", Account: "bah", Kind: "instance", Addr: "127.0.0.1:1", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	if _, ok := e.lookupUpstream("demos.example.com"); ok {
		t.Error("parent catch-all serves reserved apex")
	}
	if _, ok := e.lookupUpstreamPath("demos.example.com", "/"); ok {
		t.Error("request uses parent catch-all for reserved apex")
	}
	if _, ok := e.lookupUpstream("shop.example.com"); !ok {
		t.Error("ordinary catch-all changed")
	}
}
