package activator

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestPoolWithdrawalReconcileRetriesAdmissionAfterRestart(t *testing.T) {
	s := haService(t, "shop.example.com")
	s = s.restart(t)
	store := release.NewDirStore(t.TempDir())
	rec := haRecord(s.rt.Host, true)
	rec.Region = "ie"
	if err := provision.CreateRecord(t.Context(), store, rec); err != nil {
		t.Fatal(err)
	}
	s.b.Cfg.Record = func(ctx context.Context, rt registry.Route) (RecordFacts, error) {
		rec, err := provision.GetRecord(ctx, store, rt.Account, rt.App, rt.Host)
		if err != nil {
			return RecordFacts{}, err
		}
		return RecordFactsOf(*rec)
	}
	row := s.rt
	row.Region, row.HA = rec.Region, true
	if err := s.b.Registry.Upsert(row); err != nil {
		t.Fatal(err)
	}
	withdrawalFixture(t, s)
	var allowed atomic.Bool
	s.b.TenantStartAllowed = func(registry.Route) bool { return allowed.Load() }
	view := provision.NewRecordView(store, release.NewChangeWatch(store))
	if err := view.Rebuild(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !view.Snapshot().Complete {
		t.Fatal("incomplete record view")
	}
	var logs syncBuffer
	old := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(old) })
	now := time.Now()
	withdrawn := 0
	cfg := provision.ReconcileConfig{
		Region: rec.Region, Pools: []string{"other"},
		Now:               func() time.Time { return now },
		WithdrawalBackoff: &provision.PoolWithdrawalBackoff{},
		WithdrawPool:      s.a.PreparePoolWithdrawal,
		PoolWithdrawn:     func() { withdrawn++; s.a.ReapPoolWithdrawals() },
	}
	reconcile := func() {
		t.Helper()
		if err := provision.Reconcile(t.Context(), view.Snapshot().Store(store), s.b.Registry, cfg); err != nil {
			t.Fatal(err)
		}
	}
	awaitFinish := func(count int) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Count(logs.String(), "ha_pool_withdrawal_proof_finish host="+row.Host) == count {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("proof did not finish: %s", logs.String())
	}
	for cycle := 0; cycle < 2; cycle++ {
		start := now
		allowed.Store(false)
		if err := s.b.Registry.Upsert(row); err != nil {
			t.Fatal(err)
		}
		reconcile()
		awaitFinish(2*cycle + 1)
		want := "result=error error=ha_pool_withdrawal_pending code=cgroup cause=" + ErrTenantAdmission.Error()
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing admission cause %q: %s", want, logs.String())
		}
		s.a.mu.Lock()
		err := s.a.poolWithdrawals[row.Host].err
		s.a.mu.Unlock()
		if !errors.Is(err, ErrTenantAdmission) {
			t.Errorf("proof did not wrap admission cause: %v", err)
		}
		now = start.Add(2 * time.Second)
		reconcile()
		allowed.Store(true)
		now = start.Add(31 * time.Second)
		reconcile()
		if strings.Count(logs.String(), "ha_pool_withdrawal_proof_start host="+row.Host) != 2*cycle+1 {
			t.Fatal("retried before 30-second backoff expired")
		}
		if got, err := s.b.Registry.Get(row.Host); err != nil || got == nil || withdrawn != cycle || !s.a.Fenced(row.Host) {
			t.Fatalf("pending proof lost its row or fence: row=%+v err=%v withdrawn=%d", got, err, withdrawn)
		}
		now = start.Add(32 * time.Second)
		reconcile()
		awaitFinish(2*cycle + 2)
		now = start.Add(34 * time.Second)
		reconcile()
		if got, err := s.b.Registry.Get(row.Host); err != nil || got != nil || withdrawn != cycle+1 || s.a.Fenced(row.Host) {
			t.Fatalf("withdrawal did not finish within a minute: row=%+v err=%v withdrawn=%d logs=%s", got, err, withdrawn, logs.String())
		}
		if lockWrites(t, s.b, s.rt) != 0 {
			t.Fatal("withdrawal wrote a lease")
		}
	}
}
