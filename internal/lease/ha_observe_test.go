package lease_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
)

func TestAcquireHAObserveRefusal(t *testing.T) {
	for _, mode := range []string{"foreign", "same-box", "held", "legacy", "pool", "capacity", "cas"} {
		t.Run(mode, func(t *testing.T) {
			haBox(t)
			fx := locktest.NewLockFixture(t)
			owner := hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 1, true)
			expiry := time.Now().Add(-time.Hour).Truncate(time.Second)
			want := hafresh.Decision{Action: hafresh.ActRefuse, Reason: hafresh.ReasonOtherExpired}
			switch mode {
			case "same-box":
				owner = hafresh.OwnerFor(lease.CurrentSelf(), 1, true)
				want.Reason = hafresh.ReasonSameBoxUnsure
			case "held":
				expiry = time.Now().Add(time.Hour).Truncate(time.Second)
				want = hafresh.Decision{Action: hafresh.ActHeld, Reason: owner, Until: expiry.UTC()}
			case "legacy":
				owner = "old:123"
				want.Reason = hafresh.ReasonLeftoverLock
			}
			body := leaseBody(owner, expiry)
			expected, err := hafresh.DecodeLock(body, "")
			if err != nil {
				t.Fatal(err)
			}
			fx.PutLock("instances/h", body)
			if mode == "cas" {
				marker, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b"})
				fx.PutLock("instances/h", marker)
				fx.BeforeWrite(func(string, string) { fx.PutLock("instances/h", body) })
			}
			calls, proofs := 0, 0
			proof := func() (bool, error) {
				proofs++
				// Storage changes during the proof. The callback must still receive
				// the view classified in this round, with no additional GET.
				fx.PutLock("instances/h", leaseBody(owner, expiry.Add(time.Minute)))
				return false, nil
			}
			p := hafresh.Proofs{
				GenerationsEligible: true,
				LocalEligible:       func() bool { return mode != "pool" },
				SameBoxEmpty:        proof,
				OwnerTerminated:     func(string) (bool, error) { return proof() },
				ObserveRefusal: func(v hafresh.View, d hafresh.Decision) {
					calls++
					if d != want || !reflect.DeepEqual(v.Lock, expected.Lock) || v.ETag == "" || v.Absent {
						t.Errorf("observation=%+v %+v want=%+v %+v", v, d, expected, want)
					}
					if (mode == "foreign" || mode == "same-box" || mode == "cas") && proofs != 1 {
						t.Errorf("observer before proof: %d", proofs)
					}
				},
			}
			_, err = lease.AcquireHAForDuty(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{}, p, func(hafresh.View) error {
				if mode == "capacity" {
					return errors.New("capacity refused")
				}
				return nil
			})
			if err == nil {
				t.Fatal("expected refusal")
			}
			wantCalls, wantGets := 1, 1
			if mode == "pool" {
				wantCalls, wantGets = 0, 0
			}
			if mode == "capacity" {
				wantCalls = 0
			}
			if mode == "cas" {
				wantGets = 2
			}
			gets := 0
			for _, req := range fx.Requests() {
				if req == "GET instances/h/lock.json" {
					gets++
				}
			}
			if calls != wantCalls || gets != wantGets {
				t.Fatalf("calls=%d gets=%d want=%d,%d requests=%v", calls, gets, wantCalls, wantGets, fx.Requests())
			}
		})
	}
}
