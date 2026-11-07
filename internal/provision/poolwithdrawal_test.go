package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestPoolWithdrawalRequiresCompleteProof(t *testing.T) {
	for _, test := range []string{"success", "missing-hook", "pending", "changed-pool", "record-failure", "changed-record-lifetime", "changed-record-pool", "keep-participant", "held-record", "scoped-out"} {
		t.Run(test, func(t *testing.T) {
			rt := registry.Route{Host: "shop.example.com", Account: "bbw", App: "shop", Kind: "instance", Status: "ready", Provisioned: true, Hibernate: true, Pool: "old", Region: "ie"}
			reg := regWith(t, rt)
			defer reg.Close()
			s := dirStore(t)
			rec := Record{Host: rt.Host, Account: rt.Account, App: rt.App, Pool: rt.Pool, Region: rt.Region, Channel: "stable"}
			if err := CreateRecord(ctx, s, rec); err != nil {
				t.Fatal(err)
			}
			before, _, err := s.Get(ctx, RecordKey(rt.Account, rt.App, rt.Host))
			if err != nil {
				t.Fatal(err)
			}
			finished := 0
			cfg := ReconcileConfig{Region: "ie", Pools: []string{"new"}, PoolWithdrawn: func() { finished++ }}
			cfg.WithdrawPool = func(context.Context, registry.Route) error {
				if test == "changed-record-lifetime" || test == "changed-record-pool" {
					changed, err := GetRecord(ctx, s, rt.Account, rt.App, rt.Host)
					if err != nil {
						return err
					}
					if test == "changed-record-lifetime" {
						changed.CreatedAt = changed.CreatedAt.Add(time.Hour)
					} else {
						changed.Pool = "new"
					}
					body, err := json.Marshal(changed)
					if err != nil {
						return err
					}
					putReplace(t, s, RecordKey(rt.Account, rt.App, rt.Host), body)
				}
				if test == "pending" {
					return errors.New("pending")
				}
				if test == "changed-pool" {
					changed := *mustGet(t, reg, rt.Host)
					changed.Pool = "new"
					return reg.Upsert(changed)
				}
				return nil
			}
			if test == "keep-participant" {
				cfg.KeepParticipant = func(string) bool { return true }
			}
			if test == "held-record" {
				cfg.Hold = func(Record) (string, string, bool) { return "moving", "move", true }
			}
			if test == "scoped-out" {
				cfg.PolicyScope = func(string, string) bool { return false }
			}
			if test == "missing-hook" {
				cfg.WithdrawPool = nil
			}
			if test == "record-failure" {
				putReplace(t, s, RecordKey(rt.Account, rt.App, rt.Host), []byte("{"))
			}
			cfg.withdrawPools(ctx, s, reg, false)
			if (finished == 1) != (test == "success") {
				t.Fatalf("completion callbacks=%d", finished)
			}
			got, err := reg.Get(rt.Host)
			if err != nil {
				t.Fatal(err)
			}
			if (got == nil) != (test == "success") {
				t.Fatalf("row=%+v for %s", got, test)
			}
			if test != "record-failure" && !strings.HasPrefix(test, "changed-record-") {
				after, _, err := s.Get(ctx, RecordKey(rt.Account, rt.App, rt.Host))
				if err != nil || string(after) != string(before) {
					t.Fatalf("instance record changed: %v", err)
				}
			}
		})
	}
}

func TestPoolWithdrawalScopeAndIngress(t *testing.T) {
	for _, shape := range []string{"ordinary", "sidecar", "manual", "foreign-region", "foreign-fleet", "platform", "canary", "claim", "replica", "eligible"} {
		t.Run(shape, func(t *testing.T) {
			rt := registry.Route{Host: "shop.example.com", Account: "bbw", App: "shop", Kind: "instance", Status: "ready", Provisioned: true, Hibernate: true, Pool: "old", Region: "ie"}
			switch shape {
			case "sidecar":
				rt.Kind = SidecarKind
			case "manual":
				rt.Provisioned = false
			case "foreign-region":
				rt.Region = "us"
			case "foreign-fleet":
				rt.Region = "fleet/other"
			case "platform":
				rt.Platform = true
			case "canary":
				rt.Canary = true
			case "claim":
				rt.ClaimOwnership.ClaimOwner = "other"
			case "replica":
				rt.Replica = true
			case "eligible":
				rt.Pool = "new"
			}
			cfg := ReconcileConfig{Region: "ie", Pools: []string{"new"}}
			if got := cfg.poolWithdrawalCandidate(rt, false); got != (shape == "ordinary") {
				t.Fatalf("candidate=%v for %s", got, shape)
			}
		})
	}
}

func TestPoolWithdrawalSidecarOwnKind(t *testing.T) {
	s := dirStore(t)
	rec := SidecarRecord{Schema: 1, Name: "worker", App: "shop", Account: "bbw", Pool: "old", Region: "ie", Channel: "stable", CreatedAt: time.Now()}
	rec.Host = SidecarHost(rec.Name, rec.App, rec.Account)
	if err := CreateSidecarRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	sidecar := registry.Route{Host: rec.Host, Account: rec.Account, App: rec.App, Kind: SidecarKind, Status: "ready", Provisioned: true, Hibernate: true, Pool: rec.Pool, Region: rec.Region}
	instance := sidecar
	instance.Host = "shop.example.com"
	instance.Kind = "instance"
	reg := regWith(t, sidecar, instance)
	defer reg.Close()
	calls := 0
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"new"}, WithdrawPool: func(_ context.Context, rt registry.Route) error {
		calls++
		if !rt.IsSidecar() {
			t.Fatal("sidecar pass touched sibling")
		}
		return nil
	}}
	cfg.withdrawPools(ctx, s, reg, true)
	if rt, err := reg.Get(sidecar.Host); err != nil || rt != nil {
		t.Fatalf("sidecar not removed: %+v %v", rt, err)
	}
	if rt, err := reg.Get(instance.Host); err != nil || rt == nil {
		t.Fatalf("sibling removed: %+v %v", rt, err)
	}
	if calls != 1 {
		t.Fatalf("proof calls=%d", calls)
	}
}

func TestPoolWithdrawalLogsCause(t *testing.T) {
	for _, code := range []string{"ownership", "changed", "shutdown", "fence", "stopping", "stop", "startup", "cgroup", "record", "release", "lifetime", "duties", "proof"} {
		t.Run(code, func(t *testing.T) {
			rt := registry.Route{Host: "shop.example.com", Account: "bbw", App: "shop", Kind: "instance", Status: "ready", Provisioned: true, Hibernate: true, Pool: "old", Region: "ie"}
			reg := regWith(t, rt)
			defer reg.Close()
			s := dirStore(t)
			if err := CreateRecord(ctx, s, Record{Host: rt.Host, Account: rt.Account, App: rt.App, Pool: rt.Pool, Region: rt.Region, Channel: "stable"}); err != nil {
				t.Fatal(err)
			}
			cause := fmt.Errorf("withdrawal inspection: %w", PoolWithdrawalPending(code))
			if code == "proof" {
				cause = errors.New("injected proof error")
			}
			logs := captureLog(t)
			cfg := ReconcileConfig{Region: "ie", Pools: []string{"new"}, WithdrawPool: func(context.Context, registry.Route) error { return cause }}
			cfg.withdrawPools(ctx, s, reg, false)
			want := fmt.Sprintf("ha_pool_withdrawal_pending code=%s host=%s error=%s", code, rt.Host, cause)
			if got := logs.String(); strings.Count(got, want) != 1 {
				t.Fatalf("want one line %q; got %q", want, got)
			}
			if got, err := reg.Get(rt.Host); err != nil || got == nil {
				t.Fatalf("failed proof removed row: %+v %v", got, err)
			}
		})
	}
}

func TestPoolWithdrawalPendingBackoffBeforeReads(t *testing.T) {
	for _, code := range []string{"ownership", "hook", "record", "proof", "changed", "shutdown", "fence", "stop", "startup", "cgroup", "release", "lifetime", "duties"} {
		t.Run(code, func(t *testing.T) {
			rt := registry.Route{Host: "shop.example.com", Account: "bbw", App: "shop", Kind: "instance", Status: "ready", Provisioned: true, Hibernate: true, Pool: "old", Region: "ie", BuildState: `{"read_at":"before","version":"v1"}`}
			reg := regWith(t, rt)
			defer reg.Close()
			store := dirStore(t)
			if err := CreateRecord(ctx, store, Record{Host: rt.Host, Account: rt.Account, App: rt.App, Pool: rt.Pool, Region: rt.Region, Channel: "stable"}); err != nil {
				t.Fatal(err)
			}
			s := &withdrawalCountingStore{Store: store}
			now := time.Now()
			proofs := 0
			cfg := ReconcileConfig{Region: "ie", Pools: []string{"new"}, Now: func() time.Time { return now }, WithdrawalBackoff: &PoolWithdrawalBackoff{}, WithdrawPool: func(context.Context, registry.Route) error { proofs++; return PoolWithdrawalPending(code) }}
			cfg.withdrawPools(ctx, s, reg, false)
			before := s.reads
			if before == 0 || proofs != 1 {
				t.Fatalf("reads=%d proofs=%d", before, proofs)
			}
			for i := 0; i < 4; i++ {
				now = now.Add(7 * time.Second)
				rt.BuildState = fmt.Sprintf(`{"read_at":"%d","version":"v1"}`, i)
				if err := reg.Upsert(rt); err != nil {
					t.Fatal(err)
				}
				cfg.withdrawPools(ctx, s, reg, false)
			}
			if s.reads != before || proofs != 1 {
				t.Fatalf("backoff read S3: reads=%d -> %d proofs=%d", before, s.reads, proofs)
			}
			now = now.Add(2 * time.Second)
			cfg.withdrawPools(ctx, s, reg, false)
			if proofs != 2 {
				t.Fatalf("expiry proofs=%d", proofs)
			}
			rt.NextDue = 1
			if err := reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			cfg.withdrawPools(ctx, s, reg, false)
			if proofs != 3 {
				t.Fatalf("row change proofs=%d", proofs)
			}
			cfg.Pools = []string{"another"}
			cfg.withdrawPools(ctx, s, reg, false)
			if proofs != 4 {
				t.Fatalf("membership change proofs=%d", proofs)
			}
			cfg.Pools = []string{"old"}
			cfg.withdrawPools(ctx, s, reg, false)
			cfg.Pools = []string{"another"}
			cfg.withdrawPools(ctx, s, reg, false)
			if proofs != 5 {
				t.Fatalf("eligibility reset proofs=%d", proofs)
			}
		})
	}
}

func TestPoolWithdrawalRunningProofDoesNotBackoff(t *testing.T) {
	rt := registry.Route{Host: "shop.example.com", Account: "bbw", App: "shop", Kind: "instance", Status: "ready", Provisioned: true, Hibernate: true, Pool: "old", Region: "ie"}
	reg := regWith(t, rt)
	defer reg.Close()
	s := dirStore(t)
	if err := CreateRecord(ctx, s, Record{Host: rt.Host, Account: rt.Account, App: rt.App, Pool: rt.Pool, Region: rt.Region, Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	complete := false
	proofs, withdrawn := 0, 0
	cfg := ReconcileConfig{
		Region: "ie", Pools: []string{"new"}, Now: func() time.Time { return now },
		WithdrawalBackoff: &PoolWithdrawalBackoff{},
		WithdrawPool: func(context.Context, registry.Route) error {
			proofs++
			if !complete {
				return fmt.Errorf("withdrawal inspection: %w", PoolWithdrawalPending("stopping"))
			}
			return nil
		},
		PoolWithdrawn: func() { withdrawn++ },
	}
	for i := 0; i < 2; i++ {
		cfg.withdrawPools(ctx, s, reg, false)
		if row, err := reg.Get(rt.Host); err != nil || row == nil || withdrawn != 0 {
			t.Fatalf("running proof removed row: row=%+v err=%v callbacks=%d", row, err, withdrawn)
		}
		now = now.Add(2 * time.Second)
	}
	complete = true
	cfg.withdrawPools(ctx, s, reg, false)
	if row, err := reg.Get(rt.Host); err != nil || row != nil || proofs != 3 || withdrawn != 1 {
		t.Fatalf("completed proof was not consumed on next tick: row=%+v err=%v proofs=%d callbacks=%d", row, err, proofs, withdrawn)
	}
}

type withdrawalCountingStore struct {
	release.Store
	reads int
}

func (s *withdrawalCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.reads++
	return s.Store.Get(ctx, key)
}
