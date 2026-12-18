package instancectl

import (
	"fmt"
	"net/http"
	"sort"
	"sync"

	"github.com/carlosframework/platform/internal/provision"
)

// startsInFlight is every start request root is serving right now: from
// the moment its handler is entered until it has returned, its own
// cleanup included. It exists for the startup sweep's one invariant
// (#1743, Review B round 2, Paul's ruling):
//
//	a sweep that meets a start it cannot account for does not succeed.
//
// A sweep is asked by a new agent, about what a previous agent left. A
// request of the previous agent that root is still serving may be past
// its last cancellation check and about to ask systemd, or between that
// call and its unit's first process: the sweep's snapshots of units and
// jobs need not show it, and a slice read just after would find the copy
// empty. Root cannot join such a start for the sweep without holding the
// new agent's startup behind a stuck one, so it reports it: the sweep
// answers failed, the agent marks nothing swept and sweeps again
// (startActivator), and everything that needs a clean sweep waits
// (same-box recovery, pool withdrawal with no entry, rootfs admission,
// seeds).
//
// It covers every start verb alike: the copy's run unit and generations
// in the copy's slice as much as a capped worker in its own.
//
// A start can also begin after a sweep's first look and end before its
// last: neither look shows it, and its unit lock is free again by then
// (census R1). next counts every start ever begun, read with the starts
// in flight under one mutex, so a sweep compares it across its run. That
// comparison alone decides that a sweep fails.
//
// The labels of ended starts are only there to name them, and are kept
// within bounds (Astra branch R2): a start that ends keeps its label in
// ended only while a live sweep began before it, and only up to
// endedLabelsMax labels. When the oldest live sweep exits, every label
// no remaining sweep can ask for goes; when the last exits, all go. A
// sweep overlapped by more starts than it can name still fails, and
// reports the ones it cannot name as one start with no label.
type startsInFlight struct {
	mu      sync.Mutex
	running map[string]int // starts and egress restarts per instance (#1985)
	closed  map[string]bool
	through map[string]uint64 // last accepted connection at release
	next    uint64
	labels  map[uint64]string
	// sweeps counts the live sweeps by the next each took at its first
	// look.
	sweeps map[uint64]int
	ended  map[uint64]string
}

// endedLabelsMax bounds the labels of ended starts kept for live sweeps.
const endedLabelsMax = 64

// startsSeen is one look at the tracker: the starts in flight by id, and
// next, the id of the last start begun.
type startsSeen struct {
	labels map[uint64]string
	next   uint64
}

func (f *startsInFlight) begin(label string) (end func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.labels == nil {
		f.labels = map[uint64]string{}
	}
	f.next++
	id := f.next
	f.labels[id] = label
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.labels, id)
		if oldest, ok := f.oldestSweep(); ok && id > oldest && len(f.ended) < endedLabelsMax {
			if f.ended == nil {
				f.ended = map[uint64]string{}
			}
			f.ended[id] = label
		}
	}
}

// oldestSweep is the smallest next a live sweep took at its first look.
// The caller holds mu.
func (f *startsInFlight) oldestSweep() (uint64, bool) {
	var oldest uint64
	found := false
	for n := range f.sweeps {
		if !found || n < oldest {
			oldest, found = n, true
		}
	}
	return oldest, found
}

// watch is a sweep's first look. Until done is called, a start that ends
// after it keeps its label, within endedLabelsMax.
func (f *startsInFlight) watch() (seen startsSeen, done func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sweeps == nil {
		f.sweeps = map[uint64]int{}
	}
	f.sweeps[f.next]++
	seen = startsSeen{labels: make(map[uint64]string, len(f.labels)), next: f.next}
	for id, l := range f.labels {
		seen.labels[id] = l
	}
	return seen, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.sweeps[seen.next]--; f.sweeps[seen.next] <= 0 {
			delete(f.sweeps, seen.next)
		}
		oldest, ok := f.oldestSweep()
		if !ok {
			f.ended = nil
			return
		}
		for id := range f.ended {
			if id <= oldest {
				delete(f.ended, id)
			}
		}
	}
}

// since is every start the sweep that took before cannot account for, by
// id: each in flight now, each in flight at before that has ended since,
// and each begun after before, in flight or ended. An ended start's label
// carries PZ-R25. Starts begun after before whose labels were not kept
// are one entry with an empty label: the next counter, not the labels,
// shows they began. The caller still watches (watch's done not yet
// called).
func (f *startsInFlight) since(before startsSeen) map[uint64]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[uint64]string, len(f.labels))
	began := 0 // starts begun after before that out names
	for id, l := range f.labels {
		out[id] = l
		if id > before.next {
			began++
		}
	}
	for id, l := range before.labels {
		if _, still := out[id]; !still {
			out[id] = l + " (ended during the sweep)" // PZ-R25
		}
	}
	for id, l := range f.ended {
		if _, still := out[id]; !still && id > before.next {
			out[id] = l + " (ended during the sweep)" // PZ-R25
			began++
		}
	}
	if uint64(began) < f.next-before.next {
		// At least one began and ended unnamed. The first such id is
		// found within began+1 steps.
		for id := before.next + 1; id <= f.next; id++ {
			if _, named := out[id]; !named {
				out[id] = " (ended during the sweep)" // PZ-R25
				break
			}
		}
	}
	return out
}

// trackStart registers a start verb's request for as long as its handler
// runs.
func (s *Server) trackStart(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		label := r.URL.Path
		if q := r.URL.Query(); q.Get("host") != "" {
			label += " host=" + q.Get("host")
			for _, k := range []string{"role", "gen", "worker"} {
				if v := q.Get(k); v != "" {
					label += " " + k + "=" + v
				}
			}
		}
		end, ok := s.starts.register(provision.InstanceID(r.URL.Query().Get("host")), requestSeq(r.Context()))
		if !ok {
			http.Error(w, ErrMintFenced.Error(), http.StatusConflict)
			return
		}
		defer end()
		defer s.starts.begin(label)()
		next(w, r)
	}
}

// sweepUnsettled adds to failed everything a sweep met that is not
// settled: a start in flight when the sweep began (before) or now, one
// that began and ended in between (startsInFlight.since), a rootfs unit
// whose lock is held or waited on now, and a binary generation unit a
// start is laying out now. The sweep's own holds are released by the time
// it asks.
func (s *Server) sweepUnsettled(before startsSeen, failed map[string]string) {
	now := s.starts.since(before)
	ids := make([]uint64, 0, len(now))
	for id := range now {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		key := fmt.Sprintf("start in flight: %s", now[id]) // PZ-R24
		if _, dup := failed[key]; !dup {
			failed[key] = "a start root was serving when the sweep ran; it is not proven to have stopped what it started" // PZ-R26
		}
	}
	s.rootfsLocksMu.Lock()
	var held []string
	for unit := range s.rootfsLocks {
		held = append(held, unit)
	}
	s.rootfsLocksMu.Unlock()
	s.genMu.Lock()
	for unit, n := range s.genStarting {
		if n > 0 {
			held = append(held, unit)
		}
	}
	s.genMu.Unlock()
	for _, unit := range held {
		if _, dup := failed[unit]; !dup {
			failed[unit] = errRootfsUnitInFlight(unit).Error()
		}
	}
}
