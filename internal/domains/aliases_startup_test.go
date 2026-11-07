package domains

import (
	"context"
	"testing"
)

// TestStartupNoRemovalLeavesEveryTable: with AliasReport.StartupNoRemoval
// set, a pass whose claims have all left the listing removes nothing from
// route_aliases, wildcard_domains or route_paths and reports incomplete; the
// same pass without the flag removes them all.
func TestStartupNoRemovalLeavesEveryTable(t *testing.T) {
	e := newAliasEnv(t)
	addRoute(t, e.reg, "shop.example.com", "abc", "shop")
	addRoute(t, e.reg, "api.example.com", "abc", "api")
	putClaim(t, e.store, Claim{Host: "wild.example.org", Account: "abc", App: "shop", Route: "shop.example.com", Wildcard: true, Catchall: true})
	putClaim(t, e.store, Claim{Host: "shop.example.com", Account: "abc", App: "shop", Paths: map[string]string{"api": "api.example.com"}})
	e.mustPass()
	deleteClaim(t, e.store, "wild.example.org")
	deleteClaim(t, e.store, "shop.example.com")
	count := func() (int, int, int) {
		a, err := e.reg.ListAliases()
		if err != nil {
			t.Fatal(err)
		}
		w, err := e.reg.ListWildcardDomains()
		if err != nil {
			t.Fatal(err)
		}
		p, err := e.reg.ListPaths()
		if err != nil {
			t.Fatal(err)
		}
		return len(a), len(w), len(p)
	}
	a0, w0, p0 := count()
	if a0 == 0 || w0 == 0 || p0 == 0 {
		t.Fatalf("setup: aliases %d, wildcards %d, paths %d", a0, w0, p0)
	}
	rep := AliasReport{Complete: true, StartupNoRemoval: true}
	if err := ReconcileAliasesReport(context.Background(), e.store, e.reg, aliasNow(), known(), nil, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Complete {
		t.Fatal("a startup pass that left rows for removal reported complete")
	}
	if a, w, p := count(); a != a0 || w != w0 || p != p0 {
		t.Fatalf("startup pass removed rows: aliases %d->%d, wildcards %d->%d, paths %d->%d", a0, a, w0, w, p0, p)
	}
	if rep, err := e.pass(e.store, known(), nil); err != nil || !rep.Complete {
		t.Fatalf("ordinary pass: complete=%v err=%v", rep.Complete, err)
	}
	if a, w, p := count(); a != 0 || w != 0 || p != 0 {
		t.Fatalf("ordinary pass left rows: aliases %d, wildcards %d, paths %d", a, w, p)
	}
}
