package edge

import (
	"database/sql"
	"maps"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
)

// remotePathRow writes one route_paths row for a claim of account/app.
func remotePathRow(t *testing.T, reg *registry.Registry, host, prefix, target, account, app string) {
	t.Helper()
	if err := reg.UpsertPath(registry.RoutePath{Host: host, Prefix: prefix, Target: target, Account: account, App: app}); err != nil {
		t.Fatalf("upsert path %s/%s -> %s: %v", host, prefix, target, err)
	}
}

// remoteEdge is an Edge over reg, its first Reload done by New.
func remoteEdge(t *testing.T, reg *registry.Registry) *Edge {
	t.Helper()
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

// readyRoute writes a ready instance route on an address nothing listens on:
// Reload builds its proxy and never dials it.
func readyRoute(t *testing.T, reg *registry.Registry, host, account, app string) {
	t.Helper()
	if err := reg.Upsert(registry.Route{Host: host, Account: account, App: app, Kind: "instance", Status: "ready", Addr: "127.0.0.1:1"}); err != nil {
		t.Fatalf("upsert route %s: %v", host, err)
	}
}

// TestRemotePathsBuiltForUnservedHosts: rows whose host this box does not
// serve land in the snapshot's remote map with the claim's account and app;
// rows whose host it serves fold into that host's own paths, as today, and
// never into the remote map.
func TestRemotePathsBuiltForUnservedHosts(t *testing.T) {
	reg := openReg(t)
	readyRoute(t, reg, "local.example", "acct", "front")
	remotePathRow(t, reg, "local.example", "a", "far.example", "acct", "front")
	remotePathRow(t, reg, "hub.example", "paulca", "t1.example", "acct", "hub")
	remotePathRow(t, reg, "hub.example", "bob", "t2.example", "acct", "hub")
	e := remoteEdge(t, reg)

	tb := e.table()
	if tb == nil {
		t.Fatal("no routing table published")
	}
	got, ok := tb.remote["hub.example"]
	if !ok {
		t.Fatalf("remote map has no entry for hub.example: %v", tb.remote)
	}
	if want := map[string]string{"paulca": "t1.example", "bob": "t2.example"}; !maps.Equal(got.prefixes, want) {
		t.Errorf("hub.example prefixes = %v, want %v", got.prefixes, want)
	}
	if got.account != "acct" || got.app != "hub" {
		t.Errorf("hub.example claim = %s/%s, want acct/hub", got.account, got.app)
	}
	if _, ok := tb.remote["local.example"]; ok {
		t.Error("a host this box serves has a remote map")
	}
	// A row whose target is not on this box stays in the host's own map.
	if up := tb.hosts["local.example"]; up.paths["a"] != "far.example" {
		t.Errorf("local.example paths = %v, want a -> far.example", up.paths)
	}
	if got := e.current(); !maps.EqualFunc(got, tb.hosts, func(a, b upstream) bool { return a.route.Host == b.route.Host }) {
		t.Error("current() is not the published table's hosts")
	}
}

// TestRemotePathsDropDisagreeingClaim: one host's rows come from one claim,
// so rows that name two owners are not a map this box can trust. The host is
// dropped, and said so.
func TestRemotePathsDropDisagreeingClaim(t *testing.T) {
	logs := captureLog(t)
	rows := []registry.RoutePath{
		{Host: "hub.example", Prefix: "a", Target: "t1.example", Account: "acct", App: "hub"},
		{Host: "hub.example", Prefix: "b", Target: "t2.example", Account: "other", App: "hub"},
		{Host: "ok.example", Prefix: "a", Target: "t1.example", Account: "acct", App: "ok"},
	}
	remote := buildRemotePaths(map[string]upstream{}, rows, nil, nil, nil, func(string) bool { return false })
	if _, ok := remote["hub.example"]; ok {
		t.Error("a host whose rows disagree on the claim has a remote map")
	}
	if _, ok := remote["ok.example"]; !ok {
		t.Error("an agreeing host lost its remote map")
	}
	if !strings.Contains(logs.String(), "hub.example") {
		t.Errorf("no log names the dropped host; log:\n%s", logs.String())
	}
}

// TestRemotePathsSkipRegionalName is Review Focus 3: a path-routed host that
// is also a regional name on this box gets no remote map, through Reload
// (the regional entry holds the key) and through the builder alone (a
// regional name some later fold took out of the map).
func TestRemotePathsSkipRegionalName(t *testing.T) {
	reg := openReg(t)
	remotePathRow(t, reg, "hub.example", "paulca", "t1.example", "acct", "hub")
	if err := reg.ReplaceRegionalSet("hub.example", []registry.RegionalDomain{{Host: "hub.example", Account: "acct", App: "hub"}}); err != nil {
		t.Fatal(err)
	}
	e := remoteEdge(t, reg)
	if _, ok := e.table().remote["hub.example"]; ok {
		t.Error("a regional name has a remote map")
	}

	rows := []registry.RoutePath{{Host: "hub.example", Prefix: "paulca", Target: "t1.example", Account: "acct", App: "hub"}}
	remote := buildRemotePaths(map[string]upstream{}, rows, nil, map[string]bool{"hub.example": true}, nil, func(string) bool { return false })
	if _, ok := remote["hub.example"]; ok {
		t.Error("buildRemotePaths built a map for a regional name")
	}
}

// TestRemotePathsSkipForwardHost: a forward host never has a remote map
// here: it never selects a target on another box (PathFront), and where this
// box does not serve the forward row its paths are the fleet edge's. (A
// served fleet forward host keeps a local map for hub-local targets, #1722.)
func TestRemotePathsSkipForwardHost(t *testing.T) {
	reg := openReg(t)
	if err := reg.PutForward(forwardRow("shop.example.com", "home", "acct")); err != nil {
		t.Fatal(err)
	}
	remotePathRow(t, reg, "shop.example.com", "shop", "other.example.com", "acct", "shop")
	e := remoteEdge(t, reg)
	tb := e.table()
	if _, served := tb.hosts["shop.example.com"]; served {
		t.Fatal("fixture: this box serves the forward row, so the test would not reach the forward rule")
	}
	if _, ok := tb.remote["shop.example.com"]; ok {
		t.Error("a forward host has a remote map")
	}
}

// TestRemotePathsSkipDemoReserved: a demo-reserved host has no remote map,
// and a row naming a demo-reserved target is dropped while the host's other
// prefixes stay (filterDemoRoutes' rules for the local map).
func TestRemotePathsSkipDemoReserved(t *testing.T) {
	reg := openReg(t)
	remotePathRow(t, reg, "x.demo.example.com", "a", "t1.example", "acct", "hub")
	remotePathRow(t, reg, "hub.example", "a", "y.demo.example.com", "acct", "hub")
	remotePathRow(t, reg, "hub.example", "b", "t2.example", "acct", "hub")
	e := remoteEdge(t, reg)
	e.demo = demo.Config{Domain: "demo.example.com"}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	tb := e.table()
	if _, ok := tb.remote["x.demo.example.com"]; ok {
		t.Error("a demo-reserved host has a remote map")
	}
	if got, want := tb.remote["hub.example"].prefixes, map[string]string{"b": "t2.example"}; !maps.Equal(got, want) {
		t.Errorf("hub.example prefixes = %v, want %v (the demo-reserved target dropped)", got, want)
	}
}

// TestReloadPublishesOneSnapshot: the hosts and the remote map are one
// atomically published value. A reader looping over e.table() while Reload
// runs again and again on an unchanged registry never sees a table without
// the remote map or without the local host's paths.
func TestReloadPublishesOneSnapshot(t *testing.T) {
	reg := openReg(t)
	readyRoute(t, reg, "local.example", "acct", "front")
	remotePathRow(t, reg, "local.example", "a", "far.example", "acct", "front")
	remotePathRow(t, reg, "hub.example", "paulca", "t1.example", "acct", "hub")
	e := remoteEdge(t, reg)

	stop, done := make(chan struct{}), make(chan struct{})
	var seen, torn atomic.Int64
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			tb := e.table()
			seen.Add(1)
			if tb == nil || tb.remote["hub.example"].prefixes["paulca"] != "t1.example" || tb.hosts["local.example"].paths["a"] != "far.example" {
				torn.Add(1)
			}
		}
	}()
	for range 50 {
		if err := e.Reload(); err != nil {
			close(stop)
			<-done
			t.Fatal(err)
		}
	}
	close(stop)
	<-done
	if n := torn.Load(); n != 0 {
		t.Errorf("%d of %d observed tables lacked the remote map or the local paths", n, seen.Load())
	}
}

// TestReloadReusesPathsWhileGenerationUnchanged is the cost budget's Reload
// half (spec §6): while route_paths' generation is unchanged, Reload reuses
// the rows it last read instead of reading them again, and still rebuilds
// what it makes from them against the routes it read now. A path write
// makes it read again.
func TestReloadReusesPathsWhileGenerationUnchanged(t *testing.T) {
	reg := openReg(t)
	remotePathRow(t, reg, "hub.example", "paulca", "t1.example", "acct", "hub")
	e := remoteEdge(t, reg)
	reads := e.pathRows.reads
	if reads != 1 {
		t.Fatalf("New's Reload read the path rows %d times, want 1", reads)
	}

	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := e.pathRows.reads; got != reads {
		t.Fatalf("a Reload with no path write read the rows again (%d reads, want %d)", got, reads)
	}
	if e.table().remote["hub.example"].prefixes["paulca"] != "t1.example" {
		t.Fatal("the reused rows built no remote map")
	}

	// A route change alone: the rows are reused, and the host now served
	// here takes them as its own paths, out of the remote map.
	readyRoute(t, reg, "hub.example", "acct", "hub")
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := e.pathRows.reads; got != reads {
		t.Fatalf("a route write made Reload read the path rows (%d reads, want %d)", got, reads)
	}
	tb := e.table()
	if _, ok := tb.remote["hub.example"]; ok {
		t.Error("a host served here kept its remote map")
	}
	if tb.hosts["hub.example"].paths["paulca"] != "t1.example" {
		t.Errorf("hub.example paths = %v, want paulca -> t1.example", tb.hosts["hub.example"].paths)
	}

	remotePathRow(t, reg, "hub.example", "bob", "t2.example", "acct", "hub")
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := e.pathRows.reads; got != reads+1 {
		t.Fatalf("a path write: %d reads, want %d", got, reads+1)
	}
	if e.table().hosts["hub.example"].paths["bob"] != "t2.example" {
		t.Error("the new row is not in the published map")
	}
}

// TestRemotePathsSkipRefusedHost: a host the fleet arm refuses is held out
// through every fold (FleetVerdict.Refused), the remote map included. Here a
// fleet-placed route on a fleet this box does not know.
func TestRemotePathsSkipRefusedHost(t *testing.T) {
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "shop.example", Account: "acct", App: "shop", Kind: "instance", Status: "ready",
		Region: registry.PlacementTarget("nowhere"), Addr: "127.0.0.1:1"}); err != nil {
		t.Fatal(err)
	}
	remotePathRow(t, reg, "shop.example", "a", "t1.example", "acct", "shop")
	e := remoteEdge(t, reg)
	e.EnableTunnels(NewTunnelHub("127.0.0.1", nil))
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	tb := e.table()
	if _, served := tb.hosts["shop.example"]; served {
		t.Fatal("fixture: this box serves the refused route")
	}
	if _, ok := tb.remote["shop.example"]; ok {
		t.Error("a host the fleet arm refuses has a remote map")
	}
}

// TestRemotePathsSkipDemoDroppedHost: a route the demo rules drop on this
// box (a non-demo route in the demo account, demoRouteOK) gets no remote map.
func TestRemotePathsSkipDemoDroppedHost(t *testing.T) {
	reg := openReg(t)
	readyRoute(t, reg, "shop.example", "demoacct", "shop")
	remotePathRow(t, reg, "shop.example", "a", "t1.example", "demoacct", "shop")
	e := remoteEdge(t, reg)
	e.demo = demo.Config{Account: "demoacct"}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	tb := e.table()
	if _, served := tb.hosts["shop.example"]; served {
		t.Fatal("fixture: this box serves the demo-dropped route")
	}
	if _, ok := tb.remote["shop.example"]; ok {
		t.Error("a host the demo rules drop has a remote map")
	}
}

// TestReloadRereadsWithoutPathsGeneration: with a generation trigger missing
// the counter is not trustworthy, so every Reload reads the rows.
func TestReloadRereadsWithoutPathsGeneration(t *testing.T) {
	reg := openReg(t)
	remotePathRow(t, reg, "hub.example", "paulca", "t1.example", "acct", "hub")
	e := remoteEdge(t, reg)
	db, err := sql.Open("sqlite", reg.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`DROP TRIGGER route_paths_gen_update`); err != nil {
		t.Fatal(err)
	}
	reads := e.pathRows.reads
	for i := 1; i <= 2; i++ {
		if err := e.Reload(); err != nil {
			t.Fatal(err)
		}
		if got := e.pathRows.reads; got != reads+i {
			t.Fatalf("Reload %d without a trigger: %d reads, want %d", i, got, reads+i)
		}
	}
}

// TestPathRowCacheIsPerFile: two registry files whose counters are equal
// never share a reuse: the generation carries each file's epoch.
func TestPathRowCacheIsPerFile(t *testing.T) {
	a, b := openReg(t), openReg(t)
	remotePathRow(t, a, "hub.example", "a", "t1.example", "acct", "hub")
	remotePathRow(t, b, "hub.example", "b", "t2.example", "acct", "hub")
	var c pathRowCache
	load := func(reg *registry.Registry) []registry.RoutePath {
		t.Helper()
		rows, err := c.load(reg.PathsGeneration, reg.ListPaths)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	load(a)
	if rows := load(b); c.reads != 2 || len(rows) != 1 || rows[0].Prefix != "b" {
		t.Fatalf("after switching files: %d reads, rows %v; want 2 reads and b's row", c.reads, rows)
	}
}
