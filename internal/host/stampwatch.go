package host

import (
	"context"
	"log"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
)

// The early stamp for newly derived names (#1516).
//
// An instance catch-all (`*.patrix.site` on an app) derives one alias row per
// instance on the alias pass, which runs within seconds of the instance's
// route. The row is born with no DNS stamp, and before this nothing looked at
// it until the domains loop's next tick, five minutes and up to a minute of
// jitter away. Until it reads "pointing" the edges file does not publish it,
// and the console reports it as pending-dns. Its record is the parent's
// wildcard, there before the instance was, so the first look nearly always
// says pointing: the whole wait was the timer.
//
// The alias pass now hands those names to domainStampWatch and nudges the
// domains loop, which stamps just them at once (domains.StampHealthHosts),
// then again every stampWatchEvery while any of them is not yet pointing
// with a certificate, for at most stampWatchFor. When a stamp moves, the
// loop nudges the status snapshot and the edges file, so the console and
// the other edges hear in seconds too. A name still unsettled after
// stampWatchFor (its record is missing, or points elsewhere) is left to the
// ordinary tick, as every name was before.

// How often a watched name is stamped again, and for how long.
const (
	stampWatchEvery = 20 * time.Second
	stampWatchFor   = 10 * time.Minute
)

// stampWatch is the set of names waiting for their early stamps. Safe for
// the alias pass to add to while the domains loop reads it.
type stampWatch struct {
	mu    sync.Mutex
	since map[string]time.Time // name -> when it was first watched
	// spent holds the names watched for stampWatchFor without settling. The
	// alias pass reports a never-checked name on every pass, and a name
	// whose checks keep standing down (no edge set) stays never checked, so
	// without this each report would start another watch. A name leaves it
	// when a report no longer holds it: checked by the tick, or gone.
	spent map[string]bool
	last  time.Time // when the loop last stamped them
}

// add watches names from now, and reports whether any was not watched
// already. A name already watched keeps its start, so a name the alias pass
// keeps reporting is not watched for ever, and does not wake the loop again:
// the alias pass runs on every serial bump, and each early stamp reads the
// deployment's edge set.
//
// When whole is true names is a complete alias pass's report, so add also
// forgets the spent names it no longer holds. A pass that failed part way
// reports only some names, and forgetting on it would start the watches
// again.
func (w *stampWatch) add(names []string, whole bool, now time.Time) (added bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.since == nil {
		w.since, w.spent = map[string]time.Time{}, map[string]bool{}
	}
	reported := make(map[string]bool, len(names))
	for _, n := range names {
		k := strings.ToLower(strings.TrimSuffix(n, "."))
		reported[k] = true
		if _, ok := w.since[k]; !ok && !w.spent[k] {
			w.since[k] = now
			added = true
		}
	}
	for k := range w.spent {
		if whole && !reported[k] {
			delete(w.spent, k)
		}
	}
	return added
}

// due answers the names to stamp now, or nil: none watched, or the last
// stamp was less than stampWatchEvery ago and nudged is false. A nudge (a
// name just added) skips the wait, but never stamps twice in one second.
// Names watched longer than stampWatchFor are dropped, and so are not
// answered.
func (w *stampWatch) due(now time.Time, nudged bool) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	for n, at := range w.since {
		if now.Sub(at) >= stampWatchFor {
			delete(w.since, n)
			w.spent[n] = true
		}
	}
	if len(w.since) == 0 {
		return nil
	}
	wait := stampWatchEvery
	if nudged {
		wait = time.Second
	}
	if !w.last.IsZero() && now.Sub(w.last) < wait {
		return nil
	}
	w.last = now
	names := make([]string, 0, len(w.since))
	for n := range w.since {
		names = append(names, n)
	}
	return names
}

// settled stops watching names.
func (w *stampWatch) settled(names []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, n := range names {
		delete(w.since, strings.ToLower(strings.TrimSuffix(n, ".")))
	}
}

// watching reports whether any name is watched, so the loop knows to wake.
func (w *stampWatch) watching() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.since) > 0
}

// domainStampWatch is the box's watch: one agent per process, as with
// aliasClaimCache.
var domainStampWatch stampWatch

// domainsNudge wakes the domains loop for an early stamp. Capacity one and
// every send non-blocking, as statusNudge.
var domainsNudge = make(chan struct{}, 1)

// edgesStampNudge tells the edges file loop a stamp moved (stampsChanged).
var edgesStampNudge = make(chan struct{}, 1)

// watchUnstamped is the alias pass's hand-off: watch the names it reported
// and wake the domains loop. whole is whether the pass was complete.
func watchUnstamped(names []string, whole bool, now time.Time) {
	if domainStampWatch.add(names, whole, now) {
		nudge(domainsNudge)
	}
}

// edgeIPsFor is the edge set for early stamps: the loop's own fold, read at
// most once a minute. The fold lists and reads every box's edges file, and
// an early stamp may run every stampWatchEvery; the set changes when a box
// joins or leaves, which the full tick reads afresh.
func edgeIPsFor(fold func() []string, now func() time.Time) func() []string {
	var (
		mu   sync.Mutex
		at   time.Time
		last []string
	)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		if t := now(); last == nil || t.Sub(at) >= time.Minute {
			if ips := fold(); len(ips) > 0 {
				last, at = ips, t
			} else {
				return ips // unknown: StampHealth stands down; ask again next time
			}
		}
		return last
	}
}

// nudge is a non-blocking send that coalesces.
func nudge(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// earlyStamper is the domains loop's wait between its ticks: the tick's
// timer, and the early stamps for watched names while it runs.
type earlyStamper struct {
	reg   *registry.Registry
	cfg   domains.Config // the loop's, with the edge set read at most once a minute
	fleet bool           // a fleet box: no stamps, as the tick's own (domainsLoop)
	tick  *time.Timer
}

func newEarlyStamper(reg *registry.Registry, cfg domains.Config, fleet bool, first time.Duration) *earlyStamper {
	cfg.EdgeIPs = edgeIPsFor(cfg.EdgeIPs, time.Now)
	return &earlyStamper{reg: reg, cfg: cfg, fleet: fleet, tick: time.NewTimer(first)}
}

// wait returns when the loop's tick is due, then arms the next one five
// minutes and up to a minute of jitter on, as the loop's sleep did.
// Meanwhile it stamps the watched names: at once when the alias pass wakes
// it, then every stampWatchEvery while any is unsettled. A tick that is due
// always goes first: an early stamp can take most of a minute (fresh
// lookups, an edge-set read), so the timer is checked again whenever a wake
// wins the select, and a nudge that loses to it is kept for after the tick.
func (s *earlyStamper) wait(ctx context.Context) {
	defer func() { s.tick.Reset(5*time.Minute + rand.N(time.Minute)) }()
	for !timerFired(s.tick) {
		var every <-chan time.Time
		if !s.fleet && domainStampWatch.watching() {
			every = time.After(stampWatchEvery)
		}
		nudged := false
		select {
		case <-s.tick.C:
			return
		case <-domainsNudge:
			nudged = true
		case <-every:
		}
		if timerFired(s.tick) {
			if nudged {
				nudge(domainsNudge)
			}
			return
		}
		stampWatched(ctx, s.reg, s.cfg, s.fleet, nudged)
	}
}

// timerFired takes a fired timer's tick without waiting.
func timerFired(t *time.Timer) bool {
	select {
	case <-t.C:
		return true
	default:
		return false
	}
}

// stampWatched stamps the watched names now (domains.StampHealthHosts), stops
// watching those that are settled, and tells the status snapshot and the
// edges file when a stamp moved. Inert on a fleet box.
func stampWatched(ctx context.Context, reg *registry.Registry, cfg domains.Config, fleetBox, nudged bool) {
	if fleetBox {
		return
	}
	names := domainStampWatch.due(time.Now(), nudged)
	if len(names) == 0 {
		return
	}
	settled, changed, err := domains.StampHealthHosts(ctx, reg, cfg, names)
	if err != nil {
		log.Printf("agent: domains early stamp: %v", err)
	}
	domainStampWatch.settled(settled)
	if changed { // with an error too: the stamps may have been written
		nudge(edgesStampNudge)
		nudgeStatus()
	}
}
