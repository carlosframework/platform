package edge

import (
	"database/sql"
	"maps"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// Fleet public routes, Task 6 fix round 3: FleetArmVerdict is the one place
// the fleet arm's refusals are decided, over one registry listing, in
// Reload's order. This test pins the set for a fixture that holds every
// shape the order matters for, and checks that Reload serves exactly the
// names the set does not refuse.
//
// Every fixture host is also attached as an alias of a served anchor row. A
// host the routes loop skips for any other reason (not ready, no backend)
// is then still served under that alias; only a refused host, which Reload
// holds out through every fold, is not. So Allowed(host) == !refused[host]
// for every fixture host, and a host that is merely unserved cannot pass for
// a refused one or the other way round.
//
// Served (whole-branch review round 1, finding 2) is pinned the same way:
// for each case the hosts the fleet arm serves and the fleet each goes
// toward (app shop of the fleet's owner), and for every fixture host,
// platform aliases included, Reload's actual entry goes through exactly
// that fleet or through none (review round 2: the destination after the
// platform-alias fold). An accountless hand row is served for the owner; a
// Tunnel row takes its own arm and is not Served. A platform alias placed
// on home whose source is on away goes toward away, and an unplaced
// platform alias whose source is on home goes toward home: the fold gives
// the alias its source's entry.
func TestFleetArmVerdictIsWhatReloadRefuses(t *testing.T) {
	const anchor = "anchor.example.com"
	hand := func(host, account string) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Socket: "/run/carlos/" + host + ".sock", Status: "ready",
			Region: registry.PlacementTarget("home"), Account: account, App: "shop"}
	}
	rows := func() []registry.Route {
		idle := forwardRow("idle.bah.example.com", "home", fwdOwner)
		creating := hand("creating.baj.example.com", fwdOther)
		creating.Status = "creating"
		handBaj := hand("hand.baj.example.com", fwdOther)
		handBaj.Socket = "/run/carlos/hand.sock"
		apex := registry.Route{Host: "apex.baj.example.com", Kind: "instance", Socket: "/run/carlos/hand.sock",
			Status: "ready", Platform: true, Account: fwdOther, App: "shop"}
		// A sidecar serves nothing and is not judged, wherever it is placed.
		sidecar := hand("side.baj.example.com", fwdOther)
		sidecar.Kind, sidecar.Socket = "sidecar", ""
		tunnel := hand("tunnel.baj.example.com", fwdOther)
		tunnel.Tunnel, tunnel.Socket = "t1", ""
		// Platform aliases folded onto a source on another fleet, and onto
		// a source on home from no placement.
		srcAway := hand("src.away.example.com", fwdOwner)
		srcAway.Region, srcAway.Socket = registry.PlacementTarget("away"), "/run/carlos/away.sock"
		aliasHome := hand("alias.home.example.com", fwdOwner)
		aliasHome.Platform, aliasHome.Socket = true, srcAway.Socket
		srcHome := hand("src.home.example.com", fwdOwner)
		srcHome.Socket = "/run/carlos/home.sock"
		aliasNone := hand("alias.none.example.com", fwdOwner)
		aliasNone.Platform, aliasNone.Region, aliasNone.Socket = true, "", srcHome.Socket
		return []registry.Route{
			{Host: anchor, Kind: "service", Addr: "10.0.0.1:3000", Status: "ready"},
			forwardRow("shop.bah.example.com", "home", fwdOwner),
			forwardRow("shop.baj.example.com", "home", fwdOther),
			idle,
			hand("hand.bah.example.com", fwdOwner),
			hand("hand.none.example.com", ""),
			handBaj,
			apex,
			creating,
			sidecar,
			tunnel,
			srcAway,
			aliasHome,
			srcHome,
			aliasNone,
		}
	}
	all := []string{"shop.bah.example.com", "shop.baj.example.com", "idle.bah.example.com", "hand.bah.example.com",
		"hand.none.example.com", "hand.baj.example.com", "apex.baj.example.com", "creating.baj.example.com",
		"side.baj.example.com", "tunnel.baj.example.com",
		"src.away.example.com", "alias.home.example.com", "src.home.example.com", "alias.none.example.com"}
	// The fleet arm's hosts on a box with tunnels on and not the hub: the
	// fleet-placed hand rows the owner may serve and the platform aliases
	// folded onto them, each toward its source's fleet.
	handServed := map[string]string{
		"hand.bah.example.com": "home", "hand.none.example.com": "home",
		"src.away.example.com": "away", "alias.home.example.com": "away",
		"src.home.example.com": "home", "alias.none.example.com": "home",
	}
	hubServed := maps.Clone(handServed)
	hubServed["shop.bah.example.com"] = "home"
	cases := []struct {
		name, tunnelHost, fleet string
		refused                 []string
		served                  map[string]string
	}{
		// The not-ready hand row of a non-owner is not judged (readiness
		// first), the not-ready forward row is refused, and the platform
		// alias inherits its refused source.
		{"hub", "tunnel.example.com", "", []string{"shop.baj.example.com", "idle.bah.example.com",
			"hand.baj.example.com", "apex.baj.example.com"}, hubServed},
		{"tunnels on, not the hub", "tunnel.example.com", "home", []string{"shop.bah.example.com", "shop.baj.example.com",
			"idle.bah.example.com", "hand.baj.example.com", "apex.baj.example.com"}, handServed},
		{"no tunnels", "", "", []string{"shop.bah.example.com", "shop.baj.example.com", "idle.bah.example.com"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("CARLOS_TUNNEL_HOST", c.tunnelHost)
			t.Setenv("CARLOS_FLEET", c.fleet)
			reg := openReg(t)
			for _, f := range []string{"home", "away"} {
				if err := reg.UpsertFleet(registry.Fleet{Name: f, Account: fwdOwner, Bucket: f + "-data"}); err != nil {
					t.Fatal(err)
				}
			}
			for _, rt := range rows() {
				put := reg.Upsert
				if rt.IsForward() {
					put = reg.PutForward
				}
				if err := put(rt); err != nil {
					t.Fatalf("%s: %v", rt.Host, err)
				}
			}
			// PutForward forces ready; the hand edit that leaves one not ready.
			db, err := sql.Open("sqlite", reg.Path())
			if err != nil {
				t.Fatal(err)
			}
			_, err = db.Exec(`UPDATE routes SET status = 'creating' WHERE host = ?`, "idle.bah.example.com")
			db.Close()
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range all {
				if err := reg.UpsertAlias(registry.RouteAlias{Alias: h, Host: anchor}); err != nil {
					t.Fatal(err)
				}
			}

			routes, err := reg.List()
			if err != nil {
				t.Fatal(err)
			}
			tunnels := TunnelsArmed(func(k string) string {
				return map[string]string{"CARLOS_TUNNEL_HOST": c.tunnelHost, "CARLOS_FLEET": c.fleet}[k]
			})
			var owners map[string]string
			if tunnels {
				owners = map[string]string{"home": fwdOwner, "away": fwdOwner}
			}
			hub := tunnels && HubArmed(func(k string) string {
				return map[string]string{"CARLOS_TUNNEL_HOST": c.tunnelHost, "CARLOS_FLEET": c.fleet}[k]
			})
			v := FleetArmVerdict(routes, ForwardOwners{Fleets: owners}, hub, tunnels)
			got := slices.Sorted(maps.Keys(v.Refused))
			want := slices.Sorted(slices.Values(c.refused))
			if !slices.Equal(got, want) {
				t.Fatalf("refused = %v, want %v", got, want)
			}
			for h, why := range v.Refused {
				if why == "" {
					t.Errorf("%s refused with no reason", h)
				}
			}
			if got, want := slices.Sorted(maps.Keys(v.Served)), slices.Sorted(maps.Keys(c.served)); !slices.Equal(got, want) {
				t.Fatalf("served = %v, want %v", got, want)
			}
			for h, at := range v.Served {
				if want := (FleetServed{Fleet: c.served[h], App: "shop", Account: fwdOwner}); at != want {
					t.Errorf("%s served toward %+v, want %+v", h, at, want)
				}
			}

			e, err := New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e.probers.Stop)
			if tunnels {
				e.EnableTunnels(NewTunnelHub(c.tunnelHost, map[string]string{"t1": fwdT1Tok}))
			}
			if err := e.Reload(); err != nil {
				t.Fatal(err)
			}
			if !e.Allowed(anchor) {
				t.Fatal("positive control: the anchor is not served")
			}
			for _, h := range all {
				_, refused := v.Refused[h]
				if served := e.Allowed(h); served == refused {
					t.Errorf("%s: Reload serves %v, the verdict refuses %v", h, served, refused)
				}
				// Reload's actual destination: an entry over a reverse channel
				// with no Tunnel of its own is the fleet arm's, toward its
				// route's fleet; a platform alias's entry is its source's.
				reloadFleet, reloadApp := "", ""
				if up, ok := e.lookupUpstream(h); ok && up.viaTunnel && up.route.Tunnel == "" {
					reloadFleet, _ = registry.FleetPlacement(up.route.Region)
					reloadApp = up.route.App
				}
				at := v.Served[h]
				if reloadFleet != at.Fleet || reloadApp != at.App {
					t.Errorf("%s: Reload sends it toward fleet %q (app %q), the verdict serves it toward %q (app %q)",
						h, reloadFleet, reloadApp, at.Fleet, at.App)
				}
			}
		})
	}
}
