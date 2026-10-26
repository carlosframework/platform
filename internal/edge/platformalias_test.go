package edge

import (
	"maps"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// The fold's rule: an alias resolves only to the one ready route of its
// own effective account and app on its socket. Another tenant's socket, two
// of its own tenant's routes, or its one owner not ready: refused, never a
// direct proxy. A socket nobody holds: neither.
func TestPlatformAliasFold(t *testing.T) {
	inst := func(host, acct, app, sock string) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Account: acct, App: app, Socket: sock, Status: "ready", Hibernate: true}
	}
	alias := func(host, acct, app, sock string) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Account: acct, App: app, Socket: sock, Status: "ready", Platform: true}
	}
	routes := []registry.Route{
		inst("a.abc.example.com", "abc", "shop", "/s/a.sock"),
		alias("shop.abc.example.com", "abc", "shop", "/s/a.sock"),
		alias("shop.xyz.example.com", "xyz", "shop", "/s/a.sock"),     // another account
		alias("blog.abc.example.com", "abc", "blog", "/s/a.sock"),     // another app
		alias("stale.abc.example.com", "abc", "shop", "/s/gone.sock"), // nobody's socket
		inst("legacy.example.com", "", "ops", "/s/l.sock"),            // empty account is the ops account
		alias("ops.bab.example.com", "bab", "ops", "/s/l.sock"),       // ...so this is the same tenant
		inst("d1.abc.example.com", "abc", "dup", "/s/d.sock"),         // two of one tenant's
		inst("d2.abc.example.com", "abc", "dup", "/s/d.sock"),         // routes on one socket
		alias("dup.abc.example.com", "abc", "dup", "/s/d.sock"),       // refused
		{Host: "w.abc.example.com", Kind: "sidecar", Account: "abc", App: "shop", Socket: "/s/w.sock", Status: "ready"},
		alias("side.abc.example.com", "abc", "shop", "/s/w.sock"), // a sidecar holds nothing
		{Host: "n.abc.example.com", Kind: "instance", Account: "abc", App: "shop", Socket: "/s/n.sock", Status: "creating"},
		alias("notready.abc.example.com", "abc", "shop", "/s/n.sock"), // its owner is not ready: refused
	}
	sources, refused := PlatformAliasFold(routes)
	wantSources := map[string]string{"shop.abc.example.com": "a.abc.example.com", "ops.bab.example.com": "legacy.example.com"}
	if !maps.Equal(sources, wantSources) {
		t.Errorf("sources = %v, want %v", sources, wantSources)
	}
	wantRefused := map[string]bool{"shop.xyz.example.com": true, "blog.abc.example.com": true,
		"dup.abc.example.com": true, "notready.abc.example.com": true}
	if !maps.Equal(refused, wantRefused) {
		t.Errorf("refused = %v, want %v", refused, wantRefused)
	}
}

// Wired through Reload: the alias maps to the instance's OWN entry (the
// identical proxy, the instance's route, hibernating), as an attached
// hostname does; another tenant's alias on the socket has no entry; and the
// alias's own platform host stays in the wildcard parent set.
func TestPlatformAliasSharesTheInstanceEntry(t *testing.T) {
	reg := openReg(t)
	for _, rt := range []registry.Route{
		{Host: "a.abc.oncarlos.com", Kind: "instance", Account: "abc", App: "shop", Socket: "/s/a.sock", Status: "ready", Hibernate: true},
		{Host: "shop.abc.oncarlos.com", Kind: "instance", Account: "abc", App: "shop", Socket: "/s/a.sock", Status: "ready", Platform: true},
		{Host: "shop.xyz.oncarlos.com", Kind: "instance", Account: "xyz", App: "shop", Socket: "/s/a.sock", Status: "ready", Platform: true},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	upsertAlias(t, reg, "www.shop.example", "shop.abc.oncarlos.com")
	e, err := New(reg, &routeRecordingActivator{})
	if err != nil {
		t.Fatal(err)
	}
	m := e.current()
	inst, ok := m["a.abc.oncarlos.com"]
	if !ok || !inst.hibernating {
		t.Fatalf("instance entry: %+v", inst)
	}
	for _, h := range []string{"shop.abc.oncarlos.com", "www.shop.example"} {
		up, ok := m[h]
		if !ok || up.proxy != inst.proxy || up.route.Host != "a.abc.oncarlos.com" || !up.hibernating || !up.alias {
			t.Errorf("%s is not the instance's entry: %+v", h, up)
		}
	}
	if _, ok := m["shop.xyz.oncarlos.com"]; ok {
		t.Error("another account's alias on the instance's socket is served")
	}
	hosts := e.currentHosts()
	if !slices.Contains(hosts, "shop.abc.oncarlos.com") || slices.Contains(hosts, "www.shop.example") {
		t.Errorf("currentHosts = %v, want the platform alias and not the attached hostname", hosts)
	}
}

// An alias with a prefix map of its own keeps the map over the instance's
// entry: its default backend is the instance's (and wakes it), and a
// matched prefix still names its own target.
func TestPlatformAliasKeepsItsOwnPrefixMap(t *testing.T) {
	reg := openReg(t)
	for _, rt := range []registry.Route{
		{Host: "a.abc.oncarlos.com", Kind: "instance", Account: "abc", App: "shop", Socket: "/s/a.sock", Status: "ready", Hibernate: true},
		{Host: "shop.abc.oncarlos.com", Kind: "instance", Account: "abc", App: "shop", Socket: "/s/a.sock", Status: "ready", Platform: true},
		{Host: "docs.abc.oncarlos.com", Kind: "service", Account: "abc", App: "docs", Addr: "127.0.0.1:1", Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.UpsertPath(registry.RoutePath{Host: "shop.abc.oncarlos.com", Prefix: "docs", Target: "docs.abc.oncarlos.com"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, &routeRecordingActivator{})
	if err != nil {
		t.Fatal(err)
	}
	m := e.current()
	up := m["shop.abc.oncarlos.com"]
	if up.proxy != m["a.abc.oncarlos.com"].proxy || !up.hibernating || up.route.Host != "a.abc.oncarlos.com" {
		t.Fatalf("alias default backend is not the instance's entry: %+v", up)
	}
	if up.paths["docs"] != "docs.abc.oncarlos.com" {
		t.Errorf("alias prefix map lost: %v", up.paths)
	}
	if m["a.abc.oncarlos.com"].paths != nil {
		t.Errorf("the alias's prefix map leaked onto the instance: %v", m["a.abc.oncarlos.com"].paths)
	}
}

// An alias never inherits its instance's prefix map (Astra r2 P1): the
// published owner of a hostname is read from its own path rows, so an
// inherited map would route one app's door caller to another app.
func TestPlatformAliasDoesNotInheritTheInstancesPrefixMap(t *testing.T) {
	reg := openReg(t)
	for _, rt := range []registry.Route{
		{Host: "a.abc.oncarlos.com", Kind: "instance", Account: "abc", App: "shop", Socket: "/s/a.sock", Status: "ready", Hibernate: true},
		{Host: "shop.abc.oncarlos.com", Kind: "instance", Account: "abc", App: "shop", Socket: "/s/a.sock", Status: "ready", Platform: true},
		{Host: "docs.abc.oncarlos.com", Kind: "service", Account: "abc", App: "docs", Addr: "127.0.0.1:1", Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.UpsertPath(registry.RoutePath{Host: "a.abc.oncarlos.com", Prefix: "docs", Target: "docs.abc.oncarlos.com"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, &routeRecordingActivator{})
	if err != nil {
		t.Fatal(err)
	}
	m := e.current()
	if m["a.abc.oncarlos.com"].paths["docs"] == "" {
		t.Fatal("fixture: the instance has no prefix map")
	}
	up := m["shop.abc.oncarlos.com"]
	if up.paths != nil || up.proxy != m["a.abc.oncarlos.com"].proxy {
		t.Errorf("alias = paths %v, instance proxy %v; want no prefix map over the instance's entry", up.paths, up.proxy == m["a.abc.oncarlos.com"].proxy)
	}
}
