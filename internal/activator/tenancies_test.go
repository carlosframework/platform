package activator

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strings"
	"testing"
	"time"
)

// TestTenanciesVouchForLiveEntries drives real wakes and stops through the
// fake backend: an awake entry is vouched with its route's tenant, a new
// wake of the same host is a new entry number, and a host the activator
// cannot vouch for is left out.
func TestTenanciesVouchForLiveEntries(t *testing.T) {
	a, _, _, _ := testActivator(t, time.Hour)
	rt := testRoute("eu.shop.example.com")
	rt.Account, rt.App = "bdn", "shop"
	if got := a.Tenancies(); len(got) != 0 {
		t.Fatalf("asleep host vouched: %+v", got)
	}
	arrangeAwake(t, a, rt)
	first := a.Tenancies()[rt.Host]
	if first.Account != "bdn" || first.App != "shop" || first.Entry == 0 {
		t.Fatalf("awake entry = %+v", first)
	}
	if again := a.Tenancies()[rt.Host]; again != first {
		t.Fatalf("the same entry changed number: %+v then %+v", first, again)
	}

	a.RetireExcept(map[string]bool{})
	waitFor(t, "the stop", func() bool { return a.entryCount() == 0 })
	if got := a.Tenancies(); len(got) != 0 {
		t.Fatalf("stopped host still vouched: %+v", got)
	}
	arrangeAwake(t, a, rt)
	second := a.Tenancies()[rt.Host]
	if second.Entry == 0 || second.Entry == first.Entry {
		t.Fatalf("a new wake kept the entry number: %+v then %+v", first, second)
	}

	// An unstamped route vouches nothing.
	bare := testRoute("bare.example.com")
	arrangeAwake(t, a, bare)
	if _, ok := a.Tenancies()[bare.Host]; ok {
		t.Fatal("a route with no account or app was vouched")
	}
}

// TestTenanciesHostThatHadTwoTenants: a host's exec cgroup outlives its
// entries, so its counters and charged memory can carry an earlier
// tenant's use. Once two tenants' entries have been made for one host, it
// is never vouched again in this agent's life, whoever is live there now.
func TestTenanciesHostThatHadTwoTenants(t *testing.T) {
	t.Run("woken for one tenant, then another", func(t *testing.T) {
		a, _, _, _ := testActivator(t, time.Hour)
		rt := testRoute("eu.shop.example.com")
		rt.Account, rt.App = "rival", "shop"
		arrangeAwake(t, a, rt)
		a.RetireExcept(map[string]bool{})
		waitFor(t, "the stop", func() bool { return a.entryCount() == 0 })
		rt.Account = "bdn"
		arrangeAwake(t, a, rt)
		if got, ok := a.Tenancies()[rt.Host]; ok {
			t.Fatalf("the successor on a host that had another tenant was vouched: %+v", got)
		}
		other := testRoute("other.example.com")
		other.Account, other.App = "bdn", "shop"
		arrangeAwake(t, a, other)
		if _, ok := a.Tenancies()[other.Host]; !ok {
			t.Fatal("a host with one tenant lost its vouch")
		}
	})
	t.Run("a refused wake for another tenant counts", func(t *testing.T) {
		a, _, _, reg := testActivator(t, time.Hour)
		a.Routes = reg
		rt := testRoute("eu.shop.example.com")
		rt.Account, rt.App, rt.Status = "bdn", "shop", "ready"
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
		// The edge's cached row still names the predecessor: the wake
		// refreshes against the registry and refuses (wakeRouteChanged).
		stale := rt
		stale.Account = "rival"
		if _, err := a.beginRequest(context.Background(), stale); err == nil {
			t.Fatal("fixture: a wake for a re-tenanted row went ahead")
		}
		arrangeAwake(t, a, rt)
		if got, ok := a.Tenancies()[rt.Host]; ok {
			t.Fatalf("vouched %+v after another tenant's entry was made for the host", got)
		}
	})
}

// TestTenanciesRouteChangedInPlace: an entry whose route names another
// tenant than when it was first vouched is never vouched again.
func TestTenanciesRouteChangedInPlace(t *testing.T) {
	a, _, _, _ := testActivator(t, time.Hour)
	rt := testRoute("eu.shop.example.com")
	rt.Account, rt.App = "bdn", "shop"
	arrangeAwake(t, a, rt)
	if _, ok := a.Tenancies()[rt.Host]; !ok {
		t.Fatal("fixture: not vouched")
	}
	a.mu.Lock()
	a.entries[rt.Host].route.Account = "rival"
	a.mu.Unlock()
	if got, ok := a.Tenancies()[rt.Host]; ok {
		t.Fatalf("an entry re-tenanted in place was vouched: %+v", got)
	}
	a.mu.Lock()
	a.entries[rt.Host].route.Account = "bdn"
	a.mu.Unlock()
	if got, ok := a.Tenancies()[rt.Host]; ok {
		t.Fatalf("an entry that changed tenant once was vouched again: %+v", got)
	}
}

// TestEntriesEnterThroughPutEntryLocked: putEntryLocked is how the host's
// tenants are recorded, so an entry inserted any other way would be a
// tenant Tenancies never saw. Fails on any other assignment into
// a.entries in the package's production code.
func TestEntriesEnterThroughPutEntryLocked(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, pkg := range pkgs {
		for _, f := range pkg.Files {
			for _, d := range f.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					as, ok := n.(*ast.AssignStmt)
					if !ok {
						return true
					}
					for _, lhs := range as.Lhs {
						ix, ok := lhs.(*ast.IndexExpr)
						if !ok {
							continue
						}
						sel, ok := ix.X.(*ast.SelectorExpr)
						if !ok || sel.Sel.Name != "entries" {
							continue
						}
						if fn.Name.Name == "putEntryLocked" {
							found++
							continue
						}
						t.Errorf("%s: %s assigns into entries directly; use putEntryLocked", fset.Position(as.Pos()), fn.Name.Name)
					}
					return true
				})
			}
		}
	}
	if found != 1 {
		t.Fatalf("putEntryLocked's own insertion found %d times, want 1", found)
	}
}

// TestTenanciesClaimModeVouchesNothing: claim mode retains processes across
// agent restarts, so nothing is vouched there.
func TestTenanciesClaimModeVouchesNothing(t *testing.T) {
	a, _, _, _ := testActivator(t, time.Hour)
	rt := testRoute("eu.shop.example.com")
	rt.Account, rt.App = "bdn", "shop"
	arrangeAwake(t, a, rt)
	a.cfg.HostWrites.Enabled = true
	if got := a.Tenancies(); len(got) != 0 {
		t.Fatalf("claim mode vouched %+v", got)
	}
}
