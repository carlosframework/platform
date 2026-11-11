package edge

// Fleet public routes, whole-branch review round 2: a platform alias is
// served with its source's entry (the platform-alias fold), so the fleet a
// request for it reaches is its source's, whatever the alias row's own
// placement. FleetArmVerdict's Served names that same fleet: the
// destination after the fold, not the row's own.

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// The hub serves a platform alias placed on home, whose source is placed on
// away, through away's box, and Served says away. An unplaced platform alias
// whose source is on home goes through home's box, and Served says home.
func TestPlatformAliasGoesTowardItsSourcesFleet(t *testing.T) {
	row := func(host, region, socket string, platform bool) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Socket: socket, Status: "ready",
			Region: region, Account: fwdOwner, App: "shop", Platform: platform}
	}
	home, away := registry.PlacementTarget("home"), registry.PlacementTarget("away")
	hubURL, hub, _ := forwardHubAndBox(t, []registry.Route{
		row("src.away.example.com", away, "/run/carlos/away.sock", false),
		row("alias.home.example.com", home, "/run/carlos/away.sock", true),
		row("src.home.example.com", home, "/run/carlos/home.sock", false),
		row("alias.none.example.com", "", "/run/carlos/home.sock", true),
	}, nil, namedHandler("box-1"))
	stop2 := startFakeRemoteHost(t, hubURL, "away/box-2", fwdBox2Tok, namedHandler("box-2"))
	t.Cleanup(stop2)
	waitForTunnelState(t, hub.tunnels, "away/box-2", "connected", e2eReconnectBound)

	routes, err := hub.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	v := FleetArmVerdict(routes, ForwardOwners{Fleets: map[string]string{"home": fwdOwner, "away": fwdOwner}}, true, true)
	for host, want := range map[string]struct{ fleet, box string }{
		"alias.home.example.com": {"away", "box-2"},
		"alias.none.example.com": {"home", "box-1"},
	} {
		resp, body := fwdDo(t, hubURL, "GET", host, "/", "", nil)
		if resp.StatusCode != 200 || string(body) != want.box {
			t.Errorf("GET %s = %d %q, want %s's %s", host, resp.StatusCode, body, want.fleet, want.box)
		}
		if got := v.Served[host]; got != (FleetServed{Fleet: want.fleet, App: "shop", Account: fwdOwner}) {
			t.Errorf("Served[%s] = %+v, want toward fleet %s", host, got, want.fleet)
		}
	}
}
