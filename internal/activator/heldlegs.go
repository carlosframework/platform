package activator

import (
	"context"
	"log"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
)

// Held legs (edge-held streams spec §3.2, §3.5). The edge holds a client's
// event stream open across the instance's sleep and swaps, and opens one
// upstream leg at a time to whichever process is current. The activator
// admits every leg, and registers it against the entry and the generation
// it was admitted on, under a.mu, in the same step that decides it may run.
// A stop (beginStopLocked), a generation switch (installProcLocked) and an
// entry's removal cancel the registered legs under the same lock, so a leg
// is either registered before the stop and cancelled by it, or admitted
// after it and refused. A held leg is never activity: it does not count in
// flight, does not stamp lastActive, and never starts a wake.

// ErrHeldAsleep refuses a held leg for a host with no admissible instance:
// asleep, stopping, or its child dead. Nothing was woken.
var ErrHeldAsleep = errSidecarAsleep

// heldLeg is one admitted leg. gen is the generation number it was admitted
// on; ctx is derived from the admitting request's context and cancel ends it.
type heldLeg struct {
	gen    uint64
	ctx    context.Context
	cancel context.CancelFunc
	a      *Service
	host   string
	id     uint64
}

func (l *heldLeg) Context() context.Context { return l.ctx }

// Done deregisters the leg and ends its context. Safe to call more than once.
func (l *heldLeg) Done() {
	a := l.a
	a.mu.Lock()
	if e := a.entries[l.host]; e != nil && e.heldLegs[l.id] == l {
		delete(e.heldLegs, l.id)
	}
	a.mu.Unlock()
	l.cancel()
}

var _ edge.HeldLeg = (*heldLeg)(nil)

// AdmitHeldLeg admits one upstream leg of a held stream for rt's host. Its
// decisions are BeginSidecarRequest's (admitPassThrough): an admissible host
// admits; a waking one is joined and decided again; asleep, stopping,
// fenced, probe-held, shutting down or a dead child refuse with no wake. On
// admit, under a.mu, the leg is registered on the entry with the current
// generation number. It never calls begin and never touches inflight or
// lastActive.
func (a *Service) AdmitHeldLeg(ctx context.Context, rt registry.Route) (edge.HeldLeg, error) {
	var leg *heldLeg
	err := a.admitPassThrough(ctx, rt, func(e *actEntry) error {
		// The loop admits on passThroughAdmissibleLocked; a held leg needs
		// the whole predicate, evaluated here under the same a.mu, so
		// AdmitHeldLeg admits exactly when heldAdmissibleLocked holds. The
		// only difference, a worker, refuses as asleep.
		if !a.heldAdmissibleLocked(e) {
			return ErrHeldAsleep
		}
		// awaitStartup answers nil without looking at ctx when there is no
		// startup gate; a leg is never registered on a context already done.
		if err := ctx.Err(); err != nil {
			return err
		}
		leg = a.registerHeldLegLocked(e, ctx)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return leg, nil
}

// HeldAdmissible reports whether AdmitHeldLeg would admit a leg for host
// without waiting (spec §3.5). In memory, under a.mu.
func (a *Service) HeldAdmissible(host string) bool {
	a.mu.Lock()
	e := a.entries[host]
	var rt registry.Route
	if e != nil {
		rt = e.route
	}
	a.mu.Unlock()
	if e == nil || !a.LocalEligible(rt) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.entries[host] == e && samePoolRoute(e, rt) && a.heldAdmissibleLocked(e)
}

// SetHeldWakeHook sets the function called, outside a.mu, when a host may
// have become admissible: a wake completes, a recovery probe releases its
// hold, a fence lifts. nil removes it. The hook must not block; a dropped
// signal costs only latency.
func (a *Service) SetHeldWakeHook(f func(host string)) {
	if f == nil {
		a.heldWakeHook.Store(nil)
		return
	}
	a.heldWakeHook.Store(&f)
}

// noteHeldAdmissible calls the held wake hook for host. The caller holds no
// lock.
func (a *Service) noteHeldAdmissible(host string) {
	if f := a.heldWakeHook.Load(); f != nil {
		(*f)(host)
	}
}

// heldAdmissibleLocked is the one admissibility predicate (spec §3.5):
// startup recovery has finished, e is present and awake, its child alive,
// its lease serving, the host unfenced, not probe-held, the service not
// shutting down, and e is not a worker. AdmitHeldLeg admits exactly when
// it is true; the stop a lost lease or a dead child starts is
// admitPassThrough's, not this predicate's. The caller holds a.mu.
//
// A worker is refused up front: it has no socket, the edge never proxies
// to one, and its supervised respawn (respawnWorkerLocked) stops its
// current child without beginStopLocked, so no leg may be registered on
// it. The refusal is the held side's alone: BeginSidecarRequest admits on
// passThroughAdmissibleLocked, which says nothing about workers, as it did
// before held legs.
func (a *Service) heldAdmissibleLocked(e *actEntry) bool {
	return a.passThroughAdmissibleLocked(e) && !e.worker
}

// passThroughAdmissibleLocked is the admission shared by sidecar-marked
// requests and held legs (admitPassThrough): everything in
// heldAdmissibleLocked except the worker refusal. The caller holds a.mu.
func (a *Service) passThroughAdmissibleLocked(e *actEntry) bool {
	if e == nil || !a.startupDone() || a.shuttingDown {
		return false
	}
	if a.fences[e.host] != 0 || e.probeHeld || e.state != actAwake {
		return false
	}
	if e.proc == nil || e.proc.Exited() || servingError(e) != nil {
		return false
	}
	if r, ok := e.proc.(heldRefuser); ok && r.refusesHeldLegs() {
		return false
	}
	return true
}

// heldRefuser is a process whose stop has begun outside the entry's
// lifecycle (a claim start's producer cleanup, bindClaimProducer): it takes
// no held leg, though its entry may still read awake.
type heldRefuser interface{ refusesHeldLegs() bool }

// refuseHeldLegsOn is the pre-stop step for a claim process the producer's
// cleanup stops directly: under a.mu, p takes no held leg from now on, and
// every leg on the entry p serves is cancelled, before the first Stop.
// Replication and the lease are untouched; the activator finds the stopped
// process as it finds any dead child.
func (a *Service) refuseHeldLegsOn(e *actEntry, p *claimProcess) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p.heldRefused.Store(true)
	for _, x := range []*actEntry{e, a.entries[e.host]} {
		if x != nil && x.proc == Proc(p) {
			a.cancelHeldLegsLocked(x, 0)
		}
	}
}

// startupDone reports, without waiting, what awaitStartup would: true when
// it would return at once without error.
func (a *Service) startupDone() bool {
	if a.Startup == nil {
		return true
	}
	select {
	case <-a.Startup:
		return a.lifeCtx == nil || a.lifeCtx.Err() == nil
	default:
		return false
	}
}

// registerHeldLegLocked records a leg on e, on e's current generation. The
// caller holds a.mu.
func (a *Service) registerHeldLegLocked(e *actEntry, ctx context.Context) *heldLeg {
	legCtx, cancel := context.WithCancel(ctx)
	l := &heldLeg{gen: e.gen.N, ctx: legCtx, cancel: cancel, a: a, host: e.host, id: a.heldLegSeq.Add(1)}
	if e.heldLegs == nil {
		e.heldLegs = make(map[uint64]*heldLeg)
	}
	e.heldLegs[l.id] = l
	if f := heldLegRegistered.Load(); f != nil {
		(*f)(a, e, l)
	}
	return l
}

// heldLegRegistered is a test-only observer, nil in production: it is
// called under a.mu in the critical section that registers a leg, so a
// test sees the leg (and the process it is on) before anything can stop
// that process.
var heldLegRegistered atomic.Pointer[func(a *Service, e *actEntry, l *heldLeg)]

// cancelHeldLegsLocked cancels the legs registered on e: every leg when gen
// is 0, otherwise only those admitted on generation gen. It only calls
// cancel functions, so it never blocks; a leg leaves the registry at its
// Done. The caller holds a.mu.
func (a *Service) cancelHeldLegsLocked(e *actEntry, gen uint64) {
	for _, l := range e.heldLegs {
		if gen == 0 || l.gen == gen {
			l.cancel()
		}
	}
}

// admitPassThrough is the admission loop for traffic that passes through
// to an awake instance without registering activity: sidecar-marked
// requests (BeginSidecarRequest) and held legs (AdmitHeldLeg). It admits
// exactly when passThroughAdmissibleLocked holds, calling onAdmit (when non-nil)
// under a.mu before it unlocks; onAdmit's error refuses. Otherwise a lost
// lease or a dead child starts a stop and the loop decides again (it then
// finds a stopping or absent entry and refuses rather than chaining into a
// re-wake), a waking entry is joined, and everything else is refused with
// no wake.
func (a *Service) admitPassThrough(ctx context.Context, rt registry.Route, onAdmit func(*actEntry) error) error {
	if !a.LocalEligible(rt) {
		return &errLeaseRefused{reason: hafresh.ReasonPoolIneligible}
	}
	deadline := time.NewTimer(wakeWaitBound)
	defer deadline.Stop()
	if err := a.awaitStartup(ctx, deadline.C); err != nil {
		return err
	}
	for {
		if !a.LocalEligible(rt) {
			return &errLeaseRefused{reason: hafresh.ReasonPoolIneligible}
		}
		a.mu.Lock()
		e := a.entries[rt.Host]
		if e != nil && !samePoolRoute(e, rt) {
			a.mu.Unlock()
			return &errLeaseRefused{reason: reasonRouteIdentityChanged}
		}
		if a.passThroughAdmissibleLocked(e) {
			var err error
			if onAdmit != nil {
				err = onAdmit(e)
			}
			a.mu.Unlock()
			return err
		}
		if a.fences[rt.Host] != 0 {
			a.mu.Unlock()
			return ErrFenced
		}
		if e == nil || a.shuttingDown {
			// Shutting down: the stop is Shutdown's, and an exited child is
			// not recycled here (#292).
			a.mu.Unlock()
			return errSidecarAsleep
		}
		if e.probeHeld {
			a.mu.Unlock()
			return ErrFenced
		}
		switch e.state {
		case actAwake:
			// Same dead-child / lost-lease detection as a member request, but
			// the recovery stops at the stop: the loop then finds a stopping
			// (or absent) entry and turns this request away instead of
			// chaining into a re-wake.
			if repErr := servingError(e); repErr != nil || e.proc == nil || e.proc.Exited() {
				why := StopExited
				if repErr != nil {
					log.Printf("activator: LEASE LOST for %s (%v) — standing down", e.host, repErr)
					why = StopLeaseLost
				} else {
					log.Printf("activator: instance %s exited unexpectedly — recycling", e.host)
					e.unexpectedExit = true // the build's failure inside a first wake's observation (spec §6.4)
				}
				a.beginStopLocked(e, why)
				a.mu.Unlock()
				continue
			}
			// Awake, serving, unfenced and not held, yet not admissible:
			// the service's lifetime ended after startup was awaited, or
			// the process's own stop has begun (heldRefuser), which reads
			// as stopping.
			a.mu.Unlock()
			if !a.startupDone() {
				return errStartupStopped
			}
			return errSidecarAsleep

		case actWaking:
			// Joining a wake someone else started is fine — the co-spawned
			// sidecar boots moments before its entry flips awake, so its first
			// dial can land in that sliver; joining can't initiate anything.
			// A failed wake just reads as asleep (the member path already
			// logged it).
			ready := e.ready
			a.mu.Unlock()
			select {
			case <-ready:
				if e.err != nil {
					return errSidecarAsleep
				}
				continue
			case <-ctx.Done():
				return ctx.Err()
			case <-deadline.C:
				return errWakeTimeout
			}

		default: // actStopping — the stop exists to shed exactly this connection
			a.mu.Unlock()
			return errSidecarAsleep
		}
	}
}
