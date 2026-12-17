package activator

import (
	"container/list"
	"context"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"sync"
	"time"
)

// The holder cache (region HA P1b-2; spec 2026-10-26 §6.6): for a born-HA
// host this box does not hold, which box does, so the edge can forward a
// visitor's request there without an S3 request on every one. A positive
// entry names the holder; a negative one says "not held elsewhere, serve
// here" and exists only to cap the lock reads of a host that keeps
// missing. A suspect one names a holder that did not answer a forward: the
// next request shares one bounded re-read. A released or absent lock can
// use placement; other answers keep refusing until the window expires.
// Every entry carries a generation, handed out with each forward and
// renewed by each change, so outcomes older than the cache are ignored. (How many dials a dead holder costs is bounded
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
	// is suspect. N-HA15 allows one shared lock re-read in this window,
	// in addition to discovery. A still-held answer costs no further
	// reads or dials until expiry.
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
	// drained is every ref whose drained publication this cache has seen
	// (dropRef) and no later publication has cleared (allowRef). No entry
	// naming one is installed, from any path, and a read that names one is
	// not used: §25.4 step 4's acknowledgement retires every hint naming
	// the drained box, including those still in flight (branch review r1,
	// Astra B1.2). Draining boxes are not in it: they stay reachable.
	drained map[string]bool
	// failed is when each holder last failed a forward (#1765,
	// haforward.go). It has its own lock.
	failed unreachableHolders
}

type holderEntry struct {
	host          string
	ref           string    // "" for a negative entry
	suspect       bool      // ref did not answer a forward
	rechecked     bool      // the suspect window has spent its N-HA15 read
	silent        bool      // headers are late; forwarding remains allowed
	silentUntil   time.Time // suppress repeated silence reads within this window
	silentExpires time.Time // last confirmed holder expiry, retained on read errors
	expires       time.Time
	// gen is the entry's generation, new with every put and every answer
	// from ref: a forward's failure counts only under it.
	gen     uint64
	view    *hafresh.View
	attempt string
	kind    edge.ForwardKind
}

// holderFlight is one lock read in flight for a host. stale is set when
// the host's entry is set or dropped while the read runs: the read began
// before that news, so its answer is not cached and its callers look
// again. suspect is the ref of the suspect entry the read replaces: if
// the read fails after a dial failure, callers are refused. Silence alone
// keeps the previous forwarding hint. cached says the answer was cached.
type holderFlight struct {
	done    chan struct{}
	ref     string
	view    *hafresh.View
	suspect string
	// prevView is the lock the replaced suspect entry was read from, kept
	// for a re-read that fails (#1765).
	prevView      *hafresh.View
	silent        bool
	fallbackUntil time.Time
	until         time.Time // nonzero for a re-read within the original suspect window
	refuse        bool
	cached        bool
	stale         bool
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
// nothing. It reports whether the entry was installed: putLocked refuses a
// ref whose drained publication this cache has seen.
func (c *holderCache) set(host, ref string) bool {
	if ref == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.putLocked(host, ref, false, holderPositiveTTL) != nil
}

// learnedHolder is host's live entry when it still names ref as a holder
// to forward to, read from memory only (#1815): not expired, not suspect
// unless only silent (as peek answers it), and ref not drained. gen is the
// entry's generation, for the forward's NoteForward. It does not require
// the generation the learning put: a coalesced waiter's forward that ref
// answered renews the entry, and ref is still the holder.
func (c *holderCache) learnedHolder(host, ref string) (gen uint64, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.holders[host]
	if el == nil || ref == "" || c.drained[ref] {
		return 0, false
	}
	e := el.Value.(*holderEntry)
	if e.ref != ref || !c.clock().Before(e.expires) || e.suspect && !e.silent {
		return 0, false
	}
	return e.gen, true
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

// dropRef forgets every entry naming ref, suspect or not, and refuses ref
// from now until allowRef (§25.4 step 4: ref published drained): no path
// installs an entry naming it, and a lock read in flight, which may have
// read ref's old lease before the drop (a discovery on an empty cache
// included), is not cached or used if it names ref. Negative entries and
// entries naming other boxes stand. A scan, run once per drained
// publication, before the publication's acknowledgement.
func (c *holderCache) dropRef(ref string) {
	if ref == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.drained == nil {
		c.drained = map[string]bool{}
	}
	c.drained[ref] = true
	for _, el := range c.holders {
		if el.Value.(*holderEntry).ref == ref {
			c.removeLocked(el)
		}
	}
	for _, f := range c.flights {
		if f.suspect == ref {
			f.stale = true
		}
	}
}

// isDrained is whether ref published drained (dropRef) and no later
// publication has cleared it.
func (c *holderCache) isDrained(ref string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.drained[ref]
}

// allowRef ends dropRef's refusal of ref: a later publication of ref's
// edges file no longer says drained.
func (c *holderCache) allowRef(ref string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.drained, ref)
}

// putLocked sets host's entry under a new generation and returns it. An
// entry naming a drained ref is not set: host's entry is removed instead,
// and putLocked returns nil.
func (c *holderCache) putLocked(host, ref string, suspect bool, ttl time.Duration) *holderEntry {
	if f := c.flights[host]; f != nil {
		f.stale = true
	}
	if ref != "" && c.drained[ref] {
		if el := c.holders[host]; el != nil {
			c.removeLocked(el)
		}
		return nil
	}
	if c.holders == nil {
		c.holders = map[string]*list.Element{}
	}
	c.seq++
	expires := c.clock().Add(ttl)
	if el := c.holders[host]; el != nil {
		e := el.Value.(*holderEntry)
		if e.ref != ref || suspect {
			e.silentUntil = time.Time{}
		}
		e.silent = false
		e.silentExpires = time.Time{}
		e.ref, e.suspect, e.expires, e.gen = ref, suspect, expires, c.seq
		e.view, e.attempt = nil, ""
		e.rechecked = false
		e.kind = edge.Holder
		c.order.MoveToBack(el)
		return e
	}
	for len(c.holders) >= holderCacheMax {
		c.removeLocked(c.order.Front())
	}
	e := &holderEntry{host: host, ref: ref, suspect: suspect, expires: expires, gen: c.seq}
	c.holders[host] = c.order.PushBack(e)
	return e
}

func (c *holderCache) removeLocked(el *list.Element) {
	delete(c.holders, el.Value.(*holderEntry).host)
	c.order.Remove(el)
}

// resolve answers a request for host: the holder to forward to and the
// generation to report its outcome under, "" to serve here, or refuse
// while the holder is suspect. N-HA15 revalidates a live suspect once;
// other live entries answer at once. A miss is one read at a time: the first caller runs read and every caller meanwhile
// waits for its answer (or its own ctx, answering ""). read names the
// holder ("" for none) and ok false when it could not tell, which caches
// nothing. A read that replaces an expired suspect entry and fails keeps
// the box suspect for another window and refuses its callers; a read
// overtaken by news sends its callers to look again, within twice the
// read's timeout in all.
type holderRead struct {
	Ref  string
	View *hafresh.View
	Err  error
}
type holderResolution struct {
	Ref    string
	Refuse bool
	Gen    uint64
	View   *hafresh.View
}

// peek is host's live entry as resolve would answer it, without reading
// or joining a read: hit false when there is none (or only an expired
// one, which is left for resolve to handle).
func (c *holderCache) peek(host string) (_ holderResolution, hit bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.holders[host]
	if el == nil {
		return holderResolution{}, false
	}
	e := el.Value.(*holderEntry)
	if !c.clock().Before(e.expires) {
		return holderResolution{}, false
	}
	if e.suspect && !e.silent {
		return holderResolution{Refuse: true}, true
	}
	return holderResolution{Ref: e.ref, Gen: e.gen, View: e.view}, true
}

func (c *holderCache) resolve(ctx context.Context, host string, read func() holderRead) holderResolution {
	deadline := time.Now().Add(2 * holderReadTimeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return holderResolution{}
		}
		c.mu.Lock()
		suspect := ""
		silent := false
		var prevView *hafresh.View
		var until, fallbackUntil time.Time
		if el := c.holders[host]; el != nil {
			e := el.Value.(*holderEntry)
			if c.clock().Before(e.expires) {
				if !e.suspect || e.rechecked && !(e.silent && c.flights[host] != nil) {
					r := holderResolution{Ref: e.ref, Refuse: e.suspect && !e.silent, Gen: e.gen, View: e.view}
					c.mu.Unlock()
					if r.Refuse {
						return holderResolution{Refuse: true, View: r.View}
					}
					return r
				}
				if c.flights[host] == nil && len(c.flights) >= holderCacheMax {
					// Keep the suspect entry when no read can be admitted.
					r := holderResolution{Ref: e.ref, Gen: e.gen, View: e.view, Refuse: !e.silent}
					c.mu.Unlock()
					return r
				}
				until = e.expires
			}
			if e.suspect {
				suspect = e.ref
				silent = e.silent
				fallbackUntil = e.silentExpires
				prevView = e.view
			}
			// Keep the forwarding hint available to memory-only callers while
			// ordinary requests join the bounded re-read.
			if silent && !until.IsZero() {
				e.rechecked = true
			} else {
				c.removeLocked(el)
			}
		}
		f := c.flights[host]
		if f == nil {
			// Bound detached reads as well as completed observations.
			if len(c.flights) >= holderCacheMax {
				c.mu.Unlock()
				return holderResolution{}
			}
			f = &holderFlight{done: make(chan struct{}), suspect: suspect, prevView: prevView, silent: silent, until: until, fallbackUntil: fallbackUntil}
			if c.flights == nil {
				c.flights = map[string]*holderFlight{}
			}
			c.flights[host] = f
			go c.runRead(host, f, read)
		}
		c.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
			return holderResolution{}
		}
		if f.refuse {
			return holderResolution{Refuse: true, View: f.view}
		}
		if f.cached || f.stale {
			continue
		}
		return holderResolution{Ref: f.ref, View: f.view}
	}
	return holderResolution{}
}

func (c *holderCache) runRead(host string, f *holderFlight, read func() holderRead) {
	r := read()
	c.mu.Lock()
	delete(c.flights, host)
	switch {
	case f.stale:
	case r.Err == nil && r.Ref != "" && c.drained[r.Ref]:
		// The read began before ref's drained publication was folded here
		// and read its old lease: neither cached nor used. Its callers
		// look again (Astra B1.2).
		f.stale = true
		if el := c.holders[host]; el != nil && el.Value.(*holderEntry).ref == r.Ref {
			c.removeLocked(el)
		}
	case f.silent && (r.Err != nil || r.View == nil):
		// An unreadable lock supplies no new evidence about the holder.
		if c.clock().Before(f.fallbackUntil) {
			if e := c.putLocked(host, f.suspect, false, f.fallbackUntil.Sub(c.clock())); e != nil {
				e.silentUntil = f.until
				f.cached = true
			}
		} else if el := c.holders[host]; el != nil {
			c.removeLocked(el)
		}
	case !f.silent && !f.until.IsZero() && !(r.Err == nil && r.View != nil && (r.View.Absent || r.View.Lock.Release != nil)):
		// N-HA15: only a release or absence ends backoff early. Keep the
		// original deadline, including on read errors and live owners.
		if e := c.putLocked(host, f.suspect, true, f.until.Sub(c.clock())); e != nil {
			e.rechecked = true
			// The lock this re-read found still held, or the one the entry
			// had when the read failed, for the `fast` takeover of a
			// terminated holder (#1765, haforward.go).
			e.view = f.prevView
			if r.Err == nil {
				e.view = r.View
			}
		}
		f.refuse = true
	case r.Err == nil && r.View != nil:
		ttl := holderNegativeTTL
		if r.Ref != "" {
			ttl = holderPositiveTTL
		}
		if e := c.putLocked(host, r.Ref, false, ttl); e != nil {
			e.view = r.View
			if f.silent && r.Ref == f.suspect {
				e.silentUntil = f.until
			}
		}
		f.cached = true
	case f.suspect != "":
		if e := c.putLocked(host, f.suspect, true, holderSuspectTTL); e != nil {
			e.rechecked = true
			e.view = f.prevView
		}
		f.refuse = true
	}
	f.ref, f.view = r.Ref, r.View
	if f.refuse && r.Err != nil {
		f.view = f.prevView
	}
	c.mu.Unlock()
	close(f.done)
}

// placement correlates a hint without changing the observation's deadline.
// A subsequent request always decides again, regardless of this attempt tag.
func (c *holderCache) placement(host, ref string, kind edge.ForwardKind, gen uint64) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.holders[host]
	if el == nil {
		return 0
	}
	e := el.Value.(*holderEntry)
	if e.ref != "" || (e.gen != gen && (e.attempt != ref || e.kind != kind)) || !c.clock().Before(e.expires) {
		return 0
	}
	if e.attempt != ref || e.kind != kind {
		c.seq++
		e.gen = c.seq
	}
	e.attempt, e.kind = ref, kind
	return e.gen
}

// hintResult records reachability under the peer epoch, independently of the
// negative observation's lifetime. Holder-cache changes still require the
// original host generation; a newer positive holder supersedes the hint.
func (c *holderCache) hintResult(host, self string, res edge.ForwardResult, accepted func()) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.holders[host]
	if el != nil && el.Value.(*holderEntry).ref != "" {
		return false
	}
	accepted()
	if el == nil {
		return false
	}
	e := el.Value.(*holderEntry)
	if res.Gen == 0 || e.gen != res.Gen || e.ref != "" || e.attempt != res.Ref || e.kind != res.Kind || !c.clock().Before(e.expires) {
		return false
	}
	if res.Holder != "" && res.Holder != holderNone {
		if res.Holder == self {
			c.removeLocked(el)
		} else {
			c.putLocked(host, res.Holder, false, holderPositiveTTL)
		}
	} else if res.Outcome == edge.ForwardDone && (res.Status == 101 || res.Status >= 200 && res.Status < 400) && res.Holder != holderNone {
		c.seq++
		e.gen = c.seq
	}
	return true
}

// holderResult retains P1b-2 outcomes while rejecting superseded generations.
func (c *holderCache) holderResult(host, self string, res edge.ForwardResult, accepted func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.holders[host]
	if res.Gen != 0 && (el == nil || el.Value.(*holderEntry).gen != res.Gen) {
		// P1b-2 lets a still-outstanding answer clear this same true holder's
		// suspicion. A newer holder, negative observation or acquire stands.
		if el == nil {
			// An answer from the true holder also wins while its expired
			// suspect entry is absent during revalidation. A local acquire
			// marks that flight stale and must still win over this answer.
			f := c.flights[host]
			if f == nil || f.suspect != res.Ref || f.stale || res.Outcome != edge.ForwardDone || (res.Holder == "" && res.Status == 0) {
				return
			}
		} else {
			e := el.Value.(*holderEntry)
			if !e.suspect || e.ref != res.Ref || res.Outcome != edge.ForwardDone || (res.Holder == "" && res.Status == 0) {
				return
			}
		}
	}
	accepted()
	drop := func() {
		if el := c.holders[host]; el != nil {
			c.removeLocked(el)
		}
		if f := c.flights[host]; f != nil {
			f.stale = true
		}
	}
	switch {
	case res.Outcome == edge.ForwardNotInView:
		drop()
	case res.Outcome == edge.ForwardUnreachable || res.Outcome == edge.ForwardSilent:
		if el != nil && res.Gen != 0 {
			e := el.Value.(*holderEntry)
			if res.Outcome == edge.ForwardSilent && c.clock().Before(e.silentUntil) {
				return
			}
			if e.ref != "" && (!e.suspect || e.silent && res.Outcome == edge.ForwardUnreachable) {
				expires, view := e.expires, e.view
				c.putLocked(host, e.ref, true, holderSuspectTTL)
				e.view = view
				if res.Outcome == edge.ForwardSilent {
					e.silentExpires = expires
					e.silent = true
					e.silentUntil = e.expires
				}
			}
		}
	case res.Holder == holderNone:
		drop()
	case res.Holder != "":
		if res.Holder == self {
			drop()
		} else {
			c.putLocked(host, res.Holder, false, holderPositiveTTL)
		}
	case res.Status == 503:
		drop()
	case res.Status != 0 && res.Ref != "":
		if el != nil {
			e := el.Value.(*holderEntry)
			if e.suspect {
				c.putLocked(host, res.Ref, false, holderPositiveTTL)
			} else if e.ref == res.Ref {
				c.seq++
				e.gen = c.seq
			}
		} else if f := c.flights[host]; f != nil && f.suspect == res.Ref && !f.stale {
			c.putLocked(host, res.Ref, false, holderPositiveTTL)
		}
	}
}

// nameRefusalCurrent reports whether res, a name refusal for host, is about
// host's entry as it stands, and the generation to note it under: for a
// holder, the entry names res.Ref under res.Gen; for a placement or
// recovery, the entry is that attempt's hint under res.Gen. A handover's
// second attempt carries no generation (Gen 0): its refusal counts for the
// entry that names its box, which the first attempt's answer set.
func (c *holderCache) nameRefusalCurrent(host string, res edge.ForwardResult) (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.holders[host]
	if el == nil {
		return 0, false
	}
	e := el.Value.(*holderEntry)
	if !c.clock().Before(e.expires) {
		return 0, false
	}
	if res.Kind == edge.Holder {
		if e.ref == res.Ref && (res.Gen == 0 || res.Gen == e.gen) {
			return e.gen, true
		}
		return 0, false
	}
	if e.ref == "" && e.attempt == res.Ref && e.kind == res.Kind && res.Gen != 0 && res.Gen == e.gen {
		return e.gen, true
	}
	return 0, false
}
