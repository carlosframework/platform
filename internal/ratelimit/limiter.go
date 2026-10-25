package ratelimit

import (
	"net/netip"
	"sync"
	"time"
)

// Decision is the limiter's verdict on one request.
type Decision int

const (
	// Allow lets the request through.
	Allow Decision = iota
	// Shed refuses a client that already holds its share of a busy instance.
	Shed
	// OverCeiling refuses a client whose backstop bucket is empty.
	OverCeiling
)

func (d Decision) String() string {
	switch d {
	case Allow:
		return "Allow"
	case Shed:
		return "Shed"
	case OverCeiling:
		return "OverCeiling"
	}
	return "Decision(?)"
}

// nano is one token in the bucket's unit. Counting billionths of a token
// against nanoseconds makes a refill of rate tokens a second exactly rate
// units a nanosecond, so the bucket is integer arithmetic with no rounding.
const nano = int64(time.Second)

// key is one client's allowance under one rule of one host. A path rule's
// requests count against its own key, so heavy API use leaves the client's
// base allowance alone. The rule is named by its prefix, not its place in
// Effective.Paths, so adding or removing another rule never moves live
// tokens or held slots between prefixes.
type key struct {
	host   string
	rule   string // the path rule's prefix, "" for the base rule
	client netip.Prefix
}

type entry struct {
	k       key
	tokens  int64 // in billionths of a token
	last    int64 // ns since Limiter.epoch of the last refill
	fullAt  int64 // when the bucket is full again; from then on the entry says nothing a fresh one would not
	holders int   // slots held now; an entry with holders is never evicted

	prev, next *entry // links in the idle list, set only while holders == 0
}

// Limiter decides, per request, whether an instance's edge lets it through:
// a token bucket per client that always applies (the backstop), and a share
// of the instance's in-flight slots per client that applies only while the
// instance is busy. One mutex covers everything; the work under it is a map
// lookup and a little arithmetic.
//
// Memory is bounded by maxKeys tracked entries. Entries with no slots held
// are evicted to make room, those whose buckets have refilled first, then the
// least recently used. An entry holding slots is never evicted. When every
// entry holds slots, a new client is let through untracked rather than
// refused for want of memory.
type Limiter struct {
	now     func() time.Time
	epoch   time.Time
	maxKeys int

	mu       sync.Mutex
	entries  map[key]*entry
	inflight map[string]int // per host; a host with none has no entry
	idle     entry          // sentinel of a circular list of zero-holder entries, least recently used first
}

// NewLimiter returns a Limiter that reads the time from now and tracks at
// most maxKeys (host, rule, client) entries.
func NewLimiter(now func() time.Time, maxKeys int) *Limiter {
	l := &Limiter{
		now:      now,
		epoch:    now(),
		maxKeys:  max(maxKeys, 1),
		entries:  map[key]*entry{},
		inflight: map[string]int{},
	}
	l.idle.prev, l.idle.next = &l.idle, &l.idle
	return l
}

// Ticket is a slot an admitted request holds until it is answered.
type Ticket struct {
	l    *Limiter
	e    *entry
	done bool // guarded by l.mu
}

// noSlot is the Ticket for a request let through without a slot: one
// judged with holdSlot false, or a client admitted untracked.
var noSlot = &Ticket{}

// Release gives the slot back. Only the first call counts; calling it on a
// nil Ticket or on one that holds no slot does nothing.
func (t *Ticket) Release() {
	if t == nil || t.l == nil {
		return
	}
	l := t.l
	l.mu.Lock()
	if !t.done {
		t.done = true
		e := t.e
		e.holders--
		if e.holders == 0 {
			l.pushIdle(e)
		}
		if n := l.inflight[e.k.host] - 1; n > 0 {
			l.inflight[e.k.host] = n
		} else {
			delete(l.inflight, e.k.host)
		}
	}
	l.mu.Unlock()
}

// Admit decides one request. holdSlot false judges without taking a slot.
// On Shed/OverCeiling the returned Ticket is nil unless observe is true, in which
// case the request is let through and the Ticket holds a slot like Allow.
//
// The order is fixed: a backstop token is taken first, so a request that is
// then shed has still spent one. retryAfter is zero on Allow and at least a
// second otherwise. A rule field of zero or less turns that check off, so a
// zero Effective refuses nothing.
func (l *Limiter) Admit(host string, eff Effective, client netip.Prefix, path string, holdSlot, observe bool) (t *Ticket, d Decision, retryAfter time.Duration) {
	prefix, rule := eff.RuleFor(path)
	k := key{host: host, rule: prefix, client: client}
	now := int64(l.now().Sub(l.epoch))

	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[k]
	if e == nil {
		if len(l.entries) >= l.maxKeys && !l.evict(now) {
			return noSlot, Allow, 0
		}
		e = &entry{k: k, tokens: int64(min(max(rule.Burst, 0), MaxValue)) * nano, last: now, fullAt: now}
		l.entries[k] = e
		l.pushIdle(e)
	}

	if ok, wait := e.spend(now, rule.Rate, rule.Burst); !ok {
		d, retryAfter = OverCeiling, roundUpSeconds(wait)
	} else if eff.BusyAt > 0 && rule.ClientShare > 0 &&
		l.inflight[host] >= eff.BusyAt && e.holders >= rule.ClientShare {
		d, retryAfter = Shed, time.Second
	}
	if d != Allow && !observe {
		l.touch(e)
		return nil, d, retryAfter
	}
	if !holdSlot {
		l.touch(e)
		return noSlot, d, retryAfter
	}
	if e.holders == 0 {
		l.unlinkIdle(e)
	}
	e.holders++
	l.inflight[host]++
	return &Ticket{l: l, e: e}, d, retryAfter
}

// InFlight is the number of slots held for host.
func (l *Limiter) InFlight(host string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inflight[host]
}

// spend refills the bucket to now and takes one token. With none to take it
// reports how long until there is one. A rate or burst of zero or less means
// no backstop.
func (e *entry) spend(now int64, rate, burst int) (ok bool, wait time.Duration) {
	if rate <= 0 || burst <= 0 {
		e.fullAt = now
		return true, 0
	}
	// Clamped to MaxValue as Validate does, so capacity and r*elapsed below
	// stay far inside int64 whatever a caller passes.
	r, capacity := int64(min(rate, MaxValue)), int64(min(burst, MaxValue))*nano
	e.tokens = min(e.tokens, capacity) // burst may have been lowered since
	// now was read before the lock, so it can trail e.last by a little; the
	// bucket then simply does not refill.
	if elapsed := now - e.last; elapsed > 0 {
		if elapsed >= ceilDiv(capacity-e.tokens, r) {
			e.tokens = capacity
		} else {
			e.tokens += r * elapsed
		}
		e.last = now
	}
	if e.tokens >= nano {
		e.tokens -= nano
		ok = true
	} else {
		wait = time.Duration(ceilDiv(nano-e.tokens, r))
	}
	e.fullAt = e.last + ceilDiv(capacity-e.tokens, r)
	return ok, wait
}

// evict makes room for one more entry and reports whether it did. It drops
// every idle entry whose bucket has refilled, which changes no answer, and
// then the least recently used idle entries until an eighth of the map is
// free. Freeing a batch spreads the cost of the sweep over many inserts. The
// sweep walks only the idle list, so a map full of holders costs nothing.
func (l *Limiter) evict(now int64) bool {
	for e := l.idle.next; e != &l.idle; {
		next := e.next
		if now >= e.fullAt {
			l.drop(e)
		}
		e = next
	}
	low := l.maxKeys - max(1, l.maxKeys/8)
	for len(l.entries) > low && l.idle.next != &l.idle {
		l.drop(l.idle.next)
	}
	return len(l.entries) < l.maxKeys
}

func (l *Limiter) drop(e *entry) {
	l.unlinkIdle(e)
	delete(l.entries, e.k)
}

// touch marks an idle entry as just used.
func (l *Limiter) touch(e *entry) {
	if e.holders == 0 {
		l.unlinkIdle(e)
		l.pushIdle(e)
	}
}

func (l *Limiter) pushIdle(e *entry) {
	e.prev, e.next = l.idle.prev, &l.idle
	l.idle.prev.next = e
	l.idle.prev = e
}

func (l *Limiter) unlinkIdle(e *entry) {
	e.prev.next = e.next
	e.next.prev = e.prev
	e.prev, e.next = nil, nil
}

// ceilDiv is a/b rounded up, for a >= 0 and b > 0; zero for a <= 0.
func ceilDiv(a, b int64) int64 {
	if a <= 0 {
		return 0
	}
	return (a + b - 1) / b
}

// roundUpSeconds rounds a wait up to whole seconds, at least one, since
// Retry-After carries whole seconds and a client told 0 retries at once.
func roundUpSeconds(wait time.Duration) time.Duration {
	return max((wait+time.Second-1)/time.Second, 1) * time.Second
}
