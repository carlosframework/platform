package inference

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
)

// sweepEvery is the sweeper's period (§8.6). Each tick is bounded by it
// too, on the server clock.
const sweepEvery = 30 * time.Second

// ---- recovery ("Readiness") ----

// Recover runs startup recovery (§8.5) and makes the server ready. On a
// restore-pending store it logs, writes nothing, and returns nil with the
// server still not ready; ConfirmRestore or a later sweeper tick recovers
// once the flag is cleared. On an error the server stays starting and a
// retry is safe.
func (s *Server) Recover(ctx context.Context) error { return s.recoverOnce(ctx) }

// RestorePending reports the store's restore flag as the last recovery
// attempt read it, true when that read failed (F8). It does no I/O: plan
// 3's control socket asks it while the server refuses to serve. Before any
// attempt it is false.
func (s *Server) RestorePending() bool { return s.restorePending.Load() }

// ConfirmRestore clears the store's restore flag (store.ConfirmRestore),
// then recovers at once through recoverOnce, so a confirmed server serves
// without a restart or a sweeper tick.
func (s *Server) ConfirmRestore(ctx context.Context) error {
	if err := s.ledger.ConfirmRestore(ctx); err != nil {
		return fmt.Errorf("inference: confirm restore: %w", err)
	}
	s.restorePending.Store(false)
	s.pause(func(h *hooks) func() { return h.afterConfirmCommit })
	return s.recoverOnce(ctx)
}

// recoverOnce is the one recovery path ("Readiness"): Recover,
// ConfirmRestore and a sweeper tick in starting all call it, and nothing
// else reads OpenHolds. Its steps run only in recovering, with no flight
// registered, one pass at a time (it holds recoverMu throughout and
// rechecks the state under it), and complete before any admission:
// register admits only in ready, which never goes back, so recovery never
// sees a live request's hold.
//
// The steps: (1) settle every open hold, restart with a first byte and
// restart_release without, then return ctx's error if it has ended; (2)
// load the live grants into gates and warm the currency cache. Then ready.
// A failed step returns the error and moves recovering back to starting,
// and only that: a Drain meanwhile leaves draining, which is terminal (R3
// P1-2). A retry is safe: there is no flight, and settlement is
// first-wins.
func (s *Server) recoverOnce(ctx context.Context) error {
	s.pause(func(h *hooks) func() { return h.beforeRecoverLock })
	s.recoverMu.Lock()
	defer s.recoverMu.Unlock()
	if s.state() != starting {
		return nil
	}
	if ok, err := s.beginRecovery(ctx); !ok {
		return err
	}
	s.pause(func(h *hooks) func() { return h.duringRecover })
	holds, err := s.ledger.OpenHolds(ctx)
	if err != nil {
		err = fmt.Errorf("inference: recover: %w", err)
	} else {
		err = s.recoverSteps(ctx, holds)
	}
	return s.endRecovery(err)
}

// beginRecovery refreshes the restore flag (F8) and, unless it is set,
// moves starting to recovering under reg.mu. It reports whether recovery's
// steps may run; when not, err is why (nil for a pending restore or a
// state that moved on).
func (s *Server) beginRecovery(ctx context.Context) (bool, error) {
	pending, err := s.ledger.RestorePending(ctx)
	if err != nil {
		s.restorePending.Store(true) // fail closed: unreadable is set
		return false, fmt.Errorf("inference: recover: %w", err)
	}
	s.restorePending.Store(pending)
	if pending {
		s.logf("inference: recover: the store awaits restore confirm; not serving")
		return false, nil
	}
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	if s.reg.state != starting { // a Drain got in first
		return false, nil
	}
	if n := len(s.reg.flights); n != 0 {
		// register admits only in ready, so this cannot happen; if it
		// does, recovery must not run under a live request.
		return false, fmt.Errorf("inference: recover: %d flights registered before recovery", n)
	}
	s.reg.state = recovering
	return true, nil
}

// recoverSteps are recovery's steps after OpenHolds, run in recovering.
func (s *Server) recoverSteps(ctx context.Context, holds []store.OpenHoldRow) error {
	// Step 1 (§8.5, a crash is not a cut): a hold that reached its first
	// byte charges at the hold, one that did not releases. One that fails
	// to commit is queued and retried, its hold still counted.
	for _, h := range holds {
		reason := store.ReasonRestartRelease
		if h.FirstByte {
			reason = store.ReasonRestart
		}
		s.settle(ctx, store.Outcome{RequestID: h.RequestID, Reason: reason, At: s.clock.Now()})
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("inference: recover: %w", err)
	}
	// Step 2: the live grants into their gates, and the currencies of
	// their accounts into the cache.
	grants, err := s.ledger.LiveGrants(ctx, s.clock.Now())
	if err != nil {
		return fmt.Errorf("inference: recover: %w", err)
	}
	s.loadGates(grants)
	s.warmCurrencies(ctx, grants)
	return nil
}

// warmCurrencies reads the currency of every account with a live grant
// into the cache. It is only a cache: a failed read is logged, and the
// first request reads it again.
func (s *Server) warmCurrencies(ctx context.Context, grants []store.GrantState) {
	seen := map[string]bool{}
	for _, g := range grants {
		acct := g.Grant.Account
		if seen[acct] {
			continue
		}
		seen[acct] = true
		if _, _, err := s.accountCurrency(ctx, acct); err != nil {
			s.logf("inference: recover: account %s: currency: %v", acct, err)
		}
	}
}

// endRecovery ends a pass under reg.mu: recovering becomes ready, or on
// err starting. Any other state (a Drain meanwhile: draining) stays.
func (s *Server) endRecovery(err error) error {
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	if err != nil {
		if s.reg.state == recovering {
			s.reg.state = starting
		}
		return err
	}
	if s.reg.state == recovering {
		s.reg.state = ready
	}
	return nil
}

// ---- the sweeper (§8.6) ----

// RunSweeper ticks every sweepEvery on the server clock until ctx ends.
// Each tick is bounded by sweepEvery.
func (s *Server) RunSweeper(ctx context.Context) {
	for {
		due := make(chan struct{})
		t := s.clock.AfterFunc(sweepEvery, func() { close(due) })
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-due:
		}
		tctx, cancel := context.WithCancel(ctx)
		bound := s.clock.AfterFunc(sweepEvery, cancel)
		s.sweepTick(tctx)
		bound.Stop()
		cancel()
		s.pause(func(h *hooks) func() { return h.afterTick })
	}
}

// sweepTick is one tick. In starting it calls recoverOnce and does
// nothing else; in ready it sweeps; in recovering or draining it does
// nothing.
func (s *Server) sweepTick(ctx context.Context) {
	switch s.state() {
	case starting:
		if err := s.recoverOnce(ctx); err != nil {
			s.logf("inference: sweep: %v", err)
		}
	case ready:
		now := s.clock.Now()
		s.sweepHolds(ctx, now)
		s.sweepGates(now)
		if _, err := s.ledger.SweepGrants(ctx, now); err != nil {
			s.logf("inference: sweep: grants: %v", err)
		}
		for _, o := range s.queuedOutcomes() {
			s.retryUnder(ctx, o.RequestID, false)
		}
	}
}

// sweepHolds settles every hold past its TTL that no one in this process
// owns: sweep past the first byte (at the hold), sweep_release before it.
// A live handler, a pump still reading and a queued settlement are left
// alone (liveIDs, read after the holds: an id leaves them only once its
// settlement commits). Every settlement goes through settle, so one that
// fails is queued and retried, never dropped.
func (s *Server) sweepHolds(ctx context.Context, now time.Time) {
	rows, err := s.ledger.ExpiredHolds(ctx, now)
	if err != nil {
		s.logf("inference: sweep: holds: %v", err)
		return
	}
	live := s.liveIDs()
	for _, h := range rows {
		if live[h.RequestID] {
			continue
		}
		reason := store.ReasonSweepRelease
		if h.FirstByte {
			reason = store.ReasonSweep
		}
		s.settle(ctx, store.Outcome{RequestID: h.RequestID, Reason: reason, At: now})
	}
}

// sweepGates closes and evicts every gate at or past its grant's deadline,
// cutting its flights after unlocking (F4), and drops from the gates that
// stay the token rows past tokenGrace. gatesMu is a leaf lock, so the
// gates are listed under it and each examined under its own g.mu.
func (s *Server) sweepGates(now time.Time) {
	s.gatesMu.Lock()
	gs := slices.Collect(maps.Values(s.gates))
	s.gatesMu.Unlock()
	var cut []*flight
	gone := map[string]*gate{}
	for _, g := range gs {
		g.mu.Lock()
		if now.Before(g.g.Deadline) {
			g.dropStaleTokens(now)
			g.mu.Unlock()
			continue
		}
		g.openAt(now) // closes an open gate past its deadline
		cut = append(cut, g.snapshotFlights()...)
		gone[g.g.ID] = g
		g.mu.Unlock()
	}
	s.gatesMu.Lock()
	for id, g := range gone {
		if s.gates[id] == g {
			delete(s.gates, id)
		}
	}
	s.gatesMu.Unlock()
	if len(cut) > 0 {
		cutAll(cut, "expired")
	}
}

// dropStaleTokens drops, under g.mu, the token rows past tokenGrace, as
// the store's SweepGrants deletes them.
func (g *gate) dropStaleTokens(now time.Time) {
	keep := g.tokens[:0:0]
	for _, t := range g.tokens {
		if now.Before(t.ExpiresAt.Add(tokenGrace)) {
			keep = append(keep, t)
		}
	}
	g.tokens = keep
}

// ---- drain (§5.4) ----

// Drain's tail, after its wait: the flush's own bound and the last join's,
// both on the server clock. drainReserve is their sum, the time Drain
// keeps back from ctx's deadline (D4).
const (
	drainFlush   = 2 * time.Second
	drainJoin    = 2 * time.Second
	drainReserve = drainFlush + drainJoin
)

// Drain is the SIGTERM drain (§5.4). Its invariants, each enforced here
// or at the one place named:
//
//	D1 A selected or completed outcome is never replaced by an exit. The
//	   pump selects (choose) as soon as its outcome is known (a stream at
//	   [DONE], before the vendor's trailing bytes); Drain gives exit only
//	   to an entry with none (drainSelect), and only Drain settles that
//	   exit. Exit charges at the hold past the first byte and releases
//	   before it, exit_release: the store decides on the hold's first
//	   byte, in the settlement's own transaction (F25, Paul 2026-12-08).
//	D2 Every committed hold is in Drain's snapshot, or never dials. A hold
//	   joins s.pumps only through publish, under pumpsMu, where
//	   drainSelect sets decided; one that commits after the decision is
//	   released by its own admission, exit_release at 0 (hold).
//	D3 Drain waits for the admissions registered before it, as for pumps:
//	   draining is set under reg.mu, after which nothing registers, and
//	   every registration is in s.admitting until it publishes or gives up.
//	D4 The flush always gets its budget. ctx only shortens the wait: it
//	   ends drainReserve before ctx's deadline, or when ctx ends. The flush
//	   runs detached from ctx, bounded by drainFlush, and the last join by
//	   drainJoin. A ctx already ended still gets a full flush.
//	D5 Revocation keeps working: grant GET and DELETE are served while
//	   draining (notReadyFor), and recovery loads no gate once draining
//	   (loadGates).
//
// So Drain returns within min(DrainFor, ctx's deadline - drainReserve)
// plus drainReserve: give it a ctx of DrainBudget, or none with a
// deadline. A settlement the flush cannot commit stays queued, its hold
// held for the next start's recovery: never half applied. On return it
// ends s.life.
func (s *Server) Drain(ctx context.Context) {
	defer s.stopLife()
	s.reg.mu.Lock()
	s.reg.state = draining
	s.reg.mu.Unlock()

	wctx, cancel := drainWaitCtx(ctx)
	s.waitPumps(wctx)
	cancel()
	s.pause(func(h *hooks) func() { return h.afterDrainWait })
	d := s.drainSelect()
	for _, cancel := range d.cancels {
		cancel()
	}
	fctx, fcancel := context.WithCancel(context.WithoutCancel(ctx))
	bound := s.clock.AfterFunc(drainFlush, fcancel)
	for _, o := range d.flush(s.queuedOutcomes()) {
		s.settle(fctx, o)
	}
	bound.Stop()
	fcancel()
	s.joinPumps(d.dones)
}

// drainWaitCtx is the ctx Drain's wait runs under: ctx, ending
// drainReserve before ctx's deadline when it has one (D4).
func drainWaitCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if dl, ok := ctx.Deadline(); ok {
		return context.WithDeadline(ctx, dl.Add(-drainReserve))
	}
	return context.WithCancel(ctx)
}

// waitPumps waits until s.pumps and s.admitting are both empty, DrainFor
// has passed on the server clock, or ctx ends.
func (s *Server) waitPumps(ctx context.Context) {
	expired := make(chan struct{})
	t := s.clock.AfterFunc(DrainFor, func() { close(expired) })
	defer t.Stop()
	for {
		s.pumpsMu.Lock()
		n, changed := len(s.pumps)+len(s.admitting), s.pumpsChanged
		s.pumpsMu.Unlock()
		if n == 0 {
			return
		}
		select {
		case <-changed:
		case <-expired:
			return
		case <-ctx.Done():
			return
		}
	}
}

// drainDecision is what Drain decided under pumpsMu: every entry's
// selected outcome (its pump's, or the exit Drain gave it), by request id,
// the vendor requests to cancel, and every entry's pump to join.
type drainDecision struct {
	selected []store.Outcome
	cancels  []context.CancelFunc
	dones    []<-chan struct{}
}

// drainSelect is Drain's one decision (D1, D2), under pumpsMu, where
// choose selects and publish adds entries too. It sets decided, so no
// entry joins s.pumps after this snapshot. An entry whose pump selected an
// outcome keeps it; an entry with none gets exit, marked as Drain's
// (byDrain, so its pump leaves the settlement to Drain) and its stops
// marked exited (so its pump, cancelled, cuts its client).
func (s *Server) drainSelect() drainDecision {
	now := s.clock.Now()
	s.pumpsMu.Lock()
	defer s.pumpsMu.Unlock()
	s.decided = true
	var d drainDecision
	for _, id := range slices.Sorted(maps.Keys(s.pumps)) {
		e := s.pumps[id]
		if e.o == nil {
			e.o = &store.Outcome{RequestID: id, Reason: store.ReasonExit, At: now}
			e.byDrain = true
			if e.st != nil {
				e.st.exited.Store(true)
			}
			if e.cancel != nil {
				d.cancels = append(d.cancels, e.cancel)
			}
		}
		d.selected = append(d.selected, *e.o)
		d.dones = append(d.dones, e.done)
	}
	return d
}

// flush is the outcomes Drain settles: every selected one, then every
// queued one whose request has none (a sweep or recovery outcome).
func (d drainDecision) flush(queued []store.Outcome) []store.Outcome {
	out := slices.Clone(d.selected)
	have := map[string]bool{}
	for _, o := range out {
		have[o.RequestID] = true
	}
	for _, o := range queued {
		if !have[o.RequestID] {
			out = append(out, o)
		}
	}
	return out
}

// joinPumps waits for every done, at most drainJoin on the server clock.
// The flush is over by then, so the join never takes its time.
func (s *Server) joinPumps(dones []<-chan struct{}) {
	if len(dones) == 0 {
		return
	}
	expired := make(chan struct{})
	t := s.clock.AfterFunc(drainJoin, func() { close(expired) })
	defer t.Stop()
	for _, done := range dones {
		select {
		case <-done:
		case <-expired:
			return
		}
	}
}

// ---- cuts ----

// CutWhere cuts every registered flight, app key and token alike, whose
// parent matches, and returns how many it cut. It snapshots under reg.mu,
// the lock register revalidates under, so a registration either finishes
// before the walk and is cut by it or starts after and sees the new view;
// it cuts after unlocking. Each cut flight's upstream is still read to
// the end and settled, as on any cut (internal/relay/serve.go EndAll,
// EndWhere). Plan 2's authority calls it (authority.Cutter) after
// publishing the view it cuts for.
func (s *Server) CutWhere(reason string, match func(Parent) bool) int {
	s.pause(func(h *hooks) func() { return h.beforeCutWhereLock })
	s.reg.mu.Lock()
	var fs []*flight
	for f := range s.reg.flights {
		if match(f.parent) {
			fs = append(fs, f)
		}
	}
	s.reg.mu.Unlock()
	if len(fs) > 0 {
		cutAll(fs, reason)
	}
	return len(fs)
}
