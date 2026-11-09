package domains_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
)

// #724: a customer attaches a hostname and THEN adds the record, as the
// attach output tells them to. The box's caching resolver has already
// answered NXDOMAIN for the name and holds that for the zone's SOA minimum,
// so every pass inside that window reads "" and the alias stays unpublished.
// ResolveFresh asks without the cache and may only UPGRADE a verdict to
// "pointing"; it never makes a verdict worse.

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

func TestStampHealthFreshLookupNeverDowngrades(t *testing.T) {
	cases := map[string]func(string) ([]string, error){
		"fresh NXDOMAIN":  nxdomain,
		"fresh failure":   func(string) ([]string, error) { return nil, errors.New("timeout") },
		"fresh elsewhere": func(string) ([]string, error) { return []string{"198.51.100.9"}, nil },
	}
	for name, fresh := range cases {
		t.Run(name, func(t *testing.T) {
			reg := regWithAlias(t, "shop.example.com")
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
	// Our resolver failing is not a customer verdict to second-guess: the
	// existing hold-last-verdict rule applies untouched.
	reg := regWithAlias(t, "shop.example.com")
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
	if got := aliasStatus(t, reg, "shop.example.com"); got != "unresolved" {
		t.Fatalf("alias dns_status = %q, want unresolved", got)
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
