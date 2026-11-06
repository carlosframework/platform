package activator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
)

func TestAcquireHAPoolEligibility(t *testing.T) {
	for _, state := range []string{"absent", "clean", "unclean", "lifted", "own expired", "foreign terminated", "unexpired", "stale non-HA", "hand-added HA row"} {
		t.Run(state, func(t *testing.T) {
			makeBackend := haBackend
			if state == "stale non-HA" {
				makeBackend = haBackendIndexed
			}
			b, rt := makeBackend(t, "shop.example.com")
			rt.Pool = "ha"
			b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`["cohort1"]`) }
			switch state {
			case "clean", "unclean":
				putLockFor(t, b, rt, markerBody(t, "b", "i-b", haFixOf(b).lifetime, 0, state == "clean"))
			case "lifted":
				putLockFor(t, b, rt, leaseBody(t, "moved:lifted", time.Unix(0, 0)))
			case "own expired":
				putLockFor(t, b, rt, leaseBody(t, hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a"}, 1, true), time.Now().Add(-time.Hour)))
			case "foreign terminated", "unexpired":
				expires := time.Now().Add(-time.Hour)
				if state == "unexpired" {
					expires = time.Now().Add(time.Hour)
				}
				putLockFor(t, b, rt, leaseBody(t, hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 1, true), expires))
			case "hand-added HA row":
				rt.Provisioned = false
				rt.HA = true
			}
			terms := 0
			b.OwnerTerminated = func(context.Context, string) (bool, error) { terms++; return true, nil }
			l, err := b.Acquire(context.Background(), rt)
			if l != nil {
				l.Release(context.Background())
			}
			var refused *errLeaseRefused
			if !errors.As(err, &refused) || refused.reason != hafresh.ReasonPoolIneligible {
				t.Errorf("acquire: %v", err)
			}
			if lockRequests(t, b, rt) != 0 || terms != 0 || haFixOf(b).restores != 0 || spawns(b) != 0 || recordGets(b) != 0 {
				t.Fatalf("refusal did work: requests=%v terms=%d restores=%d spawns=%d records=%d", haFixOf(b).fx.Requests(), terms, haFixOf(b).restores, spawns(b), recordGets(b))
			}
		})
	}
}

func TestPoolSpawnAndDutyAdmission(t *testing.T) {
	b, rt := haBackend(t, "shop.example.com")
	b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`[]`) }
	if err := b.haSpawnGate(rt); err == nil {
		t.Fatal("spawn allowed after withdrawal")
	}
	for _, ha := range []bool{false, true} {
		if DecideDuty(DutyInput{HA: ha, OwnedAwake: true, LocalDenied: true}) != Defer {
			t.Errorf("awake duty allowed: HA=%v", ha)
		}
	}
	split := &SplitBackend{Exec: b, Unit: &UnitBackend{}}
	rt.Backing = registry.BackingUnit
	if _, err := split.Acquire(context.Background(), rt); err == nil {
		t.Fatal("unit acquire allowed")
	}
	if _, _, err := split.Start(context.Background(), rt); err == nil {
		t.Fatal("unit spawn allowed")
	}
	if _, _, err := split.StartGen(context.Background(), rt, 1, false); err == nil {
		t.Fatal("unit generation spawn allowed")
	}
}

func TestPoolAdoptRefusesBeforeImport(t *testing.T) {
	s, req := haAdoptionFixture(t)
	before := len(s.fx.Requests())
	s.b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`[]`) }
	result, _ := s.a.AdoptHost(context.Background(), s.rt, req)
	if result != Deferred {
		t.Fatalf("result %v", result)
	}
	if _, exists, err := s.b.Registry.HAAdoption(context.Background(), s.rt.Host, req.Lifetime, req.Departure); err != nil || exists {
		t.Fatalf("adoption progress: exists=%v err=%v", exists, err)
	}
	if len(s.fx.Requests()) != before || haFixOf(s.b).restores != 0 || spawns(s.b) != 0 {
		t.Fatalf("adoption did work: %v", s.fx.Requests()[before:])
	}
}

func eligibleSharedPools() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`[""]`) }

func TestPoolEvidenceBackend(t *testing.T) {
	rt := registry.Route{Pool: "ha"}
	b := &ExecBackend{}
	if b.poolEligible(rt) {
		t.Fatal("nil pool provider allowed")
	}
	for _, evidence := range []string{"", "null", "[]", `{}`, `["ha",null]`, `["ha","ha"]`, `["other"]`, `[""]`} {
		b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(evidence) }
		if b.poolEligible(rt) {
			t.Errorf("evidence %s allowed named pool", evidence)
		}
	}
	b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`["ha"]`) }
	if !b.poolEligible(rt) {
		t.Fatal("configured pool refused")
	}
}

func TestPoolWithdrawalDefersAwakeDuty(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	if !s.a.HoldsAwake(s.rt.Host) {
		t.Fatal("fixture is not awake")
	}
	s.b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`[]`) }
	d, err := s.a.Duty(context.Background(), s.rt)
	if err != nil || d != Defer {
		t.Fatalf("duty=%v err=%v", d, err)
	}
	called := false
	err = s.a.WithDuty(context.Background(), s.rt, func(context.Context) error { called = true; return nil })
	if !errors.Is(err, ErrDutyDeferred) || called {
		t.Fatalf("err=%v duty called=%v", err, called)
	}
}
