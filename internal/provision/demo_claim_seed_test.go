package provision

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/demo"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

func claimSeedRecord(t *testing.T, account string) Record {
	t.Helper()
	id, _ := seeds.NewID()
	claim, _ := demobuild.NewJobID()
	return Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop", Account: account, Channel: "stable", Region: "ie", CreatedAt: time.Now(), Seed: &SeedSource{ID: id, ClaimID: claim, Kind: seeds.KindDemoClaim, State: seeds.StateReserving, By: "shop@example.com", At: time.Now()}}
}
func TestDemoClaimFreshSeed(t *testing.T) {
	t.Run("noExistingRoute", func(t *testing.T) {
		s := dirStore(t)
		account := writeAccountManifest(t, s, acctID, "Shop")
		if err := PutManifest(ctx, s, account, "shop", Manifest{Schema: 1, App: "shop", Domain: "example.com", Channel: "stable"}); err != nil {
			t.Fatal(err)
		}
		rec := claimSeedRecord(t, account)
		if err := CreateRecord(ctx, s, rec); err != nil {
			t.Fatal(err)
		}
		reg := regWith(t)
		cfg := nestedSeedCfg(dirStore(t))
		cfg.Pools = nil
		if err := Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
		if rt, _ := reg.Get(rec.Host); rt != nil {
			t.Fatal("reserving minted a route")
		}
		recp, err := SetRecordSeed(ctx, s, account, rec.App, rec.Host, SeedPublishDemoClaim(rec.Seed.ID, rec.Seed.ClaimID, strings.Repeat("a", 64), 4096, strings.Repeat("b", 64)))
		if err != nil {
			t.Fatal(err)
		}
		rec = *recp
		if err := Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
		rt := mustGet(t, reg, rec.Host)
		if rt.Kind != "instance" || rt.DBPath != NestedDBPath("/data", rec.Host) || rt.ImportGate != rec.Seed.VerifyHash || rt.Seed != "" || rt.SeedSource != SeedColumn(rec) {
			t.Fatalf("ungated or non-normal route: %+v", rt)
		}
		js, err := reg.ImportJournals()
		if err != nil || len(js) != 0 {
			t.Fatalf("claim entered import journal: %v %v", js, err)
		}
		if _, err = SetRecordSeed(ctx, s, account, rec.App, rec.Host, SeedCommitDemoClaim(rec.Seed.ID, rec.Seed.ClaimID)); !errors.Is(err, ErrSeedConflict) {
			t.Fatalf("commit before placement: %v", err)
		}
		if _, err = SetRecordSeed(ctx, s, account, rec.App, rec.Host, SeedPlace(rec.Seed.ID)); err != nil {
			t.Fatal(err)
		}
		if err = Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
		if mustGet(t, reg, rec.Host).ImportGate == "" {
			t.Fatal("placement opened gate")
		}
		if _, err = SetRecordSeed(ctx, s, account, rec.App, rec.Host, SeedCommitDemoClaim(rec.Seed.ID, rec.Seed.ClaimID)); err != nil {
			t.Fatal(err)
		}
		if err = Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
		if mustGet(t, reg, rec.Host).ImportGate != "" {
			t.Fatal("commit kept gate")
		}
	})
	for name, mutate := range map[string]func(*Record){
		"demoDescriptor": func(r *Record) {
			r.Demo = &demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: r.Host, Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}
		},
		"fleet":          func(r *Record) { r.Region = "fleet/example" },
		"replaces":       func(r *Record) { r.Seed.Replaces = "127.0.0.1:8080" },
		"fakeTXID":       func(r *Record) { r.Seed.TXID = "1" },
		"replicaFrom":    func(r *Record) { r.Seed.From = "source.example.com" },
		"HA":             func(r *Record) { r.HA = true },
		"pool":           func(r *Record) { r.Pool = "example" },
		"nonhibernating": func(r *Record) { v := false; r.Hibernate = &v },
	} {
		t.Run(name, func(t *testing.T) {
			r := claimSeedRecord(t, "bae")
			mutate(&r)
			if err := ValidateShape(r); err == nil {
				t.Fatal("unsupported shape admitted")
			}
		})
	}
	t.Run("existingRoute", func(t *testing.T) {
		r := claimSeedRecord(t, "bae")
		r.Seed.State = seeds.StateReady
		r.Seed.SHA256 = strings.Repeat("a", 64)
		r.Seed.Bytes = 4096
		r.Seed.VerifyHash = strings.Repeat("b", 64)
		row := registry.Route{Host: r.Host, Kind: "instance", Account: r.Account, App: r.App, Provisioned: true}
		if seedAction(r, &row, nestedSeedCfg(dirStore(t)), func() (bool, error) { return true, nil }, true) != seedSkip {
			t.Fatal("adopted unrelated row")
		}
	})
}
func TestDemoClaimSeedCommit(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	r := claimSeedRecord(t, "bae")
	if err := CreateRecord(context.Background(), s, r); err != nil {
		t.Fatal(err)
	}
	publish := SeedPublishDemoClaim(r.Seed.ID, r.Seed.ClaimID, strings.Repeat("a", 64), 4096, strings.Repeat("b", 64))
	if _, err := SetRecordSeed(ctx, s, r.Account, r.App, r.Host, publish); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRecordSeed(ctx, s, r.Account, r.App, r.Host, SeedCommitDemoClaim(r.Seed.ID, "wrong")); !errors.Is(err, ErrSeedConflict) {
		t.Fatal(err)
	}
	if !r.Seed.BlocksRun() {
		t.Fatal("run/schedule not blocked")
	}
	if _, err := SetRecordSeed(ctx, s, r.Account, r.App, r.Host, SeedPlace(r.Seed.ID)); err != nil {
		t.Fatal(err)
	}
	got, err := SetRecordSeed(ctx, s, r.Account, r.App, r.Host, SeedCommitDemoClaim(r.Seed.ID, r.Seed.ClaimID))
	if err != nil {
		t.Fatal(err)
	}
	if got.Seed.BlocksRun() || got.Seed.Unfinished() || got.Seed.MoveBlock() != "" {
		t.Fatal("committed is not ordinary")
	}
	if _, err := SetRecordSeed(ctx, s, r.Account, r.App, r.Host, SeedAbort(r.Seed.ID)); !errors.Is(err, ErrSeedConflict) {
		t.Fatalf("committed abort: %v", err)
	}
}

func TestDemoClaimSeedGate(t *testing.T) {
	r := claimSeedRecord(t, "bae")
	for _, state := range []string{seeds.StateReserving, seeds.StateReady, seeds.StatePlaced, seeds.StateAborted, seeds.StateRolledBack} {
		r.Seed.State = state
		if !r.ImportUncommitted() {
			t.Fatalf("run/schedule admits %s", state)
		}
		if err := RunAdmit(RunAdmission{ID: "run", By: "shop@example.com", Deadline: time.Now().Add(time.Minute)})(&r); !errors.Is(err, ErrRunImport) {
			t.Fatalf("run %s: %v", state, err)
		}
	}
}

func TestDemoClaimSeedCommitAbort(t *testing.T) {
	for _, mode := range []string{"ours", "foreignMarker", "unprovenStop", "foreignLifetime", "foreignSeed", "retry"} {
		t.Run(mode, func(t *testing.T) {
			store := dirStore(t)
			data := dirStore(t)
			r := claimSeedRecord(t, "bae")
			r.Seed.State = seeds.StateAborted
			r.Seed.SHA256 = strings.Repeat("a", 64)
			r.Seed.Bytes = 4096
			r.Seed.VerifyHash = strings.Repeat("b", 64)
			if err := CreateRecord(ctx, store, r); err != nil {
				t.Fatal(err)
			}
			live := r
			live.Seed = cloneSeed(r.Seed)
			live.Seed.State = seeds.StateReady
			live.Seed.SHA256 = strings.Repeat("a", 64)
			live.Seed.Bytes = 4096
			live.Seed.VerifyHash = strings.Repeat("b", 64)
			dataDir := t.TempDir()
			row := RouteFor(live, dataDir, "", true, nil)
			if mode == "foreignLifetime" {
				row.Incarnation = 9
			}
			if mode == "foreignSeed" {
				col, _ := seeds.ParseRowSeed(row.SeedSource)
				col.ID, _ = seeds.NewID()
				row.SeedSource = col.Encode()
			}
			reg := regWith(t, row)
			row = *mustGet(t, reg, r.Host)
			cfg := nestedSeedCfg(data)
			cfg.Pools = nil
			cfg.DataDir = dataDir
			calls := []string{}
			marker := r.Seed.ID
			if mode == "foreignMarker" {
				marker = "other"
			}
			cfg.Seeds.NextFenceGen = func() (uint64, error) { return 7, nil }
			cfg.Seeds.FenceForRollback = func(context.Context, string, uint64) (bool, error) {
				calls = append(calls, "stop")
				current := mustGet(t, reg, r.Host)
				if current.ImportGate != registry.ImportGateClosed {
					t.Fatal("stop before gate closed")
				}
				return mode != "unprovenStop", nil
			}
			cfg.Seeds.LiftFence = func(string, uint64) {}
			cfg.Seeds.LocalSeedID = func(string) (string, error) { return marker, nil }
			removeCalls := 0
			cfg.Seeds.RemoveLocal = func(registry.Route) error {
				calls = append(calls, "remove")
				removeCalls++
				if mode == "retry" && removeCalls == 1 {
					return errors.New("local removal interrupted")
				}
				return nil
			}
			cfg.Seeds.RetireKey = func(string, string, string) error { calls = append(calls, "key"); return nil }
			cfg.Seeds.DeleteReplica = func(context.Context, string) error {
				t.Fatal("box deleted replica before console lease check")
				return nil
			}
			abortDemoClaimSeed(ctx, store, reg, cfg, r, &row)
			if mode == "retry" {
				row = *mustGet(t, reg, r.Host)
				if row.ImportGate != registry.ImportGateClosed {
					t.Fatal("retry opened gate")
				}
				abortDemoClaimSeed(ctx, store, reg, cfg, r, &row)
			}
			got, err := GetRecord(ctx, store, r.Account, r.App, r.Host)
			if err != nil {
				t.Fatal(err)
			}
			refused := mode == "unprovenStop" || mode == "foreignLifetime" || mode == "foreignSeed"
			if refused {
				if got.Seed.State != seeds.StateAborted {
					t.Fatal("unproven/foreign abort acknowledged")
				}
				if len(calls) > 1 {
					t.Fatal(calls)
				}
				return
			}
			if got.Seed.State != seeds.StateRolledBack {
				t.Fatalf("not cleaned: %+v", got.Seed)
			}
			if rt, _ := reg.Get(r.Host); rt != nil {
				t.Fatal("row retained")
			}
			want := []string{"stop", "remove"}
			if mode == "retry" {
				want = []string{"stop", "remove", "stop", "remove"}
			}
			if mode == "foreignMarker" {
				want = []string{"stop"}
			}
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("effects %v", calls)
			}
			if js, _ := reg.ImportJournals(); len(js) != 0 {
				t.Fatal("swap journal created")
			}
		})
	}
}

func TestDemoClaimFreshSeedMintRace(t *testing.T) {
	r := claimSeedRecord(t, "bae")
	r.Seed.State = seeds.StateReady
	r.Seed.SHA256 = strings.Repeat("a", 64)
	r.Seed.Bytes = 4096
	r.Seed.VerifyHash = strings.Repeat("b", 64)
	existing := registry.Route{Host: r.Host, Kind: "service", Account: "bab", App: "other", Addr: "127.0.0.1:8080"}
	reg := regWith(t, existing)
	before := *mustGet(t, reg, r.Host)
	if err := reg.CreateSeedRoute(RouteFor(r, "/data", "", true, nil)); err == nil {
		t.Fatal("overwrote route minted during reconcile")
	}
	after := *mustGet(t, reg, r.Host)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("existing route changed")
	}
}

func TestDemoClaimFreshSeedQuietWatch(t *testing.T) {
	f := newViewFixture(t, true, true)
	r := claimSeedRecord(t, f.acct[0])
	r.Host = "claim.shop.example.com"
	r.Slug = "claim"
	if err := CreateRecord(ctx, f.live, r); err != nil {
		t.Fatal(err)
	}
	v := f.view()
	mustRebuild(t, v)
	for range 3 {
		f.live.reset()
		mustRefresh(t, v)
		if got, want := f.live.got(), []string{"GetIfChanged " + release.ChangeIndexKey}; !reflect.DeepEqual(got, want) {
			t.Fatalf("new watch calls: %v", got)
		}
	}
}

func TestDemoClaimSeedCommitNeverUsesImportJournal(t *testing.T) {
	x := journaledImport(t, seeds.StateCommitted)
	r := x.rec
	r.Seed = cloneSeed(r.Seed)
	r.Seed.Kind = seeds.KindDemoClaim
	r.Seed.ClaimID, _ = demobuild.NewJobID()
	r.Seed.Replaces = ""
	key := RecordKey(r.Account, r.App, r.Host)
	_, etag, err := x.s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.s.Put(ctx, key, mustJSON(t, r), etag); err != nil {
		t.Fatal(err)
	}
	if err = Reconcile(ctx, x.s, x.reg, x.cfg); err != nil {
		t.Fatal(err)
	}
	x.untouched(t)
}

func TestDemoClaimOrphanCleanup(t *testing.T) {
	for _, mode := range []string{"matching", "foreignMarker", "stopUncertain", "removeFails", "replacement", "siblingDB", "outsideDB"} {
		t.Run(mode, func(t *testing.T) {
			st := dirStore(t)
			account := writeAccountManifest(t, st, acctID, "Shop")
			if err := PutManifest(ctx, st, account, "shop", Manifest{Schema: 1, App: "shop", Domain: "example.com", Channel: "stable"}); err != nil {
				t.Fatal(err)
			}
			r := claimSeedRecord(t, account)
			r.Seed.State = seeds.StateReady
			r.Seed.SHA256 = strings.Repeat("a", 64)
			r.Seed.Bytes = 4096
			r.Seed.VerifyHash = strings.Repeat("b", 64)
			row := RouteFor(r, "/data", "", true, nil)
			switch mode {
			case "siblingDB":
				row.DBPath = NestedDBPath("/data", "other.example.com")
			case "outsideDB":
				row.DBPath = "/data/shop.db"
			}
			if !NestedPaths("/data", row) {
				t.Fatal("fixture does not exercise the loose nested-path guard")
			}
			reg := regWith(t, row)
			before := *mustGet(t, reg, row.Host)
			cfg := nestedSeedCfg(dirStore(t))
			cfg.Pools = nil
			cfg.Seeds.NextFenceGen = func() (uint64, error) { return 1, nil }
			stopped := false
			removed := false
			cfg.Seeds.FenceForRollback = func(context.Context, string, uint64) (bool, error) {
				stopped = true
				return mode != "stopUncertain", nil
			}
			cfg.Seeds.LiftFence = func(string, uint64) {}
			cfg.Seeds.LocalSeedID = func(string) (string, error) {
				if !stopped {
					t.Fatal("marker read before stop")
				}
				if mode == "foreignMarker" {
					return "foreign", nil
				}
				return r.Seed.ID, nil
			}
			cfg.Seeds.RemoveLocal = func(registry.Route) error {
				if !stopped {
					t.Fatal("removed before stop")
				}
				removed = true
				if mode == "removeFails" {
					return errors.New("injected removal failure")
				}
				return nil
			}
			cfg.Seeds.RetireKey = func(string, string, string) error { return nil }
			cfg.Seeds.DeleteReplica = func(context.Context, string) error { t.Fatal("orphan deleted replica"); return nil }
			if mode == "replacement" {
				cfg.Seeds.FenceForRollback = func(context.Context, string, uint64) (bool, error) {
					stopped = true
					if err := CreateRecord(ctx, st, r); err != nil {
						t.Fatal(err)
					}
					return true, nil
				}
			}
			if err := Reconcile(ctx, st, reg, cfg); err != nil {
				t.Fatal(err)
			}
			got, _ := reg.Get(r.Host)
			if mode == "siblingDB" || mode == "outsideDB" {
				if stopped || removed || got == nil || *got != before {
					t.Fatal("foreign database path reached orphan cleanup")
				}
				return
			}
			if mode == "stopUncertain" || mode == "removeFails" || mode == "replacement" {
				if got == nil {
					t.Fatal("uncertain orphan deleted")
				}
			} else if got != nil {
				t.Fatal("clean orphan retained")
			}
			if mode == "matching" && !removed {
				t.Fatal("orphan database was not removed")
			}
			if (mode == "foreignMarker" || mode == "replacement" || mode == "stopUncertain") && removed {
				t.Fatal("unproven removal")
			}
		})
	}
}
