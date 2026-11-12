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
// touch that lands mid-pass is lost; this asks again every stageRequestEvery
// until root has recorded an outcome for the head: its stamp shows the head
// installed, or its refusal record names it. Armed only with the flag on.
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
}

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
	r.pending[host] = pendingHead{ver: ver, base: base, baseSet: ok, since: r.clock()}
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
	outstanding := false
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
		rt, err := r.get(host)
		if err != nil {
			outstanding = true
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
	}
	if outstanding {
		r.touch()
	}
	return outstanding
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

// armedStageRelay is the relay stageRequester feeds; nil while the rollout
// is not armed, which leaves stageRequester exactly as it was.
var armedStageRelay atomic.Pointer[stageRelay]

// newStageRelay is the relay over root's real records: the registry's stamp
// and the refusal files in the agent's data dir (its bake dir).
func newStageRelay(reg *registry.Registry, dd string) *stageRelay {
	return &stageRelay{pending: map[string]pendingHead{}, get: reg.Get,
		refused: func(host string) (*release.Refusal, error) { return release.ReadRefusal(dd, host) },
		touch:   func() { touchStageMarker(dd) }}
}

// armStageRelay starts the retransmission loop; it ends with ctx.
func armStageRelay(ctx context.Context, reg *registry.Registry, dd string) {
	r := newStageRelay(reg, dd)
	armedStageRelay.Store(r)
	go r.run(ctx, stageRequestEvery)
}

// armRolloutAndRelay arms the scheduler and, only when it armed, the stage
// relay (spec §7.7): a stage touch lost to a running root pass is asked
// again. With CARLOS_SWAP off armedStageRelay stays nil and the stage path is
// byte-for-byte what it was.
func armRolloutAndRelay(ctx context.Context, getenv func(string) string, svc *activator.Service, reg *registry.Registry, dd string,
	sink activator.EventSink, openStore func(context.Context) (release.Store, error)) *rollout.Manager {
	m := armRollout(ctx, getenv, svc, reg, dd, sink, openStore)
	if svc != nil && svc.ReplicaDeployID == nil && !rollout.Enabled(getenv) {
		if book, err := rollout.OpenFailureBook(dd); err == nil {
			svc.ReplicaDeployID = book.ReplicaDeployID
			svc.MarkReplicaRelease, svc.ReplicaReleaseMark = book.MarkReplicaRelease, book.ReplicaReleaseMark
		}
	}
	if m != nil {
		armStageRelay(ctx, reg, dd)
	}
	return m
}
