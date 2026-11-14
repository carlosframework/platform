package activator

import (
	"context"
	"errors"
	"path"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

var ErrHALeaseUnavailable = errors.New("ha_lease_unavailable")

const haLossRetryInterval = 10 * time.Second
const haLossDemandWindow = 60 * time.Second
const haLossAttemptBudget = 2 * time.Second
const haLossWorkers = 4

// A loss belongs to the entry that lost ownership, including its record
// lifetime and generation. Entry removal cannot discharge it. Only the
// recovery entry's healthy, newly acquired replica can do that.
type haLeaseLoss struct {
	old            *actEntry
	route          registry.Route
	running        bool
	next           time.Time
	recovery       *actEntry
	foreign        bool
	wanted         time.Time // last refused request
	request        uint64
	foreignRequest uint64
	discovery      chan struct{} // closed before the normal wake/stop lifecycle begins
	refused        chan struct{}
}

type haLossState struct {
	hosts   map[string]*haLeaseLoss
	startup []lease.Obligation
	workers int
	joined  sync.WaitGroup
}

// Startup reads the durable obligations once, before requests. The request
// path never waits on the obligation store's disk-write mutex.
func (a *Service) initHALosses() { a.haLoss.startup = lease.PendingObligations() }

func haOwedKey(b Backend, rt registry.Route) (string, string) {
	switch b := b.(type) {
	case *SplitBackend:
		return haOwedKey(b.pick(rt), rt)
	case *ExecBackend:
		return b.Cfg.Bucket, path.Join(b.Cfg.hibernatePrefix(rt.Host), "lock.json")
	}
	return "", ""
}

func (a *Service) latchHALossLocked(e *actEntry) {
	if a.entries[e.host] != e || e.gen.Stateless {
		return
	}
	if _, ok := haEntryRep(e); !ok && !e.route.HA {
		return
	}
	if a.haLoss.hosts == nil {
		a.haLoss.hosts = make(map[string]*haLeaseLoss)
	}
	if l := a.haLoss.hosts[e.host]; l != nil {
		// A failed recovery must itself finish stopping before another try.
		if l.recovery == e {
			l.old = e
			l.foreign = false
		}
		return
	}
	if e.haRefused == nil {
		e.haRefused = make(chan struct{})
	}
	close(e.haRefused)
	a.haLoss.hosts[e.host] = &haLeaseLoss{old: e, route: e.route, refused: e.haRefused}
	a.holders.drop(e.host)
	// A held request for a moving host gets F-A's answer now (handover.go).
	a.pokeMoveLocked(e.host)
}

// endHARecoveryLocked is e leaving a.entries (a failed wake's cleanup, or
// finishStop): if e was its loss's recovery entry, that recovery is over
// (#1062). The loss stays latched, so local wakes are still refused, and
// the next request starts a new recovery; only a recovery's healthy, newly
// acquired replica discharges a loss. Left set, l.recovery named a gone
// entry, so the drain counted it as recovering forever: only a new
// recovery replaced it, and none starts without demand for a route that
// is still there and eligible. Under a.mu.
func (a *Service) endHARecoveryLocked(e *actEntry) {
	if l := e.haRecovery; l != nil && l.recovery == e {
		l.recovery = nil
	}
}

func haUnexpectedLoss(e *actEntry, err error) bool {
	return err != nil && (!e.haReleasing || !errors.Is(err, lease.ErrSpent))
}

// haLeaseRefusalLocked is entirely local. Call before any healthy-entry
// shortcut, stop wait or request accounting. Ordinary intentional stops
// may spend their handles during release; that alone is not a loss.
func (a *Service) haLeaseRefusalLocked(rt registry.Route) error {
	e := a.entries[rt.Host]
	if e != nil && e.state == actWaking && e.writeFenced {
		// The write fence cancelled this wake (writefence.go): the failed
		// wake's cleanup is its one stop owner, so nothing is latched or
		// begun here, and no request waits on that cleanup.
		return ErrHALeaseUnavailable
	}
	if e != nil && (e.route.HA || haHeld(nil, e.rep)) && !e.gen.Stateless {
		health := servingError(e)
		if e.state == actAwake && health != nil {
			a.beginStopLocked(e, StopLeaseLost)
		} else if e.state == actStopping && (e.stopWhy == StopLeaseLost || haUnexpectedLoss(e, health)) {
			a.latchHALossLocked(e)
		}
	}
	if !a.LocalEligible(rt) {
		if l := a.haLoss.hosts[rt.Host]; l != nil && l.old == nil && l.recovery == nil && !l.running {
			delete(a.haLoss.hosts, rt.Host)
		}
		if a.haLoss.hosts[rt.Host] != nil {
			return ErrHALeaseUnavailable
		}
		return nil
	}
	if a.haLoss.hosts[rt.Host] != nil {
		return ErrHALeaseUnavailable
	}
	bucket, key := haOwedKey(a.backend, rt)
	for _, o := range a.haLoss.startup {
		if bucket != "" && o.Bucket == bucket && o.Key == key {
			if a.haLoss.hosts == nil {
				a.haLoss.hosts = make(map[string]*haLeaseLoss)
			}
			refused := make(chan struct{})
			close(refused)
			a.haLoss.hosts[rt.Host] = &haLeaseLoss{route: rt, refused: refused}
			return ErrHALeaseUnavailable
		}
	}
	return nil
}

// retryHALostHost reserves bounded work without doing I/O on the caller.
// The ordinary acquire settles owed markers and applies pool, lifetime,
// same-box-empty and foreign-termination checks. It never reuses a Held.
func (a *Service) retryHALostHost(rt registry.Route) {
	a.mu.Lock()
	if l := a.haLoss.hosts[rt.Host]; l != nil {
		l.wanted = a.now()
		l.request++
		l.route = rt
	}
	a.mu.Unlock()
	a.scheduleHALostHost(rt.Host)
}

func (a *Service) scheduleHALostHost(host string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	l := a.haLoss.hosts[host]
	if l == nil || l.wanted.IsZero() || !a.now().Before(l.wanted.Add(haLossDemandWindow)) || (l.foreignRequest != 0 && l.foreignRequest == l.request) {
		return
	}
	rt := l.route
	if !a.LocalEligible(rt) {
		return
	}
	if a.Startup != nil {
		select {
		case <-a.Startup:
		default:
			return
		}
	}
	if l.running || a.haLoss.workers >= haLossWorkers || a.shuttingDown || a.life().Err() != nil || a.now().Before(l.next) || a.entries[rt.Host] != nil || a.fences[rt.Host] != 0 || a.unprovenWakes[rt.Host] != nil || a.releaseOps[rt.Host] != nil || len(a.straySidecars[rt.Host]) != 0 {
		return
	}
	if l.old != nil {
		select {
		case <-l.old.stopped:
		default:
			return
		}
	}
	l.running = true
	l.discovery = make(chan struct{})
	l.next = a.now().Add(haLossRetryInterval)
	a.haLoss.workers++
	a.haLoss.joined.Add(1)
	go a.recoverHALostHost(rt, l, l.request)
}

func (a *Service) recoverHALostHost(rt registry.Route, l *haLeaseLoss, request uint64) {
	discovery := l.discovery
	foreign := false
	var foreignRequest uint64
	defer func() {
		a.mu.Lock()
		if discovery != nil {
			close(discovery)
		}
		if foreign && a.haLoss.hosts[rt.Host] == l {
			l.foreignRequest = foreignRequest
		}
		l.running = false
		a.haLoss.workers--
		a.mu.Unlock()
		a.haLoss.joined.Done()
	}()
	attempt, cancel := context.WithTimeout(a.life(), haLossAttemptBudget)
	defer cancel()
	lookup := a.Routes
	if lookup == nil {
		lookup, _ = a.due.(RouteLookup)
	}
	if lookup == nil {
		return
	}
	fresh, err := lookup.Get(rt.Host)
	if err != nil {
		return
	}
	if fresh == nil || leaseRouteChanged(rt, fresh, rt.IsSidecar()) != nil || fresh.Pool != rt.Pool || fresh.Incarnation != rt.Incarnation || fresh.ServingSeq != rt.ServingSeq || fresh.CreatedAt != rt.CreatedAt || fresh.HA != rt.HA || fresh.Moved || fresh.HoldOp != "" || a.disabled(*fresh) || !a.LocalEligible(*fresh) {
		a.mu.Lock()
		if l.request == request {
			l.wanted = time.Time{}
		}
		a.mu.Unlock()
		return
	}
	rt = *fresh
	// Discovery and acquisition share one deadline. No helper goroutine is
	// abandoned when it expires: the worker owns and joins all its work.
	if r := holderReaderFor(a.backend, rt); r != nil {
		v, err := r.readHolderView(attempt, rt)
		if err != nil {
			return
		}
		owner, parsed := hafresh.ParseOwner(v.Lock.Owner)
		self := r.self()
		foreign = !v.Absent && v.Lock.Release == nil && parsed && owner.HA && owner.Ref != self.Ref && (self.IID == "" || owner.IID != self.IID)
		if foreign {
			a.mu.Lock()
			foreignRequest = l.request
			a.mu.Unlock()
		}
		if ref := otherHolder(v, self, a.holders.clock()); ref != "" {
			a.mu.Lock()
			if a.haLoss.hosts[rt.Host] == l {
				a.holders.set(rt.Host, ref)
				l.foreign = true
				l.foreignRequest = l.request
			}
			a.mu.Unlock()
			return
		}
	}
	a.mu.Lock()
	if a.haLoss.hosts[rt.Host] != l || a.shuttingDown || a.entries[rt.Host] != nil || a.fences[rt.Host] != 0 || attempt.Err() != nil {
		a.mu.Unlock()
		return
	}
	e := &actEntry{host: rt.Host, route: rt, state: actWaking, ready: make(chan struct{})}
	if rt.IsSidecar() {
		e = a.newWorkerEntry(rt)
	}
	e.haRecovery = l
	e.haAcquireUntil, _ = attempt.Deadline()
	l.recovery = e
	l.foreign = false
	a.putEntryLocked(rt.Host, e)
	close(discovery)
	discovery = nil
	a.mu.Unlock()
	a.wake(e)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.haLoss.hosts[rt.Host] != l || a.entries[rt.Host] != e || e.state != actAwake {
		return
	}
	_, ha := haEntryRep(e)
	if e.err != nil || e.proc == nil || e.proc.Exited() || servingError(e) != nil || !a.LocalEligible(e.route) || !ha {
		a.beginStopLocked(e, StopLeaseLost)
		return
	}
	delete(a.haLoss.hosts, rt.Host)
	e.haRecovery = nil
	bucket, key := haOwedKey(a.backend, rt)
	kept := a.haLoss.startup[:0]
	for _, o := range a.haLoss.startup {
		if o.Bucket != bucket || o.Key != key {
			kept = append(kept, o)
		}
	}
	a.haLoss.startup = kept
}

func (a *Service) retryHALostHosts() {
	a.mu.Lock()
	hosts := make([]string, 0, len(a.haLoss.hosts))
	for host := range a.haLoss.hosts {
		hosts = append(hosts, host)
	}
	a.mu.Unlock()
	for _, host := range hosts {
		a.scheduleHALostHost(host)
	}
}
