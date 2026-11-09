package domains_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
)

// #724: a customer attaches a hostname and THEN adds the record, as the
// attach output tells them to. The box's caching resolver has already
// answered NXDOMAIN for the name and holds that for the zone's SOA minimum,
// so every pass inside that window reads "" and the alias stays unpublished.
// ResolveFresh asks without the cache. For a name that was not "pointing"
// before the pass it decides the verdict, so the cache is never asked about
// a name that may not exist yet; for a name that was "pointing" it may only
// UPGRADE the cached verdict back to "pointing", never make it worse.

const edgeIP = "203.0.113.7"

func freshCfg(cached, fresh func(string) ([]string, error), calls *[]string) domains.Config {
	return domains.Config{
		AppsDomain: "oncarlos.test",
		EdgeIPs:    func() []string { return []string{edgeIP} },
		Resolve:    cached,
		ResolveFresh: func(host string) ([]string, error) {
			*calls = append(*calls, host)
			return fresh(host)
		},
		Now: func() time.Time { return time.Unix(5000, 0) },
	}
}

func nxdomain(string) ([]string, error) {
	return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
}

func pointingAt(string) ([]string, error) { return []string{edgeIP}, nil }

func aliasStatus(t *testing.T, reg *registry.Registry, alias string) string {
	t.Helper()
	aliases, err := reg.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range aliases {
		if a.Alias == alias {
			return a.DNSStatus
		}
	}
	t.Fatalf("alias %s not found", alias)
	return ""
}

func regWithAlias(t *testing.T, alias string) *registry.Registry {
	t.Helper()
	reg := regWith(t, registry.Route{Host: "app.acct.oncarlos.test", Kind: "service", Addr: "10.0.0.1:1", Status: "ready"})
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: alias, Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestStampHealthFreshLookupBeatsCachedNXDOMAIN(t *testing.T) {
	reg := regWithAlias(t, "shop.example.com")
	var calls []string
	cfg := freshCfg(func(h string) ([]string, error) {
		if h == "shop.example.com" {
			return nxdomain(h)
		}
		return pointingAt(h)
	}, pointingAt, &calls)
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if got := aliasStatus(t, reg, "shop.example.com"); got != "pointing" {
		t.Fatalf("alias dns_status = %q, want pointing: the uncached answer says the record is live", got)
	}
}

func TestStampHealthFreshLookupBeatsCachedElsewhere(t *testing.T) {
	// The customer moved the name from another host: the cache still holds
	// the old record until its TTL runs out.
	reg := regWithAlias(t, "shop.example.com")
	var calls []string
	cfg := freshCfg(func(h string) ([]string, error) {
		if h == "shop.example.com" {
			return []string{"198.51.100.9"}, nil
		}
		return pointingAt(h)
	}, pointingAt, &calls)
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if got := aliasStatus(t, reg, "shop.example.com"); got != "pointing" {
		t.Fatalf("alias dns_status = %q, want pointing", got)
	}
}

// A name that was "pointing" keeps the cached-first path: the fresh answer
// may only raise the cached verdict back to "pointing", never lower it.
// This is the invariant that stops the fresh path unpublishing a name.
func TestStampHealthFreshLookupNeverDowngrades(t *testing.T) {
	cases := map[string]func(string) ([]string, error){
		"fresh NXDOMAIN":  nxdomain,
		"fresh failure":   func(string) ([]string, error) { return nil, errors.New("timeout") },
		"fresh elsewhere": func(string) ([]string, error) { return []string{"198.51.100.9"}, nil },
	}
	for name, fresh := range cases {
		t.Run(name, func(t *testing.T) {
			reg := regWithAlias(t, "shop.example.com")
			stampAlias(t, reg, "shop.example.com", "pointing")
			var calls []string
			cfg := freshCfg(func(h string) ([]string, error) {
				if h == "shop.example.com" {
					return nxdomain(h)
				}
				return pointingAt(h)
			}, fresh, &calls)
			if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
				t.Fatal(err)
			}
			if got := aliasStatus(t, reg, "shop.example.com"); got != "" {
				t.Fatalf("alias dns_status = %q, want \"\" (the cached verdict stands)", got)
			}
		})
	}
}

func TestStampHealthFreshLookupOnlyWhereItCanHelp(t *testing.T) {
	reg := regWith(t,
		registry.Route{Host: "app.acct.oncarlos.test", Kind: "service", Addr: "10.0.0.1:1", Status: "ready"},
		registry.Route{Host: "gone.acct.oncarlos.test", Kind: "service", Addr: "10.0.0.1:2", Status: "ready"},
	)
	for _, a := range []string{"live.example.com", "new.example.com"} {
		if err := reg.UpsertAlias(registry.RouteAlias{Alias: a, Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
			t.Fatal(err)
		}
	}
	stampAlias(t, reg, "live.example.com", "pointing")
	var calls []string
	cfg := freshCfg(func(h string) ([]string, error) {
		switch h {
		case "new.example.com", "gone.acct.oncarlos.test":
			return nxdomain(h)
		}
		return pointingAt(h)
	}, pointingAt, &calls)
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	// Already pointing: no second lookup. Under the apps domain: the
	// platform's own zone, not a customer's, so nothing to bypass.
	if len(calls) != 1 || calls[0] != "new.example.com" {
		t.Fatalf("fresh lookups = %v, want only [new.example.com]", calls)
	}
	if got := mustGet(t, reg, "gone.acct.oncarlos.test"); got.DNSStatus != "" {
		t.Fatalf("apps-domain route = %q, want \"\"", got.DNSStatus)
	}
}

func TestStampHealthFreshLookupLeavesResolverFailureAlone(t *testing.T) {
	// Our resolver failing on a published name is not a customer verdict to
	// second-guess: the existing hold-last-verdict rule applies untouched.
	reg := regWithAlias(t, "shop.example.com")
	stampAlias(t, reg, "shop.example.com", "pointing")
	var calls []string
	cfg := freshCfg(func(h string) ([]string, error) {
		if h == "shop.example.com" {
			return nil, errors.New("SERVFAIL")
		}
		return pointingAt(h)
	}, pointingAt, &calls)
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("fresh lookups = %v, want none on a resolver failure", calls)
	}
	if got := aliasStatus(t, reg, "shop.example.com"); got != "pointing" {
		t.Fatalf("alias dns_status = %q, want pointing held", got)
	}
}

// Astra R1 P2-4: abandoned attaches never point here, so the eligible set
// grows without bound. Each pass does at most freshPassMax fresh lookups,
// and the random order works through the whole backlog across passes.
func TestStampHealthFreshLookupsAreBoundedAndFair(t *testing.T) {
	defer domains.SetFreshPassMax(2)()
	reg := regWith(t, registry.Route{Host: "app.acct.oncarlos.test", Kind: "service", Addr: "10.0.0.1:1", Status: "ready"})
	names := []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com"}
	for _, a := range names {
		if err := reg.UpsertAlias(registry.RouteAlias{Alias: a, Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
			t.Fatal(err)
		}
	}
	var calls []string
	cfg := freshCfg(func(h string) ([]string, error) {
		if h == "app.acct.oncarlos.test" {
			return pointingAt(h)
		}
		return nxdomain(h)
	}, nxdomain, &calls)
	seen := map[string]bool{}
	for pass := 0; pass < 60; pass++ {
		calls = nil
		if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
		if len(calls) != 2 {
			t.Fatalf("pass %d made %d fresh lookups, want 2", pass, len(calls))
		}
		for _, c := range calls {
			seen[c] = true
		}
	}
	for _, n := range names {
		if !seen[n] {
			t.Errorf("%s never got a fresh lookup in 60 passes", n)
		}
	}
}

// Astra R2 P2-3: names that can never get a fresh lookup (sidecar hosts
// under .internal) take no share of the budget, so a customer alias is
// asked every pass however many of them there are.
func TestStampHealthSpecialUseNamesTakeNoBudget(t *testing.T) {
	defer domains.SetFreshPassMax(1)()
	routes := []registry.Route{{Host: "app.acct.oncarlos.test", Kind: "service", Addr: "10.0.0.1:1", Status: "ready"}}
	for i := 0; i < 80; i++ {
		routes = append(routes, registry.Route{Host: fmt.Sprintf("bot%d.app.acct.sidecar.internal", i), Kind: "service", Addr: "10.0.0.1:1", Status: "ready"})
	}
	reg := regWith(t, routes...)
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "shop.example.com", Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
		t.Fatal(err)
	}
	var calls []string
	cfg := freshCfg(func(h string) ([]string, error) {
		if h == "app.acct.oncarlos.test" {
			return pointingAt(h)
		}
		return nxdomain(h)
	}, nxdomain, &calls)
	for pass := 0; pass < 5; pass++ {
		calls = nil
		if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
		if len(calls) != 1 || calls[0] != "shop.example.com" {
			t.Fatalf("pass %d fresh lookups = %v, want [shop.example.com]", pass, calls)
		}
	}
}

func stampAlias(t *testing.T, reg *registry.Registry, alias, status string) {
	t.Helper()
	if err := reg.SetAliasDNSStatus(alias, status, 4000); err != nil {
		t.Fatal(err)
	}
}

// counted wraps a cached resolver and records every name it is asked about.
func counted(resolve func(string) ([]string, error), asked map[string]int) func(string) ([]string, error) {
	return func(h string) ([]string, error) {
		asked[h]++
		return resolve(h)
	}
}

// #724 follow-up: a name that was not "pointing" before this pass is looked
// at fresh FIRST, so the box's cached resolver never hears about it while
// the record may not exist yet. A cached query would plant a "no such name"
// in systemd-resolved and the VPC resolver for the SOA minimum, and the
// cert issuer reads those caches.
func TestStampHealthNewNameIsLookedAtFreshFirst(t *testing.T) {
	cases := []struct {
		name  string
		fresh func(string) ([]string, error)
		want  string
	}{
		{"record absent", nxdomain, ""},
		{"record pointing", pointingAt, "pointing"},
		{"record elsewhere", func(string) ([]string, error) { return []string{"198.51.100.9"}, nil }, "elsewhere"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := regWithAlias(t, "shop.example.com")
			asked := map[string]int{}
			var calls []string
			// The cached resolver would say not-found, the primed answer.
			cfg := freshCfg(counted(func(h string) ([]string, error) {
				if h == "shop.example.com" {
					return nxdomain(h)
				}
				return pointingAt(h)
			}, asked), tc.fresh, &calls)
			if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
				t.Fatal(err)
			}
			if got := aliasStatus(t, reg, "shop.example.com"); got != tc.want {
				t.Fatalf("alias dns_status = %q, want %q", got, tc.want)
			}
			if asked["shop.example.com"] != 0 {
				t.Fatalf("cached resolver asked about shop.example.com %d times, want 0", asked["shop.example.com"])
			}
			if len(calls) != 1 || calls[0] != "shop.example.com" {
				t.Fatalf("fresh lookups = %v, want [shop.example.com]", calls)
			}
		})
	}
}

// Routes are stamped the same way as aliases: a custom-domain route that
// was not pointing is looked at fresh first.
func TestStampHealthNewRouteIsLookedAtFreshFirst(t *testing.T) {
	reg := regWith(t, registry.Route{Host: "shop.example.com", Kind: "service", Addr: "10.0.0.1:1", Status: "ready"})
	asked := map[string]int{}
	var calls []string
	cfg := freshCfg(counted(nxdomain, asked), pointingAt, &calls)
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, "shop.example.com").DNSStatus; got != "pointing" {
		t.Fatalf("route dns_status = %q, want pointing", got)
	}
	if asked["shop.example.com"] != 0 {
		t.Fatalf("cached resolver asked about shop.example.com %d times, want 0", asked["shop.example.com"])
	}
}

// A fresh lookup that FAILS (no authority, backoff, timeout) decides
// nothing: the cached path stamps exactly as it did before #724.
func TestStampHealthFreshErrorFallsBackToCached(t *testing.T) {
	failing := func(string) ([]string, error) { return nil, errors.New("fresh dns: no authoritative answer") }
	cases := []struct {
		name   string
		cached func(string) ([]string, error)
		want   string
	}{
		{"cached pointing", pointingAt, "pointing"},
		{"cached not-found", nxdomain, ""},
		{"cached elsewhere", func(string) ([]string, error) { return []string{"198.51.100.9"}, nil }, "elsewhere"},
		{"cached failure", func(string) ([]string, error) { return nil, errors.New("SERVFAIL") }, "unresolved"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := regWithAlias(t, "shop.example.com")
			asked := map[string]int{}
			var calls []string
			cfg := freshCfg(counted(func(h string) ([]string, error) {
				if h == "shop.example.com" {
					return tc.cached(h)
				}
				return pointingAt(h)
			}, asked), failing, &calls)
			if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
				t.Fatal(err)
			}
			if asked["shop.example.com"] != 1 {
				t.Fatalf("cached resolver asked about shop.example.com %d times, want 1", asked["shop.example.com"])
			}
			if len(calls) != 1 {
				t.Fatalf("fresh lookups = %v, want exactly one (no second try in the upgrade)", calls)
			}
			if got := aliasStatus(t, reg, "shop.example.com"); got != tc.want {
				t.Fatalf("alias dns_status = %q, want %q", got, tc.want)
			}
		})
	}
}

// A name that was "pointing" is decided by the cached path, as before: a
// positive cache entry is cheap and cannot be a primed miss. The upgrade
// still re-raises a cached "" when the fresh look says pointing.
func TestStampHealthPointingNameStaysCachedFirst(t *testing.T) {
	t.Run("cached pointing", func(t *testing.T) {
		reg := regWithAlias(t, "shop.example.com")
		stampAlias(t, reg, "shop.example.com", "pointing")
		asked := map[string]int{}
		var calls []string
		cfg := freshCfg(counted(pointingAt, asked), nxdomain, &calls)
		if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
		if asked["shop.example.com"] != 1 || len(calls) != 0 {
			t.Fatalf("cached asked %d, fresh %v; want cached once and no fresh look", asked["shop.example.com"], calls)
		}
		if got := aliasStatus(t, reg, "shop.example.com"); got != "pointing" {
			t.Fatalf("alias dns_status = %q, want pointing", got)
		}
	})
	t.Run("cached not-found, fresh pointing", func(t *testing.T) {
		reg := regWithAlias(t, "shop.example.com")
		stampAlias(t, reg, "shop.example.com", "pointing")
		asked := map[string]int{}
		var calls []string
		cfg := freshCfg(counted(func(h string) ([]string, error) {
			if h == "shop.example.com" {
				return nxdomain(h)
			}
			return pointingAt(h)
		}, asked), pointingAt, &calls)
		if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
		if asked["shop.example.com"] != 1 {
			t.Fatalf("cached resolver asked about shop.example.com %d times, want 1 (cached first)", asked["shop.example.com"])
		}
		if got := aliasStatus(t, reg, "shop.example.com"); got != "pointing" {
			t.Fatalf("alias dns_status = %q, want pointing re-raised", got)
		}
	})
}

// Names past the per-pass fresh budget are stamped by the cached path, as
// before.
func TestStampHealthFreshFirstRespectsTheBudget(t *testing.T) {
	defer domains.SetFreshPassMax(1)()
	reg := regWithAlias(t, "a.example.com")
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "b.example.com", Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
		t.Fatal(err)
	}
	asked := map[string]int{}
	var calls []string
	cfg := freshCfg(counted(pointingAt, asked), func(string) ([]string, error) { return []string{"198.51.100.9"}, nil }, &calls)
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("fresh lookups = %v, want 1 (the budget)", calls)
	}
	freshName := calls[0]
	other := "a.example.com"
	if freshName == other {
		other = "b.example.com"
	}
	if asked[freshName] != 0 || asked[other] != 1 {
		t.Fatalf("cached asked %v; want none for %s and once for %s", asked, freshName, other)
	}
	if got := aliasStatus(t, reg, freshName); got != "elsewhere" {
		t.Fatalf("%s = %q, want elsewhere (fresh)", freshName, got)
	}
	if got := aliasStatus(t, reg, other); got != "pointing" {
		t.Fatalf("%s = %q, want pointing (cached)", other, got)
	}
}

// Apps-domain names (the platform's own zone) and names with no public
// zone are never eligible: cached only, no fresh call.
func TestStampHealthIneligibleNamesStayCached(t *testing.T) {
	reg := regWith(t,
		registry.Route{Host: "app.acct.oncarlos.test", Kind: "service", Addr: "10.0.0.1:1", Status: "ready"},
		registry.Route{Host: "bot.app.acct.sidecar.internal", Kind: "service", Addr: "10.0.0.1:2", Status: "ready"},
	)
	asked := map[string]int{}
	var calls []string
	cfg := freshCfg(counted(pointingAt, asked), pointingAt, &calls)
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("fresh lookups = %v, want none", calls)
	}
	for _, h := range []string{"app.acct.oncarlos.test", "bot.app.acct.sidecar.internal"} {
		if asked[h] != 1 {
			t.Fatalf("cached resolver asked about %s %d times, want 1", h, asked[h])
		}
	}
}

// Astra R1 P1 on #724 follow-up: new names must not spend the fresh budget
// a published name needs. A "pointing" alias whose cache has gone stale
// (NXDOMAIN) but whose record still points here is re-checked before any
// fresh-first name, so it stays published; new names past the budget get
// the cached look.
func TestStampHealthUpgradesBeforeFreshFirst(t *testing.T) {
	defer domains.SetFreshPassMax(2)()
	newNames := []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com"}
	for pass := 0; pass < 20; pass++ {
		reg := regWithAlias(t, "live.example.com")
		stampAlias(t, reg, "live.example.com", "pointing")
		for _, n := range newNames {
			if err := reg.UpsertAlias(registry.RouteAlias{Alias: n, Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
				t.Fatal(err)
			}
		}
		asked := map[string]int{}
		var calls []string
		cfg := freshCfg(counted(func(h string) ([]string, error) {
			if h == "live.example.com" {
				return nxdomain(h)
			}
			return pointingAt(h)
		}, asked), func(h string) ([]string, error) {
			if h == "live.example.com" {
				return pointingAt(h)
			}
			return []string{"198.51.100.9"}, nil
		}, &calls)
		if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
		if got := aliasStatus(t, reg, "live.example.com"); got != "pointing" {
			t.Fatalf("pass %d: published alias = %q, want pointing (fresh calls %v)", pass, got, calls)
		}
		if len(calls) != 2 || calls[0] != "live.example.com" {
			t.Fatalf("pass %d: fresh lookups = %v, want live.example.com then one new name", pass, calls)
		}
		for _, n := range newNames {
			want, cached := "pointing", 1
			if n == calls[1] {
				want, cached = "elsewhere", 0
			}
			if got := aliasStatus(t, reg, n); got != want || asked[n] != cached {
				t.Fatalf("pass %d: %s = %q with %d cached queries, want %q with %d", pass, n, got, asked[n], want, cached)
			}
		}
	}
}

// realFresh is one FreshResolver kept across passes, as in production,
// for example.com served by a fake authority whose A answers can be
// switched off (silent) and on (pointing here). cached is what the box's
// cached resolver says about shop.example.com.
type realFresh struct {
	fa     *fakeAuthority
	live   *atomic.Bool
	cached *func(string) ([]string, error)
	asked  map[string]int // cached-resolver queries by name
	now    *time.Time
	cfg    domains.Config
}

func newRealFresh(t *testing.T) *realFresh {
	t.Helper()
	live := &atomic.Bool{}
	fa := startAuthority(t, "example.com", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		if !live.Load() {
			return false
		}
		r.Authoritative = true
		r.Answers = []dnsmessage.Resource{aRecord("shop.example.com.", edgeIP)}
		return true
	})
	rf := &realFresh{fa: fa, live: live, now: clock(), asked: map[string]int{}}
	cached := nxdomain
	rf.cached = &cached
	fresh := oneZone(fa).resolver(rf.now)
	rf.cfg = domains.Config{
		AppsDomain: "oncarlos.test",
		EdgeIPs:    func() []string { return []string{edgeIP} },
		Resolve: func(h string) ([]string, error) {
			rf.asked[h]++
			if h == "shop.example.com" {
				return (*rf.cached)(h)
			}
			return pointingAt(h)
		},
		// Wired exactly as domainsTickConfig wires production.
		ResolveFresh:   fresh.Resolve,
		ResolveUpgrade: fresh.ResolveUpgrade,
		FreshForget:    fresh.Forget,
		FreshStrike:    fresh.Strike,
		FreshRetain:    fresh.Retain,
		Now:            func() time.Time { return *rf.now },
	}
	return rf
}

func (rf *realFresh) pass(t *testing.T, reg *registry.Registry, live bool, cached func(string) ([]string, error)) {
	t.Helper()
	rf.live.Store(live)
	*rf.cached = cached
	if err := domains.StampHealth(context.Background(), reg, rf.cfg, nil); err != nil {
		t.Fatal(err)
	}
}

// INVARIANT GUARD (Astra R2 P1-1 on #724): a fresh failure recorded while
// a name was unpublished never suppresses a look after it is published.
// Passes A1 and A2: the new name's fresh look fails twice (silent zone,
// backoff recorded on the second) and the cache says pointing, so it is
// published. Pass B, inside the backoff: the cache has gone negative while
// the record still points here. The upgrade look must really be sent, and
// the name stays published.
func TestStampHealthPublicationClearsAnOnboardingBackoff(t *testing.T) {
	rf := newRealFresh(t)
	reg := regWithAlias(t, "shop.example.com")
	rf.pass(t, reg, false, pointingAt)
	rf.pass(t, reg, false, pointingAt)
	if got := aliasStatus(t, reg, "shop.example.com"); got != "pointing" {
		t.Fatalf("pass A: alias = %q, want pointing from the cached fallback", got)
	}
	sent := rf.fa.queries.Load()
	*rf.now = rf.now.Add(10 * time.Minute)
	rf.pass(t, reg, true, nxdomain)
	if rf.fa.queries.Load() == sent {
		t.Fatal("pass B: the upgrade look was suppressed by the onboarding failure's backoff")
	}
	if got := aliasStatus(t, reg, "shop.example.com"); got != "pointing" {
		t.Fatalf("pass B: alias = %q, want pointing (unpublished by a stale backoff)", got)
	}
}

// Control: a failure incurred while the name is published still backs off.
// The published name's upgrade look fails (pass A, cache negative: the
// record was really removed, so it stamps ""); inside the backoff no look
// is sent, however the authority answers now.
func TestStampHealthPublishedFailureStillBacksOff(t *testing.T) {
	rf := newRealFresh(t)
	reg := regWithAlias(t, "shop.example.com")
	stampAlias(t, reg, "shop.example.com", "pointing")
	rf.pass(t, reg, false, nxdomain)
	if got := aliasStatus(t, reg, "shop.example.com"); got != "" {
		t.Fatalf("pass A: alias = %q, want \"\" (cached removal stands)", got)
	}
	sent := rf.fa.queries.Load()
	if sent == 0 {
		t.Fatal("pass A sent no fresh look")
	}
	*rf.now = rf.now.Add(10 * time.Minute)
	rf.pass(t, reg, true, nxdomain)
	if rf.fa.queries.Load() != sent {
		t.Fatalf("pass B asked inside the backoff (%d -> %d)", sent, rf.fa.queries.Load())
	}
}

// INVARIANT GUARD (Fable R3 P2-1 on #724): two strikes before the cache.
// A new name's first fresh failure asks nobody else and leaves the stamp
// alone; the next pass asks fresh again. Only a second failure in a row
// takes the cached look, and then the backoff holds (no exchange on the
// pass after, and no Forget for a name that stays "").
func TestStampHealthNewNameTwoStrikes(t *testing.T) {
	t.Run("fails, fails", func(t *testing.T) {
		rf := newRealFresh(t)
		reg := regWithAlias(t, "shop.example.com")
		rf.pass(t, reg, false, nxdomain)
		if rf.asked["shop.example.com"] != 0 {
			t.Fatal("pass A: first fresh failure asked the cache")
		}
		if a := aliasRow(t, reg, "shop.example.com"); a.DNSStatus != "" || a.DNSCheckedAt != 0 {
			t.Fatalf("pass A: stamp %q at %d, want untouched", a.DNSStatus, a.DNSCheckedAt)
		}
		sent := rf.fa.queries.Load()
		rf.pass(t, reg, false, nxdomain)
		if rf.fa.queries.Load() == sent {
			t.Fatal("pass B: no fresh retry after the first failure")
		}
		if rf.asked["shop.example.com"] != 1 {
			t.Fatalf("pass B: cached asked %d times, want 1 (second strike)", rf.asked["shop.example.com"])
		}
		if a := aliasRow(t, reg, "shop.example.com"); a.DNSStatus != "" || a.DNSCheckedAt == 0 {
			t.Fatalf("pass B: stamp %q at %d, want the cached \"\" stamped", a.DNSStatus, a.DNSCheckedAt)
		}
		sent = rf.fa.queries.Load()
		rf.pass(t, reg, true, nxdomain)
		if rf.fa.queries.Load() != sent {
			t.Fatal("pass C: asked inside the backoff (Forget called for a name that stayed \"\")")
		}
	})
	t.Run("fails, then answers", func(t *testing.T) {
		rf := newRealFresh(t)
		reg := regWithAlias(t, "shop.example.com")
		rf.pass(t, reg, false, nxdomain)
		rf.pass(t, reg, true, nxdomain)
		if got := aliasStatus(t, reg, "shop.example.com"); got != "pointing" {
			t.Fatalf("pass B: alias = %q, want pointing", got)
		}
		if rf.asked["shop.example.com"] != 0 {
			t.Fatalf("cached asked %d times, want 0", rf.asked["shop.example.com"])
		}
	})
}

func aliasRow(t *testing.T, reg *registry.Registry, alias string) registry.RouteAlias {
	t.Helper()
	aliases, err := reg.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range aliases {
		if a.Alias == alias {
			return a
		}
	}
	t.Fatalf("alias %s not found", alias)
	return registry.RouteAlias{}
}

// deepCfg is production wiring over deepWorld, with a cached resolver that
// says NXDOMAIN for name and counts its queries.
func deepCfg(t *testing.T, name string, asked map[string]int) (domains.Config, *world) {
	t.Helper()
	w, _ := deepWorld(t)
	fresh := w.resolver(clock())
	return domains.Config{
		AppsDomain: "oncarlos.test",
		EdgeIPs:    func() []string { return []string{edgeIP} },
		Resolve: counted(func(h string) ([]string, error) {
			if h == name {
				return nxdomain(h)
			}
			return pointingAt(h)
		}, asked),
		ResolveFresh:   fresh.Resolve,
		ResolveUpgrade: fresh.ResolveUpgrade,
		FreshForget:    fresh.Forget,
		FreshStrike:    fresh.Strike,
		FreshRetain:    fresh.Retain,
		Now:            func() time.Time { return time.Unix(5000, 0) },
	}, w
}

// INVARIANT GUARD (Astra R3 P1 on #724, and P1 on 259abef0): a published
// name under a delegation deeper than the top-down walk follows stays
// published: its upgrade look asks the nearest zones, climbing past a
// label that is no zone (deepGapName) as main did. The same name as a NEW
// candidate never takes that look: nothing below the registrable domain
// reaches the cache.
func TestStampHealthDeepDelegation(t *testing.T) {
	for _, name := range []string{deepName, deepGapName} {
		t.Run("published "+name, func(t *testing.T) {
			asked := map[string]int{}
			cfg, _ := deepCfg(t, name, asked)
			reg := regWithAlias(t, name)
			stampAlias(t, reg, name, "pointing")
			if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
				t.Fatal(err)
			}
			if got := aliasStatus(t, reg, name); got != "pointing" {
				t.Fatalf("published alias = %q, want pointing", got)
			}
		})
		t.Run("new "+name, func(t *testing.T) {
			asked := map[string]int{}
			cfg, w := deepCfg(t, name, asked)
			reg := regWithAlias(t, name)
			if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
				t.Fatal(err)
			}
			noCachedBelow(t, w, name, "example.com")
			if asked[name] != 0 {
				t.Fatalf("cached resolver asked about %s on the first failure", name)
			}
		})
	}
}

// worldCfg is production wiring over w's resolver, with a cached resolver
// that says NXDOMAIN for name and counts its queries in asked.
func worldCfg(w *world, name string, asked map[string]int, edges ...string) (domains.Config, *domains.FreshResolver) {
	fresh := w.resolver(clock())
	return domains.Config{
		AppsDomain: "oncarlos.test",
		EdgeIPs:    func() []string { return append([]string{edgeIP}, edges...) },
		Resolve: counted(func(h string) ([]string, error) {
			if h == name {
				return nxdomain(h)
			}
			return pointingAt(h)
		}, asked),
		ResolveFresh:   fresh.Resolve,
		ResolveUpgrade: fresh.ResolveUpgrade,
		FreshForget:    fresh.Forget,
		FreshStrike:    fresh.Strike,
		FreshRetain:    fresh.Retain,
		Now:            func() time.Time { return time.Unix(5000, 0) },
	}, fresh
}

// INVARIANT GUARD (item 1 of the last round on #724): an authoritative
// NODATA never sends a new name to the cache. A name with only an AAAA
// record pointing at an IPv6 edge is "pointing" from the same server's AAAA
// answer; a name that exists with no address record (a TXT there before
// the CNAME, an _acme-challenge child) is stamped "". Zero cached queries
// for the name either way: the cache would keep a per-type negative.
func TestStampHealthNoDataNeverAsksTheCache(t *testing.T) {
	const edge6 = "2001:db8::7"
	for name, tc := range map[string]struct {
		aaaa func(dnsmessage.Question, *dnsmessage.Message) bool
		want string
	}{
		"AAAA only, pointing at an IPv6 edge": {authoritative(aaaaRecord("shop.example.com.", edge6)), "pointing"},
		"AAAA only, elsewhere":                {authoritative(aaaaRecord("shop.example.com.", "2001:db8::99")), "elsewhere"},
		"TXT only":                            {nodata("example.com"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := oneZone(startAuthority(t, "example.com", byType(nodata("example.com"), tc.aaaa)))
			asked := map[string]int{}
			cfg, _ := worldCfg(w, "shop.example.com", asked, edge6)
			reg := regWithAlias(t, "shop.example.com")
			if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
				t.Fatal(err)
			}
			if a := aliasRow(t, reg, "shop.example.com"); a.DNSStatus != tc.want || a.DNSCheckedAt == 0 {
				t.Fatalf("alias stamp = %q at %d, want %q stamped this pass", a.DNSStatus, a.DNSCheckedAt, tc.want)
			}
			if asked["shop.example.com"] != 0 {
				t.Fatalf("cached resolver asked about shop.example.com %d times, want 0", asked["shop.example.com"])
			}
			noCachedBelow(t, w, "shop.example.com", "example.com")
		})
	}
}

// INVARIANT GUARD (Astra P1 of the last round on #724): example.com's only
// nameserver host is eu.example.com, on the path of shop.eu.example.com.
// Published, the name stays "pointing" while the cache says NXDOMAIN: its
// upgrade look may ask the cache for that host. As a NEW candidate the
// same name still sends no cached query below the registrable domain.
func TestStampHealthOnPathOnlyNameserver(t *testing.T) {
	const name = "shop.eu.example.com"
	t.Run("published", func(t *testing.T) {
		cfg, _ := worldCfg(onPathWorld(t), name, map[string]int{})
		reg := regWithAlias(t, name)
		stampAlias(t, reg, name, "pointing")
		if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
		if got := aliasStatus(t, reg, name); got != "pointing" {
			t.Fatalf("published alias = %q, want pointing", got)
		}
	})
	t.Run("new", func(t *testing.T) {
		w := onPathWorld(t)
		asked := map[string]int{}
		cfg, _ := worldCfg(w, name, asked)
		reg := regWithAlias(t, name)
		if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
		noCachedBelow(t, w, name, "example.com")
		if asked[name] != 0 {
			t.Fatalf("cached resolver asked about %s %d times, want 0", name, asked[name])
		}
	})
}

// INVARIANT GUARD (strike map overflow, last round on #724): a new name's
// first fresh failure is held; then the two-strike map overflows with
// other names' failures; the name's second failure, on the next pass,
// still takes the cached look instead of being held again.
func TestStampHealthStrikeSurvivesAFullMap(t *testing.T) {
	w := oneZone(startAuthority(t, "example.com", nil))
	asked := map[string]int{}
	cfg, fresh := worldCfg(w, "shop.example.com", asked)
	reg := regWithAlias(t, "shop.example.com")
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if asked["shop.example.com"] != 0 || aliasRow(t, reg, "shop.example.com").DNSCheckedAt != 0 {
		t.Fatal("pass A: the first fresh failure was not held")
	}
	for i := 0; i < 2*domains.FreshMaxBackoff; i++ {
		fresh.Strike(fmt.Sprintf("n%d.example.net", i))
	}
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if asked["shop.example.com"] != 1 || aliasRow(t, reg, "shop.example.com").DNSCheckedAt == 0 {
		t.Fatalf("pass B: cached asked %d times, want 1: the pending strike was forgotten and the name held again", asked["shop.example.com"])
	}
}

// Fable P3 of the last round: a hostname carried by two rows (a route and
// an alias) is decided once per pass. Decided twice, the second row's
// fresh failure would be the second strike inside the same pass and take
// the cached look the first had just held.
func TestStampHealthDecidesAHostOncePerPass(t *testing.T) {
	const name = "shop.example.com"
	fa := startAuthority(t, "example.com", nil)
	w := oneZone(fa)
	asked := map[string]int{}
	cfg, _ := worldCfg(w, name, asked)
	reg := regWith(t,
		registry.Route{Host: "app.acct.oncarlos.test", Kind: "service", Addr: "10.0.0.1:1", Status: "ready"},
		registry.Route{Host: name, Kind: "service", Addr: "10.0.0.1:2", Status: "ready"},
	)
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: name, Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
		t.Fatal(err)
	}
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if asked[name] != 0 {
		t.Fatalf("pass A: cached asked about %s %d times, want 0 (one held first strike)", name, asked[name])
	}
	if rt, a := mustGet(t, reg, name), aliasRow(t, reg, name); rt.DNSCheckedAt != 0 || a.DNSCheckedAt != 0 {
		t.Fatalf("pass A: route checked at %d, alias at %d; want both held", rt.DNSCheckedAt, a.DNSCheckedAt)
	}
	sent := fa.queries.Load()
	// Pass B: the second strike. One fresh look, one cached look, and the
	// verdict on both rows.
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if fa.queries.Load() == sent || asked[name] != 1 {
		t.Fatalf("pass B: %d more fresh queries and %d cached; want a fresh retry and exactly one cached look", fa.queries.Load()-sent, asked[name])
	}
	if rt, a := mustGet(t, reg, name), aliasRow(t, reg, name); rt.DNSCheckedAt == 0 || a.DNSCheckedAt == 0 {
		t.Fatalf("pass B: route checked at %d, alias at %d; want both stamped", rt.DNSCheckedAt, a.DNSCheckedAt)
	}
}

// Fable R3 P2-2: never-checked names get the fresh budget before standing
// non-pointing ones, and a lookup answered from the backoff costs none.
func TestStampHealthFreshBudgetOrder(t *testing.T) {
	defer domains.SetFreshPassMax(1)()
	t.Run("never checked first", func(t *testing.T) {
		for trial := 0; trial < 10; trial++ {
			reg := regWithAlias(t, "old.example.com")
			if err := reg.SetAliasDNSStatus("old.example.com", "elsewhere", 100); err != nil {
				t.Fatal(err)
			}
			if err := reg.UpsertAlias(registry.RouteAlias{Alias: "new.example.com", Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
				t.Fatal(err)
			}
			var calls []string
			cfg := freshCfg(pointingAt, nxdomain, &calls)
			if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
				t.Fatal(err)
			}
			if len(calls) != 1 || calls[0] != "new.example.com" {
				t.Fatalf("fresh lookups = %v, want [new.example.com]", calls)
			}
		}
	})
	// Distinct from never-checked-first: both names have been checked, and
	// the one checked longest ago gets the budget.
	t.Run("oldest check first", func(t *testing.T) {
		for trial := 0; trial < 10; trial++ {
			reg := regWithAlias(t, "recent.example.com")
			if err := reg.UpsertAlias(registry.RouteAlias{Alias: "stale.example.com", Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
				t.Fatal(err)
			}
			for alias, at := range map[string]int64{"recent.example.com": 300, "stale.example.com": 200} {
				if err := reg.SetAliasDNSStatus(alias, "elsewhere", at); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			cfg := freshCfg(pointingAt, nxdomain, &calls)
			if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
				t.Fatal(err)
			}
			if len(calls) != 1 || calls[0] != "stale.example.com" {
				t.Fatalf("fresh lookups = %v, want [stale.example.com]", calls)
			}
		}
	})
	t.Run("backoff hits are free", func(t *testing.T) {
		reg := regWithAlias(t, "a.example.com")
		if err := reg.UpsertAlias(registry.RouteAlias{Alias: "b.example.com", Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
			t.Fatal(err)
		}
		for alias, at := range map[string]int64{"a.example.com": 100, "b.example.com": 200} {
			if err := reg.SetAliasDNSStatus(alias, "elsewhere", at); err != nil {
				t.Fatal(err)
			}
		}
		var calls []string
		cfg := freshCfg(pointingAt, func(h string) ([]string, error) {
			if h == "a.example.com" {
				return nil, fmt.Errorf("%w", domains.ErrFreshBackingOff)
			}
			return nxdomain(h)
		}, &calls)
		if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
		if len(calls) != 2 {
			t.Fatalf("fresh lookups = %v, want both: the backoff hit cost nothing", calls)
		}
	})
}

// Fable R3 P2-3: past the budget, a published name keeps its cached
// verdict (no upgrade look), by count and by time.
func TestStampHealthPublishedNamePastTheBudget(t *testing.T) {
	setup := func(t *testing.T) (*registry.Registry, domains.Config, *[]string) {
		reg := regWithAlias(t, "a.example.com")
		if err := reg.UpsertAlias(registry.RouteAlias{Alias: "b.example.com", Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
			t.Fatal(err)
		}
		stampAlias(t, reg, "a.example.com", "pointing")
		stampAlias(t, reg, "b.example.com", "pointing")
		var calls []string
		cfg := freshCfg(func(h string) ([]string, error) {
			if h == "app.acct.oncarlos.test" {
				return pointingAt(h)
			}
			return nxdomain(h)
		}, pointingAt, &calls)
		return reg, cfg, &calls
	}
	t.Run("count", func(t *testing.T) {
		defer domains.SetFreshPassMax(1)()
		reg, cfg, calls := setup(t)
		if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
		if len(*calls) != 1 {
			t.Fatalf("fresh lookups = %v, want 1", *calls)
		}
		other := "a.example.com"
		if (*calls)[0] == other {
			other = "b.example.com"
		}
		if aliasStatus(t, reg, (*calls)[0]) != "pointing" || aliasStatus(t, reg, other) != "" {
			t.Fatalf("looked-at name raised and the other on its cached \"\" expected")
		}
	})
	t.Run("time", func(t *testing.T) {
		defer domains.SetFreshPassTime(0)()
		reg, cfg, calls := setup(t)
		if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
		if len(*calls) != 0 {
			t.Fatalf("fresh lookups = %v, want none with no time budget", *calls)
		}
		if aliasStatus(t, reg, "a.example.com") != "" || aliasStatus(t, reg, "b.example.com") != "" {
			t.Fatal("past the time budget a published name keeps its cached verdict")
		}
	})
}

// INVARIANT GUARD (Astra P1 on 259abef0): one server holds example.com and
// the delegated eu.example.com, and shop.eu.example.com has only a TXT
// record. The server answers from the child, under the child's SOA; the
// child is verified and asked, and the name is stamped "" on the first
// pass. Across two passes the cache hears nothing about the name: read as
// a failure instead, the second pass would take the cached look and plant
// the negative entry #724 is about.
func TestStampHealthCoHostedChildZoneNeverAsksTheCache(t *testing.T) {
	const name = "shop.eu.example.com"
	w := oneZone(startAuthority(t, "", cohost(nodata("eu.example.com"), "example.com", "eu.example.com")))
	asked := map[string]int{}
	cfg, _ := worldCfg(w, name, asked)
	reg := regWithAlias(t, name)
	for pass := 1; pass <= 2; pass++ {
		if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
		if a := aliasRow(t, reg, name); a.DNSStatus != "" || a.DNSCheckedAt == 0 {
			t.Fatalf("pass %d: alias stamp = %q at %d, want \"\" stamped", pass, a.DNSStatus, a.DNSCheckedAt)
		}
		if asked[name] != 0 {
			t.Fatalf("pass %d: cached resolver asked about %s %d times, want 0", pass, name, asked[name])
		}
		noCachedBelow(t, w, name, "example.com")
	}
}

// INVARIANT GUARD (Astra P2 on 259abef0): names that failed once and were
// then removed do not keep their places in the strike map. Here the map is
// full of such pending strikes; the pass hands the resolver its hostnames,
// they are dropped, and a new name's first failure is held as usual. Left
// there, they would make it count as the second strike and take the cached
// look at once.
func TestStampHealthRemovedNamesGiveTheirStrikesBack(t *testing.T) {
	const name = "shop.example.com"
	w := oneZone(startAuthority(t, "example.com", nil))
	asked := map[string]int{}
	cfg, fresh := worldCfg(w, name, asked)
	reg := regWithAlias(t, name)
	for i := 0; i < domains.FreshMaxBackoff; i++ {
		fresh.Strike(fmt.Sprintf("gone%d.example.net", i))
	}
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if asked[name] != 0 || aliasRow(t, reg, name).DNSCheckedAt != 0 {
		t.Fatalf("pass A: cached asked %d times; want the first failure held, the removed names' strikes reclaimed", asked[name])
	}
	if got := domains.FreshStrikeState(fresh, "gone7.example.net"); got != 0 {
		t.Fatalf("removed name's strike state = %d, want 0", got)
	}
	// The name is still carried, so its pending strike survives the next
	// pass's Retain: the second failure takes the cached look.
	if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if asked[name] != 1 {
		t.Fatalf("pass B: cached asked %d times, want 1 (second strike)", asked[name])
	}
}

// twoRows is a registry carrying name as both a route and an alias.
func twoRows(t *testing.T, name string) *registry.Registry {
	t.Helper()
	reg := regWith(t,
		registry.Route{Host: "app.acct.oncarlos.test", Kind: "service", Addr: "10.0.0.1:1", Status: "ready"},
		registry.Route{Host: name, Kind: "service", Addr: "10.0.0.1:2", Status: "ready"},
	)
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: name, Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
		t.Fatal(err)
	}
	return reg
}

// Astra P3 on 259abef0: a hostname with one row "pointing" and one not is
// PUBLISHED, whichever row comes first. It is decided once, by the cached
// look and the upgrade look, never fresh-first; with the cache stale and
// the upgrade succeeding, both rows end "pointing".
func TestStampHealthMixedRowsArePublished(t *testing.T) {
	const name = "shop.example.com"
	for _, pointing := range []string{"route", "alias"} {
		t.Run(pointing+" row pointing", func(t *testing.T) {
			reg := twoRows(t, name)
			var err error
			if pointing == "route" {
				err = reg.SetDNSStatus(name, "pointing", 4000)
			} else {
				err = reg.SetAliasDNSStatus(name, "pointing", 4000)
			}
			if err != nil {
				t.Fatal(err)
			}
			asked := map[string]int{}
			var firsts, upgrades []string
			cfg := freshCfg(counted(func(h string) ([]string, error) {
				if h == name {
					return nxdomain(h)
				}
				return pointingAt(h)
			}, asked), nxdomain, &firsts)
			cfg.ResolveUpgrade = func(h string) ([]string, error) {
				upgrades = append(upgrades, h)
				return pointingAt(h)
			}
			if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
				t.Fatal(err)
			}
			if len(firsts) != 0 || len(upgrades) != 1 || asked[name] != 1 {
				t.Fatalf("fresh-first looks %v, upgrade looks %v, cached looks %d; want none, one and one", firsts, upgrades, asked[name])
			}
			if rt, a := mustGet(t, reg, name), aliasRow(t, reg, name); rt.DNSStatus != "pointing" || a.DNSStatus != "pointing" {
				t.Fatalf("route %q, alias %q; want both pointing", rt.DNSStatus, a.DNSStatus)
			}
		})
	}
}

// And its place in the fresh budget is its least recently checked row's,
// whichever row that is: checked at 100 and 300, it goes before a name
// checked at 200.
func TestStampHealthDuplicateRowsTakeTheOldestCheck(t *testing.T) {
	defer domains.SetFreshPassMax(1)()
	const name = "shop.example.com"
	for _, oldest := range []string{"route", "alias"} {
		t.Run(oldest+" row oldest", func(t *testing.T) {
			for trial := 0; trial < 10; trial++ {
				reg := twoRows(t, name)
				routeAt, aliasAt := int64(100), int64(300)
				if oldest == "alias" {
					routeAt, aliasAt = 300, 100
				}
				if err := reg.SetDNSStatus(name, "elsewhere", routeAt); err != nil {
					t.Fatal(err)
				}
				if err := reg.SetAliasDNSStatus(name, "elsewhere", aliasAt); err != nil {
					t.Fatal(err)
				}
				if err := reg.UpsertAlias(registry.RouteAlias{Alias: "other.example.com", Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
					t.Fatal(err)
				}
				if err := reg.SetAliasDNSStatus("other.example.com", "elsewhere", 200); err != nil {
					t.Fatal(err)
				}
				var calls []string
				cfg := freshCfg(pointingAt, nxdomain, &calls)
				if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
					t.Fatal(err)
				}
				if len(calls) != 1 || calls[0] != name {
					t.Fatalf("fresh lookups = %v, want [%s]: the duplicate's oldest check is 100", calls, name)
				}
			}
		})
	}
}
