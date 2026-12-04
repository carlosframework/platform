package host

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rollout"
)

// relayGiveUp is how long the relay asks about one head. Root can fail to
// answer for good (its unit is broken, or the head is one it will never
// stage and never refuse), and without a bound the agent would touch the
// marker every stageRequestEvery for as long as the head stayed on the
// channel, each touch starting a root pass. After an hour it stops and says
// so; the next blocked pass that still finds the head unstaged notes it
// again, which starts a fresh hour (Astra R1 T15).
const relayGiveUp = time.Hour

// stageRelay retransmits the stage request (spec §7.7). carlos-stage.path
// does not act on a change made while carlos-stage.service is running, so a
// touch that lands mid-pass is lost; this asks again until root has recorded
// an outcome for the head: its stamp shows the head installed, or its
// refusal record names it.
//
// Since #1582 it is armed on every box, not only with CARLOS_SWAP, and paces
// each head on its own: first relayFirstWait after the head was noted, then
// each wait twice the last, up to stageRequestEvery, so a touch lost to a
// running pass is asked again a few seconds after the pass ends rather than
// up to fifteen seconds later. Two touches are never closer than
// relayFirstWait whatever the heads, and the old guards stay: heads whose
// waits have grown are asked, together, at most once per stageRequestEvery
// (mayTouch), dropped at root's refusal, and given up on after relayGiveUp.
type stageRelay struct {
	mu      sync.Mutex
	pending map[string]pendingHead // host -> the channel head a pass could not stage
	get     func(host string) (*registry.Route, error)
	// refused reads root's refusal record for a host (release.ReadRefusal
	// over the data dir): nil when there is none.
	refused func(host string) (*release.Refusal, error)
	touch   func()
	// now and logf are the clock and the log line; nil is time.Now and
	// log.Printf. They are seams for the give-up.
	now  func() time.Time
	logf func(format string, args ...any)
	// first, most and gap pace the asking (#1582): a head is first due
	// first after it is noted, each later wait doubles up to most, and two
	// touches are at least gap apart. All zero (a relay built without
	// them) asks for every outstanding head at every tick.
	first, most, gap time.Duration
	lastTouch        time.Time // guarded by mu
}

// The production pacing (newStageRelay) and the loop's tick.
const (
	relayFirstWait = 2 * time.Second
	relayTick      = time.Second
)

func (r *stageRelay) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *stageRelay) log(format string, args ...any) {
	if r.logf != nil {
		r.logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// pendingHead is a head the relay is asking root to stage, with the version
// the host had installed when it was noted (the baseline). Root records an
// outcome for a host by moving its installed Version, so a Version that is
// neither the head nor the baseline means root did something else, and a
// head still worth staging will be noted again by the next blocked pass.
type pendingHead struct {
	ver     string
	base    string
	baseSet bool // false while the row could not be read at note time
	// since is when the relay first noted this head: relayGiveUp counts
	// from it. A head noted again keeps it; a newer head starts its own.
	since time.Time
	// next is when the head is next due to be asked for, and wait the
	// last wait (#1582). A head noted again keeps both, so a loop that
	// notes it every tick cannot hold its asking off.
	next time.Time
	wait time.Duration
}

// installed is the host's installed Version as of now: ok is false when the
// row cannot be read, and a vanished route reads as "".
func (r *stageRelay) installed(host string) (ver string, ok bool) {
	rt, err := r.get(host)
	if err != nil {
		return "", false
	}
	if rt == nil {
		return "", true
	}
	return rt.Version, true
}

// note records the channel head a pass could not stage. A newer head for the
// same host replaces the older one: only the newest is worth asking for. The
// same head noted again only refreshes the baseline, and only when it has
// changed and the row can be read.
func (r *stageRelay) note(host, ver string) {
	base, ok := r.installed(host) // outside the lock: a registry read
	r.mu.Lock()
	defer r.mu.Unlock()
	p, have := r.pending[host]
	if have && p.ver == ver {
		if ok && (!p.baseSet || p.base != base) {
			p.base, p.baseSet = base, true
			r.pending[host] = p
		}
		return
	}
	now := r.clock()
	r.pending[host] = pendingHead{ver: ver, base: base, baseSet: ok, since: now, next: now.Add(r.first), wait: r.first}
}

// tick touches the marker once if any head is still outstanding. A head is
// dropped when root has installed it, when the host's installed Version has
// moved off the baseline (root recorded some outcome, for instance by
// installing a newer head straight from the channel), when root's refusal
// record names it, or when the route is gone. Without the baseline rule a
// head that was overtaken would be asked for every stageRequestEvery, each
// touch starting a root pass, until the route went. A row or a record that
// cannot be read is no outcome, so it keeps the head pending, until
// relayGiveUp has passed since it was first noted: then it is dropped with a
// log line, and a later blocked pass notes it afresh.
func (r *stageRelay) tick() bool {
	r.mu.Lock()
	snap := make(map[string]pendingHead, len(r.pending))
	for h, p := range r.pending {
		snap[h] = p
	}
	r.mu.Unlock()
	now := r.clock()
	outstanding := false
	var due []string // outstanding heads whose wait is over
	for host, p := range snap {
		if waited := r.clock().Sub(p.since); waited >= relayGiveUp {
			r.mu.Lock()
			cur, have := r.pending[host]
			gone := have && cur.ver == p.ver && cur.since.Equal(p.since) // a newer head noted meanwhile stays
			if gone {
				delete(r.pending, host)
			}
			r.mu.Unlock()
			if gone {
				r.log("host: stage relay: giving up on %s for %s after %v: root has neither installed nor refused it; the next blocked pass will ask again", p.ver, host, waited.Round(time.Second))
			}
			continue
		}
		if now.Before(p.next) {
			// Not due: asked recently enough. No outcome is read for it
			// until it is, so a head waiting costs nothing.
			outstanding = true
			continue
		}
		rt, err := r.get(host)
		if err != nil {
			outstanding = true
			due = append(due, host)
			continue
		}
		done := rt == nil || rt.Version == p.ver
		if !done && !p.baseSet {
			// The row was unreadable at note time: this read is the
			// earliest baseline there is.
			r.mu.Lock()
			if cur, ok := r.pending[host]; ok && cur == p {
				cur.base, cur.baseSet = rt.Version, true
				r.pending[host] = cur
			}
			r.mu.Unlock()
		} else if !done {
			done = rt.Version != p.base
		}
		if !done {
			rec, rerr := r.refused(host)
			if rerr != nil {
				outstanding = true
				due = append(due, host)
				continue
			}
			done = rec != nil && rec.Version == p.ver
		}
		if done {
			r.mu.Lock()
			if r.pending[host].ver == p.ver { // a newer head noted meanwhile stays
				delete(r.pending, host)
			}
			r.mu.Unlock()
			continue
		}
		outstanding = true
		due = append(due, host)
	}
	if len(due) > 0 && r.mayTouch(now, due, snap) {
		r.touch()
		r.asked(due, snap, now)
	}
	return outstanding
}

// mayTouch reports whether a touch may go now, and if so counts it. Since
// the last touch, at least gap must have passed, and at least the shortest
// wait among the due heads: one fresh head is asked again after its own
// short wait, while heads root keeps not answering, whose waits have grown
// to stageRequestEvery, start no more than one root pass in that window
// together, as the relay always held them to.
func (r *stageRelay) mayTouch(now time.Time, due []string, snap map[string]pendingHead) bool {
	need := snap[due[0]].wait
	for _, host := range due[1:] {
		need = min(need, snap[host].wait)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.lastTouch.IsZero() && now.Sub(r.lastTouch) < max(r.gap, need) {
		return false
	}
	r.lastTouch = now
	return true
}

// asked moves each due head's next ask on by twice its last wait, up to
// most. A head replaced or dropped since the snapshot is left as it is.
func (r *stageRelay) asked(due []string, snap map[string]pendingHead, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, host := range due {
		cur, ok := r.pending[host]
		if !ok || cur.ver != snap[host].ver || !cur.since.Equal(snap[host].since) {
			continue
		}
		cur.wait = min(2*cur.wait, r.most)
		cur.next = now.Add(cur.wait)
		r.pending[host] = cur
	}
}

// run ticks every interval until ctx ends. It is its own goroutine's body, so
// a slow registry read delays the next retransmission and nothing else.
func (r *stageRelay) run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.tick()
		}
	}
}

// armedStageRelay is the relay stageRequester feeds; nil until the agent
// arms it with its activator (#1582: on every box), and nil in tests that
// do not arm one, which leaves stageRequester exactly as it was.
var armedStageRelay atomic.Pointer[stageRelay]

// newStageRelay is the relay over root's real records: the registry's stamp
// and the refusal files in the agent's data dir (its bake dir).
func newStageRelay(reg *registry.Registry, dd string) *stageRelay {
	return &stageRelay{pending: map[string]pendingHead{}, get: reg.Get,
		refused: func(host string) (*release.Refusal, error) { return release.ReadRefusal(dd, host) },
		touch:   func() { touchStageMarker(dd) },
		first:   relayFirstWait, most: stageRequestEvery, gap: relayFirstWait}
}

// armStageRelay starts the retransmission loop; it ends with ctx.
func armStageRelay(ctx context.Context, reg *registry.Registry, dd string) {
	r := newStageRelay(reg, dd)
	armedStageRelay.Store(r)
	go r.run(ctx, relayTick)
}

// armRolloutAndStageRelay is the agent's arming (runAgent): the scheduler
// through armRolloutAndRelay, then the stage relay, on every box (#1582).
func armRolloutAndStageRelay(ctx context.Context, getenv func(string) string, svc *activator.Service, reg *registry.Registry, dd string,
	sink activator.EventSink, openStore func(context.Context) (release.Store, error)) {
	armRolloutAndRelay(ctx, getenv, svc, reg, dd, sink, openStore)
	armStageRelay(ctx, reg, dd)
}

// armRolloutAndRelay arms the scheduler. The stage relay (spec §7.7), which
// it also armed when the scheduler armed, is armed on every box since #1582
// by armRolloutAndStageRelay, after this; this arms no relay.
func armRolloutAndRelay(ctx context.Context, getenv func(string) string, svc *activator.Service, reg *registry.Registry, dd string,
	sink activator.EventSink, openStore func(context.Context) (release.Store, error)) *rollout.Manager {
	m := armRollout(ctx, getenv, svc, reg, dd, sink, openStore)
	if svc != nil && svc.ReplicaDeployID == nil && !rollout.Enabled(getenv) {
		if book, err := rollout.OpenFailureBook(dd); err == nil {
			svc.ReplicaDeployID = book.ReplicaDeployID
			svc.MarkReplicaRelease, svc.ReplicaReleaseMark = book.MarkReplicaRelease, book.ReplicaReleaseMark
		}
	}
	return m
}
