package activator

import (
	"errors"
	"log"
	"time"
)

// wakeFailureLogEvery is the most often one host's failed wakes reach the
// journal (#861). An always-on resident retries on its backoff and a
// request-driven host on its next request, so a host that cannot start
// would otherwise write a line per attempt.
const wakeFailureLogEvery = time.Minute

// wakeFailureForget is how long a host's note outlives its last journalled
// line. Older notes are dropped on the next failure anywhere, so the map
// holds only hosts that failed recently, whether or not they ever wake
// again or stay in the registry (Astra R1 2).
const wakeFailureForget = 10 * wakeFailureLogEvery

// wakeFailNote is one host's last journalled failure and the failures
// since that were not logged.
type wakeFailNote struct {
	at         time.Time
	suppressed int
}

// journalledWakeFailure is whether a failed wake's error belongs in the
// journal: a real failure (residentFailure, which leaves out a fence,
// shutdown, cancellation and another box's ownership of a runtime row),
// and never another holder's lease or config this box cannot provide yet,
// which a binary row's errors carry unmarked (markOwnershipRefusal) and
// which are routine on an HA box (Astra R1 1). genStartUnproven and
// errRootfsNotAdmitted have journal lines of their own; ErrDutyDeferred
// is not a failure.
func journalledWakeFailure(err error) bool {
	var held *errLeaseHeld
	var refused *errConfigRefused
	switch {
	case errors.As(err, &held), errors.As(err, &refused):
		return false
	case genStartUnproven(err), errors.Is(err, errRootfsNotAdmitted), errors.Is(err, ErrDutyDeferred):
		return false
	}
	return residentFailure(err)
}

// logWakeFailure writes a failed wake's reason to the journal (#861):
// before this, a wake that failed after root was asked left only the
// member's event, and on a box the operator read nothing but systemd's
// "SIGKILL ... on client request". The first failure logs at once; after
// that at most one line per wakeFailureLogEvery, counting the failures in
// between. Callers pass only journalledWakeFailure errors.
func (a *Service) logWakeFailure(host string, err error) {
	now := a.now()
	a.wakeFailMu.Lock()
	if a.wakeFailLogged == nil {
		a.wakeFailLogged = map[string]*wakeFailNote{}
	}
	for h, n := range a.wakeFailLogged {
		if now.Sub(n.at) >= wakeFailureForget {
			delete(a.wakeFailLogged, h)
		}
	}
	n := a.wakeFailLogged[host]
	if n != nil && now.Sub(n.at) < wakeFailureLogEvery {
		n.suppressed++
		a.wakeFailMu.Unlock()
		return
	}
	suppressed := 0
	if n != nil {
		suppressed = n.suppressed
	}
	a.wakeFailLogged[host] = &wakeFailNote{at: now}
	a.wakeFailMu.Unlock()
	if suppressed > 0 {
		log.Printf("activator: %s: wake failed (%d more since the last line): %v", host, suppressed, err)
		return
	}
	log.Printf("activator: %s: wake failed: %v", host, err)
}

// clearWakeFailure forgets host's failure note after a wake that worked,
// so its next failure is logged at once.
func (a *Service) clearWakeFailure(host string) {
	a.wakeFailMu.Lock()
	delete(a.wakeFailLogged, host)
	a.wakeFailMu.Unlock()
}
