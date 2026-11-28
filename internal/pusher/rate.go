package pusher

import (
	"math"
	"sync"
	"time"
)

// The rate caps (design decision 7, ruled by Paul 2026-11-20): per
// instance (the stamped host) 5 a second with a burst of 50, and per key
// on this box 50 a second with a burst of 50.
const (
	HostRate  = 5
	HostBurst = 50
	KeyRate   = 50
	KeyBurst  = 50
)

// Buckets is one token bucket per key, in memory: a restart refills every
// bucket, which is at most one burst. It is the mailer's, with the rate
// and burst given.
type Buckets struct {
	rate  float64
	burst float64

	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

// NewBuckets is rate a second with a burst of burst.
func NewBuckets(rate, burst float64) *Buckets {
	return &Buckets{rate: rate, burst: burst, buckets: map[string]*bucket{}}
}

// Take spends one token of key's bucket at now. When none is left it
// spends nothing and reports how long until one is.
func (b *Buckets) Take(key string, now time.Time) (ok bool, wait time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	bk, seen := b.buckets[key]
	if !seen {
		bk = &bucket{tokens: b.burst, last: now}
		b.buckets[key] = bk
	}
	if now.After(bk.last) {
		bk.tokens = math.Min(b.burst, bk.tokens+now.Sub(bk.last).Seconds()*b.rate)
		bk.last = now
	}
	if bk.tokens >= 1 {
		bk.tokens--
		return true, 0
	}
	return false, time.Duration((1 - bk.tokens) / b.rate * float64(time.Second))
}

// Refund gives back one token of key's bucket, up to the burst: a push
// that took a token and was then refused for another reason.
func (b *Buckets) Refund(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if bk, ok := b.buckets[key]; ok {
		bk.tokens = math.Min(b.burst, bk.tokens+1)
	}
}
