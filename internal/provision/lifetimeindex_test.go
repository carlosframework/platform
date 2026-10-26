package provision

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
)

func lifetimeRecord(host string, ha bool) Record {
	return Record{Schema: 1, Host: host, App: "tito", Account: domains.Sqid(acctID), Channel: "stable",
		CreatedAt: time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC), HA: ha}
}

func TestLifetimeIndexReplaceMergeLookup(t *testing.T) {
	var x LifetimeIndex
	if _, ok := x.Lookup("a.example.com"); ok {
		t.Fatal("the zero index answered a lookup")
	}
	a, b := lifetimeRecord("a.example.com", false), lifetimeRecord("b.example.com", true)
	x.Replace(map[string]Record{a.Host: a, b.Host: b})
	want, err := LifetimeEntryOf(a)
	if err != nil || want.ID == "" {
		t.Fatalf("entry of a: %+v, %v", want, err)
	}
	if e, ok := x.Lookup(a.Host); !ok || e != want || e.HA {
		t.Fatalf("a: %+v %v, want %+v", e, ok, want)
	}
	if e, ok := x.Lookup(b.Host); !ok || !e.HA {
		t.Fatalf("b: %+v %v", e, ok)
	}
	// The ID is the record's incarnation identity.
	if id, _ := Incarnation(a.Account, a.App, a.Host, a.CreatedAt); want.ID != id {
		t.Fatalf("ID %q, want Incarnation %q", want.ID, id)
	}

	// A partial scan keeps what it did not see.
	c := lifetimeRecord("c.example.com", false)
	x.Merge(map[string]Record{c.Host: c})
	for _, h := range []string{a.Host, b.Host, c.Host} {
		if _, ok := x.Lookup(h); !ok {
			t.Fatalf("Merge lost %s", h)
		}
	}
	// A complete scan forgets what it no longer holds.
	x.Replace(map[string]Record{c.Host: c})
	if _, ok := x.Lookup(a.Host); ok {
		t.Fatal("Replace kept a host the complete scan no longer holds")
	}
}

// HA is never cleared (region HA P1a): neither a record's HA nor a MarkHA
// is undone by a later Replace or Merge, whatever they carry.
func TestLifetimeIndexMarkHASticky(t *testing.T) {
	var x LifetimeIndex
	legacy := lifetimeRecord("shop.example.com", false)
	x.Replace(map[string]Record{legacy.Host: legacy})
	x.MarkHA(legacy.Host)
	x.Replace(map[string]Record{legacy.Host: legacy})
	if e, ok := x.Lookup(legacy.Host); !ok || !e.HA || e.ID == "" {
		t.Fatalf("Replace cleared MarkHA: %+v %v", e, ok)
	}
	x.Merge(map[string]Record{legacy.Host: legacy})
	if e, _ := x.Lookup(legacy.Host); !e.HA {
		t.Fatal("Merge cleared MarkHA")
	}
	// A host only marked, never indexed, answers HA with no lifetime.
	x.Replace(nil)
	if e, ok := x.Lookup(legacy.Host); !ok || !e.HA || e.ID != "" {
		t.Fatalf("marked host after its record left the scan: %+v %v", e, ok)
	}

	// A record's own HA sticks the same way.
	var y LifetimeIndex
	born := lifetimeRecord("born.example.com", true)
	y.Merge(map[string]Record{born.Host: born})
	born.HA = false
	y.Replace(map[string]Record{born.Host: born})
	if e, _ := y.Lookup(born.Host); !e.HA {
		t.Fatal("a later record without HA cleared the host's HA")
	}
}

// The reconcile pass fills the index (Replace on a complete scan, Merge on
// a partial one) and carries the record's HA onto the row, at mint and
// after.
func TestReconcileFillsLifetimesAndHA(t *testing.T) {
	s, sqid := setup(t)
	born := acmeRecord(sqid)
	born.HA = true
	if err := CreateRecord(ctx, s, born); err != nil {
		t.Fatal(err)
	}
	other := acmeRecord(sqid)
	other.Host, other.Slug = "other.go.tito.io", "other"
	if err := CreateRecord(ctx, s, other); err != nil {
		t.Fatal(err)
	}
	// A row minted before the field existed for the HA host: converged.
	reg := regWith(t)
	idx := &LifetimeIndex{}
	idx.Merge(map[string]Record{"gone.go.tito.io": lifetimeRecord("gone.go.tito.io", false)})
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data", Lifetimes: idx}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt := mustGet(t, reg, born.Host); !rt.HA {
		t.Fatalf("the born-HA record minted a row without HA: %+v", rt)
	}
	if rt := mustGet(t, reg, other.Host); rt.HA {
		t.Fatalf("a plain record minted an HA row: %+v", rt)
	}
	if e, ok := idx.Lookup(born.Host); !ok || !e.HA || e.ID == "" {
		t.Fatalf("index for the HA host: %+v %v", e, ok)
	}
	if e, ok := idx.Lookup(other.Host); !ok || e.HA {
		t.Fatalf("index for the plain host: %+v %v", e, ok)
	}
	if _, ok := idx.Lookup("gone.go.tito.io"); ok {
		t.Fatal("a complete scan kept a host it no longer holds")
	}

	// An existing row without the mark is converged to it. Upsert keeps a
	// stored mark, so the row starts minted without it.
	reg3 := regWith(t, func() registry.Route { r := RouteFor(born, "/data", `["seed"]`, false, nil); r.HA = false; return r }())
	if rt := mustGet(t, reg3, born.Host); rt.HA {
		t.Fatal("fixture: the row should start unmarked")
	}
	if err := Reconcile(ctx, s, reg3, ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}); err != nil {
		t.Fatal(err)
	}
	if rt := mustGet(t, reg3, born.Host); !rt.HA {
		t.Fatal("the owned converge did not mark an existing row HA")
	}

	// A partial scan (an account whose manifest will not read) merges.
	writeAccountManifest(t, s, acctID+1, "Broken")
	putReplace(t, s, "accounts/"+domains.Sqid(acctID+1)+"/account.json", []byte("{not json"))
	idx.Merge(map[string]Record{"kept.go.tito.io": lifetimeRecord("kept.go.tito.io", false)})
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if _, ok := idx.Lookup("kept.go.tito.io"); !ok {
		t.Fatal("a partial scan replaced the index")
	}
}
