package release

import (
	"sync"
	"time"
)

// RetryBackoff is the one retry policy for a read that keeps failing while
// nothing it depends on has moved (S3 polling part 2 §3.8): a held canary,
// another app's staging failure, a config delivery or a relay reconcile that
// keeps erroring.
//
//   - The first retry comes at the loop's own cadence (first), so a
//     transient error still converges within a tick.
//   - Each further failure for the same key doubles the wait, up to
//     ChangeIndexBackstop.
//   - Reset (the scope moved, a new head, a successful pass) makes the key
//     due at once, and its next failure starts again at first.
//
// A persistently failing key therefore costs about a dozen reads in its first
// hour and about 48 a day after that.
//
// Keys are built by callers, conventionally scope + "|" + head + "|" + leg, so
// a new head is a new key and starts fresh. The backoff is memory only: a
// restarted process has every key due. It is safe for concurrent use.
type RetryBackoff struct {
	first time.Duration

	mu      sync.Mutex
	entries map[string]retryEntry
}

// retryEntry is one key's pending retry.
type retryEntry struct {
	interval  time.Duration // the wait set by the last failure
	notBefore time.Time
}

// NewRetryBackoff returns a backoff whose first retry waits first (the
// caller's loop cadence) and whose waits stop doubling at
// ChangeIndexBackstop.
func NewRetryBackoff(first time.Duration) *RetryBackoff {
	return &RetryBackoff{first: first, entries: map[string]retryEntry{}}
}

// Due reports whether key may be retried at now: it has no pending failure,
// or its wait has run out.
func (b *RetryBackoff) Due(key string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[key]
	return !ok || !now.Before(e.notBefore)
}

// Failed records a failed read of key at now. The first failure waits first;
// each one after it doubles the wait, capped at ChangeIndexBackstop.
func (b *RetryBackoff) Failed(key string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	interval := b.first
	if e, ok := b.entries[key]; ok {
		interval = 2 * e.interval
	}
	if interval > ChangeIndexBackstop || interval <= 0 {
		interval = ChangeIndexBackstop
	}
	b.entries[key] = retryEntry{interval: interval, notBefore: now.Add(interval)}
}

// Reset forgets key's failures: it is due at once, and its next failure
// waits first again. Call it when the key's scope moves, its head changes,
// or a pass over it succeeds.
func (b *RetryBackoff) Reset(key string) {
	b.mu.Lock()
	delete(b.entries, key)
	b.mu.Unlock()
}

// Keep drops every entry whose key alive reports false, so an app that is
// gone leaves nothing behind. alive runs without the backoff's lock held.
func (b *RetryBackoff) Keep(alive func(key string) bool) {
	b.mu.Lock()
	keys := make([]string, 0, len(b.entries))
	for k := range b.entries {
		keys = append(keys, k)
	}
	b.mu.Unlock()
	var gone []string
	for _, k := range keys {
		if !alive(k) {
			gone = append(gone, k)
		}
	}
	b.mu.Lock()
	for _, k := range gone {
		delete(b.entries, k)
	}
	b.mu.Unlock()
}
