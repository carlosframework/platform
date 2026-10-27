package activator

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
)

// Region HA P1b-1: a born-HA host whose holder box is terminated, and
// whose lease has expired, is taken over by the first wake at a surviving
// box. These run through the production Acquire against the lock fixture.

// heldByB is box b's HA lease on the host, expiring at expires.
const heldByB = "box/v1;ref=b;iid=i-b;pid=7;ha=1"

// terminatedOracle is an OwnerTerminated that answers yes, no or err for
// every id, and records the ids it was asked about.
type terminatedOracle struct {
	mu    sync.Mutex
	asked []string
	yes   map[string]bool
	err   error
}

func (o *terminatedOracle) terminated(_ context.Context, iid string) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.asked = append(o.asked, iid)
	if o.err != nil {
		return false, o.err
	}
	return o.yes[iid], nil
}

func (o *terminatedOracle) calls() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.asked...)
}

// takeoverBackend is an HA backend whose host's lock is b's lease,
// expiring at expires, with oracle (nil: none wired) as OwnerTerminated.
func takeoverBackend(t *testing.T, expires time.Time, oracle *terminatedOracle) (*ExecBackend, registry.Route, []byte) {
	t.Helper()
	b, rt := haBackend(t, "shop.example.com")
	if oracle != nil {
		b.OwnerTerminated = oracle.terminated
	}
	if o, ok := hafresh.ParseOwner(heldByB); !ok || !o.HA || o.IID != "i-b" {
		t.Fatalf("fixture: %q does not parse as b's HA owner", heldByB)
	}
	body := leaseBody(t, heldByB, expires)
	putLockFor(t, b, rt, body)
	return b, rt, body
}

func lockBodyOf(b *ExecBackend, rt registry.Route) []byte {
	return haFixOf(b).fx.LockBody(b.Cfg.hibernatePrefix(rt.Host))
}

func TestTakeoverOfATerminatedHolder(t *testing.T) {
	ctx := context.Background()
	logs := captureLog(t)
	oracle := &terminatedOracle{yes: map[string]bool{"i-b": true}}
	b, rt, _ := takeoverBackend(t, time.Now().Add(-time.Minute), oracle)
	l, err := b.Acquire(ctx, rt)
	if err != nil {
		t.Fatalf("the terminated holder's expired lock was not taken: %v", err)
	}
	releaseHALease(t, l)
	if got := oracle.calls(); len(got) != 1 || got[0] != "i-b" {
		t.Fatalf("OwnerTerminated asked about %v, want [i-b]", got)
	}
	v, err := hafresh.DecodeLock(lockBodyOf(b, rt), "x")
	if err != nil {
		t.Fatal(err)
	}
	o, ok := hafresh.ParseOwner(v.Lock.Owner)
	if !ok || !o.HA || o.Ref != "a" || o.IID != "i-a" || v.Lock.Generation != 10 || v.Lock.Release != nil {
		t.Fatalf("the taken lock is %+v, want this box's HA lease at generation 10", v.Lock)
	}
	if !strings.Contains(logs.String(), "HA lease acquired in") || !strings.Contains(logs.String(), "(holder terminated)") {
		t.Fatalf("the lease log does not say the holder was terminated:\n%s", logs)
	}
	if !strings.Contains(logs.String(), "activator: shop.example.com: the holder i-b is terminated (EC2) and its lease expired; taking the host over") {
		t.Fatalf("the activator did not log the takeover:\n%s", logs)
	}
	w, ok := b.haAcquired(rt.Host)
	if !ok || w.view.Absent || w.view.Lock.Release != nil || w.view.Lock.Owner != heldByB {
		t.Fatalf("the wake classified %+v, want b's expired lease and no marker", w.view)
	}
	if fresh, err := b.Restore(ctx, rt); err != nil || fresh {
		t.Fatalf("restore after the takeover: fresh %v, err %v", fresh, err)
	}
	if restoreCalls(b) != 1 {
		t.Fatalf("%d replica restores, want 1", restoreCalls(b))
	}
	if !strings.Contains(logs.String(), "activator: shop.example.com: restored ("+hafresh.KeepNoMarker+")") {
		t.Fatalf("the restore's keep reason is not %s:\n%s", hafresh.KeepNoMarker, logs)
	}
}

// A terminated holder's lock is not taken before it expires (N-HA9): the
// wake is held, the cloud is not asked, nothing is written.
func TestTakeoverWaitsForExpiry(t *testing.T) {
	ctx := context.Background()
	oracle := &terminatedOracle{yes: map[string]bool{"i-b": true}}
	b, rt, body := takeoverBackend(t, time.Now().Add(10*time.Minute), oracle)
	_, err := b.Acquire(ctx, rt)
	var held *errLeaseHeld
	if !errors.As(err, &held) || held.holder != heldByB {
		t.Fatalf("an unexpired lock of a terminated holder: %v", err)
	}
	if got := oracle.calls(); len(got) != 0 {
		t.Fatalf("OwnerTerminated was asked about %v for an unexpired lock", got)
	}
	if lockWrites(t, b, rt) != 0 || !bytes.Equal(lockBodyOf(b, rt), body) {
		t.Fatal("the held wake wrote the lock")
	}
}

// A describe that fails proves nothing: the wake is refused, the lock
// stays b's, and the refusal is logged once a minute, not once a wake.
func TestTakeoverDescribeFailureKeepsHostDown(t *testing.T) {
	ctx := context.Background()
	logs := captureLog(t)
	oracle := &terminatedOracle{err: errors.New("RequestLimitExceeded")}
	b, rt, body := takeoverBackend(t, time.Now().Add(-time.Minute), oracle)
	for range 3 {
		_, err := b.Acquire(ctx, rt)
		var refused *errLeaseRefused
		if !errors.As(err, &refused) || !strings.Contains(refused.reason, hafresh.ReasonOtherExpired) {
			t.Fatalf("a failed describe: %v", err)
		}
	}
	if lockWrites(t, b, rt) != 0 || !bytes.Equal(lockBodyOf(b, rt), body) {
		t.Fatal("the refused wake wrote the lock")
	}
	if n := strings.Count(logs.String(), "RequestLimitExceeded (the host stays down"); n != 1 {
		t.Fatalf("the describe failure was logged %d times in three wakes, want 1:\n%s", n, logs)
	}
	if strings.Contains(logs.String(), "taking the host over") {
		t.Fatalf("a failed describe logged a takeover:\n%s", logs)
	}
}

// Without the oracle (P1a's wiring), another box's expired lock is never
// taken.
func TestNoTakeoverWithoutTheOracle(t *testing.T) {
	ctx := context.Background()
	b, rt, body := takeoverBackend(t, time.Now().Add(-time.Minute), nil)
	if b.ownerTerminated(ctx, rt) != nil {
		t.Fatal("a proof was built with no OwnerTerminated wired")
	}
	_, err := b.Acquire(ctx, rt)
	var refused *errLeaseRefused
	if !errors.As(err, &refused) || refused.reason != hafresh.ReasonOtherExpired {
		t.Fatalf("an expired lock of another box with no oracle: %v", err)
	}
	if lockWrites(t, b, rt) != 0 || !bytes.Equal(lockBodyOf(b, rt), body) {
		t.Fatal("the refused wake wrote the lock")
	}
}
