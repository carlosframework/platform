package edge

import (
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
)

// The fold's rule for a platform row without a socket whose app is not
// static (proxiedFold), branch by branch.
func TestPlatformAliasFoldProxied(t *testing.T) {
	app := func(host, name, addr, hash, status string) registry.Route {
		return registry.Route{Host: host, Kind: "service", Account: "abc", App: name, Addr: addr, Gate: hash, Status: status, Provisioned: true}
	}
	minted := func(host, acct, name, addr string) registry.Route {
		return registry.Route{Host: host, Kind: "service", Account: acct, App: name, Addr: addr, Status: "ready", Platform: true}
	}
	set := app("set.example.com", "set", "10.0.0.1:1", "hash", "ready")
	set.Addrs = "10.0.0.1:1,10.0.0.2:1"
	signin := app("si.example.com", "si", "10.0.0.1:1", "", "ready")
	signin.SignIn = "https://console.example.com 0123456789abcdef0123456789abcdef"
	fleet := app("fl.example.com", "fl", "", "hash", "ready")
	fleet.Kind, fleet.Socket, fleet.Region = "instance", "/s/fl.sock", registry.PlacementTarget("blue")
	fleet2 := fleet
	fleet2.Host, fleet2.Region = "fl2.example.com", registry.PlacementTarget("green")
	fleetAlias := minted("fl.abc.example.com", "abc", "fl", "")
	fleetAlias.Kind, fleetAlias.Region = "instance", fleet.Region
	fleetOpen, fleetGated, fleetBoth := fleet, fleet, fleetAlias
	fleetOpen.Host, fleetOpen.App, fleetOpen.Gate = "fb1.example.com", "fb", ""
	fleetGated.Host, fleetGated.App = "fb2.example.com", "fb"
	fleetBoth.Host, fleetBoth.App = "fb.abc.example.com", "fb"
	sidecar := app("sc.example.com", "sc", "10.0.0.1:1", "hash", "ready")
	sidecar.Kind = "sidecar"
	site := app("st.example.com", "st", "10.0.0.1:1", "", "ready")
	site.Kind = "static"
	routes := []registry.Route{
		app("one.example.com", "one", "10.0.0.1:1", "hash", "ready"),
		minted("one.abc.example.com", "abc", "one", "10.0.0.1:1"), // its one owner
		minted("one.xyz.example.com", "xyz", "one", "10.0.0.1:1"), // another account's: no owner, refused
		set, app("set2.example.com", "set", "10.0.0.3:1", "hash", "ready"),
		minted("set.abc.example.com", "abc", "set", "10.0.0.2:1"), // any address of one owner's set, beside another route
		app("moved.example.com", "moved", "10.0.0.9:1", "hash", "ready"),
		minted("moved.abc.example.com", "abc", "moved", "10.0.0.1:1"), // the one route left has another address: refused
		app("sib.example.com", "sib", "10.0.0.9:1", "", "ready"),
		minted("sib.abc.example.com", "abc", "sib", "10.0.0.1:1"), // and with no gate: refused
		signin, minted("si.abc.example.com", "abc", "si", "10.0.0.1:1"), // a sign-in gate is a gate
		fleetOpen, fleetGated, fleetBoth, // two on one placement, one gated: refused
		fleet, fleet2, fleetAlias, // a fleet's row has no address: the one owner with its placement
		app("pub.example.com", "mix", "10.0.0.1:1", "", "ready"),
		app("priv.example.com", "mix", "10.0.0.2:1", "hash", "ready"),
		minted("mix.abc.example.com", "abc", "mix", "10.0.0.1:1"),    // its address has one owner, with no gate: untouched
		minted("mix2.abc.example.com", "abc", "mix", "10.0.0.2:1"),   // the address picks the gated owner
		minted("mix3.abc.example.com", "abc", "mix", "10.0.0.3:1"),   // nobody's address, two routes: refused
		app("s1.example.com", "same", "10.0.0.1:1", "hash", "ready"), // two routes on one address, one gated
		app("s2.example.com", "same", "10.0.0.1:1", "", "ready"),
		minted("same.abc.example.com", "abc", "same", "10.0.0.1:1"), // refused
		app("nr.example.com", "nr", "10.0.0.1:1", "hash", "moving"),
		minted("nr.abc.example.com", "abc", "nr", "10.0.0.1:1"),     // the owner is not ready: refused
		minted("gone.abc.example.com", "abc", "gone", "10.0.0.1:1"), // no owner: refused
		sidecar, minted("sc.abc.example.com", "abc", "sc", "10.0.0.1:1"), // a sidecar is no owner: refused
		site, minted("st.abc.example.com", "abc", "st", "10.0.0.1:1"), // nor is a static route: refused
		app("o1.example.com", "open", "10.0.0.1:1", "", "ready"),
		app("o2.example.com", "open", "10.0.0.1:1", "", "moving"),
		minted("open.abc.example.com", "abc", "open", "10.0.0.1:1"), // no gate in the app: untouched
	}
	sources, refused := PlatformAliasFold(routes)
	wantSources := map[string]string{"one.abc.example.com": "one.example.com", "set.abc.example.com": "set.example.com",
		"si.abc.example.com": "si.example.com", "fl.abc.example.com": "fl.example.com",
		"mix2.abc.example.com": "priv.example.com"}
	if !maps.Equal(sources, wantSources) {
		t.Errorf("sources = %v, want %v", sources, wantSources)
	}
	wantRefused := map[string]bool{}
	for _, h := range []string{"one.xyz", "fb.abc", "moved.abc", "sib.abc", "mix3.abc", "same.abc", "nr.abc", "gone.abc", "sc.abc", "st.abc"} {
		wantRefused[h+".example.com"] = true
	}
	if !maps.Equal(refused, wantRefused) {
		t.Errorf("refused = %v, want %v", refused, wantRefused)
	}
	v := FleetArmVerdict(routes, ForwardOwners{}, false, false)
	for host := range wantRefused {
		if v.Refused[host] != proxiedAliasRefusal {
			t.Errorf("FleetArmVerdict.Refused[%s] = %q, want the proxied refusal", host, v.Refused[host])
		}
	}
	if len(v.Refused) != len(wantRefused) {
		t.Errorf("FleetArmVerdict refuses %v, want %v only", v.Refused, wantRefused)
	}
}

// unixPage serves a page on a unix socket until the test ends.
func unixPage(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "own")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "a.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("the page")) })}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String()
}

// An app's own address answers as its route does, through a real edge: the
// same gate while the route is there, and nothing once it is gone. For a
// socket and for a network address.
func TestPlatformAliasAnswersAsItsOwner(t *testing.T) {
	const host, own = "a.abc.oncarlos.com", "shop.abc.oncarlos.com"
	backend, _ := cookieEchoBackend(t, "the page")
	hash := mustHash(t)
	for name, bind := range map[string]func(*registry.Route){
		"socket":  func(rt *registry.Route) { rt.Kind, rt.Socket = "instance", unixPage(t) },
		"address": func(rt *registry.Route) { rt.Kind, rt.Addr = "service", backend.Listener.Addr().String() },
	} {
		t.Run(name, func(t *testing.T) {
			reg := openReg(t)
			rt := registry.Route{Host: host, Account: "abc", App: "shop", Status: "ready", Gate: hash}
			bind(&rt)
			alias := rt
			alias.Host, alias.Platform, alias.Gate = own, true, ""
			for _, r := range []registry.Route{rt, alias} {
				if err := reg.Upsert(r); err != nil {
					t.Fatal(err)
				}
			}
			// Another route of the app, on a backend of its own, with no gate:
			// it never decides for the name above.
			if err := reg.Upsert(registry.Route{Host: "b.abc.oncarlos.com", Kind: "service", Account: "abc", App: "shop", Addr: "127.0.0.1:1", Status: "ready"}); err != nil {
				t.Fatal(err)
			}
			upsertAlias(t, reg, "www.shop.example", own)
			e, err := New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(e)
			t.Cleanup(srv.Close)
			status := func(h string) int { return doHost(t, srv, http.MethodGet, h, "/", "").StatusCode }
			for _, h := range []string{host, own, "www.shop.example"} {
				if got := status(h); got != http.StatusUnauthorized {
					t.Errorf("GET %s = %d with its route gated, want 401", h, got)
				}
			}
			if err := reg.Delete(host); err != nil {
				t.Fatal(err)
			}
			if err := e.Reload(); err != nil {
				t.Fatal(err)
			}
			want := status("nobody.example.com")
			for _, h := range []string{host, own, "www.shop.example"} {
				if got := status(h); got != want {
					t.Errorf("GET %s = %d after its route was removed, want an unrouted name's %d", h, got, want)
				}
			}
			// The process behind it was up throughout: a route with no gate
			// answers from it.
			rt.Gate = ""
			if err := reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			if err := e.Reload(); err != nil {
				t.Fatal(err)
			}
			if got := status(own); got != http.StatusOK {
				t.Fatalf("GET %s = %d with no gate, want 200", own, got)
			}
		})
	}
}

// A name no route owns is held out: a catch-all over its parent does not
// answer it, whether its row has a socket or an address.
func TestOwnerlessPlatformAliasIsHeldOut(t *testing.T) {
	reg := openReg(t)
	for _, rt := range []registry.Route{
		{Host: "catch.example.com", Kind: "service", Account: "abc", App: "catch", Addr: "127.0.0.1:1", Status: "ready"},
		{Host: "sock.abc.oncarlos.com", Kind: "instance", Account: "abc", App: "sock", Socket: "/s/gone.sock", Status: "ready", Platform: true},
		{Host: "addr.abc.oncarlos.com", Kind: "service", Account: "abc", App: "addr", Addr: "127.0.0.1:2", Status: "ready", Platform: true},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	upsertAlias(t, reg, "*.abc.oncarlos.com", "catch.example.com")
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := e.current()
	if up, ok := lookupIn(m, "other.abc.oncarlos.com"); !ok || up.route.App != "catch" {
		t.Fatalf("fixture: the catch-all does not answer: %+v", up.route)
	}
	for _, h := range []string{"sock.abc.oncarlos.com", "addr.abc.oncarlos.com"} {
		if up, ok := lookupIn(m, h); ok {
			t.Errorf("%s is answered by %s", h, up.route.Host)
		}
	}
}

// A customer fleet's gated instance, through the tunnel hub: its platform
// row takes the instance's entry, gate and all, on the fleet arm.
func TestPlatformAliasOfAFleetInstanceTakesItsGate(t *testing.T) {
	home := registry.PlacementTarget("home")
	hubURL, hub, _ := forwardHubAndBox(t, []registry.Route{
		{Host: "src.home.example.com", Kind: "instance", Socket: "/run/carlos/home.sock", Status: "ready", Region: home, Account: fwdOwner, App: "shop", Gate: mustHash(t)},
		{Host: "alias.home.example.com", Kind: "instance", Status: "ready", Region: home, Account: fwdOwner, App: "shop", Platform: true},
	}, nil, namedHandler("box-1"))
	if up := hub.current()["alias.home.example.com"]; up.route.Host != "src.home.example.com" {
		t.Errorf("alias entry is %q's, want its instance's", up.route.Host)
	}
	for _, h := range []string{"src.home.example.com", "alias.home.example.com"} {
		if resp, body := fwdDo(t, hubURL, "GET", h, "/", "", nil); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s = %d %q, want 401", h, resp.StatusCode, body)
		}
	}
}

// A regional name over a gated app's folded name is denied, as over a real
// route, though its target could serve it.
func TestRegionalNameOverAFoldedAddressAliasIsDenied(t *testing.T) {
	const own = "shop.abc.oncarlos.com"
	reg := openReg(t)
	for _, rt := range []registry.Route{
		{Host: "a.abc.oncarlos.com", Kind: "service", Account: "abc", App: "shop", Addr: "127.0.0.1:1", Status: "ready", Gate: mustHash(t)},
		{Host: own, Kind: "service", Account: "abc", App: "shop", Addr: "127.0.0.1:1", Status: "ready", Platform: true},
		{Host: "inst.example.com", Kind: "instance", Account: "abc", App: "shop", Socket: "/s/i.sock", Status: "ready", Provisioned: true, Region: "eu"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if up := e.current()[own]; up.route.Host != "a.abc.oncarlos.com" {
		t.Fatalf("fixture: %s is %q's entry", own, up.route.Host)
	}
	if err := reg.ReplaceRegionalSet(own, []registry.RegionalDomain{{Host: own, Target: "inst.example.com", Account: "abc", App: "shop", Region: "eu"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if up := e.current()[own]; up.regional != regionalDeny || !up.regionalConflict {
		t.Errorf("%s = regional %v conflict %t route %q, want the regional deny over a real route", own, up.regional, up.regionalConflict, up.route.Host)
	}
}

func mustHash(t *testing.T) string {
	t.Helper()
	h, err := gate.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	return h
}
