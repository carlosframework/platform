//go:build linux

package activator

import (
	"context"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/seeds"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestDemoClaimFreshSeed(t *testing.T) {
	noOwnReplica(t)
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "snapshotThenApp", true: "missingSnapshot"}[missing], func(t *testing.T) {
			b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
			b.OnDemoClaimSeedWake = func(context.Context, registry.Route, *seeds.RowSeed) error { return nil }
			rt, objects, id := seededRoute(t, b, rt, seeds.StateReady)
			src, _ := seeds.ParseRowSeed(rt.SeedSource)
			src.Kind = seeds.KindDemoClaim
			src.ClaimID, _ = demobuild.NewJobID()
			rt.SeedSource = src.Encode()
			if missing {
				delete(objects.body, id)
			}
			fresh, err := b.Restore(context.Background(), rt)
			if fresh || (err != nil) != missing {
				t.Fatalf("fresh=%v err=%v", fresh, err)
			}
			if !missing {
				if err := checkSeedDB(context.Background(), rt.DBPath); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
func TestDemoClaimSeedGate(t *testing.T) {
	b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
	b.OnDemoClaimSeedWake = func(context.Context, registry.Route, *seeds.RowSeed) error { return nil }
	rt, _, _ = seededRoute(t, b, rt, seeds.StateReady)
	src, _ := seeds.ParseRowSeed(rt.SeedSource)
	src.Kind = seeds.KindDemoClaim
	src.ClaimID, _ = demobuild.NewJobID()
	rt.SeedSource = src.Encode()
	called := 0
	b.OnSeedPlaced = func(context.Context, string, string, string, string) error { called++; return nil }
	if err := b.SeedPlaced(context.Background(), rt, plainRep{}); err == nil || called != 0 {
		t.Fatal("placed without replica confirmation")
	}
	rep := &syncRep{}
	if err := b.SeedPlaced(context.Background(), rt, rep); err != nil || rep.synced != 1 || called != 1 {
		t.Fatalf("sync: %v %d %d", err, rep.synced, called)
	}
	src.State = seeds.StateAborted
	rt.SeedSource = src.Encode()
	if fresh, err := b.Restore(context.Background(), rt); err == nil || fresh {
		t.Fatal("aborted seed fell through to empty restore")
	}
}

func TestDemoClaimFreshSeedConcurrentWake(t *testing.T) {
	a, b, _, _ := testActivator(t, time.Minute)
	b.startGate = make(chan struct{})
	rt := testRoute("shop.example.com")
	id, _ := seeds.NewID()
	claim, _ := demobuild.NewJobID()
	rt.SeedSource = seeds.RowSeed{ID: id, Kind: seeds.KindDemoClaim, ClaimID: claim, State: seeds.StateReady}.Encode()
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := a.beginRequest(context.Background(), rt)
			if err != nil {
				t.Error(err)
				return
			}
			release()
		}()
	}
	waitFor(t, "wake", func() bool { _, _, started := b.counts(); return started == 1 })
	close(b.startGate)
	wg.Wait()
	acquires, restores, starts := b.counts()
	if acquires != 1 || restores != 1 || starts != 1 {
		t.Fatalf("%d leases, %d restores, %d starts", acquires, restores, starts)
	}
}
func TestDemoClaimSeedCommit(t *testing.T) {
	b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
	b.OnDemoClaimSeedWake = func(context.Context, registry.Route, *seeds.RowSeed) error { return nil }
	rt, objects, _ := seededRoute(t, b, rt, seeds.StateCommitted)
	src, _ := seeds.ParseRowSeed(rt.SeedSource)
	src.Kind = seeds.KindDemoClaim
	src.ClaimID, _ = demobuild.NewJobID()
	rt.SeedSource = src.Encode()
	if err := os.MkdirAll(filepath.Dir(rt.DBPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeMinimalSQLite(rt.DBPath); err != nil {
		t.Fatal(err)
	}
	// A committed destination keeps its own warm lineage without fetching seed data.
	if fresh, err := b.Restore(context.Background(), rt); err != nil || fresh {
		t.Fatalf("%v %v", fresh, err)
	}
	if objects.opens != 0 {
		t.Fatal("committed wake fetched temporary snapshot")
	}
}

type failedClaimPlacement struct {
	*fakeBackend
	stuck bool
}

func (b *failedClaimPlacement) SeedPlaced(context.Context, registry.Route, Rep) error {
	p := b.lastProc()
	p.mu.Lock()
	p.stuck = b.stuck
	p.mu.Unlock()
	return errors.New("first replica not confirmed")
}
func TestDemoClaimSeedGateFailedReplicaKeepsLeaseUntilStopped(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		t.Run(fmt.Sprint(stuck), func(t *testing.T) {
			a, b, _, _ := testActivator(t, time.Minute)
			a.backend = &failedClaimPlacement{b, stuck}
			rt := testRoute("shop.example.com")
			id, _ := seeds.NewID()
			claim, _ := demobuild.NewJobID()
			rt.SeedSource = seeds.RowSeed{ID: id, Kind: seeds.KindDemoClaim, ClaimID: claim, State: seeds.StateReady}.Encode()
			if release, err := a.beginRequest(context.Background(), rt); err == nil {
				release()
				t.Fatal("served unconfirmed replica")
			}
			rep := b.lastRep()
			if rep == nil {
				t.Fatal("no replica")
			}
			want := 1
			if stuck {
				want = 0
			}
			if rep.closeCount() != want {
				t.Fatalf("replica closed %d times, want %d", rep.closeCount(), want)
			}
			b.lastProc().mu.Lock()
			b.lastProc().stuck = false
			b.lastProc().mu.Unlock()
		})
	}
}
