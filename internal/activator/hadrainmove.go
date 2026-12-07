package activator

// The drain driver's activator hooks (region HA spec §25.4 steps 2 and 3,
// H5, §25.15 R3.1). The driver itself lives in internal/host (hadrain.go);
// these are the reads and the one stop it needs from the activator. None
// of them is an input to hafresh.DecideAcquire (I1): the stop is the
// ordinary stop path, and DrainTakeOwner only reads the lock.

import (
	"context"
	"errors"
	"path"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// StopDrain is the drain's stop reason (§25.4 step 3.3). It reuses
// StopRetired's approved text, which says what happens to the instance on
// this box; nothing compares stop reasons but StopLeaseLost.
const StopDrain = StopRetired

// drainInflightPoll is how often WaitDrainInflight looks at a host's
// in-flight count, which has no change signal. Memory only.
const drainInflightPoll = 20 * time.Millisecond

// DrainQuiet is what is still settling on this box (§25.4 step 2, H5):
// every count must be zero before the box is quiescent.
type DrainQuiet struct {
	// Waking are entries whose wake is under way: restoring, or an
	// acquire waiting on its conditional PUT.
	Waking int `json:"waking"`
	// Stopping are entries whose stop is under way or pending (an unproven
	// stop keeps its lease, renewing, until the sweep proves it).
	Stopping int `json:"stopping"`
	// Recovering are lost-lease recoveries (discovery or a recovery wake).
	Recovering int `json:"recovering"`
	// Owed are release obligations of every kind: owed markers
	// (lease.PendingObligations), owed legacy releases, retained failed
	// wakes and open release commands.
	Owed int `json:"owed"`
}

// Zero is whether nothing is settling.
func (q DrainQuiet) Zero() bool { return q == DrainQuiet{} }

// DrainQuietNow counts what is still settling, memory only.
func (a *Service) DrainQuietNow() DrainQuiet {
	q, _ := a.DrainQuietNamed()
	return q
}

// DrainQuietHosts names the hosts behind each DrainQuiet count (#1062),
// sorted, one name per count: a host can appear more than once in Owed
// (an owed marker and an owed release, say).
type DrainQuietHosts struct {
	Waking     []string `json:"waking"`
	Stopping   []string `json:"stopping"`
	Recovering []string `json:"recovering"`
	// Owed names each release obligation by its host: an owed marker by
	// its lock's host (the key itself when it is not a lock), then owed
	// legacy releases, retained failed wakes and open release commands.
	Owed []string `json:"owed"`
}

// DrainQuietNamed is DrainQuietNow with the hosts behind each count, read
// in the same critical section, memory only.
func (a *Service) DrainQuietNamed() (DrainQuiet, DrainQuietHosts) {
	obligations := lease.PendingObligations()
	n := DrainQuietHosts{Waking: []string{}, Stopping: []string{}, Recovering: []string{}, Owed: []string{}}
	for _, o := range obligations {
		n.Owed = append(n.Owed, obligationHost(o.Key))
	}
	a.mu.Lock()
	for host := range a.unprovenWakes {
		n.Owed = append(n.Owed, host)
	}
	for o := range a.owedReleases {
		n.Owed = append(n.Owed, o.host)
	}
	for host := range a.releaseOps {
		n.Owed = append(n.Owed, host)
	}
	for host, e := range a.entries {
		switch e.state {
		case actWaking:
			n.Waking = append(n.Waking, host)
		case actStopping:
			n.Stopping = append(n.Stopping, host)
		}
	}
	for host, l := range a.haLoss.hosts {
		if l.running || l.recovery != nil {
			n.Recovering = append(n.Recovering, host)
		}
	}
	a.mu.Unlock()
	for _, s := range [][]string{n.Waking, n.Stopping, n.Recovering, n.Owed} {
		sort.Strings(s)
	}
	q := DrainQuiet{Waking: len(n.Waking), Stopping: len(n.Stopping), Recovering: len(n.Recovering), Owed: len(n.Owed)}
	return q, n
}

// obligationHost is the host of an owed marker's lock key
// (<prefix>/<host>/lock.json, haOwedKey), or the key itself.
func obligationHost(key string) string {
	if path.Base(key) == "lock.json" && path.Dir(key) != "." {
		return path.Base(path.Dir(key))
	}
	return key
}

// DrainHost is one awake host the drain must release (§25.4 step 3).
type DrainHost struct {
	Route registry.Route
	// Movable is an awake HA instance with no loss latched: it is moved
	// (BeginMove, stop, take). Anything else awake is released through the
	// normal stop and listed as released: an always-on worker (build
	// ruling 2026-11-09: never taken, it resumes on its HRW box through
	// the departure import), or a host that is not HA.
	Movable bool
	Worker  bool
	// Inflight and LastActive order the moves, busiest first.
	Inflight   int
	LastActive time.Time
	// Lifetime and Gen are the host's record lifetime and the generation
	// of its lease, which its marker keeps: what the take names.
	Lifetime string
	Gen      int64
	// Generations is whether its lease is a storage-generations lock: only
	// a box that takes those may take it (#1767).
	Generations bool
}

// DrainHosts is every entry that names this box, busiest first: awake
// entries to move or release, and (Movable false, for the report) any
// other entry. Called after quiescence, it is the awake set.
func (a *Service) DrainHosts() []DrainHost {
	a.mu.Lock()
	var out []DrainHost
	for _, e := range a.entries {
		if e.state != actAwake {
			continue
		}
		_, ha := haEntryRep(e)
		movable := ha && !e.worker && a.haLeaseRefusalLocked(e.route) == nil
		out = append(out, DrainHost{Route: e.route, Movable: movable, Worker: e.worker, Inflight: e.inflight, LastActive: e.lastActive})
	}
	a.mu.Unlock()
	for i := range out {
		if !out[i].Movable {
			continue
		}
		if hb, ok := a.backend.(haReleaser); ok {
			out[i].Lifetime = hb.haReleaseBase(out[i].Route).Lifetime
		}
		if tb := takeBackendFor(a.backend, out[i].Route); tb != nil {
			out[i].Gen, _ = tb.haAcquiredGeneration(out[i].Route.Host)
			if gb, ok := tb.(interface{ haGenerationsHeld(string) bool }); ok {
				out[i].Generations = gb.haGenerationsHeld(out[i].Route.Host)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Inflight != out[j].Inflight {
			return out[i].Inflight > out[j].Inflight
		}
		if !out[i].LastActive.Equal(out[j].LastActive) {
			return out[i].LastActive.After(out[j].LastActive)
		}
		return out[i].Route.Host < out[j].Route.Host
	})
	return out
}

// DrainHeld is every host with an entry here, in any state: after the
// moves, a non-empty answer is a lease that may still name this box.
func (a *Service) DrainHeld() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, 0, len(a.entries))
	for host := range a.entries {
		out = append(out, host)
	}
	sort.Strings(out)
	return out
}

// WaitDrainInflight waits until host has no request in flight on its
// entry (§25.4 step 3.2: today's 10 s HTTP drain bound is ctx's), or the
// entry is gone. It returns ctx's error at the bound; the stop then ends
// what is left, as a shutdown stop does.
func (a *Service) WaitDrainInflight(ctx context.Context, host string) error {
	t := time.NewTicker(drainInflightPoll)
	defer t.Stop()
	for {
		a.mu.Lock()
		e := a.entries[host]
		busy := e != nil && e.state == actAwake && e.inflight > 0
		a.mu.Unlock()
		if !busy {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// DrainRelease is how a drain stop ended.
type DrainRelease struct {
	// Marker is a release marker written (or a 412: the lease was no
	// longer this box's, so nothing names it). False for an HA host means
	// none was written: an owed marker, or a stop that wrote nothing.
	Marker bool
	// Clean is the marker's clean flag (§5.2): false means writes or files
	// may be lost, and the drain fails (R2.11).
	Clean bool
	// HA is whether the entry held an HA lease.
	HA bool
}

// ErrDrainStopGone is DrainStop for a host with no awake entry.
var ErrDrainStopGone = errors.New("activator: drain stop: host is not awake here")

// DrainStop stops host through the existing stop path with the drain as
// its reason (beginStopLocked, then stop and finishStop, which writes the
// marker, §5.2), and waits for the stop to finish. A stop whose
// termination is unproven stays pending, with the lease held and renewing,
// and the activator keeps owning it; DrainStop then returns ctx's error,
// and the sweep finishes the stop later as it does today.
func (a *Service) DrainStop(ctx context.Context, host string) (DrainRelease, error) {
	a.mu.Lock()
	e := a.entries[host]
	if e == nil || (e.state != actAwake && e.state != actStopping) {
		a.mu.Unlock()
		return DrainRelease{}, ErrDrainStopGone
	}
	_, ha := haEntryRep(e)
	if e.state == actAwake {
		// The drain's release leaves a one-file restore for the successor
		// (releaseHAClean). A stop already under way (an idle sleep) is
		// not the drain's and releases as it would have.
		e.drainRelease = true
		a.beginStopLocked(e, StopDrain)
	}
	stopped := e.stopped
	a.mu.Unlock()
	select {
	case <-stopped:
	case <-ctx.Done():
		return DrainRelease{HA: ha}, ctx.Err()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	o := drainOutcomeLocked(e)
	return DrainRelease{HA: o.HA, Marker: o.Marker, Clean: o.Clean}, nil
}

// DrainOutcome is one finished stop's release, as the drain records it.
type DrainOutcome struct {
	Host string `json:"host"`
	HA   bool   `json:"ha"`
	// Marker: a release marker was written (or the lease was no longer
	// this box's, a 412). For a lease that is not HA: the replica closed
	// (its lease deleted). An entry with no replica holds no lease, and
	// counts as released.
	Marker bool `json:"marker"`
	Clean  bool `json:"clean"`
}

// drainOutcomeLocked is e's release as finishStop left it. Under a.mu.
func drainOutcomeLocked(e *actEntry) DrainOutcome {
	_, ha := haEntryRep(e)
	o := DrainOutcome{Host: e.host, HA: ha}
	switch {
	case ha:
		o.Marker, o.Clean = e.haReleased, e.haReleased && e.haReleaseClean
	case e.rep == nil:
		// No replica, so no lease of this entry to release.
		o.Marker, o.Clean = true, true
	default:
		o.Marker = e.stopOutcome != nil && e.stopOutcome.replicaClosed
		o.Clean = o.Marker
	}
	return o
}

// drainReleases is the drain transaction's release log (R2.11): from
// BeginDrainReleases until EndDrainReleases, every stop that finishes on
// this box (finishStop: idle sleeps, retried pending stops, the drain's
// own stops) records its outcome, so the drain can refuse any unclean or
// missing marker, whichever path wrote it.
type drainReleases struct {
	on  bool
	log []DrainOutcome
}

// BeginDrainReleases starts recording release outcomes, or keeps the
// recording already running.
func (a *Service) BeginDrainReleases() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.drainLog.on = true
}

// DrainReleases is every outcome recorded since BeginDrainReleases.
func (a *Service) DrainReleases() []DrainOutcome {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]DrainOutcome(nil), a.drainLog.log...)
}

// EndDrainReleases stops recording and forgets the log.
func (a *Service) EndDrainReleases() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.drainLog = drainReleases{}
}

// noteDrainReleaseLocked is finishStop's record of e's release. Under
// a.mu. A stateless generation holds no lease.
func (a *Service) noteDrainReleaseLocked(e *actEntry) {
	if !a.drainLog.on || e.gen.Stateless {
		return
	}
	a.drainLog.log = append(a.drainLog.log, drainOutcomeLocked(e))
}

// DrainTakeOwner is the take timeout's one lock re-read (build ruling,
// Task 4): the lock's unexpired HA owner other than this box, and the
// lock's generation. ok is false when the lock names no such owner or the
// read failed. It only reads, as ConfirmMoveHolder does; the driver checks
// the owner is in view and not draining.
func (a *Service) DrainTakeOwner(ctx context.Context, rt registry.Route) (ref string, gen int64, ok bool) {
	r := holderReaderFor(a.backend, rt)
	if r == nil {
		return "", 0, false
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), holderReadTimeout)
	defer cancel()
	v, err := r.readHolderView(rctx, rt)
	if err != nil {
		return "", 0, false
	}
	if ref = otherHolder(v, r.self(), time.Now()); ref == "" {
		return "", 0, false
	}
	return ref, v.Lock.Generation, true
}

// DrainHoldStats is the moves' holds since ResetDrainHoldStats, for the
// report (§25.4 step 5).
type DrainHoldStats struct {
	// Longest is the longest any request was held.
	Longest time.Duration
	// Todays is the held requests that ended with today's answer.
	Todays int
	// RefusedAtOnce is the requests for a moving host answered at once
	// with today's answer, never held (a hop that is not replayable, a
	// request that cannot be forwarded, a cap).
	RefusedAtOnce int
}

// ResetDrainHoldStats starts a drain's hold statistics.
func (a *Service) ResetDrainHoldStats() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.moves.stats = DrainHoldStats{}
}

// DrainHoldStatsNow is the hold statistics so far.
func (a *Service) DrainHoldStatsNow() DrainHoldStats {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.moves.stats
}
