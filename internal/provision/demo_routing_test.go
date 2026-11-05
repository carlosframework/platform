package provision

import (
	"crypto/rand"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestDemoDomainRouting(t *testing.T) {
	store := dirStore(t)
	account, _ := fwdSetup(t, store)
	id, err := demo.NewIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rec := Record{Schema: 1, Account: account, App: id.App, Host: id.Name + ".example.com", Slug: id.Name, Channel: "edge", Region: "fleet/demo", FleetBox: "box", FleetBoxAt: time.Now().UTC().Format(time.RFC3339Nano), CreatedAt: time.Now(), Demo: &demo.Descriptor{ID: id.ID, Host: id.Name + ".example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	if err = PutManifest(t.Context(), store, account, id.App, Manifest{Schema: 1, App: id.App, Domain: "example.com", Channel: "edge"}); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, store, rec)
	hub, err := registry.Open(t.TempDir() + "/hub.db")
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	local, err := registry.Open(t.TempDir() + "/local.db")
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	for range 2 {
		mustPass(t, store, hub, hubCfg(map[string]string{"demo": account}))
		fw := wantForward(t, hub, rec)
		if fw.DemoID != id.ID || fw.DemoHost != rec.Host {
			t.Fatal("forward descriptor lost")
		}
		mustPass(t, store, local, ReconcileConfig{Region: rec.Region, FleetBox: "other", DataDir: t.TempDir()})
		wantNoRow(t, local, rec.Host, "wrong box")
	}
	data := t.TempDir()
	cfg := ReconcileConfig{Region: rec.Region, FleetBox: rec.FleetBox, DataDir: data}
	mustPass(t, store, local, cfg)
	rt := getRow(t, local, rec.Host)
	if rt == nil || rt.DemoID != id.ID || rt.Socket != NestedSocket(rec.Host) || rt.Assigned != rec.FleetBoxAt || rt.FleetBox != rec.FleetBox {
		t.Fatalf("local route: %+v", rt)
	}
	rt.Provisioned = false
	if err = local.Upsert(*rt); err != nil {
		t.Fatal(err)
	}
	mustPass(t, store, local, cfg)
	rt = getRow(t, local, rec.Host)
	if !rt.Provisioned || rt.DemoLifetime != "life" {
		t.Fatalf("adoption lost descriptor: %+v", rt)
	}
}

func TestDemoDomainAdoptionRefusesIdentityLoss(t *testing.T) {
	want := registry.Route{Host: "bright-otter-42.example.com", DemoID: "AAAAAAAAAAAAAAAAAAAAAA", DemoHost: "bright-otter-42.example.com", DemoLifetime: "life", DemoExpiresAt: time.Now().Add(time.Hour).Unix()}
	existing := want
	existing.DemoID = ""
	existing.DemoHost = ""
	existing.DemoLifetime = ""
	existing.DemoExpiresAt = 0
	if shapeMatches(existing, want) {
		t.Fatal("unmarked route adopted into demo authority")
	}
	if shapeMatches(want, existing) {
		t.Fatal("demo route adopted into ordinary authority")
	}
}

func TestDemoOfflineRetirementKeepsBinding(t *testing.T) {
	store := dirStore(t)
	account, _ := fwdSetup(t, store)
	id, err := demo.NewIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rec := Record{Schema: 1, Account: account, App: id.App, Host: id.Name + ".example.com", Slug: id.Name, Channel: "edge", Region: "fleet/demo", FleetBox: "box", CreatedAt: time.Now(), Demo: &demo.Descriptor{ID: id.ID, Host: id.Name + ".example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	if err = PutManifest(t.Context(), store, account, id.App, Manifest{Schema: 1, App: id.App, Domain: "example.com", Channel: "edge"}); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, store, rec)
	reg, err := registry.Open(t.TempDir() + "/registry.db")
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	cfg := ReconcileConfig{Region: rec.Region, FleetBox: rec.FleetBox, DataDir: t.TempDir()}
	mustPass(t, store, reg, cfg)
	if err = release.TrashApp(t.Context(), store, account, id.App, "expiry", time.Now()); err != nil {
		t.Fatal(err)
	}
	mustPass(t, store, reg, cfg)
	if row := getRow(t, reg, rec.Host); row == nil || row.DemoID != id.ID {
		t.Fatal("normal removal erased cleanup binding")
	}
	if err = store.Delete(t.Context(), RecordKey(account, id.App, rec.Host)); err != nil {
		t.Fatal(err)
	}
	mustPass(t, store, reg, cfg)
	if row := getRow(t, reg, rec.Host); row == nil || row.DemoLifetime != "life" {
		t.Fatal("record absence erased cleanup binding")
	}
}
