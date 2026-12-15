package edge

// The fleet warm-up (hub HA spec §3.4, S2). When a hub's edge restarts, its
// fleets' channels come back about a second after it starts serving, and a
// replica set's copies a probe or two after that. Until then the fleet arm
// would answer every request 503 ("no connected box", "no healthy copy").
// For fleetWarmWindow from the moment the edge starts serving, such a
// request is held instead, at the front of the arm and before any of its
// body is read, until its fleet's channel registers or a copy rises
// (fire), or fleetWarmHold passes. Then the arm selects again, from
// scratch, and answers as it would have: served, or today's 503.
//
// A hold reads no store, writes nothing and takes no forward attempt: it
// waits on one channel and asks its caller's ready check again on each
// wake. Bounds keep a hub that never sees its boxes return from piling up
// waiters: fleetWarmPerHost per host and fleetWarmPerHub in all; a request
// over either gets today's answer at once.

import (
	"context"
	"sync"
	"time"
)

const (
	// fleetWarmWindow is how long after the edge starts serving a fleet
	// request may be held.
	fleetWarmWindow = 60 * time.Second
	// fleetWarmHold is the longest one request is held (plan D1: a flat
	// bound, always inside the sender's 30 s header timeout).
	fleetWarmHold = 10 * time.Second
	// fleetWarmPerHost and fleetWarmPerHub cap the requests held at once.
	fleetWarmPerHost = 256
	fleetWarmPerHub  = 1024
)

// fleetWarm is one edge's warm-up. The zero start means the edge has not
// started serving: nothing is held. A nil *fleetWarm never holds.
type fleetWarm struct {
	clock func() time.Time

	mu sync.Mutex
	// start is when the edge first started serving (startServing).
	start time.Time
	// wake is closed and replaced by fire: every held request waits on
	// the channel it saw last.
	wake    chan struct{}
	held    int
	perHost map[string]int

	// after is a test seam, nil in production: the hold's bound timer.
	after func(time.Duration) <-chan time.Time
	// admitted is a test seam, nil in production: hold calls it with the
	// host once a request is held.
	admitted func(host string)
}

func newFleetWarm(clock func() time.Time) *fleetWarm {
	return &fleetWarm{clock: clock, wake: make(chan struct{}), perHost: make(map[string]int)}
}

// startServing opens the window at t, the moment the edge starts serving.
// Only the first call counts.
func (w *fleetWarm) startServing(t time.Time) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.start.IsZero() {
		w.start = t
	}
}

// active reports whether now is inside the window: from startServing for
// fleetWarmWindow.
func (w *fleetWarm) active(now time.Time) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.activeLocked(now)
}

func (w *fleetWarm) activeLocked(now time.Time) bool {
	return !w.start.IsZero() && !now.Before(w.start) && now.Sub(w.start) < fleetWarmWindow
}

// freshChannel reports whether a channel registered at registeredAt is new
// to this edge's window: the window is open and the channel registered
// since it began. Its copy rises on its first passing probe (spec §3.4):
// a fresh channel and a passing probe both prove the copy answers now,
// and a new process has no flapping history to guard against.
func (w *fleetWarm) freshChannel(registeredAt time.Time) bool {
	if w == nil {
		return false
	}
	now := w.clock()
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.activeLocked(now) && !registeredAt.Before(w.start)
}

// fire wakes every held request to ask its ready check again: a channel
// registered, or a copy rose.
func (w *fleetWarm) fire() {
	if w == nil {
		return
	}
	w.mu.Lock()
	close(w.wake)
	w.wake = make(chan struct{})
	w.mu.Unlock()
}

// hold waits for ready. It returns true as soon as ready() is true,
// checked first and then after every fire, and false at fleetWarmHold, on
// ctx's end, outside the window, or at once when host or the edge already
// holds its cap. The caller selects again either way.
func (w *fleetWarm) hold(ctx context.Context, host string, ready func() bool) bool {
	if w == nil {
		return false
	}
	if ready() {
		return true
	}
	wake, ok := w.admit(host)
	if !ok {
		return false
	}
	defer w.release(host)
	if w.admitted != nil {
		w.admitted(host)
	}
	var bound <-chan time.Time
	if w.after != nil {
		bound = w.after(fleetWarmHold)
	} else {
		timer := time.NewTimer(fleetWarmHold)
		defer timer.Stop()
		bound = timer.C
	}
	for {
		// wake was taken before this check, so a fire between the two
		// is never missed.
		if ready() {
			return true
		}
		select {
		case <-wake:
		case <-bound:
			return false
		case <-ctx.Done():
			return false
		}
		w.mu.Lock()
		wake = w.wake
		w.mu.Unlock()
	}
}

// admit takes a place for one held request of host, and the wake channel
// it waits on; false when outside the window or at a cap.
func (w *fleetWarm) admit(host string) (chan struct{}, bool) {
	now := w.clock()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.activeLocked(now) || w.held >= fleetWarmPerHub || w.perHost[host] >= fleetWarmPerHost {
		return nil, false
	}
	w.held++
	w.perHost[host]++
	return w.wake, true
}

func (w *fleetWarm) release(host string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.held--
	if w.perHost[host]--; w.perHost[host] <= 0 {
		delete(w.perHost, host)
	}
}
