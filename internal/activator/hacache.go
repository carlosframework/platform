package activator

import (
	"container/list"
	"context"
	"sync"
	"time"
)

// The holder cache (region HA P1b-2; spec 2026-10-26 §6.6): for a born-HA
// host this box does not hold, which box does, so the edge can forward a
// visitor's request there without an S3 request on every one. A positive
// entry names the holder; a negative one says "not held elsewhere, serve
// here" and exists only to cap the lock reads of a host that keeps
// missing. A suspect one names a holder that did not answer a forward: the
// host's requests are refused until it expires, and the request after that
// reads the lock again. Every entry carries a generation, handed out with
// each forward and renewed by each change, so an outcome older than the
// cache's news is ignored. (How many dials a dead holder costs is bounded
// where the dials are made, in the edge's forward transport:
// forwardDialGate.) The cache is
// advice, never a lease: every way it can be wrong ends in a drop
// (haforward.go's NoteForward, the acquire in doWake) or, at the latest,
// its lifetime.
const (
	// holderCacheMax bounds the cache; the oldest entry set goes first.
	holderCacheMax = 50_000
	// holderPositiveTTL is the longest a named holder is believed without
	// a forward's answer confirming it.
	holderPositiveTTL = time.Hour
	// holderNegativeTTL is how long a miss that found no other holder is
	// remembered: one lock read per host per 10 s per box at most.
	holderNegativeTTL = 10 * time.Second
	// holderSuspectTTL is how long a holder that did not answer a forward
	// is suspect: its host's requests are refused at the front door, with
	// no lock read and no dial, so a dead holder whose lease has not run
	// out costs one lock read and one failed dial per host per 10 s per box.
	holderSuspectTTL = 10 * time.Second
)

// holderCache is host to holder box reference. The zero value is ready;
// now is the clock seam (nil is the real clock).
type holderCache struct {
	mu      sync.Mutex
	now     func() time.Time
	holders map[string]*list.Element // host -> *holderEntry in order
	order   list.List                // oldest set at the front
	flights map[string]*holderFlight // host -> the lock read in flight
	seq     uint64                   // the last generation handed out
}

type holderEntry struct {
	host    string
	ref     string // "" for a negative entry
	suspect bool   // ref did not answer a forward
	expires time.Time
	// gen is the entry's generation, new with every put and every answer
	// from ref: a forward's failure counts only under it.
	gen uint64
}

// holderFlight is one lock read in flight for a host. stale is set when
// the host's entry is set or dropped while the read runs: the read began
// before that news, so its answer is not cached and its callers look
// again. suspect is the ref of the expired suspect entry the read
// replaces: if the read fails, the box stays suspect and every caller is
// refused (refuse). cached is whether the read's answer was cached.
type holderFlight struct {
	done    chan struct{}
	ref     string
	suspect string
	refuse  bool
	cached  bool
	stale   bool
}

func (c *holderCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// get is host's live entry: its ref and positive true for a holder,
// positive false for a negative entry or a suspect one (which keeps its
// ref), found false for none (an expired entry is removed).
func (c *holderCache) get(host string) (ref string, positive, found bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.holders[host]
	if el == nil {
		return "", false, false
	}
	e := el.Value.(*holderEntry)
	if !c.clock().Before(e.expires) {
		c.removeLocked(el)
		return "", false, false
	}
	return e.ref, e.ref != "" && !e.suspect, true
}

// set names ref as host's holder for holderPositiveTTL. An empty ref sets
// nothing.
func (c *holderCache) set(host, ref string) {
	if ref == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putLocked(host, ref, false, holderPositiveTTL)
}

// setNegative remembers for holderNegativeTTL that host is not held
// elsewhere.
func (c *holderCache) setNegative(host string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putLocked(host, "", false, holderNegativeTTL)
}

// unreachable follows a forward under gen that could not connect: its box
// is suspect for holderSuspectTTL. An outcome under an older generation is
// ignored: the entry has changed since (a success, a holder header, a
// drop), or it is suspect already, so of many forwards failing together
// one lands. Generations are never reused, so gen also names the box.
func (c *holderCache) unreachable(host string, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.holders[host]
	if el == nil || gen == 0 {
		return
	}
	if e := el.Value.(*holderEntry); e.gen == gen && e.ref != "" && !e.suspect {
		c.putLocked(host, e.ref, true, holderSuspectTTL)
	}
}

// answered follows a forward of host's to ref that came back with an
// answer: ref is reachable. A suspect entry is replaced by ref as the
// holder; an entry naming ref gets a new generation, so older failures no
// longer count. With no entry, a read revalidating an expired suspect is
// overtaken: ref is the holder, and the read's answer is not cached. Any
// other entry stands, and nothing is set when no read is in flight: a
// drop (this box taking the lease, a holder saying none) is not undone.
func (c *holderCache) answered(host, ref string) {
	if ref == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.holders[host]
	if el == nil {
		if f := c.flights[host]; f != nil && f.suspect != "" && !f.stale {
			c.putLocked(host, ref, false, holderPositiveTTL)
		}
		return
	}
	e := el.Value.(*holderEntry)
	switch {
	case e.suspect:
		c.putLocked(host, ref, false, holderPositiveTTL)
	case e.ref == ref:
		c.seq++
		e.gen = c.seq
	}
}

// drop forgets host's entry, and any read in flight for it.
func (c *holderCache) drop(host string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.holders[host]; el != nil {
		c.removeLocked(el)
	}
	if f := c.flights[host]; f != nil {
		f.stale = true
	}
}

// putLocked sets host's entry under a new generation.
func (c *holderCache) putLocked(host, ref string, suspect bool, ttl time.Duration) {
	if f := c.flights[host]; f != nil {
		f.stale = true
	}
	if c.holders == nil {
		c.holders = map[string]*list.Element{}
	}
	c.seq++
	expires := c.clock().Add(ttl)
	if el := c.holders[host]; el != nil {
		e := el.Value.(*holderEntry)
		e.ref, e.suspect, e.expires, e.gen = ref, suspect, expires, c.seq
		c.order.MoveToBack(el)
		return
	}
	for len(c.holders) >= holderCacheMax {
		c.removeLocked(c.order.Front())
	}
	c.holders[host] = c.order.PushBack(&holderEntry{host: host, ref: ref, suspect: suspect, expires: expires, gen: c.seq})
}

func (c *holderCache) removeLocked(el *list.Element) {
	delete(c.holders, el.Value.(*holderEntry).host)
	c.order.Remove(el)
}

// resolve answers a request for host: the holder to forward to and the
// generation to report its outcome under, "" to serve here, or refuse
// while the holder is suspect. A live entry answers at once. A miss is one
// read at a time: the first caller runs read and every caller meanwhile
// waits for its answer (or its own ctx, answering ""). read names the
// holder ("" for none) and ok false when it could not tell, which caches
// nothing. A read that replaces an expired suspect entry and fails keeps
// the box suspect for another window and refuses its callers; a read
// overtaken by news sends its callers to look again, within twice the
// read's timeout in all.
func (c *holderCache) resolve(ctx context.Context, host string, read func() (ref string, ok bool)) (string, bool, uint64) {
	deadline := time.Now().Add(2 * holderReadTimeout)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		suspect := ""
		if el := c.holders[host]; el != nil {
			e := el.Value.(*holderEntry)
			if c.clock().Before(e.expires) {
				ref, refuse, gen := e.ref, e.suspect, e.gen
				c.mu.Unlock()
				if refuse {
					return "", true, 0
				}
				if ref == "" {
					return "", false, 0
				}
				return ref, false, gen
			}
			if e.suspect {
				suspect = e.ref
			}
			c.removeLocked(el)
		}
		f := c.flights[host]
		if f != nil {
			c.mu.Unlock()
			select {
			case <-f.done:
			case <-ctx.Done():
				return "", false, 0
			}
		} else {
			f = &holderFlight{done: make(chan struct{}), suspect: suspect}
			if c.flights == nil {
				c.flights = map[string]*holderFlight{}
			}
			c.flights[host] = f
			c.mu.Unlock()
			c.runRead(host, f, read)
		}
		switch {
		case f.refuse:
			return "", true, 0
		case f.cached, f.stale:
			continue
		}
		return f.ref, false, 0
	}
	return "", false, 0
}

// runRead runs f's read for host and settles f: its answer cached, unless
// news arrived while it ran (stale), or kept from caching when it could not
// tell.
func (c *holderCache) runRead(host string, f *holderFlight, read func() (string, bool)) {
	ref, ok := "", false
	defer func() {
		c.mu.Lock()
		// Out of the map first, so the puts below do not mark f stale.
		delete(c.flights, host)
		switch {
		case f.stale:
		case ok && ref != "":
			c.putLocked(host, ref, false, holderPositiveTTL)
			f.cached = true
		case ok:
			c.putLocked(host, "", false, holderNegativeTTL)
			f.cached = true
		case f.suspect != "":
			// A failed read proves no holder gone: the box that did not
			// answer stays suspect for another window.
			c.putLocked(host, f.suspect, true, holderSuspectTTL)
			f.refuse = true
		}
		f.ref = ref
		c.mu.Unlock()
		close(f.done)
	}()
	ref, ok = read()
}
