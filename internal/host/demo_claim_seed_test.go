package host

import (
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"strings"
	"testing"
	"time"
)

func TestDemoClaimSeedGateStaleWake(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	id, _ := seeds.NewID()
	claim, _ := demobuild.NewJobID()
	rec := provision.Record{Schema: 1, Host: "shop.example.com", App: "shop", Account: "bae", Channel: "edge", CreatedAt: time.Now(), Seed: &provision.SeedSource{ID: id, Kind: seeds.KindDemoClaim, ClaimID: claim, State: seeds.StateReady, SHA256: strings.Repeat("a", 64), Bytes: 4096, VerifyHash: strings.Repeat("b", 64)}}
	if err := provision.CreateRecord(t.Context(), store, rec); err != nil {
		t.Fatal(err)
	}
	row := registry.Route{Host: rec.Host, App: rec.App, Account: rec.Account, SeedSource: provision.SeedColumn(rec)}
	src, _ := seeds.ParseRowSeed(row.SeedSource)
	check := claimSeedWakeHook(store, nil)
	if err := check(t.Context(), row, src); err != nil {
		t.Fatal(err)
	}
	if _, err := provision.SetRecordSeed(t.Context(), store, rec.Account, rec.App, rec.Host, provision.SeedAbort(id)); err != nil {
		t.Fatal(err)
	}
	if err := check(t.Context(), row, src); err == nil {
		t.Fatal("stale route started after durable abort")
	}
	if err := store.Delete(t.Context(), provision.RecordKey(rec.Account, rec.App, rec.Host)); err != nil {
		t.Fatal(err)
	}
	if err := check(t.Context(), row, src); err == nil {
		t.Fatal("stale route started after cleanup")
	}
}
