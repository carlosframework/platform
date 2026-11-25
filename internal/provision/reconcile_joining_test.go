package provision

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// joiningCountStore counts every read and list a pass makes.
type joiningCountStore struct {
	release.Store
	gets, lists atomic.Int64
}

func (s *joiningCountStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets.Add(1)
	return s.Store.Get(ctx, key)
}
func (s *joiningCountStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.lists.Add(1)
	return s.Store.List(ctx, prefix)
}
func (s *joiningCountStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.lists.Add(1)
	return s.Store.ListDirs(ctx, prefix)
}

// TestReconcileJoiningOwnsNothing: a joining managed box owns no record of
// any shape, and its reconcile passes return before listing, minting or
// removing; once admitted the same configuration behaves as on main.
func TestReconcileJoiningOwnsNothing(t *testing.T) {
	joining := true
	cfg := ReconcileConfig{Region: "fleet/shop", FleetBox: "box-1", Pools: []string{"tito"}, DataDir: "/data", Joining: func() bool { return joining }}
	recs := map[string]Record{
		"labelled own":     {Region: "fleet/shop", FleetBox: "box-1"},
		"unlabelled":       {Region: "fleet/shop"},
		"static":           {Region: "fleet/shop", Kind: "static"},
		"replica-assigned": {Region: "fleet/shop", ReplicaAssignment: &replicas.Assignment{Boxes: []string{"box-1"}}},
		"service, own":     {Region: "fleet/shop", FleetBox: "box-1", Kind: "service"},
	}
	for name, rec := range recs {
		if cfg.ownsRecord(rec) {
			t.Errorf("joining: owns %s", name)
		}
	}
	joining = false
	for name, rec := range recs {
		if !cfg.ownsRecord(rec) {
			t.Errorf("admitted: does not own %s", name)
		}
	}
	if (ReconcileConfig{Region: "fleet/shop", FleetBox: "box-1"}).ownsRecord(Record{Region: "fleet/shop", FleetBox: "box-2"}) {
		t.Error("nil Joining changed the labelled-for-another-box answer")
	}

	ds, sqid := setup(t)
	rec := acmeRecord(sqid)
	rec.Region = "fleet/shop"
	if err := CreateRecord(ctx, ds, rec); err != nil {
		t.Fatal(err)
	}
	// A provisioned row that a normal pass would remove (no record behind it).
	stale := registry.Route{Host: "stale.go.tito.io", Slug: "stale", Kind: "instance", App: "tito", Account: sqid, Pool: "tito", Region: "fleet/shop", Channel: "stable", Provisioned: true, Status: "ready"}
	reg := regWith(t, stale)
	st := &joiningCountStore{Store: ds}
	joining = true
	if err := Reconcile(ctx, st, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if err := ReconcileSidecars(ctx, st, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if st.gets.Load() != 0 || st.lists.Load() != 0 {
		t.Fatalf("joining passes read the store: %d gets, %d lists", st.gets.Load(), st.lists.Load())
	}
	routes, _ := reg.List()
	if len(routes) != 1 || routes[0].Host != stale.Host {
		t.Fatalf("joining pass changed the registry: %+v", routes)
	}

	joining = false
	cfg.Now = func() time.Time { return time.Now() }
	if err := Reconcile(ctx, st, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if st.lists.Load() == 0 {
		t.Fatal("admitted pass listed nothing")
	}
	if rt, _ := reg.Get(rec.Host); rt == nil {
		t.Fatal("admitted pass did not mint the record")
	}
	if rt, _ := reg.Get(stale.Host); rt != nil {
		t.Fatal("admitted pass kept the stale provisioned row")
	}
}
