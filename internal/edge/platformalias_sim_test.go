package edge

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// preBranchPlatformAliasFold is PlatformAliasFold as main had it before
// #1760, the oracle the simulation holds every ungated app and every socket
// alias to: it judged only ready platform rows with a socket.
func preBranchPlatformAliasFold(routes []registry.Route) (sources map[string]string, refused map[string]bool) {
	owners := map[platformAliasKey][]registry.Route{}
	held := map[string]bool{}
	for _, s := range routes {
		if s.Platform || s.IsSidecar() || s.App == "" || s.Socket == "" {
			continue
		}
		k := platformAliasKey{registry.EffectiveAccount(s.Account), s.App, s.Socket}
		owners[k] = append(owners[k], s)
		held[s.Socket] = true
	}
	sources, refused = map[string]string{}, map[string]bool{}
	for _, a := range routes {
		if !a.Platform || a.Socket == "" || a.Status != "ready" {
			continue
		}
		own := owners[platformAliasKey{registry.EffectiveAccount(a.Account), a.App, a.Socket}]
		switch {
		case a.App != "" && len(own) == 1 && own[0].Status == "ready":
			sources[a.Host] = own[0].Host
		case len(own) > 0 || held[a.Socket]:
			refused[a.Host] = true
		}
	}
	return sources, refused
}

// simWorld is one generated listing.
type simWorld struct {
	routes   []registry.Route
	aliases  []registry.RouteAlias
	regional []registry.RegionalDomain
	byHost   map[string]registry.Route
}

// genSimWorld draws static owners (gate, status, binding, channel), minted
// static platform rows (binding, canary, status), socket instances with
// their aliases, names attached to the minted rows (some colliding with a
// route's own name), a catch-all over the attached names' parent, and
// regional names over some minted rows whose target is an eligible,
// ungated instance of the same app.
func genSimWorld(r *rand.Rand) simWorld {
	w := simWorld{byHost: map[string]registry.Route{}}
	add := func(rt registry.Route) {
		if _, taken := w.byHost[rt.Host]; taken {
			return
		}
		w.byHost[rt.Host] = rt
		w.routes = append(w.routes, rt)
	}
	pick := func(xs ...string) string { return xs[r.Intn(len(xs))] }
	status := func(p float64) string {
		if r.Float64() < p {
			return "ready"
		}
		return pick("creating", "moving", "failed")
	}
	bind := func(rt *registry.Route) {
		switch r.Intn(8) {
		case 0:
			rt.Tunnel = "home"
		case 1:
			rt.Addr = "127.0.0.1:9"
		case 2:
			rt.Region = "fleet:blue"
		}
	}
	n := 0
	for _, acct := range []string{"abc", "xyz", ""} {
		for _, app := range []string{"a1", "a2", "a3"} {
			for range r.Intn(4) {
				n++
				rt := registry.Route{Host: fmt.Sprintf("o%d.example.com", n), Kind: "static", Account: acct, App: app,
					Channel: pick("", "stable", "edge", "beta"), Status: status(0.8), Provisioned: true}
				if r.Intn(3) == 0 {
					rt.Gate = "hash"
				}
				bind(&rt)
				add(rt)
			}
			for range r.Intn(3) {
				n++
				rt := registry.Route{Host: fmt.Sprintf("m%d.%s.apps.example", n, acct), Kind: "static", Account: acct, App: app,
					Channel: pick("", "stable", "edge"), Status: status(0.9), Platform: true}
				if r.Intn(5) == 0 {
					rt.Canary, rt.Channel = r.Intn(2) == 0, "canary/c1"
				}
				bind(&rt)
				add(rt)
				if r.Intn(4) == 0 {
					n++
					target := registry.Route{Host: fmt.Sprintf("ri%d.example.com", n), Kind: "instance", Account: acct, App: app,
						Socket: "/s/r.sock", Status: "ready", Provisioned: true, Region: "eu"}
					add(target)
					w.regional = append(w.regional, registry.RegionalDomain{Host: rt.Host, Target: target.Host,
						Account: registry.EffectiveAccount(acct), App: app, Region: "eu"})
				}
				for range r.Intn(3) {
					n++
					name := fmt.Sprintf("n%d.att%d.example.com", n, r.Intn(2))
					if r.Intn(10) == 0 {
						name = fmt.Sprintf("o%d.example.com", 1+r.Intn(n)) // collides with a route's own name
					}
					w.aliases = append(w.aliases, registry.RouteAlias{Alias: name, Host: rt.Host, Account: acct, App: app})
				}
			}
			if r.Intn(3) == 0 {
				n++
				sock := fmt.Sprintf("/s/%d.sock", r.Intn(4))
				add(registry.Route{Host: fmt.Sprintf("i%d.example.com", n), Kind: "instance", Account: acct, App: app,
					Socket: sock, Status: status(0.8)})
				add(registry.Route{Host: fmt.Sprintf("p%d.%s.apps.example", n, acct), Kind: "instance", Account: acct,
					App: pick(app, "a1"), Socket: fmt.Sprintf("/s/%d.sock", r.Intn(4)), Status: status(0.9), Platform: true})
			}
		}
	}
	add(registry.Route{Host: "catchall.example.com", Kind: "service", App: "c", Addr: "127.0.0.1:9", Status: "ready"})
	w.aliases = append(w.aliases, registry.RouteAlias{Alias: "*.att0.example.com", Host: "catchall.example.com"})
	return w
}

// The invariant (#1760, Paul's option A), over seeded random listings: a
// minted static platform name of an app with any gated static route is
// either refused or resolves to a ready, unbound, gated route of its own
// app (and then is not bound, not a canary, and has no ungated local route
// beside that one); a minted static name with no static route of its app is
// refused; for every other row the result is the pre-branch rule's. And
// over the map Reload builds (the production platform-alias entry, the
// attached-hostname fold, the regional fold, the final refusals, the
// catch-all lookup): no minted name of a gated app, no name attached to
// one and no regional name over one ever answers with an ungated route of
// that app, and a folded minted name routes no prefix of its own. A
// catch-all of another app may answer an attached name of a refused minted
// name, as main answers any unrouted name.
func TestStaticPlatformAliasInvariantSimulation(t *testing.T) {
	r := rand.New(rand.NewSource(1760))
	e := &Edge{}
	// hits counts each branch the listings reached, so the run cannot pass
	// by never generating the case it checks.
	hits := map[string]int{}
	for iter := range 2000 {
		w := genSimWorld(r)
		sources, refused := PlatformAliasFold(w.routes)
		oldSources, oldRefused := preBranchPlatformAliasFold(w.routes)
		v := FleetArmVerdict(w.routes, ForwardOwners{}, false, false)
		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("iteration %d: "+format, append([]any{iter}, args...)...)
		}
		type appK struct{ acct, app string }
		keyOf := func(rt registry.Route) appK { return appK{registry.EffectiveAccount(rt.Account), rt.App} }
		owners := map[appK][]registry.Route{}
		for _, rt := range w.routes {
			if !rt.Platform && !rt.IsSidecar() && rt.Kind == "static" {
				owners[keyOf(rt)] = append(owners[keyOf(rt)], rt)
			}
		}
		gatedApp := func(k appK) bool {
			for _, o := range owners[k] {
				if o.Gate != "" {
					return true
				}
			}
			return false
		}
		// The map as Reload builds it, in Reload's order.
		m := map[string]upstream{}
		for _, rt := range w.routes {
			if _, out := v.Refused[rt.Host]; out || rt.Status != "ready" || rt.IsSidecar() {
				continue
			}
			up := upstream{route: rt}
			if rt.Platform && r.Intn(2) == 0 {
				up.paths = map[string]string{"p": "catchall.example.com"} // its own stored path rows
			}
			m[rt.Host] = up
		}
		ownPaths := map[string]bool{}
		for h, up := range m {
			ownPaths[h] = up.paths != nil
		}
		foldPlatformAliases(m, w.routes, platformAliasEntry)
		// A folded static apex routes no prefix (Astra R4); a socket alias
		// keeps its own map, as on main.
		for h := range sources {
			up, ok := m[h]
			if !ok {
				continue
			}
			if up.staticApex && up.paths != nil {
				fail("folded static apex %s keeps a prefix map %v", h, up.paths)
			}
			if !up.staticApex && (up.paths != nil) != ownPaths[h] {
				fail("socket alias %s: prefix map %v, own map %t", h, up.paths, ownPaths[h])
			}
			if up.staticApex && ownPaths[h] {
				hits["folded apex with its own path rows"]++
			}
		}
		for _, a := range w.aliases {
			if _, taken := m[a.Alias]; taken {
				continue
			}
			if _, out := v.Refused[a.Host]; out {
				continue
			}
			if up, ok := m[a.Host]; ok {
				up.alias, up.platformAlias = true, false
				m[a.Alias] = up
			}
		}
		e.foldRegional(m, w.routes, w.regional)
		refusedHosts(m, v.Refused)
		// answersOpen reports whether name answers with an ungated route of
		// app k: the gated app's bytes without its gate.
		answersOpen := func(name string, k appK) (registry.Route, bool) {
			up, ok := lookupIn(m, name)
			if !ok || up.regional == regionalDeny {
				return registry.Route{}, false
			}
			return up.route, up.route.Host != "" && keyOf(up.route) == k && up.route.Gate == ""
		}
		regionalOver := map[string]bool{}
		for _, row := range w.regional {
			regionalOver[row.Host] = true
		}

		for _, a := range w.routes {
			if !a.Platform {
				continue
			}
			src, folded := sources[a.Host]
			if !isStaticPlatform(a) || a.Status != "ready" {
				if src != oldSources[a.Host] || refused[a.Host] != oldRefused[a.Host] {
					fail("%s: got (%q, %t), pre-branch (%q, %t)", a.Host, src, refused[a.Host], oldSources[a.Host], oldRefused[a.Host])
				}
				continue
			}
			k := keyOf(a)
			switch {
			case len(owners[k]) == 0:
				hits["no owner"]++
				if !refused[a.Host] {
					fail("%s: no static route of its app, not refused", a.Host)
				}
			case !gatedApp(k):
				hits["ungated"]++
				if folded || refused[a.Host] || oldSources[a.Host] != "" || oldRefused[a.Host] {
					fail("%s: ungated app's name changed: (%q, %t)", a.Host, src, refused[a.Host])
				}
				continue
			case folded:
				hits["folded"]++
				o := w.byHost[src]
				if o.Gate == "" || o.Status != "ready" || staticBound(o) || o.Platform || keyOf(o) != k {
					fail("%s resolves to %s (gate %q, %s, bound %t), not a ready, unbound, gated route of its app", a.Host, o.Host, o.Gate, o.Status, staticBound(o))
				}
				if staticBound(a) || a.Canary || strings.HasPrefix(a.Channel, "canary/") {
					fail("%s is bound or a canary and was folded", a.Host)
				}
				for _, other := range owners[k] {
					if other.Status == "ready" && !staticBound(other) && (other.Gate == "" || other.Host != src) {
						fail("%s folded onto %s beside another local route %s", a.Host, src, other.Host)
					}
				}
				if regionalOver[a.Host] {
					hits["regional over a folded apex"]++
					if up := m[a.Host]; up.regional != regionalDeny || !up.regionalConflict {
						fail("regional name over folded %s is not denied as over a real route: %+v", a.Host, up.regional)
					}
				}
			case !refused[a.Host]:
				fail("%s: gated app's name neither folded nor refused", a.Host)
			default:
				hits["gated refused"]++
			}
			if refused[a.Host] {
				if _, ok := v.Refused[a.Host]; !ok {
					fail("%s refused by the fold, not by FleetArmVerdict", a.Host)
				}
				if _, ok := lookupIn(m, a.Host); ok {
					fail("refused %s is answered", a.Host)
				}
			}
			// The gated app's bytes never answer open: not on the minted
			// name, nor on any name attached to it.
			if rt, open := answersOpen(a.Host, k); open {
				fail("minted %s of a gated app answers with ungated %s", a.Host, rt.Host)
			}
			for _, al := range w.aliases {
				if al.Host != a.Host || strings.HasPrefix(al.Alias, "*.") {
					continue
				}
				if _, isRow := w.byHost[al.Alias]; isRow {
					continue // a route's own name is the route's
				}
				if rt, open := answersOpen(al.Alias, k); open {
					fail("%s attached to %s of a gated app answers with ungated %s", al.Alias, a.Host, rt.Host)
				}
				if refused[a.Host] {
					if up, ok := lookupIn(m, al.Alias); ok && up.route.Host == "catchall.example.com" {
						hits["attached to refused, another app's catch-all answers"]++
					}
				}
			}
		}
	}
	t.Logf("branches reached: %v", hits)
	for _, branch := range []string{"no owner", "ungated", "folded", "gated refused", "regional over a folded apex",
		"attached to refused, another app's catch-all answers", "folded apex with its own path rows"} {
		if hits[branch] < 50 {
			t.Errorf("branch %q reached %d times, want at least 50: %v", branch, hits[branch], hits)
		}
	}
}
