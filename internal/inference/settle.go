package inference

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
)

// The settlement queue's schedule: the first retry 1 s after a failure,
// doubling to 30 s, each attempt bounded by retryTimeout (round 2, P2).
const (
	retryFirst   = time.Second
	retryMax     = 30 * time.Second
	retryTimeout = 5 * time.Second
)

// pumpEntry is one held request's upstream in s.pumps, from its hold's
// commit to its settlement's. o is the selected outcome, set once under
// pumpsMu before the first settle (R3 P1-1): by the pump (choose), or by
// Drain, which selects exit only for an entry with none and then owns its
// settlement (byDrain). cancel ends the vendor request and st carries
// Drain's exit to the pump; the pump sets both when it starts. done is
// closed when the pump returns.
type pumpEntry struct {
	grant   string // "" for an app key
	o       *store.Outcome
	byDrain bool
	cancel  context.CancelFunc
	st      *stops
	done    chan struct{}
}

func newPumpEntry(grant string) *pumpEntry {
	return &pumpEntry{grant: grant, done: make(chan struct{})}
}

// choose records o as e's selected outcome unless one is already set,
// and returns the selected one: the first selection wins. e may already
// have left s.pumps (Drain's exit committed); its selection still stands.
// mine is false when Drain selected it: Drain alone settles that.
func (s *Server) choose(e *pumpEntry, o store.Outcome) (selected store.Outcome, mine bool) {
	s.pumpsMu.Lock()
	defer s.pumpsMu.Unlock()
	if e.o == nil {
		e.o = &o
	}
	return *e.o, !e.byDrain
}

// settleQueue holds the settlements that failed to commit, by request id.
// Each keeps its hold counted in available, its account slot taken and
// its id live to the sweeper until a retry commits (§8.5). Nothing is
// ever dropped: there is no last try. A settle that lost is not a try:
// see won.
type settleQueue struct {
	mu      sync.Mutex
	pending map[string]*queued
	// retrying counts the retries running for an id, from their read of
	// its entry to their settle's end. won holds the ids whose settlement
	// committed while another settle could still be running for them: a
	// retry was, or Drain had decided (its flush and the pumps both settle
	// then). That other settle lost, first wins, so enqueue drops what it
	// fails to commit: a winner's removal is never undone. A win before
	// Drain's decision goes with its id's last retry; one after it stays,
	// true, until the process ends.
	retrying map[string]int
	won      map[string]bool
}

type queued struct {
	o     store.Outcome
	grant string
	delay time.Duration // the wait before the next retry
	timer stopper
}

// settle is the one settle path: ledger.Settle(ctx, o). On commit (or a
// settlement already there, first wins) the account slot is given back
// by request id and the s.pumps and queue entries go. On any error,
// ctx's included, the outcome is queued and the hold stays, with two
// exceptions: nothingToSettle, the store proves the request has neither a
// hold nor a settlement, so nothing is held and no retry could commit;
// and enqueue's, another settle of the request has already committed here.
//
// The pump passes s.life; recoverOnce, the sweeper and Drain pass their
// own; a queue retry passes context.WithTimeout(s.life, 5 s).
func (s *Server) settle(ctx context.Context, o store.Outcome) {
	s.pause(func(h *hooks) func() { return h.beforeSettle })
	_, _, err := s.ledger.Settle(ctx, o)
	switch {
	case err == nil:
	case s.nothingToSettle(ctx, o.RequestID, err):
		s.logf("inference: settle: request %s reason %s: no open hold and no settlement; dropped", o.RequestID, o.Reason)
	default:
		if s.enqueue(o) {
			s.logf("inference: settle: request %s reason %s: not saved, queued: %v", o.RequestID, o.Reason, err)
		} else {
			s.logf("inference: settle: request %s reason %s: not saved, already settled here; dropped: %v", o.RequestID, o.Reason, err)
		}
		return
	}
	s.settled(o.RequestID)
	s.pause(func(h *hooks) func() { return h.afterSettle })
}

// nothingToSettle reports whether Settle's err proves id has nothing left
// to settle. Only the store's own ErrNoHold counts, compared by identity:
// the store returns it bare when, in one transaction, it found neither a
// settlement nor a hold. A wrapped or joined ErrNoHold came from somewhere
// else and proves nothing. Even then a fresh read must confirm neither row
// exists; a hold there, a settlement there or a failed read keeps the
// outcome queued.
func (s *Server) nothingToSettle(ctx context.Context, id string, err error) bool {
	if err != store.ErrNoHold { // identity, not errors.Is, on purpose: see above
		return false
	}
	held, settled, rerr := s.ledger.RequestState(ctx, id)
	return rerr == nil && !held && !settled
}

// settled releases what a committed settlement frees: the account slot,
// the s.pumps entry and any queue entry. The registry entry is finish's
// alone (P1-4). It records the win (won) when another settle of id may
// still be running, all under pumpsMu: so it reads decided wholly before
// Drain's decision, or after it, never between the decision and the
// flush's read of the queue.
func (s *Server) settled(id string) {
	s.slots.give(id)
	s.pumpsMu.Lock()
	defer s.pumpsMu.Unlock()
	if _, ok := s.pumps[id]; ok {
		delete(s.pumps, id)
		s.pumpsChangedLocked()
	}
	q := &s.queue
	q.mu.Lock()
	defer q.mu.Unlock()
	if p := q.pending[id]; p != nil {
		if p.timer != nil {
			p.timer.Stop()
		}
		delete(q.pending, id)
	}
	if s.decided || q.retrying[id] > 0 {
		q.won[id] = s.decided
	}
}

// pumpsChangedLocked wakes Drain's wait, under pumpsMu: an entry or an
// admission went.
func (s *Server) pumpsChangedLocked() {
	close(s.pumpsChanged)
	s.pumpsChanged = make(chan struct{})
}

// admission is one registered request's admission in s.admitting: its
// grant ("" for an app key), and holding once it has called OpenHold, so
// its hold may commit before it reaches s.pumps.
type admission struct {
	grant   string
	holding bool
}

// beginAdmission records f as admitting, from its registration until its
// hold joins s.pumps or it gives up (D3). register calls it under reg.mu,
// so an admission is recorded before Drain can see draining.
func (s *Server) beginAdmission(f *flight, grant string) {
	s.pumpsMu.Lock()
	defer s.pumpsMu.Unlock()
	s.admitting[f.id] = &admission{grant: grant}
}

// startHold marks id's admission holding, before its OpenHold call, unless
// Drain has decided: then it reports false and nothing may be held (D2).
func (s *Server) startHold(id string) bool {
	s.pumpsMu.Lock()
	defer s.pumpsMu.Unlock()
	if s.decided {
		return false
	}
	if a := s.admitting[id]; a != nil {
		a.holding = true
	}
	return true
}

// endAdmission ends id's admission without a pump: refused, cut, or past
// Drain's decision. A repeat is a no-op.
func (s *Server) endAdmission(id string) {
	s.pumpsMu.Lock()
	defer s.pumpsMu.Unlock()
	s.endAdmissionLocked(id)
}

func (s *Server) endAdmissionLocked(id string) {
	if _, ok := s.admitting[id]; ok {
		delete(s.admitting, id)
		s.pumpsChangedLocked()
	}
}

// publish ends id's admission by putting its committed hold into s.pumps,
// in one critical section with Drain's decision, so the entry is in
// Drain's snapshot or not in s.pumps at all (D2). It returns nil once
// Drain has decided: the caller releases the hold, never dialled.
func (s *Server) publish(id, grant string) *pumpEntry {
	s.pumpsMu.Lock()
	defer s.pumpsMu.Unlock()
	s.endAdmissionLocked(id)
	if s.decided {
		return nil
	}
	e := newPumpEntry(grant)
	s.pumps[id] = e
	return e
}

// enqueue queues o, or schedules the next retry of the outcome already
// queued for its id (the first queued stays: a later one is no better),
// doubling the wait up to retryMax. Once the server's life has ended
// nothing is scheduled; the entry stays for Drain's flush and the hold
// for the next start's recovery. It queues nothing, and reports false,
// for an id another settle has won: that settlement is committed.
func (s *Server) enqueue(o store.Outcome) bool {
	grant := ""
	s.pumpsMu.Lock()
	if e := s.pumps[o.RequestID]; e != nil {
		grant = e.grant
	}
	s.pumpsMu.Unlock()

	q := &s.queue
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.won[o.RequestID]; ok {
		return false
	}
	p := q.pending[o.RequestID]
	if p == nil {
		p = &queued{o: o, grant: grant, delay: retryFirst}
		q.pending[o.RequestID] = p
	} else {
		p.delay = min(2*p.delay, retryMax)
	}
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	if s.life.Err() != nil {
		return true
	}
	id := o.RequestID
	p.timer = s.clock.AfterFunc(p.delay, func() {
		if s.life.Err() == nil {
			s.bg.Go(func() { s.retry(id) })
		}
	})
	return true
}

// retry settles id's queued outcome once more, bounded by retryTimeout.
// It stays queued, so live, until the commit.
func (s *Server) retry(id string) { s.retryUnder(s.life, id, true) }

// retryUnder is retry under the caller's ctx: s.life for the queue's own
// timer (fired: that timer is spent), the tick's for the sweeper. It
// counts itself in retrying from its read of the entry, so a commit of id
// meanwhile, by any path, is recorded as won and this settle's failure is
// dropped.
func (s *Server) retryUnder(parent context.Context, id string, fired bool) {
	q := &s.queue
	q.mu.Lock()
	p := q.pending[id]
	if p == nil {
		q.mu.Unlock()
		return
	}
	o := p.o
	if fired {
		p.timer = nil
	}
	q.retrying[id]++
	q.mu.Unlock()
	defer s.retried(id)
	ctx, cancel := context.WithTimeout(parent, retryTimeout)
	defer cancel()
	s.settle(ctx, o)
}

// retried ends one retry of id. The last one takes a win recorded before
// Drain's decision with it: no settle that read the entry is left to lose.
func (s *Server) retried(id string) {
	q := &s.queue
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.retrying[id]--; q.retrying[id] > 0 {
		return
	}
	delete(q.retrying, id)
	if !q.won[id] {
		delete(q.won, id)
	}
}

// queuedOutcomes is a snapshot of every queued outcome, by request id.
func (s *Server) queuedOutcomes() []store.Outcome {
	q := &s.queue
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]store.Outcome, 0, len(q.pending))
	for _, p := range q.pending {
		out = append(out, p.o)
	}
	slices.SortFunc(out, func(a, b store.Outcome) int { return strings.Compare(a.RequestID, b.RequestID) })
	return out
}

// liveIDs is every request id the sweeper must leave alone: registered
// flights, upstreams in s.pumps and queued settlements.
func (s *Server) liveIDs() map[string]bool {
	ids := map[string]bool{}
	s.reg.mu.Lock()
	for f := range s.reg.flights {
		ids[f.id] = true
	}
	s.reg.mu.Unlock()
	s.pumpsMu.Lock()
	for id := range s.pumps {
		ids[id] = true
	}
	s.pumpsMu.Unlock()
	s.queue.mu.Lock()
	for id := range s.queue.pending {
		ids[id] = true
	}
	s.queue.mu.Unlock()
	return ids
}

// settlingOf is how many of grant's requests are holding, in a pump or
// in the settlement queue (F6): a hold that may have committed, an
// upstream being read to its end, or a settlement not yet committed. An
// admission is holding from before its OpenHold call, moves to s.pumps
// under pumpsMu, and leaves s.pumps only once its settlement commits, so
// a count of 0 means every hold the grant had is settled in the store.
func (s *Server) settlingOf(grant string) int {
	ids := map[string]bool{}
	s.pumpsMu.Lock()
	for id, a := range s.admitting {
		if a.holding && a.grant == grant {
			ids[id] = true
		}
	}
	for id, e := range s.pumps {
		if e.grant == grant {
			ids[id] = true
		}
	}
	s.pumpsMu.Unlock()
	s.queue.mu.Lock()
	for id, p := range s.queue.pending {
		if p.grant == grant {
			ids[id] = true
		}
	}
	s.queue.mu.Unlock()
	return len(ids)
}
