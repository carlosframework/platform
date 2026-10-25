package instancectl

import (
	"context"
	"fmt"
	"sync/atomic"
)

// rootfsUnitHold is one rootfs unit's lock, held (task 11 fix E6). Root
// touches a rootfs unit's files in two sequences that must never
// interleave: a start's prepare-then-start (the layout, the drop-ins, the
// jit file, systemctl start, and the start's own cleanup when it fails) and
// a removal's proof-then-removal (rootfsUnitProven, then files()). Without
// the lock a removal could prove a worker gone, a second start of the same
// name could lay it out and start it, and the removal would then take the
// running worker's files. So, per unit name (the run unit, a generation, a
// worker, the cmd unit):
//
//   - a start takes the lock and waits for whoever holds it, or gives up
//     when its request's context ends first (holdRootfsUnit, fix L3), so
//     a start whose client has gone lays nothing out; two starts of one
//     name run one after the other;
//   - a removal takes the lock only if it is free (tryHoldRootfsUnit) and
//     otherwise refuses, unproven, so a stop or a sweep never waits behind
//     a start and never removes under one;
//   - every proof function (removeRootfsUnitFiles, With, Once) requires the
//     hold for its unit and refuses without it, so there is no way to the
//     raw removal that does not hold the lock. A start's own cleanup passes
//     the hold the start already has.
//
// A hold cannot be forged (fix L4): only the two acquisitions make one, it
// points at the unit's live lock entry, and the proof accepts it only while
// that entry records it as the holder. The entries are made on first use
// and dropped when no holder or waiter remains (fix L2), so the map is as
// large as the units being started or removed right now, not as the
// number of generations the box has ever run.
//
// The generation-zero run unit also has the legacy start fence
// (legacystart.go), which cancels and joins a start before a stop of the
// host: the stop then finds the lock free.
type rootfsUnitHold struct {
	unit  string
	entry *rootfsUnitLock
	s     *Server
}

// rootfsUnitLock is one unit's lock entry: sem is the lock (one token),
// holder the hold that has it, refs the holders and waiters that keep the
// entry in the map (under Server.rootfsLocksMu).
type rootfsUnitLock struct {
	sem    chan struct{}
	holder atomic.Pointer[rootfsUnitHold]
	refs   int
}

// rootfsLockRef takes a reference on unit's entry, making it on first use.
func (s *Server) rootfsLockRef(unit string) *rootfsUnitLock {
	s.rootfsLocksMu.Lock()
	defer s.rootfsLocksMu.Unlock()
	if s.rootfsLocks == nil {
		s.rootfsLocks = map[string]*rootfsUnitLock{}
	}
	e := s.rootfsLocks[unit]
	if e == nil {
		e = &rootfsUnitLock{sem: make(chan struct{}, 1)}
		s.rootfsLocks[unit] = e
	}
	e.refs++
	return e
}

// rootfsLockUnref drops a reference; the last one drops the entry.
func (s *Server) rootfsLockUnref(unit string, e *rootfsUnitLock) {
	s.rootfsLocksMu.Lock()
	defer s.rootfsLocksMu.Unlock()
	if e.refs--; e.refs == 0 && s.rootfsLocks[unit] == e {
		delete(s.rootfsLocks, unit)
	}
}

// rootfsLockCount is how many entries exist now (tests: zero once nothing
// is started or removed).
func (s *Server) rootfsLockCount() int {
	s.rootfsLocksMu.Lock()
	defer s.rootfsLocksMu.Unlock()
	return len(s.rootfsLocks)
}

// holdRootfsUnit takes unit's lock, waiting for a start or removal that
// holds it: a start's way in. It gives up with ctx's error when the
// request has ended, before waiting, while waiting, or by the time the
// lock was taken (a select with both cases ready may pick either, final
// review L3): then it holds nothing and the caller lays nothing out.
func (s *Server) holdRootfsUnit(ctx context.Context, unit string) (*rootfsUnitHold, error) {
	ended := func(err error) (*rootfsUnitHold, error) {
		return nil, fmt.Errorf("%s: not started: the request ended while another start or a removal of it was in flight: %w", unit, err)
	}
	if err := ctx.Err(); err != nil {
		return ended(err)
	}
	e := s.rootfsLockRef(unit)
	select {
	case e.sem <- struct{}{}:
	case <-ctx.Done():
		s.rootfsLockUnref(unit, e)
		return ended(ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		<-e.sem
		s.rootfsLockUnref(unit, e)
		return ended(err)
	}
	h := &rootfsUnitHold{unit: unit, entry: e, s: s}
	e.holder.Store(h)
	return h, nil
}

// tryHoldRootfsUnit takes unit's lock only if nothing holds it: a
// removal's way in. ok is false when a start or another removal of unit is
// in flight; the caller refuses, files kept (errRootfsUnitInFlight).
func (s *Server) tryHoldRootfsUnit(unit string) (hold *rootfsUnitHold, ok bool) {
	e := s.rootfsLockRef(unit)
	select {
	case e.sem <- struct{}{}:
	default:
		s.rootfsLockUnref(unit, e)
		return nil, false
	}
	h := &rootfsUnitHold{unit: unit, entry: e, s: s}
	e.holder.Store(h)
	return h, true
}

// release gives the lock back and drops the hold's reference on the
// entry. A second release, or one of a hold that is not the holder, does
// nothing.
func (h *rootfsUnitHold) release() {
	if h == nil || h.entry == nil || !h.entry.holder.CompareAndSwap(h, nil) {
		return
	}
	<-h.entry.sem
	h.s.rootfsLockUnref(h.unit, h.entry)
}

// holdsRootfsUnit reports whether h is the live hold of unit on this
// server: made by this server for that unit, pointing at the entry this
// server's map holds for the unit right now, and still recorded there as
// the holder. A nil hold, another server's, one for another unit, one
// released, one built by hand, or one whose entry is not the live one
// (a detached entry pointing back at its own hold) fails (final review
// L4).
func (s *Server) holdsRootfsUnit(h *rootfsUnitHold, unit string) bool {
	if h == nil || h.s != s || h.unit != unit || h.entry == nil || h.entry.holder.Load() != h {
		return false
	}
	s.rootfsLocksMu.Lock()
	defer s.rootfsLocksMu.Unlock()
	return s.rootfsLocks[unit] == h.entry
}

// errRootfsUnitInFlight is a removal's refusal while unit's lock is held.
func errRootfsUnitInFlight(unit string) error {
	return fmt.Errorf("%s: a start or removal of it is in flight", unit)
}

// errRootfsUnitNotHeld is a proof function's refusal when its caller does
// not hold the unit's lock: a programming error, never a path to the files.
func errRootfsUnitNotHeld(unit string) error {
	return fmt.Errorf("%s: its files are removed only under its lock", unit)
}
