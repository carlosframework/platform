package host

// Path routes across boxes (#186), spec §5.1: each real route row in the
// edges file carries its own route's account and app (route_account,
// route_app) and the two eligibility marks the shared predicates answer for
// it (path_front, path_target). The door owner (account/app) is unchanged.

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// pathWire is the wire shape of the four fields, read from the raw JSON so
// the test pins the published names, not the writer's struct.
type pathWire struct {
	RouteAccount string `json:"route_account"`
	RouteApp     string `json:"route_app"`
	PathFront    bool   `json:"path_front"`
	PathTarget   bool   `json:"path_target"`
}

var pathWireKeys = []string{"route_account", "route_app", "path_front", "path_target"}

// publishPathHosts runs one writer pass on box "annie" and returns each
// host's raw entry.
func publishPathHosts(t *testing.T, reg *registry.Registry) map[string]map[string]json.RawMessage {
	t.Helper()
	withheldAliasSaid = sync.Map{}
	s := release.NewDirStore(t.TempDir())
	var last []byte
	if err := edgesFileWriteClaims(t.Context(), s, reg, edgesFile{Box: "annie"}, "1.2.3.4", &last, false, nil, false, nil, nil); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(t.Context(), edgesFileKey("annie"))
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Hosts map[string]map[string]json.RawMessage `json:"hosts"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	return raw.Hosts
}

// pathFields decodes the four fields of one raw entry.
func pathFields(t *testing.T, entry map[string]json.RawMessage) pathWire {
	t.Helper()
	b, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	var w pathWire
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	return w
}

func upsertRoute(t *testing.T, reg *registry.Registry, rt registry.Route) {
	t.Helper()
	if err := reg.Upsert(rt); err != nil {
		t.Fatalf("Upsert(%s): %v", rt.Host, err)
	}
}

// A hub whose prefixes reach other apps publishes no door owner (the mixed
// rule stands), but its route row names its own account and app and both
// marks.
func TestEdgesFilePublishesRouteOwner(t *testing.T) {
	reg := edgesTestRegistry(t)
	upsertRoute(t, reg, registry.Route{Host: "hub.example.com", Kind: "instance", Addr: "10.0.0.1:3000", Status: "ready", Account: "bae", App: "hub"})
	upsertRoute(t, reg, registry.Route{Host: "acme.example.net", Kind: "instance", Addr: "10.0.0.2:3000", Status: "ready", Account: "bae", App: "acme"})
	if err := reg.UpsertPath(registry.RoutePath{Host: "hub.example.com", Prefix: "acme", Target: "acme.example.net", Account: "bae", App: "hub"}); err != nil {
		t.Fatal(err)
	}
	hosts := publishPathHosts(t, reg)
	e, ok := hosts["hub.example.com"]
	if !ok {
		t.Fatalf("hub.example.com not published: %v", hosts)
	}
	if _, ok := e["account"]; ok {
		t.Errorf("hub.example.com publishes a door account %s, want none (mixed)", e["account"])
	}
	if _, ok := e["app"]; ok {
		t.Errorf("hub.example.com publishes a door app %s, want none (mixed)", e["app"])
	}
	want := pathWire{RouteAccount: "bae", RouteApp: "hub", PathFront: true, PathTarget: true}
	if got := pathFields(t, e); got != want {
		t.Errorf("hub.example.com path fields = %+v, want %+v", got, want)
	}
	if got, want := pathFields(t, hosts["acme.example.net"]), (pathWire{RouteAccount: "bae", RouteApp: "acme", PathFront: true, PathTarget: true}); got != want {
		t.Errorf("acme.example.net path fields = %+v, want %+v", got, want)
	}
}

// A route with no valid account names the ops account, as every other reader
// of a route's account does (release.RouteAccount).
func TestEdgesFileRouteOwnerDefaultsToTheOpsAccount(t *testing.T) {
	reg := edgesTestRegistry(t)
	upsertRoute(t, reg, registry.Route{Host: "ops.example.com", Kind: "static", Addr: "10.0.0.1:3000", Status: "ready", App: "site"})
	got := pathFields(t, publishPathHosts(t, reg)["ops.example.com"])
	if got.RouteAccount != release.OpsAccount || got.RouteApp != "site" {
		t.Errorf("route owner = %q/%q, want %q/site", got.RouteAccount, got.RouteApp, release.OpsAccount)
	}
}

// Aliases and "*." rows are never a path front or target across boxes: an
// attached custom domain, a platform alias, a catch-all route row and a
// served wildcard catch-all publish none of the four fields, while their
// primary does.
func TestEdgesFileAliasRowsCarryNoRouteOwner(t *testing.T) {
	reg := edgesTestRegistry(t)
	upsertRoute(t, reg, registry.Route{Host: "shop.example.com", Kind: "instance", Socket: "/run/carlos/shop.sock", Status: "ready", Account: "bae", App: "shop"})
	// A platform alias: a platform row on the same tenant's socket.
	upsertRoute(t, reg, registry.Route{Host: "shop.apps.example.org", Kind: "instance", Socket: "/run/carlos/shop.sock", Status: "ready", Platform: true, Account: "bae", App: "shop"})
	// A catch-all route row.
	upsertRoute(t, reg, registry.Route{Host: "*.go.example.org", Kind: "instance", Addr: "10.0.0.3:3000", Status: "ready", Account: "bae", App: "go"})
	// An attached custom domain and a served wildcard catch-all.
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "tickets.example.net", Host: "shop.example.com", Account: "bae", App: "shop", DNSStatus: "pointing"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "*.shop.example.net", Host: "shop.example.com", Account: "bae", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertWildcardDomain(registry.WildcardDomain{Host: "shop.example.net", Account: "bae", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	hosts := publishPathHosts(t, reg)
	for _, n := range []string{"shop.apps.example.org", "*.go.example.org", "tickets.example.net", "*.shop.example.net"} {
		e, ok := hosts[n]
		if !ok {
			t.Fatalf("%s not published: %v", n, hosts)
		}
		for _, k := range pathWireKeys {
			if v, ok := e[k]; ok {
				t.Errorf("%s publishes %s = %s, want none on an alias or \"*.\" row", n, k, v)
			}
		}
	}
	want := pathWire{RouteAccount: "bae", RouteApp: "shop", PathFront: true, PathTarget: true}
	if got := pathFields(t, hosts["shop.example.com"]); got != want {
		t.Errorf("primary path fields = %+v, want %+v", got, want)
	}
}

// pathGuardAbsent names the PathEligibilityCases the writer leaves out by its
// own filters (edgesFileWriteClaims: a row that is not ready, a sidecar).
// A change to those filters shows up here, as a case appearing or vanishing.
var pathGuardAbsent = []string{"starting instance", "ready sidecar"}

// TestEdgesFilePathMarksMatchPredicates is spec §5.1's guard: for every route
// kind and flag the registry carries, the marks a box publishes are exactly
// what registry.PathFront and registry.PathTarget answer for the route it
// read, so a sender reading the marks and a box checking its own route can
// never disagree. A row the writer does not publish carries no marks at all.
func TestEdgesFilePathMarksMatchPredicates(t *testing.T) {
	var absent []string
	for i, c := range registry.PathEligibilityCases {
		t.Run(c.Name, func(t *testing.T) {
			rt := c.Route
			rt.Host = fmt.Sprintf("case%d.example.com", i)
			var reg *registry.Registry
			if rt.IsForward() {
				// A forward row is published only by a hub serving its fleet
				// (edgesfile_forward_test.go's world).
				setHubEnv(t, fpTunnel, "")
				reg = fpRegistry(t)
				rt.Account, rt.App, rt.Slug = fpOwner, "shop", "shop"
				rt.Region, rt.Channel = registry.PlacementTarget("home"), "production"
				fpPutForward(t, reg, rt)
			} else {
				reg = edgesTestRegistry(t)
				rt.Account, rt.App, rt.Addr = "bae", "shop", "10.0.0.1:3000"
				upsertRoute(t, reg, rt)
			}
			sp, err := reg.Get(rt.Host)
			if err != nil || sp == nil {
				t.Fatalf("Get(%s) = %v, %v", rt.Host, sp, err)
			}
			stored := *sp
			if registry.PathFront(stored) != c.Front || registry.PathTarget(stored) != c.Target {
				t.Fatalf("stored route %+v answers front %v target %v, the case says %v %v: the fixture did not survive the registry",
					stored, registry.PathFront(stored), registry.PathTarget(stored), c.Front, c.Target)
			}
			e, published := publishPathHosts(t, reg)[rt.Host]
			if !published {
				absent = append(absent, c.Name)
				return
			}
			got := pathFields(t, e)
			if got.PathFront != registry.PathFront(stored) || got.PathTarget != registry.PathTarget(stored) {
				t.Errorf("published front %v target %v, predicates say %v %v", got.PathFront, got.PathTarget,
					registry.PathFront(stored), registry.PathTarget(stored))
			}
			if got.RouteAccount != release.RouteAccount(stored) || got.RouteApp != stored.App {
				t.Errorf("published route owner %q/%q, want %q/%q", got.RouteAccount, got.RouteApp, release.RouteAccount(stored), stored.App)
			}
			if stored.IsForward() && got.PathTarget {
				t.Error("a forward row is published as a path target")
			}
		})
	}
	if !slices.Equal(absent, pathGuardAbsent) {
		t.Errorf("cases the writer leaves out = %q, want %q", absent, pathGuardAbsent)
	}
}
