package host

import (
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
)

// assetAuthority holds the box's two authority clocks (edge asset cache
// design §4.2, "The invariant").
//
//   - The records confirmed time, per app ("<acct>/<app>"): the start time of
//     the last reconcile pass that read the app's records completely and
//     applied them (provision.ReconcileReport).
//   - The domain confirmed time, for the whole box: the start time of the
//     last ReconcileAliases pass that was complete (domains.AliasReport).
//
// A host's authority time is the older of the two for its app. It is the `at`
// a home publishes in its edges file, and every edge serves a host's cached
// assets only while that time is within the last hour. A time that is too
// new lets a stale generation or owner be served fleet-wide, so the clocks
// only ever move forward, only on a complete pass, and only to that pass's
// start: a record or claim written while the pass ran may not have been
// seen. Publishing never moves them. A restarted process starts with both
// empty, so nothing is caught until the first complete convergence.
//
// Any new input a future change adds to the catch decision must bring its
// own completeness report into this minimum.
type assetAuthority struct {
	// now is the clock pass start times are read from (time.Now in the
	// agent; a fake clock in tests).
	now func() time.Time

	mu       sync.Mutex
	records  map[string]time.Time
	domain   time.Time
	domainOK bool
	// known counts the clocks that have gone from unknown to known. The
	// edges file loop runs a pass when it moves, so a host that becomes
	// publishable after a restart is published within seconds, not at the
	// five-minute timer.
	known uint64
	// seq moves at the start and at the end of every records and alias
	// pass, and inflight counts the passes running now. A decision that
	// reads several registry tables (routes, paths, aliases) is consistent
	// only when no pass was running when it began and seq has not moved by
	// the time it finished (settled): the passes write those tables one
	// statement at a time, so a read that overlaps one can join a target
	// from after it with a path set from before it, a combination neither
	// the pass's start nor its end allowed.
	seq      uint64
	inflight int
}

func newAssetAuthority(now func() time.Time) *assetAuthority {
	if now == nil {
		now = time.Now
	}
	return &assetAuthority{now: now, records: map[string]time.Time{}}
}

// boxAssetAuthority is this process's authority: one agent per process, and
// the reconcile passes, both alias legs and the edges file writer must all
// read and write the same clocks (aliasClaimCache's reason).
var boxAssetAuthority = newAssetAuthority(time.Now)

// passBegin marks a records or alias pass as running and returns its start
// time, read once before the pass reads anything. Every passBegin is paired
// with a passEnd after the pass's last registry write and its report.
func (a *assetAuthority) passBegin() time.Time {
	a.mu.Lock()
	a.seq++
	a.inflight++
	a.mu.Unlock()
	return a.now()
}

// passEnd marks the pass passBegin started as finished.
func (a *assetAuthority) passEnd() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seq++
	a.inflight--
}

// recordsPass records a reconcile pass that started at start. Each app the
// report names complete has its records confirmed time moved to start; every
// other app keeps the time it had. A pass that failed reports nothing.
func (a *assetAuthority) recordsPass(start time.Time, rep provision.ReconcileReport) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, ok := range rep.Complete {
		if !ok {
			continue
		}
		prev, had := a.records[id]
		if !had {
			a.known++
		}
		if !had || start.After(prev) {
			a.records[id] = start
		}
	}
}

// aliasPass records a ReconcileAliases pass that started at start. Only a
// complete pass moves the domain confirmed time.
func (a *assetAuthority) aliasPass(start time.Time, rep domains.AliasReport) {
	if !rep.Complete {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.domainOK {
		a.known++
	}
	if !a.domainOK || start.After(a.domain) {
		a.domain, a.domainOK = start, true
	}
}

// hostAt is the authority time of a host owned by acct/app: the older of the
// app's records confirmed time and the box's domain confirmed time. False
// until both are known.
func (a *assetAuthority) hostAt(acct, app string) (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.records[acct+"/"+app]
	if !ok || !a.domainOK {
		return time.Time{}, false
	}
	if a.domain.Before(rec) {
		return a.domain, true
	}
	return rec, true
}

// knownCount is the number of unknown-to-known transitions so far.
func (a *assetAuthority) knownCount() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.known
}

// assetClocks is a copy of the authority's clocks taken at one moment.
//
// A publication takes it BEFORE it reads the registry. A pass reports to the
// authority only after its registry writes, so every pass the copy credits
// had finished writing before the rows were read: the rows are at least as
// new as the times. Read the other way round, a pass could finish between
// the two reads and its newer time would be paired with the older rows it
// replaced, which is exactly a stale generation or owner under a fresh at.
//
// The copy also carries the pass sequence it was taken at; settled says
// whether the registry reads that followed it can be trusted together.
type assetClocks struct {
	records  map[string]time.Time
	domain   time.Time
	domainOK bool
	known    uint64
	seq      uint64
	quiet    bool // no pass was running when the copy was taken
}

func (a *assetAuthority) snapshot() assetClocks {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := assetClocks{records: make(map[string]time.Time, len(a.records)), domain: a.domain, domainOK: a.domainOK, known: a.known,
		seq: a.seq, quiet: a.inflight == 0}
	for k, v := range a.records {
		c.records[k] = v
	}
	return c
}

// hostAt is assetAuthority.hostAt over the copy.
func (c assetClocks) hostAt(acct, app string) (time.Time, bool) {
	rec, ok := c.records[acct+"/"+app]
	if !ok || !c.domainOK {
		return time.Time{}, false
	}
	if c.domain.Before(rec) {
		return c.domain, true
	}
	return rec, true
}

// settled reports whether no records or alias pass ran at any point between
// the copy c and now: none was running when c was taken, and none has
// started or finished since. Registry reads made in between then show one
// state the passes left, not a mixture. Called after the last read.
func (a *assetAuthority) settled(c assetClocks) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return c.quiet && a.seq == c.seq
}
