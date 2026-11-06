package lease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	s3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"
)

func TestPauseLimitForTTL(t *testing.T) {
	for _, c := range []struct {
		ttl, want time.Duration
	}{
		{LeaseTTL, pauseLimit},
		{45 * time.Minute, pauseLimit}, // the moves staging term
		{time.Hour, pauseLimit},
		{3 * time.Minute, pauseLimit},
		{3*time.Minute - time.Nanosecond, 0},
		{3 * time.Second, 0},
	} {
		if got := pauseLimitForTTL(c.ttl); got != c.want {
			t.Errorf("pauseLimitForTTL(%s) = %s, want %s", c.ttl, got, c.want)
		}
	}
	if pauseLimit != 30*time.Second {
		t.Fatalf("pause limit %s: the load balancer's 30 s exclusion bound is the reasoning; change both together", pauseLimit)
	}
}

func pauseRenewer(t *testing.T, backend *lockStore, ttl, pause time.Duration) *renewer {
	t.Helper()
	leaser := lss3.NewLeaser()
	leaser.SetClient(backend)
	leaser.TTL = ttl
	started := time.Now()
	lock, e := leaser.AcquireLease(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	rn := startRenewerPause(backend, leaser, lock, started, ttl/10, pause, nil)
	t.Cleanup(func() { leaser.ReleaseLease(context.Background(), rn.stop()) })
	return rn
}

// A gap since the last liveness sample longer than the limit latches
// ErrPaused (which is ErrLost) at the next check, whoever makes it, and
// no renewal follows. The gap is made by moving the last sample back,
// which is what a stopped process sees on resume.
func TestPauseGapLatchesLossWithoutRenewing(t *testing.T) {
	backend := &lockStore{}
	rn := pauseRenewer(t, backend, 3*time.Second, 300*time.Millisecond)
	puts, _ := backend.counts()
	rn.mu.Lock()
	rn.seen = time.Now().Add(-time.Second)
	rn.mu.Unlock()
	err := rn.Err()
	if !errors.Is(err, ErrPaused) || !errors.Is(err, ErrLost) {
		t.Fatalf("a gap past the pause limit: %v, want ErrPaused (an ErrLost)", err)
	}
	await(t, rn.lost)
	await(t, rn.done)
	// A full renewal interval later, still nothing written.
	time.Sleep(time.Second + 100*time.Millisecond)
	if now, _ := backend.counts(); now != puts {
		t.Fatalf("%d renewal(s) after the pause latched", now-puts)
	}
	if _, e := rn.SafeUntil(); !errors.Is(e, ErrPaused) {
		t.Fatalf("SafeUntil after the pause: %v", e)
	}
}

// With the limit on, a holder that keeps running keeps renewing. The
// limit here is shorter than the renewal interval, as in production (30 s
// against 5 min), so the renewal's own checks cannot keep the holder
// alive: only watch's sampling between renewals does.
func TestPauseLimitKeepsAHealthyHolder(t *testing.T) {
	backend := &lockStore{}
	rn := pauseRenewer(t, backend, 3*time.Second, 600*time.Millisecond)
	start, _ := backend.counts()
	time.Sleep(2500 * time.Millisecond) // two and a half renewal intervals
	if e := rn.Err(); e != nil {
		t.Fatalf("healthy holder lost its lease: %v", e)
	}
	if now, _ := backend.counts(); now-start < 2 {
		t.Fatalf("only %d renewal(s) in two and a half intervals", now-start)
	}
}

// renewalBodies is a lockStore that keeps every renewal's body in order.
type renewalBodies struct {
	*lockStore
	mu     sync.Mutex
	bodies [][]byte
}

func (r *renewalBodies) PutObject(ctx context.Context, p *s3.PutObjectInput, o ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	raw, err := io.ReadAll(p.Body)
	if err != nil {
		return nil, err
	}
	if p.IfMatch != nil {
		r.mu.Lock()
		r.bodies = append(r.bodies, raw)
		r.mu.Unlock()
	}
	p.Body = bytes.NewReader(raw)
	return r.lockStore.PutObject(ctx, p, o...)
}

// A pause landing after a renewal's check and before its write (Astra
// review round 1, P1) must not give the lock a post-resume expiry: the
// write carries the check's sample plus the TTL, however late it is sent.
// The seam stands in for the pause; litestream's RenewLease, which stamps
// time.Now() as it writes, fails this.
func TestRenewalExpiryStartsAtItsCheck(t *testing.T) {
	backend := &renewalBodies{lockStore: &lockStore{}}
	leaser := lss3.NewLeaser()
	leaser.SetClient(backend)
	ttl := 1500 * time.Millisecond
	leaser.TTL = ttl
	lock, e := leaser.AcquireLease(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	var once sync.Once
	entered := make(chan time.Time, 1)
	stall := 700 * time.Millisecond
	rn := startRenewerPause(backend, leaser, lock, time.Now(), ttl/10, 0, func() {
		once.Do(func() {
			entered <- time.Now()
			time.Sleep(stall)
		})
	})
	defer func() { leaser.ReleaseLease(context.Background(), rn.stop()) }()
	var at time.Time
	select {
	case at = <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("no renewal")
	}
	var first []byte
	for deadline := time.Now().Add(3 * time.Second); first == nil; time.Sleep(5 * time.Millisecond) {
		backend.mu.Lock()
		if len(backend.bodies) > 0 {
			first = backend.bodies[0]
		}
		backend.mu.Unlock()
		if first == nil && time.Now().After(deadline) {
			t.Fatal("the stalled renewal never landed")
		}
	}
	var written litestream.Lease
	if err := json.Unmarshal(first, &written); err != nil {
		t.Fatal(err)
	}
	if limit := at.Add(ttl); written.ExpiresAt.After(limit) {
		t.Fatalf("the renewal written after a %s stall expires %s past its check's sample plus the TTL", stall, written.ExpiresAt.Sub(limit).Round(time.Millisecond))
	}
}
