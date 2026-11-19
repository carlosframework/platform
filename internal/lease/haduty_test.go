package lease_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

func TestDutyAcquireRestrictionOnly(t *testing.T) {
	for _, state := range []string{"absent", "marker", "legacy", "self-expired", "peer-expired", "live"} {
		t.Run(state, func(t *testing.T) {
			haBox(t)
			fx := leasetest.NewLockFixture(t)
			switch state {
			case "marker":
				b, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "a", IID: "i-a"})
				fx.PutLock("instances/h", b)
			case "legacy":
				fx.PutLock("instances/h", leaseBody("old", time.Now().Add(-time.Hour)))
			case "self-expired":
				fx.PutLock("instances/h", leaseBody(hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a"}, 1, true), time.Now().Add(-time.Hour)))
			case "peer-expired":
				fx.PutLock("instances/h", leaseBody(hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 1, true), time.Now().Add(-time.Hour)))
			case "live":
				fx.PutLock("instances/h", leaseBody(hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 1, true), time.Now().Add(time.Hour)))
			}
			denied := errors.New("duty-denied")
			calls := 0
			_, err := lease.AcquireHAForDuty(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}, func(hafresh.View) error { calls++; return denied })
			if !errors.Is(err, denied) || calls != 1 || len(writes(fx)) != 0 {
				t.Fatalf("err=%v calls=%d writes=%v", err, calls, writes(fx))
			}
			h, err := lease.AcquireHAForDuty(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}, func(hafresh.View) error { return nil })
			if state == "absent" || state == "marker" {
				if err != nil {
					t.Fatal(err)
				}
				h.Release(ctx)
			} else if err == nil {
				h.Release(ctx)
				t.Fatal("restriction widened authority")
			}
		})
	}
	t.Run("three CAS rounds", func(t *testing.T) {
		haBox(t)
		fx := leasetest.NewLockFixture(t)
		gen := int64(3)
		marker := func() []byte {
			gen++
			b, _ := hafresh.MarkerBody(gen, hafresh.Marker{V: 1, Box: "a", IID: "i-a"})
			return b
		}
		fx.PutLock("instances/h", marker())
		fx.BeforeWrite(func(m, k string) {
			if m == http.MethodPut {
				fx.PutLock("instances/h", marker())
			}
		})
		calls := 0
		_, err := lease.AcquireHAForDuty(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}, func(v hafresh.View) error {
			calls++
			if v.Lock.Generation != int64(calls+3) {
				t.Errorf("stale view %+v", v)
			}
			return nil
		})
		if err == nil || calls != 3 {
			t.Fatalf("err=%v calls=%d", err, calls)
		}
	})
}

func TestDutyAcquireRestrictionOnlyReclassifiedPeer(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	marker, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "a", IID: "i-a"})
	fx.PutLock("instances/h", marker)
	puts := 0
	fx.BeforeWrite(func(method, key string) {
		if method == http.MethodPut {
			puts++
			fx.PutLock("instances/h", leaseBody(hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 1, true), time.Now().Add(-time.Hour)))
		}
	})
	denied := errors.New("peer duty refused")
	calls, proofs := 0, 0
	h, err := lease.AcquireHAForDuty(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }, OwnerTerminated: func(string) (bool, error) { proofs++; return true, nil }}, func(v hafresh.View) error {
		calls++
		if calls == 1 && v.Lock.Release != nil && v.Lock.Release.Box == "a" {
			return nil
		}
		if calls == 2 && v.Lock.Release == nil {
			if o, ok := hafresh.ParseOwner(v.Lock.Owner); ok && o.Ref == "b" {
				return denied
			}
		}
		t.Errorf("unexpected round %d: %+v", calls, v)
		return denied
	})
	if h != nil {
		h.Release(ctx)
	}
	if !errors.Is(err, denied) || calls != 2 || puts != 1 || proofs != 0 {
		t.Fatalf("err=%v calls=%d puts=%d proofs=%d", err, calls, puts, proofs)
	}
}
