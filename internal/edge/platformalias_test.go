package edge

import (
	"maps"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// The fold's rule: an alias resolves only to the one ready route of its
// own effective account and app on its socket. Anything else (another
// tenant's socket, two of its own tenant's routes, its one owner not ready,
// a socket nobody holds) is refused, never a direct proxy.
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
		alias("stale.abc.example.com", "abc", "shop", "/s/gone.sock"), // nobody's socket: refused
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
		"dup.abc.example.com": true, "notready.abc.example.com": true,
		"stale.abc.example.com": true, "side.abc.example.com": true}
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

// The fold's static rule (#1760, Paul's option A): a minted static platform
// name is served only when its gate status is affirmatively established.
// Every branch: owner gone, ungated (untouched, bound or not), and for a
// gated app a bound apex, a canary, the one ready unbound gated route on
// any channel (folds, "" and "stable" alike), an ungated local route beside
// it, a gated bound route beside an ungated local one, two gated, and the
// gated one not ready (all refused).
func TestPlatformAliasFoldStatic(t *testing.T) {
	site := func(host, app, channel, gate, status string) registry.Route {
		return registry.Route{Host: host, Kind: "static", Account: "abc", App: app, Channel: channel, Gate: gate, Status: status, Provisioned: true}
	}
	minted := func(host, acct, app, channel string) registry.Route {
		return registry.Route{Host: host, Kind: "static", Account: acct, App: app, Channel: channel, Status: "ready", Platform: true}
	}
	bind := func(rt registry.Route, f func(*registry.Route)) registry.Route { f(&rt); return rt }
	tunnel := func(r *registry.Route) { r.Tunnel = "home" }
	addr := func(r *registry.Route) { r.Addr = "127.0.0.1:9" }
	canary := minted("c1.docs.abc.example.com", "abc", "docs", "canary/c1")
	canary.Canary = true
	routes := []registry.Route{
		site("docs.example.com", "docs", "edge", "hash", "ready"),
		minted("docs.abc.example.com", "abc", "docs", "stable"), // the one gated route, another channel: folds
		canary, // a gated app's canary: refused
		minted("c2.docs.abc.example.com", "abc", "docs", "canary/c2"), // canary by channel alone: refused
		site("st.example.com", "st", "stable", "hash", "ready"),
		minted("st.abc.example.com", "abc", "st", ""), // "" and "stable" are not compared: folds
		site("t1.example.com", "two", "edge", "hash", "ready"),
		site("t2.example.com", "two", "beta", "", "ready"),
		minted("two.abc.example.com", "abc", "two", "edge"), // an ungated local route beside the gated one: refused
		bind(site("gb.example.com", "gb", "edge", "hash", "ready"), tunnel),
		site("gb-open.example.com", "gb", "edge", "", "ready"),
		minted("gb.abc.example.com", "abc", "gb", "edge"), // gated bound + ungated local (R2 P1.1): refused
		site("g1.example.com", "gg", "edge", "hash", "ready"),
		site("g2.example.com", "gg", "beta", "hash2", "ready"),
		minted("gg.abc.example.com", "abc", "gg", "edge"), // two gated: refused
		site("nr.example.com", "nr", "edge", "hash", "creating"),
		minted("nr.abc.example.com", "abc", "nr", "edge"), // the gated one not ready: refused
		site("tun.example.com", "tun", "edge", "hash", "ready"),
		bind(minted("tun.abc.example.com", "abc", "tun", "edge"), tunnel), // bound apex, gated app: refused
		site("addr.example.com", "addr", "edge", "hash", "ready"),
		bind(minted("addr.abc.example.com", "abc", "addr", "edge"), addr), // bound apex, gated app: refused
		bind(site("bo.example.com", "bo", "edge", "hash", "ready"), tunnel),
		minted("bo.abc.example.com", "abc", "bo", "edge"),     // gated but bound only: refused
		minted("gone.abc.example.com", "abc", "gone", "edge"), // owner retired (R2 P1.2): refused
		site("open.example.com", "open", "edge", "", "ready"),
		minted("open.abc.example.com", "abc", "open", "beta"),         // ungated: untouched
		minted("c1.open.abc.example.com", "abc", "open", "canary/c1"), // ungated canary: untouched
		site("ob.example.com", "ob", "edge", "", "ready"),
		bind(minted("ob.abc.example.com", "abc", "ob", "edge"), tunnel), // ungated, bound apex: untouched
		site("acct.example.com", "acct", "edge", "hash", "ready"),
		minted("acct.xyz.example.com", "xyz", "acct", "edge"), // abc's gated route is not xyz's: no owner, refused
	}
	sources, refused := PlatformAliasFold(routes)
	wantSources := map[string]string{"docs.abc.example.com": "docs.example.com", "st.abc.example.com": "st.example.com"}
	if !maps.Equal(sources, wantSources) {
		t.Errorf("sources = %v, want %v", sources, wantSources)
	}
	wantRefused := map[string]bool{}
	for _, h := range []string{"c1.docs.abc.example.com", "c2.docs.abc.example.com", "two.abc.example.com", "gb.abc.example.com",
		"gg.abc.example.com", "nr.abc.example.com", "tun.abc.example.com", "addr.abc.example.com", "bo.abc.example.com",
		"gone.abc.example.com", "acct.xyz.example.com"} {
		wantRefused[h] = true
	}
	if !maps.Equal(refused, wantRefused) {
		t.Errorf("refused = %v, want %v", refused, wantRefused)
	}
	// The fleet verdict carries the static refusals, so every later fold
	// holds them out.
	v := FleetArmVerdict(routes, ForwardOwners{}, false, false)
	for host := range wantRefused {
		if _, ok := v.Refused[host]; !ok {
			t.Errorf("FleetArmVerdict does not refuse %s: %v", host, v.Refused)
		}
	}
	for host := range wantSources {
		if why, ok := v.Refused[host]; ok {
			t.Errorf("FleetArmVerdict refuses served alias %s: %s", host, why)
		}
	}
}

// TestPlatformAliasFoldStaticSignin: the static rule reads a sign-in gate as
// a gate (Route.Gated, #852), even on a row with SignIn and no Gate, which
// the converge never writes: a bound-only sign-in app refuses its minted
// name, as a password-gated one does ("bo" above), where an open one would
// be left untouched; a sign-in app's one ready unbound route folds.
func TestPlatformAliasFoldStaticSignin(t *testing.T) {
	const col = "https://console.example.com 0123456789abcdef0123456789abcdef"
	site := func(host, app string) registry.Route {
		return registry.Route{Host: host, Kind: "static", Account: "abc", App: app, Channel: "edge", SignIn: col, Status: "ready", Provisioned: true}
	}
	minted := func(host, app string) registry.Route {
		return registry.Route{Host: host, Kind: "static", Account: "abc", App: app, Channel: "edge", Status: "ready", Platform: true}
	}
	bound := site("sb.example.com", "sb")
	bound.Tunnel = "home"
	routes := []registry.Route{
		bound, minted("sb.abc.example.com", "sb"), // sign-in, bound only: refused
		site("sf.example.com", "sf"), minted("sf.abc.example.com", "sf"), // the one sign-in route: folds
	}
	sources, refused := PlatformAliasFold(routes)
	if want := map[string]string{"sf.abc.example.com": "sf.example.com"}; !maps.Equal(sources, want) {
		t.Errorf("sources = %v, want %v", sources, want)
	}
	if want := map[string]bool{"sb.abc.example.com": true}; !maps.Equal(refused, want) {
		t.Errorf("refused = %v, want %v", refused, want)
	}
}
