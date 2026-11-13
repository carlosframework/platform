package activator

import (
	"log"

	"github.com/carlosframework/platform/internal/lease"
)

// The activator's side of the write fence (G6 F-C, fallback A). The lease
// side (internal/lease, fence.go and fencerun.go) closes a replicator's
// Fenced() once a write has waited longer than its limit to reach
// storage. From that moment the entry that owns the replica stands down:
//
//   - e.writeFenced is set, so admission refuses every new request at once
//     (servingError answers lease.ErrReplicaStale) and no spawn is admitted
//     (ownedLocked answers errSwapLeaseLost);
//   - an awake entry begins the ordinary StopLeaseLost stop, whose own
//     steps end the processes (the plan's "How the ordinary stop ends the
//     writers");
//   - a waking entry's wake is cancelled, so the failed wake's cleanup
//     (cleanupFailedWake) stays the one stop owner. A wake that has already
//     returned when the event lands is stopped at its awake transition
//     instead (wake, F1);
//   - an entry already stopping is only marked: its stop is under way.
//
// Nothing is killed here and nothing is asked of root. The watcher attaches
// as replication starts (doWake, right after retainDatabase), so a fence
// while the wake is still opening its files publisher is seen, and again,
// idempotently, wherever a replica is installed (installProcLocked). It
// ends with the replicator (Done()).

// writeFenceRep is the write fence's half of a replica: the event, the
// replicator's end, and whether the fence runs on it at all.
type writeFenceRep interface {
	Fenced() <-chan struct{}
	Done() <-chan struct{}
	FenceArmed() bool
}

var _ writeFenceRep = (*lease.Replicator)(nil)

// watchWriteFenceLocked starts e's write-fence watcher on rep: only for an
// HA replica whose fence is armed, and once per replica (a second call with
// the replica already watched does nothing). The caller holds a.mu.
func (a *Service) watchWriteFenceLocked(e *actEntry, rep Rep) {
	if e == nil || rep == nil {
		return
	}
	w, ok := rep.(writeFenceRep)
	if !ok || !w.FenceArmed() {
		return
	}
	if hr, ok := rep.(haRep); !ok || !hr.HA() {
		return
	}
	if e.fenceRep == rep {
		return
	}
	e.fenceRep = rep
	a.fenceWatchers.Add(1)
	if a.fenceWatchStarted != nil {
		a.fenceWatchStarted(e.host)
	}
	go a.watchWriteFence(e, rep, w)
}

// watchWriteFence waits for rep's fence event or its end. At the event,
// under a.mu, it acts only while e is still the host's entry and rep still
// its watched replica: it marks e, and begins the stop of an awake entry
// or cancels a waking one's wake. Waiting on Fenced() and not on the lease's
// loss means it acts when the lease was already lost, too (plan P1-2).
func (a *Service) watchWriteFence(e *actEntry, rep Rep, w writeFenceRep) {
	defer a.fenceWatchers.Done()
	select {
	case <-w.Fenced():
	case <-w.Done():
		// An event that landed before the end still counts.
		select {
		case <-w.Fenced():
		default:
			return
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.entries[e.host] != e || e.fenceRep != rep {
		return
	}
	e.writeFenced = true
	switch e.state {
	case actAwake:
		log.Printf("activator: %s: write fence: standing down (stopping)", e.host)
		a.beginStopLocked(e, StopLeaseLost)
	case actWaking:
		// The wake owns its cleanup: cancelled, it fails and
		// cleanupFailedWake stops what it started. A wake that has already
		// returned stops at its awake transition (wake reads writeFenced).
		log.Printf("activator: %s: write fence: standing down (wake cancelled)", e.host)
		if e.wakeCancel != nil {
			e.wakeCancel()
		}
	default:
		log.Printf("activator: %s: write fence: standing down (already stopping)", e.host)
	}
}
