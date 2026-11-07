package provision

import (
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

func TestPoolWithdrawalPendingWrapsCause(t *testing.T) {
	cause := errors.New("containment unavailable")
	for _, err := range []error{PoolWithdrawalPending("cgroup"), PoolWithdrawalPending("cgroup", nil), PoolWithdrawalPending("cgroup", cause)} {
		var pending *poolWithdrawalPendingError
		if !errors.Is(err, errPoolWithdrawalPending) || !errors.As(err, &pending) || pending.code != "cgroup" || err.Error() != "ha_pool_withdrawal_pending code=cgroup" {
			t.Fatalf("pending code or identity changed: %v", err)
		}
	}
	if err := PoolWithdrawalPending("cgroup", cause); !errors.Is(err, cause) {
		t.Fatalf("underlying cause lost: %v", err)
	}
}

func TestPoolWithdrawalBackoffDoublesPerHost(t *testing.T) {
	var b PoolWithdrawalBackoff
	a := registry.Route{Host: "a.example.com"}
	z := registry.Route{Host: "z.example.com"}
	now := time.Now()
	for _, delay := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		b.pending(a, "other", now)
		if !b.deferred(a, "other", now.Add(delay-time.Nanosecond)) || b.deferred(a, "other", now.Add(delay)) {
			t.Fatalf("retry did not wait exactly %s", delay)
		}
		now = now.Add(delay)
	}
	b.pending(z, "other", now)
	if !b.deferred(z, "other", now.Add(29*time.Second)) || b.deferred(z, "other", now.Add(30*time.Second)) {
		t.Fatal("another host inherited the capped backoff")
	}
	for _, change := range []string{"row", "pools", "removed"} {
		t.Run(change, func(t *testing.T) {
			row, pools := a, "other"
			switch change {
			case "row":
				row.NextDue = 1
			case "pools":
				pools = "new"
			case "removed":
				b.prune([]registry.Route{z}, pools)
			}
			b.prune([]registry.Route{row, z}, pools)
			b.pending(row, pools, now)
			if !b.deferred(row, pools, now.Add(29*time.Second)) || b.deferred(row, pools, now.Add(30*time.Second)) {
				t.Fatal("changed evidence did not reset backoff")
			}
		})
	}
}
