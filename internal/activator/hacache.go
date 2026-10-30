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
// missing. The cache is advice, never a lease: every way it can be wrong
// ends in a drop (haforward.go's NoteForward, the acquire in doWake) or,
// at the latest, its lifetime.
const (
	// holderCacheMax bounds the cache; the oldest entry set goes first.
	holderCacheMax = 50_000
	// holderPositiveTTL is the longest a named holder is believed without
	// a forward's answer confirming it.
	holderPositiveTTL = time.Hour
	// holderNegativeTTL is how long a miss that found no other holder is
	// remembered: one lock read per host per 10 s per box at most.
	holderNegativeTTL = 10 * time.Second
)

// holderCache is host to holder box reference. The zero value is ready;
// now is the clock seam (nil is the real clock).
type holderCache struct {
	mu      sync.Mutex
	now     func() time.Time
	holders map[string]*list.Element // host -> *holderEntry in order
	order   list.List                // oldest set at the front
	flights map[string]*holderFlight // host -> the lock read in flight
}

type holderEntry struct {
	host    string
	ref     string // "" for a negative entry
	expires time.Time
}

// holderFlight is one lock read in flight for a host. stale is set when
// the host's entry is set or dropped while the read runs: the read began
// before that news, so its answer goes to its waiters but is not cached.
type holderFlight struct {
	done  chan struct{}
	ref   string
	stale bool
}

func (c *holderCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// get is host's live entry: its ref and positive true for a holder,
// positive false for a negative entry, found false for none (an expired
// entry is removed).
func (c *holderCache) get(host string) (ref string, positive, found bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.getLocked(host)
}

func (c *holderCache) getLocked(host string) (string, bool, bool) {
	el := c.holders[host]
	if el == nil {
		return "", false, false
	}
	e := el.Value.(*holderEntry)
	if !c.clock().Before(e.expires) {
		c.removeLocked(el)
		return "", false, false
	}
	return e.ref, e.ref != "", true
}

// set names ref as host's holder for holderPositiveTTL. An empty ref sets
// nothing.
func (c *holderCache) set(host, ref string) {
	if ref == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putLocked(host, ref, holderPositiveTTL)
}

// setNegative remembers for holderNegativeTTL that host is not held
// elsewhere.
func (c *holderCache) setNegative(host string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putLocked(host, "", holderNegativeTTL)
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

func (c *holderCache) putLocked(host, ref string, ttl time.Duration) {
	if f := c.flights[host]; f != nil {
		f.stale = true
	}
	if c.holders == nil {
		c.holders = map[string]*list.Element{}
	}
	expires := c.clock().Add(ttl)
	if el := c.holders[host]; el != nil {
		e := el.Value.(*holderEntry)
		e.ref, e.expires = ref, expires
		c.order.MoveToBack(el)
		return
	}
	for len(c.holders) >= holderCacheMax {
		c.removeLocked(c.order.Front())
	}
	c.holders[host] = c.order.PushBack(&holderEntry{host: host, ref: ref, expires: expires})
}

func (c *holderCache) removeLocked(el *list.Element) {
	delete(c.holders, el.Value.(*holderEntry).host)
	c.order.Remove(el)
}

// resolve answers a miss for host with one read at a time: the first
// caller runs read and every caller meanwhile waits for its answer (or
// its own ctx, answering ""). read names the holder ("" for none) and ok
// false when it could not tell, which caches nothing. An entry set while
// a caller queued is answered without a read.
func (c *holderCache) resolve(ctx context.Context, host string, read func() (ref string, ok bool)) string {
	c.mu.Lock()
	if ref, _, found := c.getLocked(host); found {
		c.mu.Unlock()
		return ref
	}
	if f := c.flights[host]; f != nil {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.ref
		case <-ctx.Done():
			return ""
		}
	}
	f := &holderFlight{done: make(chan struct{})}
	if c.flights == nil {
		c.flights = map[string]*holderFlight{}
	}
	c.flights[host] = f
	c.mu.Unlock()

	ref, ok := "", false
	defer func() {
		c.mu.Lock()
		delete(c.flights, host)
		if ok && !f.stale {
			if ref != "" {
				c.putLocked(host, ref, holderPositiveTTL)
			} else {
				c.putLocked(host, "", holderNegativeTTL)
			}
		}
		f.ref = ref
		c.mu.Unlock()
		close(f.done)
	}()
	ref, ok = read()
	return ref
}
