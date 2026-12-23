package edge

import (
	"context"
	"log"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/edgesfile"
)

const (
	maxQueuePerBox    = 64
	maxQueuePerEdge   = 128
	maxQueuePerClient = 16
	maxQueueCrawlers  = maxQueuePerBox / 4 // all crawler-lane reads together
	queueLifetime     = 8 * time.Second
	queueAcquisition  = 20 * time.Second
)

func queueDisabledFromEnv() bool {
	switch os.Getenv("CARLOS_BACKHAUL_QUEUE") {
	case "", "on":
		return false
	case "off":
		return true
	default:
		log.Print("edge: invalid CARLOS_BACKHAUL_QUEUE. Use on or off. Queueing remains on.")
		return false
	}
}

// Mark large requests before stripping incoming fields. Their original
// storage can remain reachable for the lifetime of the handler.
type oversizedRead struct{}

func smallRead(r *http.Request) bool {
	size := len(r.RequestURI) + len(r.Host)
	fields := 0
	for k, vv := range r.Header {
		for _, v := range vv {
			size += len(k) + len(v)
			fields++
			if fields > 100 || size > 16<<10 {
				return false
			}
		}
	}
	return size <= 16<<10
}

func queueableRead(r *http.Request) bool {
	if (r.Method != "GET" && r.Method != "HEAD") || r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(r.Trailer) != 0 || r.Header.Get("Expect") != "" || r.Header.Get("Upgrade") != "" || isUpgradeRequest(r) {
		return false
	}
	if r.ProtoMajor == 2 && r.Header.Get("Content-Length") != "" {
		return false
	}
	ctx := r.Context()
	_, door := doorCallerFrom(ctx)
	return !door && !fromTunnel(ctx) && !markedRequest(r) && ctx.Value(oversizedRead{}) == nil && smallRead(r)
}

type queueResult int

const (
	_ queueResult = iota // zero is a grant
	queueFull
	queueShare // over a share or the crawler lane, already counted: a 429
	queueExpired
	queueCancelled
	queueStopped
)

type queueGrant struct {
	release func()
	cutoff  time.Time
	result  queueResult
}

type readTicket struct {
	visitor hopVisitor
	wake    chan struct{}
	since   time.Time
}

type queueStats struct {
	episodes, peak, granted, full, share, expired, cancelled, stopped int
	longest                                                           time.Duration
}

func (s queueStats) report(box string) {
	if !controlname.ValidLabel(box) {
		box = "(other)"
	}
	log.Printf("edge: forward queue to %s: episodes=%d peak=%d longest=%s granted=%d full=%d share=%d expired=%d cancelled=%d stopped=%d", box, s.episodes, s.peak, s.longest.Round(time.Millisecond), s.granted, s.full, s.share, s.expired, s.cancelled, s.stopped)
}

// One per request pool. The queue lock orders waiters. It may take the
// pool lock to try admission. Release drops the pool lock before waking
// the head. No goroutine or outbound connection belongs to a ticket.
type readQueue struct {
	mu          sync.Mutex
	waiting     []*readTicket
	until       time.Time
	cooling     bool
	reportAfter time.Time
	stats       queueStats
}

// Keep counts through empty queues and cooldowns. Only a new episode
// can roll the interval. Closing the edge flushes a final partial minute.
// Take snapshots under the queue lock, but log after dropping it, so a
// blocked log cannot hold up the reads that wait.
func (q *readQueue) takeStats() queueStats {
	stats := q.stats
	q.stats = queueStats{}
	q.reportAfter = time.Time{}
	return stats
}

func (e *Edge) flushQueueStats() {
	e.backhaulShares.Range(func(key, value any) bool {
		q := &value.(*poolShares).queue
		q.mu.Lock()
		stats := q.takeStats()
		q.mu.Unlock()
		if stats != (queueStats{}) {
			stats.report(key.(string))
		}
		return true
	})
}

func (q *readQueue) notify() {
	if len(q.waiting) > 0 {
		select {
		case q.waiting[0].wake <- struct{}{}:
		default:
		}
	}
}

func (q *readQueue) returned(held, limit int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if held < limit-held {
		q.cooling = false
	}
	q.notify()
}

// The queue has no independent service rate. Each slot release wakes
// the head, which hands on the wake so a batch of releases can be used
// in full even if their signals coalesced.
func (e *Edge) reserveRead(ctx context.Context, box string, visitor hopVisitor, alternative func() bool) queueGrant {
	q := &e.requestPool().forBox(box).queue
	q.mu.Lock()
	if len(q.waiting) == 0 {
		rel, ok, shed, report := e.tryPoolSlot(e.requestPool(), box, visitor)
		if ok || shed {
			q.mu.Unlock()
			report()
			if shed {
				return queueGrant{result: queueShare}
			}
			return queueGrant{release: rel}
		}
	}
	if alternative != nil && alternative() {
		q.mu.Unlock()
		// This request bypasses the queue, even if it already has a
		// backlog. Try normal admission in case capacity has returned.
		rel, ok, shed := e.backhaulAcquire(box, visitor)
		if shed {
			return queueGrant{result: queueShare}
		}
		if ok {
			return queueGrant{release: rel}
		}
		return queueGrant{result: queueFull}
	}
	now := time.Now()
	if q.cooling || len(q.waiting) >= maxQueuePerBox || len(q.waiting) > 0 && !now.Before(q.until) {
		q.stats.full++
		q.mu.Unlock()
		return queueGrant{result: queueFull}
	}
	if e.backhaulMode() == RateEnforce && visitor.key != "" {
		n := 0
		for _, w := range q.waiting {
			if w.visitor.key == visitor.key {
				n++
			}
		}
		if n >= maxQueuePerClient {
			q.stats.share++
			q.mu.Unlock()
			e.backhaulShed.record(box, false, overShare)
			return queueGrant{result: queueShare}
		}
	}
	// Without this, crawlers waiting on a full pool could hold every place
	// and leave browsers the 503.
	if e.crawlerLane == RateEnforce && visitor.lane {
		n := 0
		for _, w := range q.waiting {
			if w.visitor.lane {
				n++
			}
		}
		if n >= maxQueueCrawlers {
			q.stats.share++
			q.mu.Unlock()
			e.backhaulShed.record(box, false, overLane)
			return queueGrant{result: queueShare}
		}
	}
	if e.queueWaiting.Add(1) > maxQueuePerEdge {
		e.queueWaiting.Add(-1)
		q.stats.full++
		q.mu.Unlock()
		return queueGrant{result: queueFull}
	}
	var previous queueStats
	if len(q.waiting) == 0 {
		if !q.reportAfter.IsZero() && !now.Before(q.reportAfter) {
			previous = q.takeStats()
		}
		if q.reportAfter.IsZero() {
			q.reportAfter = now.Add(time.Minute)
		}
		q.stats.episodes++
		window := queueLifetime
		if e.queueWindow > 0 {
			window = e.queueWindow
		}
		q.until = now.Add(window)
	}
	t := &readTicket{visitor: visitor, since: now, wake: make(chan struct{}, 1)}
	q.waiting = append(q.waiting, t)
	q.stats.peak = max(q.stats.peak, len(q.waiting))
	deadline := q.until
	q.mu.Unlock()
	if previous.episodes > 0 {
		previous.report(box)
	}
	if e.queueEntered != nil {
		e.queueEntered()
	}
	return e.waitRead(ctx, box, q, t, deadline)
}

func (e *Edge) waitRead(ctx context.Context, box string, q *readQueue, t *readTicket, deadline time.Time) queueGrant {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	shutdown, drain := e.shutdownBegun(), e.conns.drainSignal()
	for {
		q.mu.Lock()
		var g queueGrant
		report := func() {}
		switch {
		case ctx.Err() != nil:
			g.result = queueCancelled
			q.stats.cancelled++
		case stopped(shutdown) || stopped(drain):
			g.result = queueStopped
			q.stats.stopped++
		case !time.Now().Before(deadline):
			g.result = queueExpired
			q.stats.expired++
			q.cooling = true
		default:
			if q.waiting[0] == t {
				rel, ok, shed, over := e.tryPoolSlot(e.requestPool(), box, t.visitor)
				report = over
				if ok {
					g.release = rel
					g.cutoff = t.since.Add(queueAcquisition)
					q.stats.granted++
					break
				}
				if shed {
					g.result = queueShare
					q.stats.share++
					break
				}
			}
			q.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-shutdown:
			case <-drain:
			case <-timer.C:
			case <-t.wake:
			}
			continue
		}
		i := slices.Index(q.waiting, t)
		q.waiting = slices.Delete(q.waiting, i, i+1)
		e.queueWaiting.Add(-1)
		q.stats.longest = max(q.stats.longest, time.Since(t.since))
		if len(q.waiting) == 0 {
			q.waiting = nil
		} else if i == 0 {
			q.notify()
		}
		q.mu.Unlock()
		report()
		return g
	}
}

// Both forms of connection drain stop waiting reads, even when a hub
// keeps accepting new connections. EndConnectionDrain resets the signal.
func (d *connDrain) drainSignal() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.queueStop == nil {
		d.queueStop = make(chan struct{})
		if d.draining.Load() {
			close(d.queueStop)
		}
	}
	return d.queueStop
}

func (d *connDrain) startDraining() {
	if !d.draining.Swap(true) && d.queueStop != nil {
		close(d.queueStop)
	}
}

// A queued read gets a single acquisition budget, including any follow.
// Never put a reservation on the context: a second hop needs its own slot.
type queueCutoffKey struct{}

func (e *Edge) admitRead(w http.ResponseWriter, r *http.Request, host, dial, box string, owner backhaulOwner, key []byte) (*http.Request, []byte, func(), bool) {
	alternative := func() bool {
		_, _, ok := e.homes.Load().backhaulAlternative(host, box, owner, time.Now())
		return ok
	}
	g := e.reserveRead(r.Context(), box, e.backhaulVisitor(r), alternative)
	switch g.result {
	case queueCancelled:
		return r, nil, nil, false
	case queueStopped:
		AdmissionUnavailableResponse(w, r)
		return r, nil, nil, false
	case queueFull, queueExpired, queueShare:
		e.refuseRead(w, dial, box, g.result == queueShare)
		return r, nil, nil, false
	}
	if g.cutoff.IsZero() {
		return r, key, g.release, true
	}
	// No outbound stream, signature or body copy existed while waiting.
	fresh := e.queuedKey(r, host, dial, box, owner)
	if r.Context().Err() == nil && len(fresh) != 0 && !e.conns.draining.Load() &&
		!stopped(e.shutdownBegun()) && time.Now().Before(g.cutoff) {
		return r.WithContext(context.WithValue(r.Context(), queueCutoffKey{}, g.cutoff)), fresh, g.release, true
	}
	g.release()
	if r.Context().Err() == nil {
		AdmissionUnavailableResponse(w, r)
	}
	return r, nil, nil, false
}

// A map refresh can change authority or placement while queued. Reject a
// changed winner. A matching local prefix alone says nothing about
// ownership: a remote exact name can still outrank the front's alias.
// Use the same verdict as serveNameOwner before comparing destinations.
func (e *Edge) queuedKey(r *http.Request, host, dial, box string, owner backhaulOwner) []byte {
	m := e.homes.Load()
	if m == nil {
		return nil
	}
	sel := e.selectUpstream(r, host, r.URL.Path)
	if sel.Remote != nil {
		return nil
	}
	resolved := m.resolveName(host, nil, false)
	if sel.OK {
		var verdict ownerVerdict
		verdict, resolved = e.nameOwnerVerdict(host, sel, false, false)
		if verdict != ownerElsewhere {
			return nil
		}
	}
	if resolved.State != edgesfile.NameDialable || !owner.matches(backhaulOwnerOf(resolved.Authority)) {
		return nil
	}
	addr, ref := e.backhaulTarget(host, resolved.Serving.Dial, resolved.Serving.Box, owner)
	if addr != dial || ref != box || e.backhaulHolders.isDrained(box) {
		return nil
	}
	return signingKey(m.meshKeys())
}
