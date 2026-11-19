package lease_test

import (
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
)

func TestAcquireHAPoolEligibility(t *testing.T) {
	for _, state := range []string{"absent", "clean", "unclean", "lifted", "own expired", "foreign terminated", "unexpired"} {
		t.Run(state, func(t *testing.T) {
			haBox(t)
			fx := locktest.NewLockFixture(t)
			switch state {
			case "clean", "unclean":
				body, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: state == "clean"})
				fx.PutLock("instances/h", body)
			case "lifted":
				fx.PutLock("instances/h", leaseBody("moved:lifted", time.Unix(0, 0)))
			case "own expired":
				fx.PutLock("instances/h", leaseBody(hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a"}, 1, true), time.Now().Add(-time.Hour)))
			case "foreign terminated", "unexpired":
				expires := time.Now().Add(-time.Hour)
				if state == "unexpired" {
					expires = time.Now().Add(time.Hour)
				}
				fx.PutLock("instances/h", leaseBody(hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 1, true), expires))
			}
			calls := 0
			p := hafresh.Proofs{GenerationsEligible: true, SameBoxEmpty: func() (bool, error) { calls++; return true, nil }, OwnerTerminated: func(string) (bool, error) { calls++; return true, nil }}
			h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{}, p)
			if h != nil {
				h.Release(ctx)
			}
			var refused *lease.RefusedError
			if !errors.As(err, &refused) || refused.Reason != "ha_pool_ineligible" || len(fx.Requests()) != 0 || calls != 0 {
				t.Fatalf("err=%v requests=%v proof calls=%d", err, fx.Requests(), calls)
			}
		})
	}
}

func TestPoolWithdrawalBetweenCASRounds(t *testing.T) {
	haBox(t)
	fx := locktest.NewLockFixture(t)
	eligible := true
	marker, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "a", IID: "i-a"})
	fx.PutLock("instances/h", marker)
	puts, allows := 0, 0
	fx.BeforeWrite(func(method, key string) {
		if method == "PUT" {
			puts++
			next, _ := hafresh.MarkerBody(4, hafresh.Marker{V: 1, Box: "a", IID: "i-a"})
			fx.PutLock("instances/h", next)
			eligible = false
		}
	})
	p := hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return eligible }}
	h, err := lease.AcquireHAForDuty(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{}, p, func(hafresh.View) error { allows++; return nil })
	if h != nil {
		h.Release(ctx)
	}
	var refused *lease.RefusedError
	if !errors.As(err, &refused) || refused.Reason != hafresh.ReasonPoolIneligible || puts != 1 || allows != 1 {
		t.Fatalf("err=%v puts=%d allows=%d", err, puts, allows)
	}
}

func TestPoolRefusalLeavesOwedReleaseForRetry(t *testing.T) {
	haBox(t)
	now := time.Now()
	t.Cleanup(lease.SetOwedClockForTest(func() time.Time { return now }))
	fx := locktest.NewLockFixture(t)
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	fx.FailNextMatching("PUT", 403, func(_ string, body []byte) bool { return true })
	if err = h.Release(ctx); err == nil {
		t.Fatal("release should be owed")
	}
	if len(lease.PendingObligations()) != 1 {
		t.Fatal("missing obligation")
	}
	before := len(fx.Requests())
	_, err = lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return false }})
	var refused *lease.RefusedError
	if !errors.As(err, &refused) || refused.Reason != hafresh.ReasonPoolIneligible || len(fx.Requests()) != before || len(lease.PendingObligations()) != 1 {
		t.Fatalf("err=%v requests=%v", err, fx.Requests()[before:])
	}
	now = now.Add(time.Minute)
	if err = lease.RetryPending(ctx); err != nil {
		t.Fatal(err)
	}
	if len(lease.PendingObligations()) != 0 {
		t.Fatal("release retry was blocked")
	}
}
