package rollout

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Activator is the part of *activator.Service the scheduler drives. Swap is
// plan 3's, for instances; ReplaceWorker is Task 11's same-entry
// stop-then-start for workers and native sidecar members (spec §7.9), and
// PublishHeldServing releases a worker fallback's serving identity once
// done() has recorded the failure it falls back from (spec §8.1).
type Activator interface {
	Current(host string) (activator.Gen, bool)
	Owns(host string) bool
	Swap(ctx context.Context, a activator.Attempt, newest func(host string) uint64) activator.SwapResult
	ReplaceWorker(ctx context.Context, a activator.Attempt, fallback *release.StagedIdentity, newest func(host string) uint64) activator.SwapResult
	PublishHeldServing(host string)
}

// Routes is the part of *registry.Registry the scheduler reads and writes.
type Routes interface {
	Get(host string) (*registry.Route, error)
	SetGoodBuild(host string, expect, next registry.GoodBuild) error
	SetServingVersion(host, ver string) error
}

// Deps is everything the manager needs from the box. Its funcs are always
// called without the manager's locks held.
type Deps struct {
	Act     Activator
	Routes  Routes
	Book    *FailureBook
	OptDir  string
	DataDir string
	// Box is this box's label (host.BoxLabel), named by the cohort-halted
	// event (spec §9.4: app, box, build, reason).
	Box string
	// Demand is release.CanonicalDemand bound to the deploy store and this
	// box's platform (spec §4.2).
	Demand func(ctx context.Context, acct, app, version, stagedPath string) (demand, digest string, err error)
	// Policy reads the app's default config bundle (spec §4.1).
	Policy func(ctx context.Context, acct, app string) (*appconfig.Manifest, error)
	// Pointer reads a channel's signed pointer, verified (release.Channel).
	// It is the retry signal (spec rev 14 §8.4) and the PromotedAt a failure
	// record keeps. Nil: records clear only by a newer installed build. It
	// is the raw signed read, not the per-box digest ratchet: only its
	// Version and PromotedAt are used, to clear failure records, and root's
	// install, which the ratchet guards, decides which build is installed.
	Pointer func(ctx context.Context, acct, app, channel string) (*release.ChannelPointer, error)
	Events  activator.EventSink
	// Touch asks root for a stage pass (the stage relay, spec §7.7).
	Touch func()
	// Materialize installs and stamps a cold managed host's build (the exec
	// backend's Materialize hook) so a wake is planned against it (Task 10,
	// spec §6.4, §8.4). Nil: a cold managed host's wake is refused.
	Materialize func(ctx context.Context, host string) error
	// OnChange, when set, is told after every rollout transition (an
	// attempt's outcome, a wake's event, a newly installed build, a retry),
	// so the box republishes its status within seconds instead of at the
	// next tick (plan 6's deploy watch). It is a nudge: it is called with no
	// Manager or scheduler lock held, and it must not block.
	OnChange func()
	Now      func() time.Time
	Logf     func(format string, args ...any)
}

// pointerReadEvery bounds how often an app with a standing failure record
// has its channel pointers read for a retry. An app with no record costs no
// read at all.
const pointerReadEvery = 30 * time.Second

// stagingDeferral is how long an attempt refused as a staging error waits:
// one stage-relay window, for root to restage (spec §4.2, §7.7).
const stagingDeferral = 15 * time.Second

// abandonDeferral is how long a host waits after an attempt was abandoned
// while it was still the host's newest: a hold whose stop withdrew, a lost
// lease, a re-check that refused. Running the same attempt again at once
// would only repeat the stop cycle (plan 3's deferral to this plan). An
// attempt abandoned because a newer desire superseded it does not wait: the
// newer attempt goes as soon as it is admitted.
const abandonDeferral = 15 * time.Second

// Manager is the box's rollout scheduler: one goroutine per (account, app),
// fed by the agent pass, the adopt pass, `carlos restart` and config sync.
//
// Lock order: goodMu, then activator.Service.mu, then Manager.mu, then
// scheduler.mu, then FailureBook.mu. The activator (Current, Owns, Swap,
// ReplaceWorker) is never called while Manager.mu or a scheduler.mu is held.
// goodMu comes first because served, publishServing and writeGood call
// Act.Current under it, and observeGood takes Manager.mu and then a
// scheduler.mu under it. So never call served, publishServing or writeGood
// (or OnGen, which reaches them) while holding activator.Service.mu: that
// caller would hold Service.mu and wait for goodMu while another holds goodMu
// and waits for Service.mu.
type Manager struct {
	d        Deps
	ctx      context.Context
	policies *policyCache

	mu          sync.Mutex
	apps        map[appKey]*scheduler
	hostApp     map[string]appKey
	cfg         map[string]*configTrack
	retried     map[string]string // host -> build a retry cleared: its next attempt's cause is retry
	pointerRead map[appKey]time.Time
	// nudging holds the hosts a Nudge is working on; true asks it to look
	// once more for a nudge that arrived meanwhile.
	nudging map[string]bool
	// observing holds the hosts whose first wake is inside its 10 s
	// observation, each with the token of the wake it observes: opened by
	// that wake's healthy first-wake event, closed by an event carrying the
	// same token (OnGen). Status reports them as settling.
	observing map[string]uint64
	// planned holds each host whose planned first wake is in flight, and the
	// build it boots: from its Plan to its outcome (an OnGen event carrying
	// the plan's token), its next Plan, or the activator letting the host go
	// (a Pass that finds Owns false). prune keeps those builds' failure
	// records, because a wake's last selection check (planCheck) reads only
	// the book: a record pruned after the plan, once a promotion moved every
	// route off the build, would let the wake boot a build that failed on
	// this box. plannedSeq tells one registration from the next for that
	// Pass, which asks Owns off every lock.
	planned    map[string]plannedWake
	plannedSeq uint64
	// wakeTok is each host's newest wake token: the token of the last plan
	// made for it (final review F4). Tokens come from one counter, so they
	// are unique and only grow. An event carrying any other token is an older
	// wake's, and acts on nothing that belongs to the newer one.
	wakeTok    map[string]uint64
	tokenCount uint64

	// goodMu serialises every serving- and good-build write with its
	// acknowledgement check (served, publishServing, writeGood), so an older
	// generation's write can never land after a newer one's (spec §8.5).
	goodMu sync.Mutex
}

// NewManager builds the manager. Its schedulers run until ctx ends.
func NewManager(ctx context.Context, d Deps) *Manager {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logf == nil {
		d.Logf = log.Printf
	}
	m := &Manager{d: d, ctx: ctx,
		apps: map[appKey]*scheduler{}, hostApp: map[string]appKey{}, cfg: map[string]*configTrack{},
		retried: map[string]string{}, pointerRead: map[appKey]time.Time{}, nudging: map[string]bool{}, observing: map[string]uint64{},
		planned: map[string]plannedWake{}, wakeTok: map[string]uint64{}}
	m.policies = &policyCache{load: d.Policy, ttl: 30 * time.Second, now: d.Now, m: map[appKey]policyEntry{}}
	return m
}

// changed tells OnChange a transition happened. Every caller has released
// Manager.mu and any scheduler.mu first, so the callback may read Status.
func (m *Manager) changed() {
	if m.d.OnChange != nil {
		m.d.OnChange()
	}
}

func (m *Manager) scheduler(k appKey) *scheduler {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.apps[k]
	if s == nil {
		book := m.d.Book
		s = &scheduler{m: m, key: k, kick: make(chan struct{}, 1),
			q: newAppQueue(k.acct, k.app, func(build, host string, served bool) bool {
				return book.Blocks(k.acct, k.app, build, host, served)
			})}
		m.apps[k] = s
		go s.loop(m.ctx)
	}
	return s
}

func (m *Manager) schedulerOf(host string) *scheduler {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.hostApp[host]
	if !ok {
		return nil
	}
	return m.apps[k]
}

// track is host's config track; the caller holds m.mu.
func (m *Manager) track(host string) *configTrack {
	t := m.cfg[host]
	if t == nil {
		t = &configTrack{}
		m.cfg[host] = t
	}
	return t
}

// Pass is the agent pass of spec §6.1: each managed route's installed build,
// stamped by root, against the build its current generation serves. routes
// must be the box's whole list, because Pass also prunes failure records no
// route installs any more, and lifts the halts those records held.
func (m *Manager) Pass(routes []registry.Route) {
	keys := m.observe(routes)
	m.forget(routes)
	m.applyPointers(routes, keys)
	m.dropUnownedWakes()
	m.prune(routes)
	m.liftClearedHalts()
}

// heldOnBox reports whether rt is a route this manager keeps state for:
// Managed, but with a passing status (draining, moving, landing) read as
// ready. A row passing through one of those for a Pass keeps its place in
// the queue, its pending restart or config, and its held ack; a row that is
// gone, or that stopped being an exec route this scheduler moves, does not.
func heldOnBox(rt registry.Route) bool {
	rt.Status = "ready"
	return Managed(rt)
}

// forget drops what the manager holds for hosts no longer on the box: a
// route removed or moved away, or one that now belongs to another app or
// stopped being managed. Without it such a host stayed in Status for the
// life of the process, possibly as queued, and could hold a deploy watch
// open (Task 13). A host with an attempt running is kept: the attempt's
// done() still needs its slot, and the next Pass after it finishes forgets
// it. Failure records and cohort halts are not per host and are not
// touched; prune and liftClearedHalts own those.
//
// Manager.mu, then each scheduler.mu: the documented order. Nothing here
// calls the activator.
func (m *Manager) forget(routes []registry.Route) {
	present := make(map[string]appKey, len(routes))
	for _, rt := range routes {
		if heldOnBox(rt) {
			present[rt.Host] = appKey{release.RouteAccount(rt), rt.App}
		}
	}
	m.mu.Lock()
	running := map[string]bool{}
	var gone []string
	for k, s := range m.apps {
		s.mu.Lock()
		for host, h := range s.q.hosts {
			if pk, ok := present[host]; ok && pk == k {
				continue
			}
			if h.running != nil {
				running[host] = true
				continue
			}
			delete(s.q.hosts, host)
			gone = append(gone, host)
		}
		s.mu.Unlock()
	}
	for _, host := range gone {
		if _, ok := present[host]; ok || running[host] {
			continue // moved to another app on this box, or still running there
		}
		delete(m.hostApp, host)
		delete(m.cfg, host)
		delete(m.retried, host)
		delete(m.observing, host)
		// A later event of the host's last wake then matches no token: the
		// host is gone, and there is nothing of its wake left to act on.
		delete(m.wakeTok, host)
	}
	m.mu.Unlock()
	if len(gone) > 0 {
		m.d.Logf("rollout: forgot %d host(s) no longer on this box: %v", len(gone), gone)
		m.changed() // the hosts left the report
	}
}

// Nudge re-reads one host and wakes its scheduler. The activator sweep's
// drift arm calls it (spec §10, OnDrift) on a goroutine of its own, for every
// drifted entry on every sweep, with no dedupe of its own. So nudges for one
// host collapse here: while one is reading and observing, the others only
// ask it for one more look and return, and a slow read (the row, the
// policy) never collects a goroutine per sweep. A nudge for the build the
// host already wants changes nothing (wantBuild), so a queued or running
// attempt is neither queued again nor superseded.
func (m *Manager) Nudge(host string) {
	m.mu.Lock()
	if _, busy := m.nudging[host]; busy {
		m.nudging[host] = true
		m.mu.Unlock()
		return
	}
	m.nudging[host] = false
	m.mu.Unlock()
	for {
		if rt, err := m.d.Routes.Get(host); err == nil && rt != nil {
			m.observe([]registry.Route{*rt})
		}
		m.mu.Lock()
		again := m.nudging[host]
		if !again {
			delete(m.nudging, host)
			m.mu.Unlock()
			return
		}
		m.nudging[host] = false
		m.mu.Unlock()
	}
}

// Adopted replaces BounceAdopted as the adopt pass's restart callback when
// the flag is on: the pass has repointed the live symlink, and the scheduler
// takes the move from here, paced. It reports whether an awake instance will
// be attempted, so makeRestartRoute does not fall through to systemctl.
func (m *Manager) Adopted(host string) bool {
	if _, awake := m.d.Act.Current(host); !awake {
		return false
	}
	m.Nudge(host)
	return true
}

func (m *Manager) observe(routes []registry.Route) []appKey {
	type seen struct {
		rt      registry.Route
		serving string
		known   bool // false while waking or stopping: the slot is left alone
	}
	byApp := map[appKey][]seen{}
	for _, rt := range routes {
		if !Managed(rt) {
			continue
		}
		s := seen{rt: rt, known: true}
		if g, ok := m.d.Act.Current(rt.Host); ok && g.Build != "" {
			s.serving = g.Build
		} else if m.d.Act.Owns(rt.Host) {
			s.known = false
		}
		k := appKey{release.RouteAccount(rt), rt.App}
		byApp[k] = append(byApp[k], s)
	}
	now := m.d.Now()
	keys := make([]appKey, 0, len(byApp))
	moved := false
	for k, list := range byApp {
		keys = append(keys, k)
		policy := m.policies.get(m.ctx, k.acct, k.app)
		s := m.scheduler(k)
		retried := map[string]string{}
		m.mu.Lock()
		for _, x := range list {
			m.hostApp[x.rt.Host] = k
			if b, ok := m.retried[x.rt.Host]; ok {
				retried[x.rt.Host] = b
			}
		}
		m.mu.Unlock()
		s.mu.Lock()
		s.q.concurrency = policy.Concurrency
		for _, x := range list {
			if x.known {
				// Serving state only from a stable entry. The desired build
				// and its revision are updated either way (spec §6.3): a
				// build root installs while a hold drains or a wake runs
				// supersedes the attempt's, so its gates (pinCheck, the
				// result check) refuse the older build. Admission still
				// waits for a stable entry (admit's view leaves a waking or
				// stopping host out).
				s.q.observe(x.rt.Host, x.serving, x.rt.GoodVersion, now)
			}
			cause := activator.CauseRelease
			if retried[x.rt.Host] == x.rt.Version {
				cause = activator.CauseRetry
			}
			if s.q.wantBuild(x.rt.Host, cause, x.rt.Version, now) {
				moved = true
			}
		}
		s.mu.Unlock()
		s.poke()
	}
	if moved {
		// A sleeper has no attempt to finish, so the pass that first sees
		// its new build is the news for the deploy watch.
		m.changed()
	}
	return keys
}

// routeChannel is the channel a route follows: "" means stable, as
// release's own (unexported) routeChannel reads it.
func routeChannel(rt registry.Route) string {
	if rt.Channel == "" {
		return "stable"
	}
	return rt.Channel
}

// applyPointers is the retry signal of spec rev 14 §8.4. For each app with a
// standing failure record, at most every pointerReadEvery, it reads the
// signed pointer of every channel the app's managed routes on this box
// follow, and clears a record when a pointer names its build with a newer
// PromotedAt (`carlos promote --retry`). The pointer the build failed under,
// read again, clears nothing. A second retry of the same build is the same
// rule again: the retry's own failure recorded the newer PromotedAt, so only
// a pointer signed after it clears the record.
func (m *Manager) applyPointers(routes []registry.Route, keys []appKey) {
	if m.d.Pointer == nil {
		return
	}
	now := m.d.Now()
	for _, k := range keys {
		recs := m.d.Book.ForApp(k.acct, k.app)
		if len(recs) == 0 {
			continue
		}
		m.mu.Lock()
		due := now.Sub(m.pointerRead[k]) >= pointerReadEvery
		if due {
			m.pointerRead[k] = now
		}
		m.mu.Unlock()
		if !due {
			continue
		}
		channels := map[string]bool{}
		for _, rt := range routes {
			if Managed(rt) && release.RouteAccount(rt) == k.acct && rt.App == k.app {
				channels[routeChannel(rt)] = true
			}
		}
		for ch := range channels {
			ptr, err := m.d.Pointer(m.ctx, k.acct, k.app, ch)
			if err != nil {
				m.d.Logf("rollout: %s/%s channel %s: %v (retry not checked this pass)", k.acct, k.app, ch, err)
				continue
			}
			if ptr == nil {
				continue
			}
			for _, r := range recs {
				if ptr.Version != r.Build {
					continue
				}
				ok, err := m.d.Book.ClearOnPointer(k.acct, k.app, r.Build, ptr.PromotedAt)
				if err != nil {
					m.d.Logf("rollout: %s/%s clear record for %s: %v (cleared in memory)", k.acct, k.app, r.Build, err)
				}
				if ok {
					m.retryBuild(k, r.Build, "")
				}
			}
		}
	}
}

// retryBuild follows a cleared record: the next attempt onto build carries
// cause retry and runs as a fresh canary. host == "" is an app-wide retry,
// which reopens the halted cohort: its next attempt is a canary whatever
// wantBuild reports, because unhalt starts the cohort again. A host names
// `carlos instances retry`, whose attempt is that host's own canary;
// RetryHost has already bound the host's retry flag, in the step that
// cleared the book, and the flag is not set again here, where a forced
// attempt may already have started and spent it.
func (m *Manager) retryBuild(k appKey, build, host string) {
	s := m.scheduler(k)
	now := m.d.Now()
	s.mu.Lock()
	var hosts []string
	for name, h := range s.q.hosts {
		if h.wantBuild == build && (host == "" || name == host) {
			hosts = append(hosts, name)
			s.q.wantBuild(name, activator.CauseRetry, build, now)
		}
	}
	if host == "" {
		s.q.unhalt(build)
	}
	s.mu.Unlock()
	m.mu.Lock()
	for _, name := range hosts {
		m.retried[name] = build
	}
	m.mu.Unlock()
	m.d.Logf("rollout: %s/%s build %s retried (%v)", k.acct, k.app, build, hosts)
	s.poke()
	m.changed()
}

// RetryHost is the box half of `carlos instances retry <host>` (spec §8.4):
// the record holding host's installed build is cleared for host alone, and
// its next attempt is a canary. How the request reaches the box is plan 6's.
//
// The book entry is cleared and the host's retry flag bound in one hold of
// the scheduler's lock (scheduler.mu before FailureBook.mu), the book first.
// Admission cannot run between the two, so the adoption onto the cleared
// build is the attempt the flag lets through, as a canary, and a restart or
// config attempt cannot start in between and spend the flag.
//
// It also clears host's hold-ran marker (final review wave 2, N2), whatever
// build the marker names and whether or not a record held the host: the
// retry is the explicit recovery spec §6.4 asks for. True means either was
// cleared.
func (m *Manager) RetryHost(host string) bool {
	m.mu.Lock()
	k, ok := m.hostApp[host]
	m.mu.Unlock()
	if !ok {
		return false
	}
	s := m.scheduler(k)
	s.mu.Lock()
	build := ""
	if h := s.q.hosts[host]; h != nil {
		build = h.wantBuild
	}
	var (
		cleared bool
		err     error
	)
	if build != "" {
		cleared, err = m.d.Book.RetryHost(k.acct, k.app, build, host)
	}
	if cleared {
		s.q.wantBuild(host, activator.CauseRetry, build, m.d.Now())
		s.q.retryHost(host)
	}
	unmarked, merr := m.d.Book.ClearHoldRan(host)
	s.mu.Unlock()
	if err != nil {
		m.d.Logf("rollout: retry %s on %s: %v (cleared in memory)", build, host, err)
	}
	if merr != nil {
		m.d.Logf("rollout: retry on %s: clear hold-ran marker: %v (cleared in memory)", host, merr)
	}
	if cleared {
		m.retryBuild(k, build, host)
	} else if unmarked {
		m.changed()
	}
	return cleared || unmarked
}

// failedUnder is the PromotedAt a failure record keeps (spec rev 14 §8.4):
// the pointer that named the build when it failed. If that pointer cannot be
// read, or already names another build, it is zero, and the failure's own
// time stands in when the record is written: only a pointer signed after the
// failure can then clear the record, which is the safe direction.
func (m *Manager) failedUnder(rt registry.Route, build string) time.Time {
	if m.d.Pointer != nil {
		ptr, err := m.d.Pointer(m.ctx, release.RouteAccount(rt), rt.App, routeChannel(rt))
		if err == nil && ptr != nil && ptr.Version == build {
			return ptr.PromotedAt
		}
	}
	return time.Time{}
}

// plannedWake is a planned first wake in flight (Manager.planned). token is
// its plan's (WakePlan.Token): only an event carrying it ends the entry.
type plannedWake struct {
	acct, app, build string
	seq              uint64
	token            uint64
}

// newWakeToken starts a plan for host: a fresh token, recorded as the
// host's newest. It is taken before the plan registers anything (Plan), so
// the plan's registration and every event of its wake carry it.
func (m *Manager) newWakeToken(host string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokenCount++
	m.wakeTok[host] = m.tokenCount
	return m.tokenCount
}

// notePlanned records what host's newest plan boots: an entry for a first
// wake, none for anything else. Either way it replaces the host's previous
// plan, whose wake is over or is being planned again. A plan that is no
// longer the host's newest (tok) changes nothing: the newer plan owns the
// entry.
func (m *Manager) notePlanned(rt registry.Route, plan activator.WakePlan, tok uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.wakeTok[rt.Host] != tok {
		return
	}
	if !plan.FirstWake || plan.Boot.Version == "" || plan.Refuse != "" {
		delete(m.planned, rt.Host)
		return
	}
	m.plannedSeq++
	m.planned[rt.Host] = plannedWake{acct: release.RouteAccount(rt), app: rt.App, build: plan.Boot.Version,
		seq: m.plannedSeq, token: tok}
}

// notePlanning registers rt's installed build as host's in-flight planned
// build while its plan (tok) is still being made (Plan, planRow), so a Pass
// during the planner's slow reads keeps the build's failure record. A
// plan's end (notePlanned) replaces or clears the entry, and a newer seq
// keeps a Pass that snapshotted the old one (dropUnownedWakes) from
// dropping it.
func (m *Manager) notePlanning(rt registry.Route, tok uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.wakeTok[rt.Host] != tok {
		return
	}
	if rt.Version == "" {
		delete(m.planned, rt.Host)
		return
	}
	m.plannedSeq++
	m.planned[rt.Host] = plannedWake{acct: release.RouteAccount(rt), app: rt.App, build: rt.Version,
		seq: m.plannedSeq, token: tok}
}

// dropUnownedWakes forgets the planned wakes of hosts the activator no
// longer owns: a wake that ended with no event (refused at its lease,
// abandoned at its exec) sends no event carrying its token and leaves its
// entry behind, and only the entry's own end may let the record go. (A
// replan's first plan gets no event either; the replan, a newer Plan,
// replaces its entry.) Owns is asked with no lock held (the lock order
// on Manager), and an entry is dropped only if no newer plan replaced it
// meanwhile.
func (m *Manager) dropUnownedWakes() {
	m.mu.Lock()
	seen := make(map[string]uint64, len(m.planned))
	for host, w := range m.planned {
		seen[host] = w.seq
	}
	m.mu.Unlock()
	gone := map[string]uint64{}
	for host, seq := range seen {
		if !m.d.Act.Owns(host) {
			gone[host] = seq
		}
	}
	if len(gone) == 0 {
		return
	}
	m.mu.Lock()
	for host, seq := range gone {
		if w, ok := m.planned[host]; ok && w.seq == seq {
			delete(m.planned, host)
		}
	}
	m.mu.Unlock()
}

// prune drops failure records for builds no route installs. A held-down
// instance's route still names its failed build, so its record stays (spec
// §8.4). Every route counts, whatever its status or shape: a row passing
// through "draining", "moving" or "landing" for one Pass, or one the
// scheduler does not manage, still names its build, and dropping the record
// then would lift the halt and let a later wake boot the failed hold build
// against its database. Pruning errs towards keeping. An empty route list is
// never authority to drop anything: registry.Open creates an empty database
// on a wrong path. A build a planned first wake still carries counts as
// installed (Manager.planned): the wake was planned before the install moved
// off it, and its exec may yet boot it. The installed callback runs under the
// book's lock and reads only this map, built first.
func (m *Manager) prune(routes []registry.Route) {
	if len(routes) == 0 {
		return
	}
	installed := map[[3]string]bool{}
	for _, rt := range routes {
		if rt.Version != "" {
			installed[[3]string{release.RouteAccount(rt), rt.App, rt.Version}] = true
		}
	}
	m.mu.Lock()
	for _, w := range m.planned {
		installed[[3]string{w.acct, w.app, w.build}] = true
	}
	m.mu.Unlock()
	if err := m.d.Book.Prune(func(acct, app, build string) bool { return installed[[3]string{acct, app, build}] }); err != nil {
		m.d.Logf("rollout: prune failure records: %v", err)
	}
}

// liftClearedHalts reopens every halted adoption cohort whose failure record
// no longer stands (spec §8.2, §8.4: a newer build, a retry or an install by
// hand lifts the hold). A halt lives in memory beside its record, so a record
// pruned after an install by hand would otherwise leave the build refused for
// good if it were installed again. failCohort writes the record and the halt
// under the same scheduler lock this reads them under.
func (m *Manager) liftClearedHalts() {
	m.mu.Lock()
	scheds := make([]*scheduler, 0, len(m.apps))
	for _, s := range m.apps {
		scheds = append(scheds, s)
	}
	m.mu.Unlock()
	for _, s := range scheds {
		var lifted []string
		s.mu.Lock()
		for key, c := range s.q.cohorts {
			build, adopt := strings.CutPrefix(key, "adopt:")
			if !adopt || !c.halted {
				continue
			}
			if _, held := m.d.Book.Lookup(s.key.acct, s.key.app, build); !held {
				s.q.unhalt(build)
				lifted = append(lifted, build)
			}
		}
		s.mu.Unlock()
		if len(lifted) > 0 {
			m.d.Logf("rollout: %s/%s: halt lifted for %v, their failure records are gone", s.key.acct, s.key.app, lifted)
			s.poke()
			m.changed()
		}
	}
}

// Bootstrap is spec §8.5's first start: every awake instance records the
// build it serves as good. Nothing is inferred from Version or PrevVersion.
func (m *Manager) Bootstrap(routes []registry.Route) {
	for _, rt := range routes {
		if !Managed(rt) || rt.GoodVersion != "" {
			continue
		}
		if g, ok := m.d.Act.Current(rt.Host); ok && g.Build != "" {
			m.writeGood(rt.Host, g)
		}
	}
}

// Restart is a `carlos restart` request for host (spec §10). id is the
// request's identity: the restart generation's etag, or a narrowed request's
// id. A sleeping instance is never woken. One that is waking, stopping or
// inside its first-wake observation keeps the request, which runs once it
// is stable (spec §6.2).
func (m *Manager) Restart(host, id string) bool {
	s := m.schedulerOf(host)
	if s == nil {
		return false
	}
	if !m.d.Act.Owns(host) {
		return false
	}
	s.mu.Lock()
	changed := s.q.wantRestart(host, id, m.d.Now())
	s.mu.Unlock()
	if changed {
		s.poke()
		m.changed()
	}
	return changed
}

// ConfigDelivered is config sync's report that host's config file now holds
// revision rev (spec §8.1). An instance with a process (awake, waking or
// stopping) gets a pending config attempt; if its wake turns out to have read
// rev, the wake's activation clears the attempt before it runs. A sleeping
// one needs none, because its next wake starts with the file: rev counts as
// what that wake will run, and config sync's ack goes out at once with
// today's hibernating acknowledgement (configTrack.deferAck). A host this
// manager does not manage is not tracked, so its ack goes out as before.
func (m *Manager) ConfigDelivered(host, rev string) {
	s := m.schedulerOf(host)
	if s == nil {
		return
	}
	// Asked before m.mu: the activator is never called under the manager's
	// lock (the lock order on Manager).
	awake := m.d.Act.Owns(host)
	m.mu.Lock()
	t := m.track(host)
	t.delivered, t.fails, t.lastErr = rev, 0, ""
	t.sleeping = !awake
	if !awake {
		t.active = rev
	}
	m.mu.Unlock()
	if !awake {
		// A sleeper needs no attempt, including one still pending for an
		// older revision it was awake for: its next wake starts with this
		// file. Left in place, that attempt would restart a generation
		// already running rev and then mark the older revision active.
		s.mu.Lock()
		s.q.dropConfig(host)
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	changed := s.q.wantConfig(host, rev, m.d.Now())
	s.mu.Unlock()
	if changed {
		s.poke()
		m.changed() // the revision is delivered and not yet active, which Status shows
	}
}

// DeferAck wraps config sync's ack writer: a revision is acknowledged only
// once it is active (spec §8.1).
func (m *Manager) DeferAck(write func(appconfig.ConfigAck)) func(appconfig.ConfigAck) {
	return func(a appconfig.ConfigAck) {
		m.mu.Lock()
		now := m.track(a.Host).deferAck(a, write)
		m.mu.Unlock()
		if now != nil {
			now()
		}
	}
}

// resolve turns a dispatch into the Attempt Swap runs: its artifact and mode.
// Recovery onto the serving build uses the generation's captured identity,
// and a move back onto the good build uses the retained one; neither is
// checked against the canonical manifest (spec §4.2). An adoption checks the
// staged file exists and then the canonical demand. A missing staged file,
// or a staged file that is not the release's canonical artifact
// (release.ErrStagedDigestMismatch), is a staging refusal, never a build
// failure. Any other trouble reading the demand runs the attempt in hold:
// missing or unverifiable policy data never permits an overlap.
func (m *Manager) resolve(ctx context.Context, d dispatch, rt registry.Route) (activator.Attempt, error) {
	acct, app := release.RouteAccount(rt), rt.App
	policy := m.policies.get(ctx, acct, app)
	a := activator.Attempt{Host: d.ID.Host, Cause: d.ID.Cause, Build: d.ID.Build, ConfigRev: d.ID.ConfigRev,
		RestartID: d.ID.RestartID, SchedRev: d.SchedRev, Canary: d.Canary}
	if g, ok := m.d.Act.Current(rt.Host); ok && g.Build == d.ID.Build {
		a.StagedPath, a.Digest, a.Demand = g.StagedPath, g.Digest, g.Demand
		a.Mode = RecoveryMode(policy, g.Demand)
		return a, nil
	}
	path := release.VersionPath(m.d.OptDir, acct, d.ID.Build, app)
	if d.ID.Build == rt.GoodVersion && rt.GoodDigest != "" {
		a.StagedPath, a.Digest, a.Demand = path, rt.GoodDigest, rt.GoodDemand
		a.Mode = RecoveryMode(policy, rt.GoodDemand)
		return a, nil
	}
	demand, digest, err := m.stagedDemand(ctx, rt, d.ID.Build, path)
	if err != nil {
		return a, err
	}
	a.StagedPath, a.Digest, a.Demand = path, digest, demand
	a.Mode = AttemptMode(policy, demand)
	return a, nil
}

// stagedDemand is the canonical demand and digest of build's staged file at
// path, for an adoption attempt (resolve) and a first wake (Plan) alike
// (spec §4.2). A missing staged file, or one that is not the release's
// canonical artifact (release.ErrStagedDigestMismatch), is an error: a
// staging refusal, never a build failure. Any other trouble reading the
// demand is hold, on the staged bytes hashed here.
func (m *Manager) stagedDemand(ctx context.Context, rt registry.Route, build, path string) (demand, digest string, err error) {
	if _, err := os.Stat(path); err != nil {
		return "", "", err
	}
	demand, digest, err = m.d.Demand(ctx, release.RouteAccount(rt), rt.App, build, path)
	if errors.Is(err, release.ErrStagedDigestMismatch) {
		return "", "", err
	}
	if err != nil {
		// The canonical manifest could not be read or compared: hold, on
		// the bytes hashed below.
		m.d.Logf("rollout: %s: canonical demand of %s: %v (runs in hold)", rt.Host, build, err)
		demand, digest = release.DemandHold, ""
	}
	if digest == "" {
		// Nothing compared the staged bytes with the manifest (plan 4:
		// DemandHold with no digest), so the demand read describes nothing
		// verified: hold. The build still runs only on the bytes hashed
		// here, because plan 3's verifyStaged refuses an empty digest.
		demand = release.DemandHold
		if digest, err = release.FileSHA256(path); err != nil {
			return "", "", err
		}
	}
	return demand, digest, nil
}

// served records a generation that became current after its checks: the
// serving build, and the good build (spec §8.5). Both only while g is the
// generation the activator serves (acknowledged).
func (m *Manager) served(host string, g activator.Gen) {
	if g.Build == "" {
		return
	}
	m.goodMu.Lock()
	defer m.goodMu.Unlock()
	if !m.acknowledged(host, g) {
		m.d.Logf("rollout: %s: generation %d (%s) is no longer served; not recording it", host, g.N, g.Build)
		return
	}
	m.setServingLocked(host, g)
	m.writeGoodLocked(host, g)
}

// setServingLocked writes an instance's serving build. A worker's is the
// activator's alone (Task 11, publishWorkerServing, ordered by incarnation),
// so two writers never race on one row. The caller holds m.goodMu.
func (m *Manager) setServingLocked(host string, g activator.Gen) {
	if g.Worker {
		return
	}
	if err := m.d.Routes.SetServingVersion(host, g.Build); err != nil {
		m.d.Logf("rollout: %s: record serving build %s: %v", host, g.Build, err)
	}
}

// publishServing records the serving build alone (a healthy first wake, a
// fallback), on the same terms as served.
func (m *Manager) publishServing(host string, g activator.Gen) {
	if g.Build == "" {
		return
	}
	m.goodMu.Lock()
	defer m.goodMu.Unlock()
	if !m.acknowledged(host, g) {
		return
	}
	m.setServingLocked(host, g)
}

// acknowledged reports whether g is the generation the activator serves
// for host right now (spec §8.5: the good build is written expecting the
// current one). A late completion or event of an older generation is not,
// so it can never overwrite what a newer one wrote. Generation numbers
// decide when both sides have one; a worker's (no number) is compared by
// its staged artifact.
func (m *Manager) acknowledged(host string, g activator.Gen) bool {
	cur, ok := m.d.Act.Current(host)
	if !ok {
		return false
	}
	if cur.N != 0 && g.N != 0 {
		return cur.N == g.N
	}
	return cur.StagedPath == g.StagedPath && cur.Digest == g.Digest
}

// writeGood is writeGoodLocked for a caller outside served: a settled first
// wake, a healthy planned wake. Same terms: g must be acknowledged.
func (m *Manager) writeGood(host string, g activator.Gen) {
	m.goodMu.Lock()
	defer m.goodMu.Unlock()
	if !m.acknowledged(host, g) {
		return
	}
	m.writeGoodLocked(host, g)
}

// writeGoodLocked replaces host's good build with g's identity,
// conditionally on the row still holding what was just read. goodMu
// serialises every writer and each has just proven g current, so a retry
// only covers a write from outside this manager; a second loss is logged
// and the next serve tries again. The caller holds m.goodMu.
//
// A good build recorded (written, or found already written) clears the
// host's hold-ran marker (final review wave 2, N2): the instance passed on
// g, so g is what a later wake may fall back to.
func (m *Manager) writeGoodLocked(host string, g activator.Gen) {
	if g.Build == "" || g.Digest == "" {
		return
	}
	next := registry.GoodBuild{Version: g.Build, Digest: g.Digest, Demand: g.Demand}
	for range 2 {
		cur, err := m.d.Routes.Get(host)
		if err != nil || cur == nil {
			return
		}
		if cur.Good() == next {
			m.goodRecorded(host, next.Version)
			return
		}
		err = m.d.Routes.SetGoodBuild(host, cur.Good(), next)
		if err == nil {
			m.goodRecorded(host, next.Version)
			return
		}
		if !errors.Is(err, registry.ErrGoodBuildChanged) {
			m.d.Logf("rollout: %s: record good build %s: %v", host, g.Build, err)
			return
		}
	}
	m.d.Logf("rollout: %s: good build moved twice under this write, leaving it", host)
}

// goodRecorded follows a good-build write that landed (writeGoodLocked):
// the hold-ran marker goes, and the queue learns the build.
func (m *Manager) goodRecorded(host, ver string) {
	if _, err := m.d.Book.ClearHoldRan(host); err != nil {
		m.d.Logf("rollout: %s: clear hold-ran marker after good build %s: %v (cleared in memory)", host, ver, err)
	}
	m.observeGood(host, ver)
}

func (m *Manager) observeGood(host, ver string) {
	s := m.schedulerOf(host)
	if s == nil {
		return
	}
	s.mu.Lock()
	if h := s.q.hosts[host]; h != nil {
		h.good = ver
	}
	s.mu.Unlock()
}

func (m *Manager) configActivated(host, rev string) {
	if rev == "" {
		return
	}
	m.mu.Lock()
	write, _ := m.track(host).activate(rev)
	m.mu.Unlock()
	m.activationDone(host, rev, write)
}

// activationDone is the rest of an activation of rev, after the config
// track has recorded it under m.mu: the queue's pending config attempt for
// rev is cleared, and the held ack (write, nil when none) is written. Called
// with no lock held: the ack is I/O.
func (m *Manager) activationDone(host, rev string, write func()) {
	if s := m.schedulerOf(host); s != nil {
		s.mu.Lock()
		s.q.configActive(host, rev)
		s.mu.Unlock()
	}
	if write != nil {
		write()
	}
}

// configSlept is configActivated for an instance seen asleep with rev
// pending (spec §8.1): its next wake starts with the delivered file, so rev
// is what that wake runs and no config attempt is left to make. A held ack
// goes out as a sleeper's does at delivery, marked Hibernating. rev was read
// before the activator reported the instance asleep, so the file already
// held it when the instance stopped: this can only under-claim.
func (m *Manager) configSlept(host, rev string) {
	m.mu.Lock()
	t := m.track(host)
	if t.ack != nil && t.ackRev == rev {
		t.ack.Hibernating, t.ack.Restarted = true, false
	}
	write, _ := t.activate(rev)
	m.mu.Unlock()
	m.activationDone(host, rev, write)
}

// configFailure counts a failed attempt that carried config revision rev
// and returns its backoff. Only a failure of the delivered revision counts:
// one of an older revision says nothing about the newer one's attempts. The
// caller sets the queue's backoff (appQueue.configFailed) in the step that
// frees the attempt's slot.
func (m *Manager) configFailure(host, rev, reason string) (time.Duration, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.track(host)
	if rev == "" || rev != t.delivered {
		return 0, false
	}
	t.fails++
	t.lastErr = reason
	return configBackoff(t.fails), true
}

// cohortFailed runs the cohort-failure transition for s's app.
func (m *Manager) cohortFailed(s *scheduler, rt registry.Route, rec FailureRecord) {
	s.mu.Lock()
	added, superseded, err := failCohort(m.d.Book, s.q, rec)
	s.mu.Unlock()
	if err != nil {
		m.d.Logf("rollout: write failure record %s/%s %s: %v (held in memory)", rec.Account, rec.App, rec.Build, err)
	}
	if len(superseded) > 0 {
		m.d.Logf("rollout: %s/%s build %s failed: superseding attempts past spawn on %v", rec.Account, rec.App, rec.Build, superseded)
	}
	if added {
		m.d.Logf("rollout: %s/%s build %s failed on %s: %s", rec.Account, rec.App, rec.Build, rec.Host, rec.Reason)
		m.emit(rt, EvCohortHalted, "warn", textCohortHalted(rec.Build, m.d.Box, reasonWord(rec.Reason)))
	}
	s.poke()
}

func (m *Manager) stagingRefused(rt registry.Route, build string, err error) {
	m.d.Logf("rollout: %s: build %s refused as a staging error: %v", rt.Host, build, err)
	m.emit(rt, EvStagingRefused, "warn", textStagingRefused(build))
	if m.d.Touch != nil {
		m.d.Touch()
	}
}

// emit logs an event and publishes it to the member's log. text is built
// from build names and reason words only; RedactPaths stays as a second
// guard against a box path in a build name.
func (m *Manager) emit(rt registry.Route, code EventCode, level, text string) {
	m.d.Logf("rollout: %s %s: %s", code, rt.Host, text)
	if m.d.Events != nil {
		m.d.Events.Event(release.RouteAccount(rt), rt.App, rt.Host, level, activator.RedactPaths(text))
	}
}
