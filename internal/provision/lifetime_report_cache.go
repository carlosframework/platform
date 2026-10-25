package provision

import (
	"context"
	"sync"

	"github.com/carlosframework/platform/internal/release"
)

// retiredConfirmations caches, for one record view snapshot, the report's
// answer for a record key whose snapshot body the judge found stale
// (self-serve moves plan 1 with the edge asset cache's report, merge
// reviews 4 and 5), keyed by the slot ETag the pass's own slot read
// returned.
//
// Two answers are cached. A positive retirement confirmation (the bucket
// still stale or absent beside a retired slot whose ETag did not move
// between the two observations) is cached as confirmed. Every other answer
// (a live slot, whatever the bucket said; a valid, corrupt or unjudgeable
// bucket observation) is cached as INCOMPLETE once its one fresh judgment
// has been made: the pass that made it reports what it found, and later
// passes of the same snapshot report the app incomplete without asking
// again. A live slot is never trusted for a confirmation, because a pending
// create can make the record valid without the slot changing.
//
// It is report bookkeeping only. Removal, the journal's rollback and its
// cleanup each make their own fresh judgment and never read it.
//
// It lives on the snapshot, so a Refresh that replaces the snapshot or a
// backstop Rebuild starts it empty. An entry is used only while the pass's
// own slot read (the snapshot observation's, which reads the slot from the
// bucket) returns the same ETag, and a write through any store over the
// snapshot to the record key or the slot key drops it.
//
// Request budget, per snapshot-stale record key, beyond the snapshot
// observation's own slot reads (two, up to three, on every pass): one bucket
// observation (two to three record GETs and two to three slot GETs, at most
// three of each) once per snapshot generation and slot version; none on
// later passes of the same generation with the slot unchanged.
type retiredConfirmations struct {
	mu sync.Mutex
	m  map[string]retiredConfirmation // record key -> the cached answer
}

type retiredConfirmation struct {
	slotKey, slotETag string
	confirmed         bool // false: incomplete for the rest of this snapshot
}

// answer is the cached answer for recKey at slotETag; cached false when there
// is none for that slot version.
func (c *retiredConfirmations) answer(recKey, slotETag string) (confirmed, cached bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[recKey]
	if !ok || e.slotETag != slotETag {
		return false, false
	}
	return e.confirmed, true
}

func (c *retiredConfirmations) remember(recKey, slotKey, slotETag string, confirmed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]retiredConfirmation{}
	}
	c.m[recKey] = retiredConfirmation{slotKey: slotKey, slotETag: slotETag, confirmed: confirmed}
}

// confirmedLen counts the cached confirmations; incompleteLen the entries
// cached as incomplete. Tests read them.
func (c *retiredConfirmations) confirmedLen() int { return c.count(true) }

func (c *retiredConfirmations) incompleteLen() int { return c.count(false) }

func (c *retiredConfirmations) count(confirmed bool) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, e := range c.m {
		if e.confirmed == confirmed {
			n++
		}
	}
	return n
}

// forget drops every entry whose record key or slot key is key: a write by
// this box through the snapshot's store.
func (c *retiredConfirmations) forget(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.m {
		if k == key || e.slotKey == key {
			delete(c.m, k)
		}
	}
}

func (c *retiredConfirmations) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// reportRetirementConfirmed says, for the report only, whether a record the
// judge found stale over the snapshot store st (obs is that observation) is
// a retirement the bucket confirms: still stale there, or gone. A valid,
// corrupt or unjudgeable bucket answer is not one. See retiredConfirmations
// for what is cached and the request budget.
func reportRetirementConfirmed(ctx context.Context, j *LifetimeJudge, st release.Store, obs Observation, acct, app, host string) bool {
	ss, _ := st.(*snapStore)
	key := RecordKey(acct, app, host)
	if ss != nil {
		if confirmed, cached := ss.sn.retired.answer(key, obs.SlotETag); cached {
			return confirmed
		}
	}
	fresh := j.Observe(ctx, freshStore(st), acct, app, host)
	ok := fresh.Verdict != LifetimeUnreadable && !(fresh.Present && fresh.Verdict != LifetimeStale)
	if ss != nil {
		retired := obs.Slot != nil && obs.Slot.State == SlotRetired && obs.SlotETag != "" &&
			fresh.Slot != nil && fresh.Slot.State == SlotRetired && fresh.SlotETag == obs.SlotETag
		ss.sn.retired.remember(key, HostIncarnationKey(host), obs.SlotETag, ok && retired)
	}
	return ok
}
