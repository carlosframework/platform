package edge

import (
	"context"
	"log"
	"time"
)

// An early poll on a miss (#1582).
//
// Every other edge learns a new host from its home box's edges file on the
// home map's 30s poll, and until then answers "not here yet" (pending.go).
// For a site made a moment ago that was the whole wait: the home box served
// it within seconds, and a visitor steered to another edge waited up to half
// a minute for that edge's next poll.
//
// So an edge that answers "not here yet" for a platform host wakes its home
// map for one early look (missPoll): the change index's generation for
// control/edges (#336), and the hosts half of a refresh only when it has
// moved past what the fold reflects. A miss for a host that does not exist
// (a typo, a scanner guessing subdomains) therefore costs one small read. It
// reads no mesh keys and runs no departure tick: those stay the 30s poll's.
// Without an armed change watch (CARLOS_CHANGE_INDEX unset, a fleet box) a
// miss does nothing, because every look would be a full walk of
// control/edges. Misses are coalesced, and they start at most one look every
// homeMapMissEvery, which is the pending page's own retry interval: the
// page's next try finds the host, and no stream of misses reads the bucket
// faster than that.

// homeMapMissEvery is the least time between a poll and one a miss starts.
// A var so tests can shorten it.
var homeMapMissEvery = pendingRetryAfter * time.Second

// nudgeMiss asks run for an early poll. Non-blocking and coalescing: a burst
// of misses is one wake. Nil-safe: an edge with no home map has nothing to
// learn hosts from.
func (m *homeMap) nudgeMiss() {
	if m == nil || m.miss == nil {
		return
	}
	select {
	case m.miss <- struct{}{}:
	default:
	}
}

// missPollDue reports whether a miss may start a poll at now, the last poll
// having started at polled (zero: none yet).
func missPollDue(polled, now time.Time) bool {
	return polled.IsZero() || now.Sub(polled) >= homeMapMissEvery
}

// missPoll is a miss's early look: the change index's control/edges
// generation, and the hosts half of a refresh only when it moved past the
// one the fold reflects. Under refreshMu, as every refresh is. Inert
// without an armed change watch.
func (m *homeMap) missPoll() {
	w := m.changeWatch()
	if w == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), homeMapTimeout)
	defer cancel()
	if _, err := pollWatch(ctx, w, m.watchTimeout); err != nil {
		return // the 30s poll reads the hosts whatever the index says
	}
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	if gen, ok := w.Gen(edgesScope); ok && m.actedOK && gen == m.actedGen {
		return // control/edges has not moved: nothing new to learn
	}
	// The hosts half and the reader's stamp, as refresh runs them; the mesh
	// keys and the departure tick stay the 30s poll's.
	err := m.refreshHosts(ctx)
	m.stampReader(err) // as refresh does: the snapshot just changed
	if err != nil {
		log.Printf("edge: home map early look on a miss: %v", err)
		return
	}
	m.health.MapLoaded()
}
