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

// clearWakeFailure forgets host's failure and held notes after a wake
// that worked, so its next failure is logged at once.
func (a *Service) clearWakeFailure(host string) {
	a.wakeFailMu.Lock()
	delete(a.wakeFailLogged, host)
	delete(a.heldSeen, host)
	a.wakeFailMu.Unlock()
}

// attemptError is a stateless preparation's failure with the release
// attempt it acted on (prepareStateless), so a failed wake can tell one
// held attempt from the next. Its text is the error's own.
type attemptError struct {
	attempt string
	err     error
}

func (e *attemptError) Error() string { return e.err.Error() }
func (e *attemptError) Unwrap() error { return e.err }

// withAttempt wraps err with attempt, when both are set.
func withAttempt(attempt string, err error) error {
	if err == nil || attempt == "" {
		return err
	}
	return &attemptError{attempt: attempt, err: err}
}

// heldNote is a failed wake held by a release attempt: the attempt's ID
// and the error's class.
type heldNote struct{ attempt, class string }

// heldSeen is a host's last heldNote and when a wake last met it.
type heldSeen struct {
	note heldNote
	at   time.Time
}

// heldClasses are the classes a held attempt's error is told apart by.
// Anything else is its own text.
var heldClasses = []error{errReplicaReleaseNotStarted, errReplicaRecordRefused, errReplicaTermLost,
	errReplicaStepUnconfirmed, errReplicaMarkUnsaved, errReleaseNotPassed, ErrReplicaReleaseUnknown}

// heldBy reports the heldNote of a failed wake that a release attempt
// held and that does not back off (residentFailure is false): an
// always-on instance retries it on every tick.
func heldBy(err error) (heldNote, bool) {
	var ae *attemptError
	if !errors.As(err, &ae) || residentFailure(err) {
		return heldNote{}, false
	}
	class := err.Error()
	for _, c := range heldClasses {
		if errors.Is(err, c) {
			class = c.Error()
			break
		}
	}
	return heldNote{attempt: ae.attempt, class: class}, true
}

// noteHeldWake is a failed wake's report for a held release attempt
// (#511 F11): an always-on start held by one attempt is retried every
// tick with no backoff, so its journal line and member event are written
// for the first wake of each (attempt, class) on a host and not for the
// repeats. It returns whether the caller still reports err: false only
// for a repeat. Any other failure forgets the host's note, as a wake that
// worked does (clearWakeFailure), so a later hold is said again. A note
// no wake has met for wakeFailureForget is dropped.
func (a *Service) noteHeldWake(host string, err error) bool {
	n, held := heldBy(err)
	now := a.now()
	a.wakeFailMu.Lock()
	for h, s := range a.heldSeen {
		if now.Sub(s.at) >= wakeFailureForget {
			delete(a.heldSeen, h)
		}
	}
	if !held {
		delete(a.heldSeen, host)
		a.wakeFailMu.Unlock()
		return true
	}
	last, seen := a.heldSeen[host]
	if a.heldSeen == nil {
		a.heldSeen = map[string]heldSeen{}
	}
	a.heldSeen[host] = heldSeen{note: n, at: now}
	a.wakeFailMu.Unlock()
	if seen && last.note == n {
		return false
	}
	log.Printf("activator: %s: held by release attempt %s: %v; said again only when it changes", host, n.attempt, err)
	return true
}

// heldNow reports whether host's last failed wake was held by a release
// attempt (noteHeldWake).
func (a *Service) heldNow(host string) bool {
	a.wakeFailMu.Lock()
	defer a.wakeFailMu.Unlock()
	_, ok := a.heldSeen[host]
	return ok
}
