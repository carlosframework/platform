package ratelimit

import (
	"sync"
	"testing"
)

func TestSharesAcquire(t *testing.T) {
	s := NewShares(100)
	const k = "203.0.113.1"
	var rels []func()
	for i := range 5 {
		rel, ok := s.Acquire(k, false, 2)
		if !ok {
			t.Fatalf("not busy, acquire %d refused", i+1)
		}
		rels = append(rels, rel)
	}
	if got := s.Held(k); got != 5 {
		t.Fatalf("Held = %d, want 5", got)
	}
	if rel, ok := s.Acquire(k, true, 5); ok || rel == nil {
		t.Fatalf("busy at share: ok %v release %v, want refused with a non-nil no-op release", ok, rel != nil)
	}
	if got := s.Held(k); got != 5 {
		t.Fatalf("refusal changed Held to %d", got)
	}
	if _, ok := s.Acquire("203.0.113.2", true, 5); !ok {
		t.Fatal("busy, a key under its share was refused")
	}
	rels[0]()
	rels[0]() // idempotent
	if got := s.Held(k); got != 4 {
		t.Fatalf("Held after double release = %d, want 4", got)
	}
	rel, ok := s.Acquire(k, true, 5)
	if !ok {
		t.Fatal("busy, refused after a release freed a slot")
	}
	rel()
	for _, r := range rels[1:] {
		r()
	}
	if got := s.Held(k); got != 0 {
		t.Fatalf("Held = %d, want 0", got)
	}
}

func TestSharesMemoryBound(t *testing.T) {
	s := NewShares(3)
	var rels []func()
	for _, k := range []string{"a", "b", "c"} {
		rel, _ := s.Acquire(k, false, 1)
		rels = append(rels, rel)
	}
	// Full of holders: a new key goes through untracked.
	rel, ok := s.Acquire("d", true, 1)
	if !ok {
		t.Fatal("new key on a full Shares was refused")
	}
	if got := s.Held("d"); got != 0 {
		t.Fatalf("untracked key Held = %d, want 0", got)
	}
	rel()
	for _, r := range rels {
		r()
	}
	if n := s.tracked(); n != 0 {
		t.Fatalf("tracked = %d after every release, want 0", n)
	}
	// Released keys leave the map, so there is room again.
	rel, _ = s.Acquire("d", false, 1)
	if got := s.Held("d"); got != 1 {
		t.Fatalf("Held = %d, want 1", got)
	}
	rel()
}

func TestSharesRace(t *testing.T) {
	s := NewShares(8)
	keys := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	var wg sync.WaitGroup
	for g := range 64 {
		wg.Go(func() {
			for i := range 1000 {
				k := keys[(g+i)%len(keys)]
				rel, _ := s.Acquire(k, i%2 == 0, 3)
				_ = s.Held(k)
				rel()
				rel()
			}
		})
	}
	wg.Wait()
	if n := s.tracked(); n != 0 {
		t.Fatalf("tracked = %d after every release, want 0", n)
	}
}

func (s *Shares) tracked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.held)
}
