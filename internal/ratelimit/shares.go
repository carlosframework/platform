package ratelimit

import "sync"

// Shares counts concurrent holders per key and, while the caller says it is
// busy, refuses a key that already holds its share. It has no rate and no
// clock. The backhaul uses it for the slots each sending edge holds.
//
// Memory is bounded by maxKeys. A key leaves the map when its last holder
// releases, so only keys with holders are tracked; when maxKeys of them
// already hold slots, a new key is let through untracked.
type Shares struct {
	maxKeys int

	mu   sync.Mutex
	held map[string]int
}

// NewShares returns a Shares that tracks at most maxKeys keys.
func NewShares(maxKeys int) *Shares {
	return &Shares{maxKeys: max(maxKeys, 1), held: map[string]int{}}
}

func noRelease() {}

// Acquire refuses when busy is true and key already holds >= share slots.
// A share of zero or less never refuses. release is never nil, and only its
// first call counts.
func (s *Shares) Acquire(key string, busy bool, share int) (release func(), ok bool) {
	s.mu.Lock()
	n, tracked := s.held[key]
	if busy && share > 0 && n >= share {
		s.mu.Unlock()
		return noRelease, false
	}
	if !tracked && len(s.held) >= s.maxKeys {
		s.mu.Unlock()
		return noRelease, true
	}
	s.held[key] = n + 1
	s.mu.Unlock()
	h := &shareHold{s: s, key: key}
	return h.release, true
}

// Held is the number of slots key holds.
func (s *Shares) Held(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[key]
}

type shareHold struct {
	s    *Shares
	key  string
	done bool // guarded by s.mu
}

func (h *shareHold) release() {
	s := h.s
	s.mu.Lock()
	if !h.done {
		h.done = true
		if n := s.held[h.key] - 1; n > 0 {
			s.held[h.key] = n
		} else {
			delete(s.held, h.key)
		}
	}
	s.mu.Unlock()
}
