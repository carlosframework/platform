package activator

// Held requests during a planned handover, the activator's half (region HA
// spec §25.3 H1, §25.4 step 3, §25.5, §25.15 r4). While this box, draining,
// moves an awake host H to a successor, the edge asks MoveState about every
// request for H, at its front door (internal/edge/handover.go). The answer
// is memory-only and made under a.mu:
//
//  1. the loss latch first: a lost lease gets F-A's answer in every phase;
//  2. holding or releasing: the request is held, its body unread, within
//     the bounds below; a hop that is not replayable (or is a second
//     attempt) and a request that cannot be forwarded get today's answer
//     at once, never queued (R3.3);
//  3. taken(holder, gen): released at once, a client's request to the
//     confirmed holder, a replayable hop with the handover answer after a
//     coalesced lock check (R3.4);
//  4. anything else: none. For a host this box holds, the request takes an
//     admission ticket under the same lock that sets holding (R3.2), and
//     the move waits for tickets before it stops the app.
//
// The drain driver (Task 5) is the only caller of the move API below; no
// driver logic lives here. Nothing in this file is an input to
// hafresh.DecideAcquire (I1): the coalesced check only reads the lock.
//
// Move API, in the order the driver calls it for one host H:
//
//	BeginMove(H)              holding: refuses unless H is awake here with an
//	                          HA lease and no loss is latched.
//	WaitMoveTickets(ctx, H)   waits for H's admission tickets (requests that
//	                          read "none" and are not yet counted in flight by
//	                          begin, or are waiting in begin) within ctx, which
//	                          the driver bounds by the 10 s in-flight drain.
//	SetMoveReleasing(H)       the stop and marker are under way.
//	SetMoveTaken(H, ref, gen) the take answered: ref is the confirmed holder
//	                          from lock.json at generation gen (Task 4).
//	                          Holds are released. Kept until EndDrainMoves.
//	SetMoveLeft(H, reason)    the move failed or was abandoned: every hold
//	                          gets today's answer and H's entry is dropped,
//	                          so later requests go on as today.
//	EndDrainMoves()           the drain is over (drained acknowledged, or
//	                          cancelled): every move entry is dropped.

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

// The bounds of §25.5's table.
const (
	moveHoldPerHost = 64
	moveHoldPerBox  = 1024
	// moveCheckEvery is the coalesced lock check's spacing (R3.4).
	moveCheckEvery = 5 * time.Second
)

// moveHoldClient and moveHoldHop are how long a client's request and a
// hop may be held: wakeWaitBound's 30 s, and 25 s inside the hop's 30 s
// header timeout. Vars only so a test can shorten them.
var (
	moveHoldClient = 30 * time.Second
	moveHoldHop    = 25 * time.Second
)

type movePhase uint8

const (
	moveHolding movePhase = iota + 1
	moveReleasing
	moveTaken
)

// hostMove is one host's move on this box. It belongs to one accepted
// host lifetime (route, captured at BeginMove): a request for another
// lifetime of the same hostname never sees it (sameMoveLifetime).
type hostMove struct {
	route  registry.Route
	phase  movePhase
	holder string
	gen    int64
	// changed is closed, and replaced, at every transition, and when the
	// loss latch closes for the host.
	changed chan struct{}
	// held is the number of requests held for the host now.
	held int
	// gone is set when the entry is dropped (left or drain ended).
	gone bool
	// check is the coalesced lock check (ConfirmMoveHolder).
	checkAt     time.Time
	checkFlight chan struct{}
	checkResult edge.MoveDecision
}

// moveTable is the box's moves, guarded by a.mu.
type moveTable struct {
	hosts map[string]*hostMove
	held  int
	// tickets counts, per host, the requests that read "none" for a host
	// this box holds and have not yet finished, been forwarded or been
	// counted by begin.
	tickets map[string]int
	// ticketsDone is closed, and replaced, whenever a ticket ends.
	ticketsDone chan struct{}
	// stats are the holds' outcomes for the drain report.
	stats DrainHoldStats
}

var (
	// ErrMoveNotHeld: BeginMove for a host that is not awake here with an
	// HA lease.
	ErrMoveNotHeld = errors.New("handover: host is not held here")
	// ErrMoveInProgress: BeginMove for a host already moving.
	ErrMoveInProgress = errors.New("handover: host is already moving")
	// ErrMoveUnknown: a move transition for a host that is not moving.
	ErrMoveUnknown = errors.New("handover: host is not moving")
)

func (m *hostMove) notifyLocked() {
	close(m.changed)
	m.changed = make(chan struct{})
}

// pokeMoveLocked wakes host's holds to look again (the loss latch).
func (a *Service) pokeMoveLocked(host string) {
	if m := a.moves.hosts[host]; m != nil {
		m.notifyLocked()
	}
}

// MoveState is the front-door handover decision for rt (H1). See the file
// comment for the order.
func (a *Service) MoveState(rt registry.Route, ask edge.MoveAsk) edge.MoveDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.moves.hosts[rt.Host]
	if m == nil || !sameMoveLifetime(m.route, rt) {
		return a.moveNoneLocked(rt)
	}
	if d, ok := a.moveDecideLocked(rt, m, ask); ok {
		if d.Phase == edge.MoveRefused || d.Phase == edge.MoveLost {
			a.moves.stats.RefusedAtOnce++
		}
		return d
	}
	// Held: reserve a slot within the caps, or today's answer at once.
	if m.held >= moveHoldPerHost || a.moves.held >= moveHoldPerBox {
		a.moves.stats.RefusedAtOnce++
		return edge.MoveDecision{Phase: edge.MoveRefused}
	}
	m.held++
	a.moves.held++
	bound := moveHoldClient
	if ask.Hop {
		bound = moveHoldHop
	}
	return edge.MoveDecision{Phase: edge.MoveHolding, Wait: func(ctx context.Context) edge.MoveDecision {
		return a.waitMove(ctx, rt, m, ask, bound)
	}}
}

// moveNoneLocked is MoveState's "none": an admission ticket when this box
// holds rt's host (an entry for the same route, in any state).
func (a *Service) moveNoneLocked(rt registry.Route) edge.MoveDecision {
	e := a.entries[rt.Host]
	if e == nil || !samePoolRoute(e, rt) {
		return edge.MoveDecision{}
	}
	if a.moves.tickets == nil {
		a.moves.tickets = make(map[string]int)
	}
	a.moves.tickets[rt.Host]++
	host := rt.Host
	var once sync.Once
	// Each ticket ends exactly once, however often Done is called: a
	// repeated call must never end another request's ticket.
	return edge.MoveDecision{Done: func() {
		once.Do(func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.moves.tickets[host]--; a.moves.tickets[host] <= 0 {
				delete(a.moves.tickets, host)
			}
			if a.moves.ticketsDone != nil {
				close(a.moves.ticketsDone)
				a.moves.ticketsDone = nil
			}
		})
	}}
}

// sameMoveLifetime is whether rt is the accepted host lifetime a move was
// begun for: the same host, account, app, incarnation and serving
// sequence. A replacement incarnation or a reassigned route of the same
// hostname is another lifetime, and the move's holds, refusals, holder and
// cached check are not its.
func sameMoveLifetime(moved, rt registry.Route) bool {
	return moved.Host == rt.Host && registry.EffectiveAccount(moved.Account) == registry.EffectiveAccount(rt.Account) &&
		moved.App == rt.App && moved.Incarnation == rt.Incarnation && moved.ServingSeq == rt.ServingSeq
}

// moveDecideLocked answers every phase but a hold: ok false means hold.
func (a *Service) moveDecideLocked(rt registry.Route, m *hostMove, ask edge.MoveAsk) (edge.MoveDecision, bool) {
	if m.gone || !sameMoveLifetime(m.route, rt) {
		return edge.MoveDecision{Phase: edge.MoveRefused}, true
	}
	if a.haLeaseRefusalLocked(rt) != nil {
		return edge.MoveDecision{Phase: edge.MoveLost}, true
	}
	if ask.Hop && !ask.Replayable {
		return edge.MoveDecision{Phase: edge.MoveRefused}, true
	}
	if !ask.Hop && !ask.Forwardable {
		return edge.MoveDecision{Phase: edge.MoveRefused}, true
	}
	if m.phase != moveTaken {
		return edge.MoveDecision{}, false
	}
	d := edge.MoveDecision{Phase: edge.MoveTaken, Holder: m.holder, Gen: m.gen}
	if !ask.Hop {
		if res, hit := a.holders.peek(rt.Host); hit && res.Ref == m.holder {
			d.ForwardGen = res.Gen
		}
	}
	return d, true
}

// waitMove is a held request's wait.
func (a *Service) waitMove(ctx context.Context, rt registry.Route, m *hostMove, ask edge.MoveAsk, bound time.Duration) edge.MoveDecision {
	timer := time.NewTimer(bound)
	defer timer.Stop()
	start := time.Now()
	var out edge.MoveDecision
	a.mu.Lock()
	defer func() {
		m.held--
		a.moves.held--
		if held := time.Since(start); held > a.moves.stats.Longest {
			a.moves.stats.Longest = held
		}
		if out.Phase == edge.MoveRefused || out.Phase == edge.MoveLost {
			a.moves.stats.Todays++
		}
		a.mu.Unlock()
	}()
	for {
		if d, ok := a.moveDecideLocked(rt, m, ask); ok {
			out = d
			return d
		}
		changed := m.changed
		a.mu.Unlock()
		select {
		case <-changed:
		case <-timer.C:
			a.mu.Lock()
			// A bound hit: today's answer, unless the lease was lost meanwhile.
			if d, ok := a.moveDecideLocked(rt, m, ask); ok && d.Phase == edge.MoveLost {
				out = d
				return d
			}
			out = edge.MoveDecision{Phase: edge.MoveRefused}
			return out
		case <-ctx.Done():
			a.mu.Lock()
			out = edge.MoveDecision{Phase: edge.MoveRefused}
			return out
		}
		a.mu.Lock()
	}
}

// BeginMove starts holding host's requests (§25.4 step 3.1). It refuses
// unless host is awake here with an HA lease and no loss is latched for it.
func (a *Service) BeginMove(host string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if m := a.moves.hosts[host]; m != nil {
		return ErrMoveInProgress
	}
	e := a.entries[host]
	if e == nil || e.state != actAwake {
		return ErrMoveNotHeld
	}
	if _, ha := haEntryRep(e); !ha {
		return ErrMoveNotHeld
	}
	if a.haLeaseRefusalLocked(e.route) != nil {
		return ErrHALeaseUnavailable
	}
	if a.moves.hosts == nil {
		a.moves.hosts = make(map[string]*hostMove)
	}
	a.moves.hosts[host] = &hostMove{route: e.route, phase: moveHolding, changed: make(chan struct{})}
	a.moveStreams.reset(host)
	return nil
}

// WaitMoveTickets waits until host has no outstanding admission ticket, or
// ctx ends (its error). Call it after BeginMove: from then on no new ticket
// is issued for host, so the count only falls.
func (a *Service) WaitMoveTickets(ctx context.Context, host string) error {
	for {
		a.mu.Lock()
		if a.moves.tickets[host] == 0 {
			a.mu.Unlock()
			return nil
		}
		if a.moves.ticketsDone == nil {
			a.moves.ticketsDone = make(chan struct{})
		}
		done := a.moves.ticketsDone
		a.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// MoveTickets is host's outstanding admission tickets, for the drain
// report.
func (a *Service) MoveTickets(host string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.moves.tickets[host]
}

// SetMoveReleasing marks host's stop and marker under way (§25.4 step
// 3.2-3.3). Holds continue.
func (a *Service) SetMoveReleasing(host string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.moves.hosts[host]
	if m == nil || m.phase == moveTaken {
		return ErrMoveUnknown
	}
	m.phase = moveReleasing
	m.notifyLocked()
	return nil
}

// SetMoveTaken records the take's confirmed holder of host, read from
// lock.json at generation lockGen (§25.4 step 3.4-3.5), and releases the
// holds. The entry lasts until EndDrainMoves (R3.4).
func (a *Service) SetMoveTaken(host, holderRef string, lockGen int64) error {
	if holderRef == "" {
		return errors.New("handover: a taken host needs a holder")
	}
	if self, ok := boxSelfRef(a.backend); ok && self == holderRef {
		return errors.New("handover: the confirmed holder cannot be this box")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.moves.hosts[host]
	if m == nil {
		return ErrMoveUnknown
	}
	m.phase, m.holder, m.gen = moveTaken, holderRef, lockGen
	m.checkAt, m.checkResult = time.Time{}, edge.MoveDecision{}
	a.holders.set(host, holderRef)
	m.notifyLocked()
	return nil
}

// SetMoveLeft ends host's move as failed (§25.4 failures): every hold gets
// today's answer, and the entry is dropped so later requests go on as
// today.
func (a *Service) SetMoveLeft(host, reason string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.moves.hosts[host]
	if m == nil {
		return
	}
	log.Printf("activator: handover of %s left: %s; its held requests get today's answer", host, reason)
	m.gone = true
	delete(a.moves.hosts, host)
	a.moveStreams.reset(host)
	m.notifyLocked()
}

// EndDrainMoves drops every move entry: the drain is over. A hold still
// waiting gets today's answer.
func (a *Service) EndDrainMoves() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for host, m := range a.moves.hosts {
		m.gone = true
		delete(a.moves.hosts, host)
		a.moveStreams.reset(host)
		m.notifyLocked()
	}
}

// ConfirmMoveHolder is the coalesced lock check before a hop is answered
// from taken (R3.4): at most one lock read per host per moveCheckEvery,
// shared by every request in that window, failures included. It names the
// lock's current owner, or this box's placement choice when the lock is a
// release marker (a hop receiver may acquire from it, §6.4). Anything else
// is MoveRefused. It authorizes nothing: it only reads.
func (a *Service) ConfirmMoveHolder(ctx context.Context, rt registry.Route, snapshot func() boxchoice.WakeSnapshot) edge.MoveDecision {
	refused := edge.MoveDecision{Phase: edge.MoveRefused}
	r := holderReaderFor(a.backend, rt)
	a.mu.Lock()
	for {
		m := a.moves.hosts[rt.Host]
		if m == nil || m.phase != moveTaken || r == nil || !sameMoveLifetime(m.route, rt) {
			a.mu.Unlock()
			return refused
		}
		if f := m.checkFlight; f != nil {
			a.mu.Unlock()
			select {
			case <-f:
			case <-ctx.Done():
				return refused
			}
			a.mu.Lock()
			continue
		}
		if !m.checkAt.IsZero() && a.now().Before(m.checkAt.Add(moveCheckEvery)) {
			d := m.checkResult
			a.mu.Unlock()
			return d
		}
		f := make(chan struct{})
		m.checkFlight, m.checkAt = f, a.now()
		a.mu.Unlock()
		d := a.readMoveHolder(ctx, rt, r, snapshot)
		a.mu.Lock()
		m.checkResult, m.checkFlight = d, nil
		close(f)
		a.mu.Unlock()
		return d
	}
}

// readMoveHolder is ConfirmMoveHolder's one read and its reading.
func (a *Service) readMoveHolder(ctx context.Context, rt registry.Route, r holderLockReader, snapshot func() boxchoice.WakeSnapshot) edge.MoveDecision {
	refused := edge.MoveDecision{Phase: edge.MoveRefused}
	// Every waiter's read, not this request's: detached and bounded.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), holderReadTimeout)
	defer cancel()
	v, err := r.readHolderView(rctx, rt)
	if err != nil {
		return refused
	}
	self := r.self()
	now := a.holders.clock()
	if ref := otherHolder(v, self, now); ref != "" {
		return edge.MoveDecision{Phase: edge.MoveTaken, Holder: ref, Gen: v.Lock.Generation}
	}
	if v.Absent || v.Lock.Release == nil {
		return refused
	}
	var s boxchoice.WakeSnapshot
	if snapshot != nil {
		s = snapshot()
	}
	// This box is draining: it is never its own placement choice.
	s.LocalDenied = true
	a.peers.mu.Lock()
	pv := a.peers.snapshotForLocked(now, rt.Host, s.Serving)
	a.peers.mu.Unlock()
	d := DecidePlacement(rt, self, &v, s, a.LocalEligible(rt), pv, now)
	if (d.Kind == Place || d.Kind == Recovery) && d.Ref != "" && d.Ref != self.Ref && d.Ref != s.Self {
		return edge.MoveDecision{Phase: edge.MoveTaken, Holder: d.Ref, Gen: v.Lock.Generation}
	}
	return refused
}

var _ edge.HAMover = (*Service)(nil)
