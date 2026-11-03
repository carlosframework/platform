package provision

import (
	"github.com/carlosframework/platform/internal/release"
	"testing"
	"time"
)

func TestDepartureInventoryComplete(t *testing.T) {
	f := sidecarSetup(t)
	defer f.reg.Close()
	f.putRecord(t, SidecarRecord{Name: "worker", App: "shop", Channel: "edge", Pool: "cohort1"})
	inv := &DepartureInventory{}
	at := time.Now()
	pass := inv.Begin("one", at, at, true)
	cfg := ReconcileConfig{DataDir: f.dir, Departures: pass}
	if err := Reconcile(ctx, f.store, f.reg, cfg); err != nil {
		t.Fatal(err)
	}
	if inv.Snapshot().Complete {
		t.Fatal("one family certified coverage")
	}
	if err := ReconcileSidecars(ctx, f.store, f.reg, cfg); err != nil {
		t.Fatal(err)
	}
	snap := inv.Snapshot()
	if !snap.Complete || len(snap.Records) != 1 || snap.Records[0].Pool != "cohort1" || snap.Records[0].Kind != "sidecar" {
		t.Fatalf("hidden pre-filter sidecar %+v", snap)
	}
	if rt, _ := f.reg.Get(f.host("worker", "shop")); rt != nil {
		t.Fatal("inventory widened policy")
	}
	f.store.failReadsFor("apps/")
	pass = inv.Begin("two", at.Add(time.Second), at.Add(time.Second), true)
	cfg.Departures = pass
	_ = Reconcile(ctx, f.store, f.reg, cfg)
	_ = ReconcileSidecars(ctx, f.store, f.reg, cfg)
	snap = inv.Snapshot()
	if snap.Complete || len(snap.Records) != 1 {
		t.Fatalf("failed scan discarded evidence or certified coverage %+v", snap)
	}
}
func TestDepartureInventoryAfterEvidence(t *testing.T) {
	inv := &DepartureInventory{}
	evidence := time.Now()
	p := inv.Begin("old-source", evidence.Add(time.Second), evidence.Add(-time.Second), true)
	p.family("instance", nil, true)
	p.family("sidecar", nil, true)
	if inv.Snapshot().FreshAfter(evidence) {
		t.Fatal("old source re-stamped")
	}
	p = inv.Begin("new", evidence.Add(time.Second), evidence.Add(time.Second), true)
	p.family("instance", nil, true)
	p.family("sidecar", nil, true)
	if !inv.Snapshot().FreshAfter(evidence) {
		t.Fatal("fresh full pass refused")
	}
	copy := inv.Snapshot()
	copy.Records = append(copy.Records, DepartureHost{Host: "mutation"})
	if len(inv.Snapshot().Records) != 0 {
		t.Fatal("mutable snapshot")
	}
}

func TestDepartureInventorySourceRefresh(t *testing.T) {
	s := dirStore(t)
	sqid := writeAccountManifest(t, s, acctID, "Shop")
	reg := regWith(t)
	defer reg.Close()
	view := NewRecordView(s, release.NewChangeWatch(s))
	if err := view.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	old := view.Snapshot()
	evidence := time.Now()
	rec := Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop", Account: sqid, Channel: "edge", Pool: "hapair", HA: true, CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	inv := &DepartureInventory{}
	pass := inv.Begin("old", time.Now(), old.SourceReadStartedAt, old.Complete)
	cfg := ReconcileConfig{DataDir: t.TempDir(), Departures: pass}
	_ = Reconcile(ctx, old.Store(s), reg, cfg)
	_ = ReconcileSidecars(ctx, old.Store(s), reg, cfg)
	if inv.Snapshot().FreshAfter(evidence) {
		t.Fatal("post-evidence pass over old source certified fresh")
	}
	if err := view.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	fresh := view.Snapshot()
	cfg.Departures = inv.Begin("fresh", time.Now(), fresh.SourceReadStartedAt, fresh.Complete)
	_ = Reconcile(ctx, fresh.Store(s), reg, cfg)
	_ = ReconcileSidecars(ctx, fresh.Store(s), reg, cfg)
	snap := inv.Snapshot()
	if !snap.FreshAfter(evidence) || len(snap.Records) != 1 || snap.Records[0].Host != rec.Host || snap.Records[0].Kind != "instance" {
		t.Fatalf("fresh inventory %+v", snap)
	}
}

func TestDepartureInventoryPublishesAtPassEnd(t *testing.T) {
	inv := &DepartureInventory{}
	at := time.Now()
	p := inv.Begin("one", at, at, true)
	p.family("instance", []DepartureHost{{Host: "shop.example.com", HA: true, Lifetime: "life"}}, true)
	p.family("sidecar", nil, true)
	p = inv.Begin("two", at.Add(time.Second), at.Add(time.Second), true)
	if s := inv.Snapshot(); !s.Complete || s.Generation != "one" {
		t.Fatalf("Begin unpublished last snapshot: %+v", s)
	}
	p.family("instance", nil, false)
	if s := inv.Snapshot(); !s.Complete || s.Generation != "one" {
		t.Fatal("partial publication", s)
	}
	p.family("sidecar", nil, true)
	if s := inv.Snapshot(); s.Complete || s.Generation != "two" || len(s.Records) != 1 {
		t.Fatal("publication", s)
	}
}
