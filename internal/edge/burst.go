package edge

import (
	"container/list"
	"net/netip"
	"sync"
	"time"
)

// The probe-burst limiter. A client that collects burstThreshold not-found
// answers on one app inside burstWindow is put in a cool-down that covers
// every app on the box. This file is only the bookkeeping: serving decides
// what counts and what a cool-down refuses.
//
// Memory does not depend on request volume. A counter is the last 60
// timestamps for one (app, client) and never grows past that. A client that
// is already cooling is not counted at all. The number of counters and of
// cool-downs is capped, and at a cap the entry that was touched longest ago
// goes first, so a scan of many addresses costs a fixed amount of memory
// and shows up in stats instead of in the heap.
const (
	burstThreshold = 60
	burstWindow    = 60 * time.Second
	burstCooldown  = 10 * time.Minute
)

// These are vars only so a test can lower them.
var (
	burstMaxCounters  = 100_000
	burstMaxCooldowns = 50_000
)

// burstStats counts the entries the caps pushed out while still live.
// Expired entries dropped on the way do not count.
type burstStats struct {
	CountersEvicted  int64
	CooldownsEvicted int64
}

// burstCounter holds the last burstThreshold not-found times (unix nanos) for
// one app and client. It grows by append until it is full, then becomes a
// ring: head is the oldest entry and the next one to be overwritten. Most
// clients never see more than a few not-founds, so most counters stay small.
type burstCounter struct {
	app    string
	client netip.Prefix
	ts     []int64
	head   int
	elem   *list.Element
}

func (c *burstCounter) newest() int64 {
	return c.ts[(c.head+len(c.ts)-1)%len(c.ts)]
}

// burstCool is one client's cool-down. from is the app that tripped it on
// this box, or "" when a notice from another edge started it.
type burstCool struct {
	client netip.Prefix
	until  time.Time
	from   string
	elem   *list.Element
}

type burstLimiter struct {
	now func() time.Time

	mu sync.Mutex
	// counters is nested by client so a trip can drop all of one client's
	// counters without scanning. counterLRU holds the same counters, most
	// recently noted at the front.
	counters   map[netip.Prefix]map[string]*list.Element
	counterLRU *list.List
	// cooldowns is ordered oldest-first; extending one moves it to the back.
	cooldowns    map[netip.Prefix]*list.Element
	cooldownList *list.List
	st           burstStats
}

func newBurstLimiter(now func() time.Time) *burstLimiter {
	if now == nil {
		now = time.Now
	}
	return &burstLimiter{
		now:          now,
		counters:     make(map[netip.Prefix]map[string]*list.Element),
		counterLRU:   list.New(),
		cooldowns:    make(map[netip.Prefix]*list.Element),
		cooldownList: list.New(),
	}
}

// note records one not-found for app and client and reports whether it was
// the one that tripped a cool-down. A client already cooling is not counted.
func (b *burstLimiter) note(app string, client netip.Prefix) (tripped bool, until time.Time) {
	// The clock is read under the lock: a counter's ring assumes timestamps
	// arrive in time order, and a call that read the time and then waited for
	// the lock could otherwise record an earlier time after a later one.
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	n := now.UnixNano()
	if _, ok := b.liveCooldown(client, now); ok {
		return false, time.Time{}
	}
	c := b.counter(app, client, n)
	if len(c.ts) < burstThreshold {
		c.ts = append(c.ts, n)
	} else {
		c.ts[c.head] = n
		c.head = (c.head + 1) % burstThreshold
	}
	// A full ring whose oldest entry is still inside the window holds
	// burstThreshold not-founds within burstWindow.
	if len(c.ts) < burstThreshold || n-c.ts[c.head] >= int64(burstWindow) {
		return false, time.Time{}
	}
	b.dropClient(client)
	until = now.Add(burstCooldown)
	b.setCooldown(client, until, app, now)
	return true, until
}

// cooling reports the client's live cool-down. from names the app that
// tripped it on this box, or is empty for one a notice started.
func (b *burstLimiter) cooling(client netip.Prefix) (until time.Time, from string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cd, ok := b.liveCooldown(client, b.now())
	if !ok {
		return time.Time{}, "", false
	}
	return cd.until, cd.from, true
}

// apply starts or extends a cool-down from a notice another edge sent. It
// refuses an until that is not in the future or is more than burstCooldown
// ahead, so a notice cannot park a client for longer than a local trip would.
// An accepted until never shortens a cool-down already running. It reports
// whether until was within bounds, and never reports a trip: the edge that
// tripped has already told the others, and they must not tell it back.
func (b *burstLimiter) apply(client netip.Prefix, until time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if !until.After(now) || until.After(now.Add(burstCooldown)) {
		return false
	}
	b.dropClient(client)
	if cd, ok := b.liveCooldown(client, now); ok {
		if until.After(cd.until) {
			cd.until = until
			b.cooldownList.MoveToBack(cd.elem)
		}
		return true
	}
	b.setCooldown(client, until, "", now)
	return true
}

func (b *burstLimiter) stats() burstStats {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.st
}

// liveCooldown returns the client's cool-down if it has not ended, removing
// it if it has. Caller holds b.mu.
func (b *burstLimiter) liveCooldown(client netip.Prefix, now time.Time) (*burstCool, bool) {
	el, ok := b.cooldowns[client]
	if !ok {
		return nil, false
	}
	cd := el.Value.(*burstCool)
	if !cd.until.After(now) {
		b.cooldownList.Remove(el)
		delete(b.cooldowns, client)
		return nil, false
	}
	return cd, true
}

// setCooldown adds a cool-down for a client that has none live, making room
// first: ended cool-downs come off the front for free, and if the cap is
// still reached the oldest live one is evicted and counted. Caller holds b.mu.
func (b *burstLimiter) setCooldown(client netip.Prefix, until time.Time, from string, now time.Time) {
	for el := b.cooldownList.Front(); el != nil; el = b.cooldownList.Front() {
		cd := el.Value.(*burstCool)
		if cd.until.After(now) {
			break
		}
		b.cooldownList.Remove(el)
		delete(b.cooldowns, cd.client)
	}
	if old, ok := b.cooldowns[client]; ok {
		// An ended entry for this client that the front sweep stopped short of.
		b.cooldownList.Remove(old)
		delete(b.cooldowns, client)
	}
	for b.cooldownList.Len() >= burstMaxCooldowns {
		el := b.cooldownList.Front()
		if el == nil {
			break
		}
		b.cooldownList.Remove(el)
		delete(b.cooldowns, el.Value.(*burstCool).client)
		b.st.CooldownsEvicted++
	}
	cd := &burstCool{client: client, until: until, from: from}
	cd.elem = b.cooldownList.PushBack(cd)
	b.cooldowns[client] = cd.elem
}

// counter finds or makes the counter for app and client and marks it most
// recently used. Caller holds b.mu.
func (b *burstLimiter) counter(app string, client netip.Prefix, n int64) *burstCounter {
	if el, ok := b.counters[client][app]; ok {
		b.counterLRU.MoveToFront(el)
		return el.Value.(*burstCounter)
	}
	// Counters whose newest entry has left the window can never contribute
	// to a trip, so they come off the back for free; only past that does the
	// cap evict a live one.
	for el := b.counterLRU.Back(); el != nil; el = b.counterLRU.Back() {
		old := el.Value.(*burstCounter)
		if n-old.newest() < int64(burstWindow) {
			break
		}
		b.removeCounter(old)
	}
	for b.counterLRU.Len() >= burstMaxCounters {
		el := b.counterLRU.Back()
		if el == nil {
			break
		}
		b.removeCounter(el.Value.(*burstCounter))
		b.st.CountersEvicted++
	}
	c := &burstCounter{app: app, client: client}
	c.elem = b.counterLRU.PushFront(c)
	apps := b.counters[client]
	if apps == nil {
		apps = make(map[string]*list.Element, 1)
		b.counters[client] = apps
	}
	apps[app] = c.elem
	return c
}

func (b *burstLimiter) removeCounter(c *burstCounter) {
	b.counterLRU.Remove(c.elem)
	apps := b.counters[c.client]
	delete(apps, c.app)
	if len(apps) == 0 {
		delete(b.counters, c.client)
	}
}

// dropClient forgets every counter a client holds. Caller holds b.mu.
func (b *burstLimiter) dropClient(client netip.Prefix) {
	for _, el := range b.counters[client] {
		b.counterLRU.Remove(el)
	}
	delete(b.counters, client)
}
