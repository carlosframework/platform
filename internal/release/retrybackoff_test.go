package release

import (
	"testing"
	"time"
)

// retryReads drives a reader that ticks every cadence from start until end,
// reads whenever key is due and fails every read, and returns the times it
// read.
func retryReads(b *RetryBackoff, key string, cadence time.Duration, start, end time.Time) []time.Time {
	var reads []time.Time
	for now := start; now.Before(end); now = now.Add(cadence) {
		if b.Due(key, now) {
			reads = append(reads, now)
			b.Failed(key, now)
		}
	}
	return reads
}

// The first retry comes at the loop's own cadence, so a transient error
// still converges within one tick (§3.8).
func TestRetryBackoffFirstRetryAtCadence(t *testing.T) {
	b := NewRetryBackoff(2500 * time.Millisecond)
	t0 := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	const key = "apps/a1b2/shop|v42|stage"
	if !b.Due(key, t0) {
		t.Fatal("a key that never failed is not due")
	}
	b.Failed(key, t0)
	if b.Due(key, t0.Add(2*time.Second)) {
		t.Fatal("due 2s after a failure, want not before the 2.5s cadence")
	}
	if !b.Due(key, t0.Add(2500*time.Millisecond)) {
		t.Fatal("not due at the cadence after one failure")
	}
	if !b.Due("apps/a1b2/cafe|v7|stage", t0) {
		t.Fatal("one key's failure made another key wait")
	}
}

// Each further failure doubles the wait, never past ChangeIndexBackstop: a
// persistently failing read costs about a dozen reads in its first hour and
// about 48 a day after that (§3.8, inside §2's budget).
func TestRetryBackoffDoublesToTheBackstop(t *testing.T) {
	b := NewRetryBackoff(2500 * time.Millisecond)
	t0 := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	const key = "apps/a1b2/shop|v42|stage"

	now := t0
	for i := 0; i < 20; i++ {
		b.Failed(key, now)
		if !b.Due(key, now.Add(ChangeIndexBackstop)) {
			t.Fatalf("failure %d: not due a backstop later, want the interval capped at %v", i+1, ChangeIndexBackstop)
		}
		now = now.Add(ChangeIndexBackstop)
	}
	if b.Due(key, now.Add(-time.Second)) {
		t.Fatalf("after 20 failures the wait is under the backstop, want it capped at %v", ChangeIndexBackstop)
	}

	b2 := NewRetryBackoff(2500 * time.Millisecond)
	hour := retryReads(b2, key, 2500*time.Millisecond, t0, t0.Add(time.Hour))
	if n := len(hour); n < 10 || n > 13 {
		t.Fatalf("first hour = %d reads, want about a dozen", n)
	}
	for i := 2; i < len(hour); i++ {
		prev, cur := hour[i-1].Sub(hour[i-2]), hour[i].Sub(hour[i-1])
		if cur != 2*prev && cur != ChangeIndexBackstop {
			t.Fatalf("read %d waited %v after %v, want double or the backstop", i, cur, prev)
		}
	}
	// Carry on from where the first hour left off: one day after it.
	day := retryReads(b2, key, 2500*time.Millisecond, t0.Add(time.Hour), t0.Add(25*time.Hour))
	if n := len(day); n > 50 {
		t.Fatalf("a day after the first hour = %d reads, want at most 50", n)
	}
}

// A reset (the scope moved, a new head, a successful pass) makes the key
// due at once, and the next failure starts again at the cadence.
func TestRetryBackoffResetMakesDueAtOnce(t *testing.T) {
	b := NewRetryBackoff(5 * time.Minute)
	t0 := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	const key = "relay"
	now := t0
	for i := 0; i < 6; i++ {
		b.Failed(key, now)
		now = now.Add(time.Second)
	}
	if b.Due(key, now) {
		t.Fatal("due a second after the sixth failure")
	}
	b.Reset(key)
	if !b.Due(key, now) {
		t.Fatal("not due straight after a reset")
	}
	b.Failed(key, now)
	if !b.Due(key, now.Add(5*time.Minute)) {
		t.Fatal("the first failure after a reset waits past the cadence")
	}
	b.Reset("never-failed") // a reset of an unknown key is harmless
}

// Keep drops the entries whose key is no longer a member, so a removed app
// leaves nothing behind (Review Focus 4).
func TestRetryBackoffKeepDropsNonMembers(t *testing.T) {
	b := NewRetryBackoff(5 * time.Minute)
	t0 := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	shop, cafe := "apps/a1b2/shop|v42|stage", "apps/a1b2/cafe|v7|stage"
	b.Failed(shop, t0)
	b.Failed(cafe, t0)
	b.Keep(func(key string) bool { return key == shop })
	if b.Due(shop, t0.Add(time.Minute)) {
		t.Fatal("Keep dropped a member's entry")
	}
	if !b.Due(cafe, t0.Add(time.Minute)) {
		t.Fatal("Keep kept a non-member's entry")
	}
	b.mu.Lock()
	n := len(b.entries)
	b.mu.Unlock()
	if n != 1 {
		t.Fatalf("entries = %d after Keep, want 1", n)
	}
}

// The backoff is memory only: a restarted process has every key due, so
// its first pass reads everything, as at start (Review Focus 3).
func TestRetryBackoffFreshAfterRestart(t *testing.T) {
	t0 := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	const key = "apps/a1b2/shop|v42|stage"
	before := NewRetryBackoff(5 * time.Minute)
	for i := 0; i < 5; i++ {
		before.Failed(key, t0)
	}
	if before.Due(key, t0.Add(time.Minute)) {
		t.Fatal("the old backoff is due a minute after five failures")
	}
	after := NewRetryBackoff(5 * time.Minute)
	if !after.Due(key, t0.Add(time.Minute)) {
		t.Fatal("a new backoff has a key waiting")
	}
}
