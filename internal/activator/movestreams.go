package activator

// A move cuts its host's long-lived responses at its start (region HA
// spec §25.4 step 2, §25.8). The drain waits up to its in-flight bound
// (10 s) for the host's requests here before it releases the host; an SSE
// stream or an upgraded connection (a WebSocket) never ends on its own,
// so one open stream held every move to the whole bound. Now each request
// served for a host carries an edge.StreamEnd, and EndMoveStreams cuts
// those whose response is a stream by cancelling the request's context,
// as the connection drain does at its bound. Their clients reconnect and
// are held by the move like any other request. An ordinary request is
// not touched and keeps the bound.
//
// Memory only. The table has its own lock, so a request's track and
// untrack never take a.mu; a.mu may be held around reset (lock order:
// a.mu, then moveStreams.mu, never the other way).

import (
	"net/http"
	"sync"

	"github.com/carlosframework/platform/internal/edge"
)

type moveStreams struct {
	mu sync.Mutex
	// hosts is every request in flight per host.
	hosts map[string]map[*edge.StreamEnd]struct{}
	// ending is the hosts whose move has ended its streams: a request
	// tracked from then on is ended too once its response is a stream (a
	// request admitted on a ticket before the move began).
	ending map[string]bool
}

// track gives r a StreamEnd and counts it under host until the returned
// func runs.
func (m *moveStreams) track(host string, r *http.Request) (*http.Request, func()) {
	r, s := edge.WithStreamEnd(r)
	m.mu.Lock()
	if m.hosts == nil {
		m.hosts = make(map[string]map[*edge.StreamEnd]struct{})
	}
	set := m.hosts[host]
	if set == nil {
		set = make(map[*edge.StreamEnd]struct{})
		m.hosts[host] = set
	}
	set[s] = struct{}{}
	ending := m.ending[host]
	m.mu.Unlock()
	if ending {
		s.End()
	}
	return r, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if set := m.hosts[host]; set != nil {
			delete(set, s)
			if len(set) == 0 {
				delete(m.hosts, host)
			}
		}
	}
}

// reset forgets that host's streams were ended: a move begins or ends.
func (m *moveStreams) reset(host string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.ending, host)
}

// endingLocked marks host's streams ended until reset, and answers the
// requests in flight for it. a.mu is held, so no reset runs in between.
func (m *moveStreams) endingLocked(host string) []*edge.StreamEnd {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ending == nil {
		m.ending = make(map[string]bool)
	}
	m.ending[host] = true
	var all []*edge.StreamEnd
	for s := range m.hosts[host] {
		all = append(all, s)
	}
	return all
}

// end ends each of all that is a stream, or becomes one, and answers how
// many are streams now.
func end(all []*edge.StreamEnd) int {
	n := 0
	for _, s := range all {
		s.End()
		if s.Stream() {
			n++
		}
	}
	return n
}

// EndMoveStreams cuts host's long-lived responses on this box at the
// move's start (§25.4 step 2): SSE streams of any encoding and upgraded
// connections, now, and any that open later during the move. It answers
// how many were cut now, and 0 when host is not moving here (BeginMove
// first).
func (a *Service) EndMoveStreams(host string) int {
	a.mu.Lock()
	if a.moves.hosts[host] == nil {
		a.mu.Unlock()
		return 0
	}
	all := a.moveStreams.endingLocked(host)
	a.mu.Unlock()
	return end(all)
}
