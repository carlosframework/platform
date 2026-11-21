package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// replicaMissPace is how long a host whose live record read found no
// record it may use (absent, judged stale, corrupt, or another instance's)
// is refused with no read again (replicaMissMemo): its record is not
// read more than once per window, by resident ticks and request wakes
// together (fleet restart wake, review round 1 P2-1).
const replicaMissPace = 30 * time.Second

// replicaMissMemo is the agent's per-host negative memo of live record
// reads that found nothing usable, by host: when the last one was. Cleared
// for a host when the index answers for it or a live read succeeds. now
// is time.Now when nil.
type replicaMissMemo struct {
	mu   sync.Mutex
	at   map[string]time.Time
	now  func() time.Time
	pace time.Duration
}

func (m *replicaMissMemo) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *replicaMissMemo) window() time.Duration {
	if m.pace == 0 {
		return replicaMissPace
	}
	return m.pace
}

// held reports whether host missed within the pace window.
func (m *replicaMissMemo) held(host string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.at[host]
	return ok && m.clock().Sub(at) < m.window()
}

// miss memoises host's miss now. Every insert first drops the entries
// whose window has passed, so the memo holds only hosts missed in the
// last window: a host the reconcile pass removed is forgotten at the next
// miss of any host, with no timer.
func (m *replicaMissMemo) miss(host string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock()
	for h, at := range m.at {
		if now.Sub(at) >= m.window() {
			delete(m.at, h)
		}
	}
	if m.at == nil {
		m.at = map[string]time.Time{}
	}
	m.at[host] = now
}

// size is how many hosts the memo holds.
func (m *replicaMissMemo) size() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.at)
}

func (m *replicaMissMemo) forget(host string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.at, host)
}

// replicaRecordObservation is a stateless launch's record observation for
// rt (replicaRecordFacts). The reconcile pass's lifetime index answers it
// with no read. On an index miss (a restarted agent before its first scan,
// which waits for the moves hold and offline keep views: fastboot.go) live
// reads the record once for this wake, as Record does (haRecordFacts), so
// the wake does not wait for the scan (fleet restart wake, 2026-11-21).
//
// The live read never writes the index: the index stays the scan's
// observation, and the next scan replaces it whole. What the live read
// finds decides the answer:
//   - the record, for rt's own account, app and host: its facts;
//   - no record it may use (absent or judged stale: os.ErrNotExist;
//     corrupt; another instance's facts): a refusal, replicas.ErrFenced,
//     as every miss was before, and memo holds the host for
//     replicaMissPace, refused with no read;
//   - any other error (the store unreachable, a lifetime it could not
//     judge): that error, which is not a refusal, so an always-on
//     instance backs off as for any store outage (residentFailure).
//
// A sidecar's miss, and a box with no live read (live nil), refuse with no
// read. An index hit for another instance refuses with no read. Whatever
// this observes, the exec gate reads the record again
// (statelessFinalRecord, R1) and refuses a launch whose record moved or
// was recreated since.
func replicaRecordObservation(ctx context.Context, index *provision.LifetimeIndex, live func(context.Context, registry.Route) (activator.RecordFacts, error), memo *replicaMissMemo, rt registry.Route) (activator.RecordFacts, error) {
	acct := release.RouteAccount(rt)
	if rec, ok := index.ReplicaRecord(rt.Host); ok {
		memo.forget(rt.Host)
		if rec.Account != acct || rec.App != rt.App {
			return activator.RecordFacts{}, replicas.ErrFenced
		}
		return activator.RecordFactsOf(rec)
	}
	if live == nil || rt.IsSidecar() || memo.held(rt.Host) {
		return activator.RecordFacts{}, replicas.ErrFenced
	}
	facts, err := live(ctx, rt)
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, provision.ErrRecordCorrupt),
		err == nil && (facts.Identity.Account != acct || facts.Identity.App != rt.App || facts.Identity.Host != rt.Host):
		memo.miss(rt.Host)
		return activator.RecordFacts{}, replicas.ErrFenced
	case err != nil:
		return activator.RecordFacts{}, fmt.Errorf("%s: read the record on a lifetime index miss: %w", rt.Host, err)
	}
	memo.forget(rt.Host)
	return facts, nil
}
