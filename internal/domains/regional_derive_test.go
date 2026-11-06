package domains

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// W3 (#447, spec §7.2): the alias pass's derivation of regional_domains.
// Every claim here is written by the real writer (SetClaimPlacements), and
// every pass is the real ReconcileAliasesReport with the box's region as
// its input.

const (
	rdApex = "shop.example.com"
	rdStar = "*.shop.example.com"
	rdIE   = "shop-ie.example.net"
	rdUK   = "shop-uk.example.net"
)

// regionalCatchall is regionalClaim with the wildcard and catch-all
// capabilities, which a regional claim carries from its creation.
func regionalCatchall() Claim {
	c := regionalClaim()
	c.Wildcard, c.Catchall = true, true
	return c
}

// regionalInstance adds a route that RegionalTarget accepts for the claim's
// account and app in region: a ready, provisioned, socket-served instance.
func regionalInstance(t *testing.T, reg *registry.Registry, host, region string, mod ...func(*registry.Route)) {
	t.Helper()
	rt := registry.Route{Host: host, Kind: "instance", Socket: "/run/carlos/" + host + ".sock", Status: "ready",
		Account: "bab", App: "shop", Region: region, Provisioned: true}
	for _, m := range mod {
		m(&rt)
	}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetProvisioned(host, rt.Provisioned); err != nil {
		t.Fatal(err)
	}
}

// regionalPass runs one pass as the box in region would and returns its
// report. The deployment's routes are known (an empty, read answer).
func regionalPass(t *testing.T, s release.Store, reg *registry.Registry, region string, cache *ClaimCache) AliasReport {
	t.Helper()
	rep := AliasReport{Complete: true, Region: region}
	if err := ReconcileAliasesReport(context.Background(), s, reg, aliasNow(), map[string]bool{}, cache, &rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

func regionalRows(t *testing.T, reg *registry.Registry) map[string]registry.RegionalDomain {
	t.Helper()
	rows, err := reg.ListRegional()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]registry.RegionalDomain{}
	for _, d := range rows {
		d.CreatedAt = 0 // not part of any decision
		out[d.Host] = d
	}
	return out
}

func wantRegionalRows(t *testing.T, reg *registry.Registry, region, target string, keys ...string) {
	t.Helper()
	want := map[string]registry.RegionalDomain{}
	for _, k := range keys {
		want[k] = registry.RegionalDomain{Host: k, Target: target, Account: "bab", App: "shop", Region: region}
	}
	if got := regionalRows(t, reg); !reflect.DeepEqual(got, want) {
		t.Fatalf("regional rows =\n%+v\nwant\n%+v", got, want)
	}
}

func wildcardHosts(t *testing.T, reg *registry.Registry) []string {
	t.Helper()
	rows, err := reg.ListWildcardDomains()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, w := range rows {
		out = append(out, w.Host)
	}
	return out
}

// A regional claim is never a plain alias of its Route, a prefix map or a
// catch-all alias: even on the box that serves its bound target, the pass
// writes no route_aliases and no route_paths row for it.
func TestRegionalClaimDerivesNoAliasOrPathRow(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	putRegional(t, s, regionalCatchall())
	reg := aliasRegWith(t)
	regionalInstance(t, reg, rdIE, "")
	if rep := regionalPass(t, s, reg, "", nil); !rep.Complete {
		t.Fatal("a clean pass reported incomplete")
	}
	if got := aliasMap(t, reg); len(got) != 0 {
		t.Fatalf("a regional claim derived alias rows: %+v", got)
	}
	paths, err := reg.ListPaths()
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 0 {
		t.Fatalf("a regional claim derived path rows: %+v", paths)
	}
	wantRegionalRows(t, reg, "", rdIE, rdApex, rdStar)
}

// Every box writes both rows for every regional claim, naming its own
// region's bound host only when that route is local and RegionalTarget
// holds, and "" otherwise.
func TestRegionalRowOnEveryBox(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	putRegional(t, s, regionalCatchall())

	home := aliasRegWith(t)
	regionalInstance(t, home, rdIE, "")
	regionalPass(t, s, home, "", nil)
	wantRegionalRows(t, home, "", rdIE, rdApex, rdStar)

	uk := aliasRegWith(t)
	// No local route for uk's bound host: deny.
	regionalPass(t, s, uk, "uk", nil)
	wantRegionalRows(t, uk, "uk", "", rdApex, rdStar)
	// The home region's target on a uk box is not uk's.
	regionalInstance(t, uk, rdIE, "")
	regionalPass(t, s, uk, "uk", nil)
	wantRegionalRows(t, uk, "uk", "", rdApex, rdStar)
	// Local but not eligible, one reason at a time.
	for name, mod := range map[string]func(*registry.Route){
		"not ready":       func(r *registry.Route) { r.Status = "starting" },
		"not provisioned": func(r *registry.Route) { r.Provisioned = false },
		"other region":    func(r *registry.Route) { r.Region = "de" },
		"other account":   func(r *registry.Route) { r.Account = "zzz" },
		"tcp upstream":    func(r *registry.Route) { r.Socket, r.Addr = "", "127.0.0.1:9" },
	} {
		regionalInstance(t, uk, rdUK, "uk", mod)
		regionalPass(t, s, uk, "uk", nil)
		if got := regionalRows(t, uk)[rdApex].Target; got != "" {
			t.Fatalf("%s: target = %q, want none", name, got)
		}
	}
	// Eligible: bound.
	regionalInstance(t, uk, rdUK, "uk")
	regionalPass(t, s, uk, "uk", nil)
	wantRegionalRows(t, uk, "uk", rdUK, rdApex, rdStar)

	// A box in a region the claim has no placement in denies.
	de := aliasRegWith(t)
	regionalInstance(t, de, rdUK, "uk")
	regionalPass(t, s, de, "de", nil)
	wantRegionalRows(t, de, "de", "", rdApex, rdStar)
}

// Ruling 6: a regional claim's capabilities are fixed, so a catch-all
// claim's first derivation writes the apex and the star together, on a box
// with a target and on one without.
func TestRegionalCatchallDerivesStarWithApex(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	putRegional(t, s, regionalCatchall())
	bound := aliasRegWith(t)
	regionalInstance(t, bound, rdUK, "uk")
	regionalPass(t, s, bound, "uk", nil)
	wantRegionalRows(t, bound, "uk", rdUK, rdApex, rdStar)
	bare := aliasRegWith(t)
	regionalPass(t, s, bare, "uk", nil)
	wantRegionalRows(t, bare, "uk", "", rdApex, rdStar)

	// Without the catch-all, the apex alone.
	s2 := release.NewDirStore(t.TempDir())
	c := regionalClaim()
	c.Wildcard = true
	putRegional(t, s2, c)
	apexOnly := aliasRegWith(t)
	regionalInstance(t, apexOnly, rdUK, "uk")
	regionalPass(t, s2, apexOnly, "uk", nil)
	wantRegionalRows(t, apexOnly, "uk", rdUK, rdApex)
}

// notFoundKeyStore answers one listed key's read with not-found, as a claim
// detached between the listing and the read does.
type notFoundKeyStore struct {
	*release.DirStore
	key string
}

func (f notFoundKeyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.key {
		return nil, "", os.ErrNotExist
	}
	return f.DirStore.Get(ctx, key)
}

// A claim the listing shows but whose body this pass could not read keeps
// its rows exactly as they were, even though the routes would now derive
// something else, and the pass says it is incomplete.
func TestRegionalRowsKeptWhenClaimUnreadable(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	putRegional(t, dir, regionalCatchall())
	for name, s := range map[string]release.Store{
		"read error": unreadableKeyStore{dir, ClaimKey(rdApex)},
		"not found":  notFoundKeyStore{dir, ClaimKey(rdApex)},
	} {
		for leg, cache := range map[string]*ClaimCache{"uncached": nil, "cached": {}} {
			t.Run(name+" "+leg, func(t *testing.T) {
				reg := aliasRegWith(t)
				regionalInstance(t, reg, rdUK, "uk")
				if rep := regionalPass(t, dir, reg, "uk", nil); !rep.Complete {
					t.Fatal("setup pass incomplete")
				}
				wantRegionalRows(t, reg, "uk", rdUK, rdApex, rdStar)
				// The target goes away: a pass that read the claim would
				// now write "" for both keys.
				if err := reg.Delete(rdUK); err != nil {
					t.Fatal(err)
				}
				if rep := regionalPass(t, s, reg, "uk", cache); rep.Complete {
					t.Fatal("a pass that kept unread rows reported complete")
				}
				wantRegionalRows(t, reg, "uk", rdUK, rdApex, rdStar)
			})
		}
	}
}

// Detach: the claim is gone from the listing, so every row it derived goes
// on the next pass, the wildcard parent too, and the pass is complete.
func TestRegionalRowsDeletedOnDetach(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	putRegional(t, s, regionalCatchall())
	reg := aliasRegWith(t)
	regionalInstance(t, reg, rdUK, "uk")
	regionalPass(t, s, reg, "uk", nil)
	wantRegionalRows(t, reg, "uk", rdUK, rdApex, rdStar)
	if got := wildcardHosts(t, reg); !reflect.DeepEqual(got, []string{rdApex}) {
		t.Fatalf("wildcard rows = %v", got)
	}
	deleteClaim(t, s, rdApex)
	if rep := regionalPass(t, s, reg, "uk", nil); !rep.Complete {
		t.Fatal("the detach pass reported incomplete")
	}
	if got := regionalRows(t, reg); len(got) != 0 {
		t.Fatalf("rows survived the detach: %+v", got)
	}
	if got := wildcardHosts(t, reg); len(got) != 0 {
		t.Fatalf("wildcard rows survived the detach: %v", got)
	}
}

// A real route at the apex or the star does not stop the row (ruling 5b:
// Reload denies the key over the route). The routes themselves are left as
// they are.
func TestRegionalRowWrittenOverARealRoute(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	putRegional(t, s, regionalCatchall())
	reg := aliasRegWith(t,
		registry.Route{Host: rdApex, Kind: "service", Addr: "127.0.0.1:9", Status: "ready"},
		registry.Route{Host: rdStar, Kind: "service", Addr: "127.0.0.1:9", Status: "ready"},
	)
	regionalInstance(t, reg, rdUK, "uk")
	if rep := regionalPass(t, s, reg, "uk", nil); !rep.Complete {
		t.Fatal("pass incomplete")
	}
	wantRegionalRows(t, reg, "uk", rdUK, rdApex, rdStar)
	for _, h := range []string{rdApex, rdStar} {
		if rt, err := reg.Get(h); err != nil || rt == nil {
			t.Fatalf("route %s: %+v %v", h, rt, err)
		}
	}
	// The same with deploymentRoutes naming both: another box's routes do
	// not stop it either.
	rep := AliasReport{Region: "uk"}
	if err := ReconcileAliasesReport(context.Background(), s, reg, aliasNow(), map[string]bool{rdApex: true, rdStar: true}, nil, &rep); err != nil {
		t.Fatal(err)
	}
	wantRegionalRows(t, reg, "uk", rdUK, rdApex, rdStar)
}

// An instance catch-all whose parent is a regional claim of its own account
// derives nothing: the regional parent counts as not held. The control is
// the same catch-all under a single-mode parent, which derives the name.
func TestInstanceCatchallUnderRegionalParentDerivesNothing(t *testing.T) {
	catchall := Claim{Host: "*." + rdApex, Account: "bab", App: "shop", Instances: true}

	control := release.NewDirStore(t.TempDir())
	putClaim(t, control, Claim{Host: rdApex, Account: "bab", App: "shop-site"})
	putClaim(t, control, catchall)
	creg := aliasRegWith(t)
	addInstance(t, creg, "acme.bab.carlos.example.net", "acme", "bab", "shop")
	regionalPass(t, control, creg, "", nil)
	if _, ok := aliasMap(t, creg)["acme."+rdApex]; !ok {
		t.Fatalf("control: the single-mode parent derived nothing: %+v", aliasMap(t, creg))
	}

	s := release.NewDirStore(t.TempDir())
	putRegional(t, s, regionalClaim())
	putClaim(t, s, catchall)
	reg := aliasRegWith(t)
	addInstance(t, reg, "acme.bab.carlos.example.net", "acme", "bab", "shop")
	regionalPass(t, s, reg, "", nil)
	if got := aliasMap(t, reg); len(got) != 0 {
		t.Fatalf("an instance catch-all under a regional parent derived %+v", got)
	}
}

// A Wildcard regional claim's wildcard_domains row (the certificate parent)
// is derived only on a box that holds the bound target.
func TestRegionalWildcardRowOnlyWhereBound(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	putRegional(t, s, regionalCatchall())
	bound := aliasRegWith(t)
	regionalInstance(t, bound, rdUK, "uk")
	regionalPass(t, s, bound, "uk", nil)
	if got := wildcardHosts(t, bound); !reflect.DeepEqual(got, []string{rdApex}) {
		t.Fatalf("bound box wildcard rows = %v, want [%s]", got, rdApex)
	}
	unbound := aliasRegWith(t)
	regionalInstance(t, unbound, rdUK, "uk", func(r *registry.Route) { r.Status = "starting" })
	regionalPass(t, s, unbound, "uk", nil)
	if got := wildcardHosts(t, unbound); len(got) != 0 {
		t.Fatalf("unbound box wildcard rows = %v, want none", got)
	}
	// The target stops qualifying: the parent goes with it.
	if err := bound.SetStatus(rdUK, "starting"); err != nil {
		t.Fatal(err)
	}
	regionalPass(t, s, bound, "uk", nil)
	if got := wildcardHosts(t, bound); len(got) != 0 {
		t.Fatalf("after the target stopped qualifying wildcard rows = %v", got)
	}
	wantRegionalRows(t, bound, "uk", "", rdApex, rdStar)
}

// A regional row write that fails is logged and makes the pass incomplete,
// as every other derived write does; the pass still returns nil. The claim's
// rows are one set (ruling 7): a failed star write lands no apex either, and
// a failed star removal leaves the pair.
func TestRegionalRowWriteFailureIsIncomplete(t *testing.T) {
	for _, c := range []struct {
		name   string
		inject func(e *aliasEnv)
		detach bool
		after  []string // the rows left
	}{
		{name: "upsert", inject: func(e *aliasEnv) { e.failUpsert("regional_domains", "host = '"+rdStar+"'") }},
		{name: "delete", inject: func(e *aliasEnv) { e.failDelete("regional_domains", "host = '"+rdStar+"'") }, detach: true,
			after: []string{rdApex, rdStar}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newAliasEnv(t)
			putRegional(t, e.store, regionalCatchall())
			if c.detach {
				if rep := regionalPass(t, e.store, e.reg, "uk", nil); !rep.Complete {
					t.Fatal("setup pass incomplete")
				}
				deleteClaim(t, e.store, rdApex)
			}
			c.inject(e)
			rep := AliasReport{Complete: true, Region: "uk"}
			err := ReconcileAliasesReport(context.Background(), e.store, e.reg, aliasNow(), known(), nil, &rep)
			if err != nil || rep.Complete {
				t.Fatalf("complete=%v err=%v, want incomplete and nil", rep.Complete, err)
			}
			wantRegionalRows(t, e.reg, "uk", "", c.after...)
		})
	}
}

// An unread regional claim keeps its wildcard parent with its rows (#447,
// T4+T5 R1 P2-1) while the kept binding still serves here: the kept apex
// row's target passes release.RegionalTarget on this pass's routes, and the
// parent is of the row's account and app. Otherwise it goes, as before; and
// it counts against the per-box cap, read claims first.
func TestRegionalWildcardParentKeptWhileClaimUnreadable(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	putRegional(t, dir, regionalCatchall())
	for name, s := range map[string]release.Store{
		"read error": unreadableKeyStore{dir, ClaimKey(rdApex)},
		"not found":  notFoundKeyStore{dir, ClaimKey(rdApex)},
	} {
		t.Run(name, func(t *testing.T) {
			setup := func(t *testing.T) *registry.Registry {
				t.Helper()
				reg := aliasRegWith(t)
				regionalInstance(t, reg, rdUK, "uk")
				if rep := regionalPass(t, dir, reg, "uk", nil); !rep.Complete {
					t.Fatal("setup pass incomplete")
				}
				if got := wildcardHosts(t, reg); !reflect.DeepEqual(got, []string{rdApex}) {
					t.Fatalf("setup wildcard rows = %v", got)
				}
				return reg
			}

			t.Run("kept while the binding serves", func(t *testing.T) {
				reg := setup(t)
				for i := 0; i < 2; i++ {
					if rep := regionalPass(t, s, reg, "uk", nil); rep.Complete {
						t.Fatal("a pass that kept unread rows reported complete")
					}
					if got := wildcardHosts(t, reg); !reflect.DeepEqual(got, []string{rdApex}) {
						t.Fatalf("pass %d: wildcard rows = %v, want the parent kept", i, got)
					}
				}
				wantRegionalRows(t, reg, "uk", rdUK, rdApex, rdStar)
			})

			t.Run("gone when the target stops qualifying", func(t *testing.T) {
				reg := setup(t)
				if err := reg.SetStatus(rdUK, "starting"); err != nil {
					t.Fatal(err)
				}
				regionalPass(t, s, reg, "uk", nil)
				if got := wildcardHosts(t, reg); len(got) != 0 {
					t.Fatalf("wildcard rows = %v, want the parent gone", got)
				}
				wantRegionalRows(t, reg, "uk", rdUK, rdApex, rdStar)
			})

			t.Run("gone when the parent is another tenant's", func(t *testing.T) {
				reg := setup(t)
				if err := reg.UpsertWildcardDomain(registry.WildcardDomain{Host: rdApex, Account: "other", App: "shop"}); err != nil {
					t.Fatal(err)
				}
				regionalPass(t, s, reg, "uk", nil)
				if got := wildcardHosts(t, reg); len(got) != 0 {
					t.Fatalf("wildcard rows = %v, want a parent of another account gone", got)
				}
			})

			t.Run("counted against the cap", func(t *testing.T) {
				reg := setup(t)
				addRoute(t, reg, "primary.example.net", "bab", "site")
				for i := 0; i < maxWildcardDomains; i++ {
					putClaim(t, dir, Claim{Host: fmt.Sprintf("w%02d.example.net", i), Account: "bab", App: "site",
						Route: "primary.example.net", CreatedAt: "2026-10-29T00:00:00Z", Wildcard: true})
				}
				t.Cleanup(func() {
					for i := 0; i < maxWildcardDomains; i++ {
						deleteClaim(t, dir, fmt.Sprintf("w%02d.example.net", i))
					}
				})
				regionalPass(t, s, reg, "uk", nil)
				got := wildcardHosts(t, reg)
				if len(got) != maxWildcardDomains || slices.Contains(got, rdApex) {
					t.Fatalf("wildcard rows = %d %v, want the %d read claims and not the kept parent", len(got), got, maxWildcardDomains)
				}
			})
		})
	}
}

func TestHAIngressRegionalClaimWithoutLocalRow(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), aliasRegWith(t)
	c := regionalCatchall()
	putRegional(t, s, c)
	rep := regionalPass(t, s, reg, "", nil)
	if !rep.Complete || rep.RegionalIngress[rdApex].Target != rdIE || rep.RegionalIngress[rdStar].Target != rdIE {
		t.Fatalf("routing projection: %+v", rep)
	}
	for _, row := range regionalRows(t, reg) {
		if row.Target != "" {
			t.Fatal("routing hint granted local target", row)
		}
	}
}
