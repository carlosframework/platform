package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

type seedEscrowData struct {
	*release.DirStore
	failKey string
}

func (d *seedEscrowData) Delete(ctx context.Context, key string) error {
	if key == d.failKey {
		return errors.New("bucket deletion failed")
	}
	return d.DirStore.Delete(ctx, key)
}

// Drive the real agent hooks through the rollback journal. The restored
// address route can be back while its cleanup still needs another pass.
func TestImportRollbackRetiresOnlyOwnedEscrow(t *testing.T) {
	for _, scenario := range []string{"owned", "replacement seed", "bucket failure", "local failure"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			deploy := release.NewDirStore(t.TempDir())
			data := &seedEscrowData{DirStore: release.NewDirStore(t.TempDir())}
			rec := seedRecordFixture(t, deploy, seeds.KindImport, seeds.StateAborted)
			host, id := rec.Host, rec.Seed.ID
			if scenario == "replacement seed" {
				var err error
				id, err = seeds.NewID()
				if err != nil {
					t.Fatal(err)
				}
			}
			reg := restartTestRegistry(t)
			root := t.TempDir()
			if err := reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: "127.0.0.1:8401", App: rec.App, Account: rec.Account, Status: "ready"}); err != nil {
				t.Fatal(err)
			}
			original, err := reg.Get(host)
			if err != nil || original == nil {
				t.Fatal("missing original route", err)
			}
			journal := registry.ImportJournal{Host: host, SeedID: id, Original: *original, RecordKey: provision.RecordKey(rec.Account, rec.App, host), EnvBefore: registry.EnvBeforeAbsent}
			rt := registry.Route{Host: host, Kind: "instance", App: rec.App, Account: rec.Account, Provisioned: true, Hibernate: true, DBPath: provision.NestedDBPath(root, host), Socket: provision.NestedSocket(host), ImportGate: "verify", SeedSource: seeds.RowSeed{ID: id, Kind: seeds.KindImport, State: seeds.StateSwapped}.Encode()}
			if err := reg.SwapForImport(journal, rt); err != nil {
				t.Fatal(err)
			}
			putSnapshot(t, data, host, id)
			key := "instances/" + host + "/files/0/manifest.json"
			if _, err := data.Put(ctx, key, []byte("manifest"), ""); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, ".escrow")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			ledger, marker, other := filepath.Join(dir, host+".json"), filepath.Join(dir, host+".conflict"), filepath.Join(dir, "other.example.com.json")
			for _, path := range []string{ledger, marker, other} {
				if scenario == "local failure" && path == marker {
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "bucket failure" {
				data.failKey = key
			}
			resetArmedSeedHooks(t)
			eb := &activator.ExecBackend{DataDir: root}
			wireSeedPlacement(eb, false, storeOpener(data), storeOpener(deploy), seedBox{
				Fence: &fakeFence{gens: map[string]uint64{}}, Prefix: "instances", Swept: func() bool { return true }, NextFenceGen: fenceGenerations(reg), Getenv: func(string) string { return "" },
			})
			cfg := provision.ReconcileConfig{DataDir: root, Seeds: armedSeedHooks.Load()}
			pass := func(pending bool) {
				t.Helper()
				if err := provision.Reconcile(ctx, deploy, reg, cfg); err != nil {
					t.Fatal(err)
				}
				j, err := reg.ImportJournal(host)
				if err != nil || (j != nil) != pending || j != nil && j.State != registry.JournalCleanupPending {
					t.Fatalf("journal=%+v err=%v", j, err)
				}
				if raw, err := os.ReadFile(other); err != nil || string(raw) != "keep" {
					t.Fatal("other host affected", err)
				}
			}
			pending := scenario == "local failure" || scenario == "bucket failure"
			pass(pending)
			if scenario == "replacement seed" || scenario == "bucket failure" {
				for _, path := range []string{ledger, marker} {
					if raw, err := os.ReadFile(path); err != nil || string(raw) != "keep" {
						t.Fatal("escrow removed without successful owned delete", err)
					}
				}
				if !snapshotPresent(t, data, key) {
					t.Fatal("bucket copy missing")
				}
				if !pending {
					return
				}
				data.failKey = ""
			}
			if scenario == "local failure" {
				if snapshotPresent(t, data, key) {
					t.Fatal("local cleanup ran before replica deletion")
				}
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
			}
			if pending {
				if seedStateOf(t, deploy, rec) != seeds.StateAborted {
					t.Fatal("rollback reported complete while cleanup failed")
				}
				pass(false)
			}
			if seedStateOf(t, deploy, rec) != seeds.StateRolledBack {
				t.Fatal("rollback not finished")
			}
			if clear, err := layout.ImportPathsClear(root, host); err != nil || !clear {
				t.Fatalf("retry blocked by local state: %v", err)
			}
			if clear, err := provision.ImportStorageClear(ctx, data, "instances", host, ""); err != nil || !clear {
				t.Fatalf("retry blocked by bucket: %v", err)
			}
		})
	}
}
