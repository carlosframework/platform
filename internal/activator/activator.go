// Package activator is the hibernation state machine: instances hibernate.
// When the agent is given an S3 bucket (CARLOS_HIBERNATE_BUCKET) it stops
// relying on systemd to keep instance processes alive and instead runs them
// as its own children, on demand — "units are for the edge, instances are its
// children". A request for a host with no live process claims the per-host S3
// single-writer lease, restores the DB from S3 if the local copy is missing,
// spawns the instance, and proxies; after an idle window the instance is
// checkpointed back to S3, the lease released, and the process stopped. State
// parks in S3; processes exist only while someone's talking.
//
// Ported from lchat activator.go (Eleven's activator, issue #550 Part 4 v2),
// with the mesh (multi-box placement: gossip/HRW, peer proxying) dropped for
// single-box v1 — `// mesh seam:` comments mark every point where it slots
// back in. Membership of one: hash picks self, leases are uncontested except
// against a previous incarnation of ourselves.
//
// Sidecar co-spawn: a host with a sidecar staged (/data/<host>-sidecar.env)
// gets its `sidecar run` child spawned right after the instance turns
// healthy, and SIGTERMed first at sleep — the sidecar exists exactly while
// its instance is awake, so its lifecycle solves itself. Its own connections
// flow back through the edge (the box pins its hosted names to loopback), so
// the sidecar marks them (SidecarHeader) and the activator excludes them from
// the idle clock — otherwise the pair could never sleep, and an orphaned
// sidecar's reconnect loop would wake the instance right back (see ServeHTTP).
//
// Opt-in is PER HOST (routes.hibernate): with the bucket env set, only
// flagged instances are activator-managed; the rest stay on their systemd
// units and are proxied straight. That's what makes a production canary safe —
// the env ships fleet-wide as a no-op, then flipping one host's flag migrates
// exactly one instance: its unit stops, the flag flips, and the first request
// wakes it here.
//
// The due-time index: scheduled server-side work fires on time even while its
// instance sleeps. At sleep the stop path asks the instance for its earliest
// pending delivery (GET /api/next-due over the socket, admin-gated) and
// records it in the registry (routes.next_due — persisted so it survives
// agent restarts); the sweeper wakes any sleeping host whose time has
// arrived, with no client request. Once up, the instance's own scheduler
// delivers, and the normal idle window puts it back to sleep — which
// re-records the NEXT due time, so the cycle maintains itself. Worst-case
// lateness ≈ one activator sweep interval (≤30s) + spawn + one scheduler tick.
package activator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// SidecarHeader marks every request a co-spawned sidecar makes to its own
// instance through the edge. Marked traffic is activity-invisible: served
// while the instance is awake, refused (503) while it isn't, never a wake.
// The marker is deliberately spoofable-but-harmless: it only DOWNGRADES the
// sender's own requests (no activity credit; 503 while the instance sleeps).
// It cannot suppress other clients' activity stamps and cannot wake anything,
// so an outsider sending it gains nothing.
const SidecarHeader = "X-Carlos-Sidecar"

// Config is the agent-process opt-in, read from env. Nil (bucket unset) keeps
// proxy-only behavior byte-identical: instances run under systemd, the edge
// only proxies.
type Config struct {
	Bucket string        // CARLOS_HIBERNATE_BUCKET (required to enable)
	Region string        // CARLOS_HIBERNATE_REGION (optional; AWS default chain resolves "")
	Prefix string        // CARLOS_HIBERNATE_PREFIX (optional key prefix inside the bucket)
	Idle   time.Duration // CARLOS_HIBERNATE_IDLE (default 15m; seconds-granular, e.g. "90s")
}

// ConfigFromEnv reads the CARLOS_HIBERNATE_* env vars. A nil, nil return
// means the bucket is unset: hibernation disabled, don't construct a Service.
func ConfigFromEnv() (*Config, error) {
	bucket := strings.TrimSpace(os.Getenv("CARLOS_HIBERNATE_BUCKET"))
	if bucket == "" {
		return nil, nil
	}
	cfg := &Config{
		Bucket: bucket,
		Region: strings.TrimSpace(os.Getenv("CARLOS_HIBERNATE_REGION")),
		Prefix: strings.Trim(strings.TrimSpace(os.Getenv("CARLOS_HIBERNATE_PREFIX")), "/"),
		Idle:   15 * time.Minute,
	}
	if v := strings.TrimSpace(os.Getenv("CARLOS_HIBERNATE_IDLE")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("CARLOS_HIBERNATE_IDLE %q: want a positive duration like 15m or 90s", v)
		}
		cfg.Idle = d
	}
	return cfg, nil
}

// hibernatePrefix is the per-instance S3 key prefix: <Prefix>/<host>/ (the
// lease's lock.json is colocated under it by the lease package).
func (c Config) hibernatePrefix(host string) string {
	return HibernatePrefix(c.Prefix, host)
}

// HibernatePrefix is that layout as a free function, exported for the
// verification pass (internal/ops) that restore-drills these replicas. It is
// a function rather than a comment because a drill that guessed the prefix
// wrong would report "no replica" for a perfectly good backup — coverage
// theatre of exactly the kind the drill exists to end.
func HibernatePrefix(prefix, host string) string {
	return path.Join(prefix, host)
}

// mesh seam: Eleven also derived meshPrefix() here — <Prefix>/mesh/members,
// the membership heartbeats' home beside the per-instance prefixes (the
// bucket is the mesh's only shared substrate; instance prefixes are public
// FQDNs and the bare label "mesh" never is one, so they can't collide).

// --- backend seam ------------------------------------------------------------
//
// The state machine's side effects (S3 lease, restore, process spawn) sit
// behind these interfaces so the machine itself is unit-testable with fakes —
// wake coalescing, idle→sleep, and lease-lost stand-down need no AWS.

// Backend is the side-effect seam (Eleven's actBackend). ExecBackend is the
// production implementation for exec-child instances; UnitBackend drives
// carlos-app@ unit tenants; SplitBackend composes the two by the route's
// Backing. Every method takes the full route (Eleven passed bare host/dbPath
// strings) precisely so that composition can dispatch without a registry
// read of its own.
type Backend interface {
	// Acquire claims the per-host single-writer lease. Contention surfaces as
	// errLeaseHeld so the edge can answer 503 + Retry-After.
	Acquire(ctx context.Context, rt registry.Route) (Lease, error)
	// Restore materializes the local DB (rt.DBPath; the backend defaults it)
	// from S3 when it's absent (a no-op when the warm-cache copy is still on
	// disk). fresh reports that the local DB was absent AND no replica
	// existed — a first boot, never a restore. The activator runs the route's
	// Seed exactly then.
	Restore(ctx context.Context, rt registry.Route) (fresh bool, err error)
	// Seed runs the route's declared first-boot initialization (rt.Seed, a
	// JSON argv array) against the instance's own database, before anything
	// has spawned. Called by doWake only on a fresh boot with a seed
	// declared, so it must be safe to assume an empty database — and its
	// failure fails the wake, because a half-seeded instance must not serve.
	Seed(ctx context.Context, rt registry.Route) error
	// Start spawns the instance process and waits until its socket accepts. It
	// also returns the build it execed (the live/<host> symlink target read at
	// spawn), so the sweep can later spot a repoint under a still-running child
	// and converge it. Empty when unknown — the sweep treats that as "don't
	// cycle" (fail-safe).
	Start(ctx context.Context, rt registry.Route) (Proc, string, error)
	// NextDue asks a running instance for its earliest pending scheduled
	// delivery (unix seconds; 0 = nothing scheduled). Queried at sleep time,
	// while the socket still answers, to feed the due-time index.
	NextDue(ctx context.Context, rt registry.Route) (int64, error)
	// HasSidecar reports whether the route's host has a sidecar staged on
	// this box.
	HasSidecar(rt registry.Route) bool
	// StartSidecar spawns the host's sidecar. Fire-and-forget: a sidecar is a
	// pure outbound client with no socket, so there's nothing to health-check —
	// its own connect/backoff loop recovers from a slow start.
	StartSidecar(ctx context.Context, rt registry.Route) (Proc, error)
}

// DueStore persists the due-time index (Eleven's actDueStore) — the registry
// in production (routes.next_due), so a sleeping host's timer survives agent
// restarts instead of dying with the process. *registry.Registry satisfies it
// directly.
type DueStore interface {
	SetNextDue(host string, due int64) error
	DueInstances(now int64) ([]registry.Route, error)
	// EarliestTimers is the hibernation guard's input: host -> soonest armed
	// timer. Read with DueInstances, before the sweep takes a.mu.
	EarliestTimers() (map[string]int64, error)
}

// RouteLookup is the registry read doWake performs before Acquire (design
// §6.8): the edge hands a wake the route it had cached at request time, which
// can be stale by the time the wake actually runs (a config edit landed in
// between); doWake re-reads the committed row so it spawns against
// whatever's really in the registry, not a snapshot. *registry.Registry
// satisfies this directly with its own Get.
type RouteLookup interface {
	Get(host string) (*registry.Route, error)
}

// Lease is a held-but-not-yet-replicating lease (wake in progress; Eleven's
// actLease).
type Lease interface {
	// Replicate trades the lease for running replication of the (now present)
	// local DB; the lease handle is spent on success. syncInterval is the
	// route's replication-class tick (replicationSyncInterval; 0 = stream).
	Replicate(ctx context.Context, dbPath string, syncInterval time.Duration) (Rep, error)
	// Release gives the lease up — the bail-out when a wake fails partway.
	Release(ctx context.Context) error
}

// Rep is running replication coupled to the lease (Eleven's actRep).
type Rep interface {
	// Err reports lost leadership (a lease renewal failed).
	Err() error
	// Close does the final checkpoint/sync and releases the lease.
	Close(ctx context.Context) error
}

// Proc is a running instance child process (Eleven's actProc).
type Proc interface {
	// Stop terminates gracefully (SIGTERM, bounded wait, then SIGKILL).
	Stop(ctx context.Context) error
	// Exited reports whether the process has died on its own.
	Exited() bool
}

// Replication classes — the registry's routes.replication vocabulary
// ("" | stream | batched | daily), mapped to litestream sync intervals by
// replicationSyncInterval.
//
// Aliases, not copies: internal/registry owns the vocabulary now that
// `carlos route --replication` writes the column against it (discussion
// #10), and two independent spellings of the same three strings is exactly
// how a setter and a reader drift into disagreeing about what `daily` means.
const (
	replicationStream  = registry.ReplicationStream  // change-driven ~1s sync — loss window seconds
	replicationBatched = registry.ReplicationBatched // sync at most every 5m — loss window minutes
	replicationDaily   = registry.ReplicationDaily   // sync at wake + every 24h — loss window up to a day
)

// replicationSyncInterval maps a class to the litestream replica sync
// interval it buys. 0 means "keep litestream's default" (1s, change-driven —
// idle ticks make zero S3 calls), which is what stream and the unset ""
// deliberately share so pre-ladder registries keep today's behavior exactly.
func replicationSyncInterval(class string) time.Duration {
	switch class {
	case replicationBatched:
		return 5 * time.Minute
	case replicationDaily:
		return 24 * time.Hour
	}
	return 0
}

// --- state machine -----------------------------------------------------------

// Per-host lifecycle. An absent entry is the fourth state: asleep.
//
//	asleep --request--------------------> waking   (one wake; concurrent
//	waking --wake ok--------------------> awake     requests coalesce on it)
//	waking --wake failed----------------> asleep   (error served; next request retries)
//	awake  --idle timeout / lease lost /
//	          child died----------------> stopping (final checkpoint, release lease)
//	stopping --stop done----------------> asleep   (local DB left as a warm cache)
//
// A request that lands on waking waits (bounded) for the wake; one that lands
// on stopping waits for the stop, then re-enters as a fresh wake.
type actState int

const (
	actWaking actState = iota
	actAwake
	actStopping
)

type actEntry struct {
	host  string
	route registry.Route
	state actState

	ready            chan struct{} // waking: closed when the wake resolves; then check err
	err              error         // waking: the wake's outcome
	stopped          chan struct{} // stopping: closed when the stop completes
	wakeCancel       context.CancelFunc
	stopOutcome      *stopObservation
	sidecarUncertain bool

	// Activity tracking: an instance is idle only when nothing is in flight
	// AND the idle window has passed since the last request finished. In-flight
	// counting (not just timestamps) is what keeps an instance with one open
	// WebSocket awake — the proxy's ServeHTTP blocks for the tunnel's life.
	// (Sidecar-marked requests register in neither — see BeginSidecarRequest.)
	inflight   int
	lastActive time.Time

	rep  Rep
	proc Proc

	// Convergence: the `live/<host>` symlink target this child was spawned
	// against. A running process never re-reads the symlink, so once a ship
	// repoints it, an awake child keeps serving the old build until it's
	// cycled. spawnVersion lets the sweep notice the drift; staleSince is when
	// it first did, so a brief transient (a symlink moved then rolled straight
	// back) doesn't trigger a needless cycle. Both empty/zero until the wake
	// resolves.
	spawnVersion string
	staleSince   time.Time

	// Sidecar co-spawn: the sidecar exists exactly while its instance is
	// awake. All sidecar fields are written under a.mu in the awake state only
	// (wake's attach, the sweeper's restart); a stop flips the state under the
	// same lock first, so stop() owns them uncontended from then on.
	sidecar         Proc          // the co-spawned `sidecar run` child; nil = none running
	sidecarWanted   bool          // the host had a sidecar staged at wake time
	sidecarStarted  time.Time     // when the current sidecar spawned (backoff reset)
	sidecarBackoff  time.Duration // last restart delay (doubles, capped)
	sidecarRetryAt  time.Time     // earliest next restart attempt
	sidecarStarting bool          // a restart's backend.StartSidecar call is in flight, off a.mu (design §6.7)
	// sidecarStartDone is closed by the in-flight restart goroutine when it
	// finishes (installed or discarded), non-nil exactly while
	// sidecarStarting is true. stop() waits on it, bounded by
	// sidecarStopTimeout, instead of polling sidecarStarting.
	sidecarStartDone chan struct{}

	// pendingStop marks a stop whose proc.Stop returned ErrStillRunning
	// (design §6.3): termination is unproven, so stop() returned without
	// releasing the lease or forgetting the entry, and the entry stays in
	// stopping. sweepOnce (and, during Shutdown, finishPendingStops) polls
	// proc.Exited() for every pendingStop entry and finishes the stop
	// (finishPendingStop) the moment it's proven.
	pendingStop bool
	// stopRetrying is true while a retried proc.Stop call for a still-running
	// pendingStop entry is in flight, so finishPendingStops does not launch a
	// second one on top of it. stopRetriedAt is when the last retry was
	// issued; finishPendingStops waits actStopTimeout between retries, the
	// same cadence proc.Stop itself is bounded by.
	stopRetrying  bool
	stopRetriedAt time.Time
}

// Sidecar restart pacing — Restart=always semantics without a supervisor: the
// sweeper redoes a dead sidecar with exponential backoff, capped, and a run
// that survived sidecarHealthyRun earns a fresh backoff (so one crash a day
// never escalates to the cap).
const (
	sidecarRestartBase = 2 * time.Second
	sidecarRestartMax  = time.Minute
	sidecarHealthyRun  = time.Minute
)

// sidecarStopTimeout serves two related bounds. First, its name: the
// sidecar's own stop at sleep time. `sidecar run` has no drain handler, so
// the SIGTERM is effectively immediate, and the SIGKILL fallback behind this
// timeout is insurance. Second (design §6.7): how long stop() waits on
// sidecarStartDone for an in-flight sidecar restart to land before giving up
// and proceeding on whatever e.sidecar currently is. The restart goroutine's
// own entry-identity check makes that second wait purely a promptness
// trade-off, never a correctness one. Nothing is orphaned or misplaced
// whether it fires in time or times out.
const sidecarStopTimeout = 5 * time.Second

// stopDiscardedSidecar stops a sidecar process a restart attempt returned
// but could not install. The wake it belonged to moved on (stopped, or
// replaced by a fresh wake of the same host) while the call was in flight.
// Bounded by sidecarStopTimeout so a wedged Stop can't leak the goroutine
// forever; fire-and-forget, since nothing is waiting on this beyond the
// process actually dying.
func stopDiscardedSidecar(sc Proc) {
	if sc == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), sidecarStopTimeout)
		defer cancel()
		sc.Stop(ctx) //nolint:errcheck
	}()
}

// Build convergence: how long an awake child may serve a symlink-stale binary
// before the sweep gracefully cycles it, and how many to cycle per tick.
//   - ConvergeGrace comfortably exceeds one sweep interval (≤30s) and a
//     sidecar's ~32s reconnect, so a genuinely-persistent drift is required —
//     a symlink that moved then rolled straight back never trips it, and a
//     briefly-busy host gets a chance to idle-hibernate (which converges for
//     free) first.
//   - one per tick staggers a fleet-wide ship across sweeps instead of blipping
//     every host's connections at once.
//
// Convergence is a latency/observability fix, not urgent (the supply-chain bake
// window already holds releases), so a leisurely, gentle cadence is right.
const (
	ConvergeGrace             = 90 * time.Second
	maxConvergeCyclesPerSweep = 1
)

// ConvergeDecision is the pure state machine behind build convergence: given
// the symlink target read this tick (cur/readErr), the build the child execed
// (spawnVer), and when the drift was first seen (staleSince), it says whether
// to cycle now and returns the staleSince to carry forward. Split out so the
// grace/reset logic is unit-testable without a live activator. Three cases:
//   - read error: unknown — neither cycle nor clear the grace; retry next tick.
//   - converged / rolled-back / nothing to compare (cur=="" or spawnVer=="" or
//     cur==spawnVer): clear the grace clock, don't cycle.
//   - stale (symlink moved since spawn): start the grace clock on first sight,
//     cycle once the drift has persisted past grace.
func ConvergeDecision(cur string, readErr error, spawnVer string, staleSince, now time.Time, grace time.Duration) (cycle bool, nextStale time.Time) {
	switch {
	case readErr != nil:
		return false, staleSince
	case cur == "" || spawnVer == "" || cur == spawnVer:
		return false, time.Time{}
	default:
		if staleSince.IsZero() {
			staleSince = now
		}
		return now.Sub(staleSince) >= grace, staleSince
	}
}

// wakeWaitBound caps how long a request queues on someone else's wake or stop
// before giving up with 503 — a wedged wake must not pile up connections
// forever. A var so tests can shrink it.
var wakeWaitBound = 30 * time.Second

// errLeaseHeld: the per-host lease is held elsewhere. On one box this means a
// previous incarnation hasn't released (crashed agent; lease expires within
// ~lease.LeaseTTL) — the edge answers 503 with Retry-After.
type errLeaseHeld struct {
	holder     string
	retryAfter time.Duration
}

func (e *errLeaseHeld) Error() string {
	return fmt.Sprintf("instance lease held by %q (retry in %s)", e.holder, e.retryAfter)
}

var errWakeTimeout = errors.New("timed out waiting for instance wake")

// Service is the activator (Eleven's activatorSvc). It structurally satisfies
// the edge package's Activator interface — the edge never imports this
// package: the dependency points activator→edge only (backend_exec.go takes
// edge.Cache and edge.ListenControl; serve calls edge.MarkAnswered), and the
// seam back is the interface the edge declares for itself.
type Service struct {
	cfg     Config
	backend Backend
	due     DueStore
	now     func() time.Time             // a seam for the unit tests' clock
	liveVer func(string) (string, error) // live/<host> symlink target; a seam for tests

	// Routes, when non-nil, is read by doWake before Acquire (design §6.8)
	// to refresh the route against the registry's committed row rather than
	// spawning against the copy the edge cached at request time. Nil (every
	// test that doesn't wire it, and any caller that doesn't set it) keeps
	// today's behaviour: the wake runs on the route it was handed.
	Routes RouteLookup

	// Logs, when non-nil, receives member-visible platform events (wake
	// outcomes, restart bounces) for `carlos logs` — set before Start, like
	// the backend's own Logs field. Nil (every test, a box without the
	// shipping loop) emits nothing.
	Logs EventSink

	// mesh seam: Eleven kept the multi-box placement layer here (mesh *meshSvc):
	// requests for hosts whose HRW owner is another live box were proxied
	// there, and the due-time sweeper only woke hosts this box owned. Nil
	// meant a single box — hashing would pick self everywhere, so no mesh
	// codepath was touched at all. Single-box v1 drops the field; it re-enters
	// with the mesh port.

	mu                sync.Mutex
	entries           map[string]*actEntry
	fences            map[string]uint64
	tokenPreparations map[string]chan struct{}
	stopHistory       map[string]*stopObservation

	sweepStop chan struct{}
	sweepDone chan struct{}

	// OnWake, when set, is called with the host after EVERY successful wake
	// — fleet boxes use it to publish a binding object to the deployment
	// bucket (customer-fleets plan, Task 6) naming this box as the current
	// holder of host's lease; nil (every non-fleet deployment) is a pure
	// no-op. Deliberately a callback rather than a fleet-aware field on
	// Config: the activator has no notion of "fleet" anywhere else in this
	// package, and threading FleetName/BoxLabel through Config would leak a
	// customer-fleets concept into a package that otherwise only knows
	// hosts, leases, and processes. wake() invokes it in its own goroutine
	// (see below) so a slow or failing publish can never delay a request
	// that's waiting on this same wake.
	OnWake func(host string)
}

// New wires the state machine to its side-effect backend and due-time store.
// In production due is the *registry.Registry itself.
func New(cfg Config, backend Backend, due DueStore) *Service {
	a := &Service{
		cfg:     cfg,
		backend: backend,
		due:     due,
		now:     time.Now,
		entries: make(map[string]*actEntry),
	}
	// The convergence sweep's live/<host> reader. The exec backend knows the
	// symlink layout (OptDir is its field, not a package global — Eleven used a
	// global here); any other backend — the unit tests' fakes — leaves
	// convergence off ("" = unknown → never cycle) unless the test wires
	// a.liveVer itself.
	if lv, ok := backend.(interface {
		LiveVersion(host string) (string, error)
	}); ok {
		a.liveVer = lv.LiveVersion
	} else {
		a.liveVer = func(string) (string, error) { return "", nil }
	}
	return a
}

// begin registers a request against rt's instance, waking it if asleep.
//
// stamp is what separates a visitor from the platform's own clock. Both take
// the in-flight count — a delivery in progress must never be cut off by a
// concurrent sweep — but only a visitor's release moves lastActive. A
// scheduled tick that stamped would reset the idle window on every fire, so
// any schedule tighter than that window would pin its instance awake forever
// for however little work the handler does.
func (a *Service) begin(ctx context.Context, rt registry.Route, stamp bool) (release func(), err error) {
	deadline := time.NewTimer(wakeWaitBound)
	defer deadline.Stop()
	for {
		a.mu.Lock()
		if a.fences[rt.Host] != 0 {
			a.mu.Unlock()
			return nil, ErrFenced
		}
		e := a.entries[rt.Host]
		if e == nil {
			// Asleep → kick off ONE wake; this request and any latecomers all
			// coalesce on e.ready rather than racing a second lease claim
			// (singleflight). The wake runs detached so even its initiator is
			// held to the same bounded wait as everyone queued behind it.
			//
			// FALL THROUGH to the switch holding the lock — the initiator
			// waits on the entry IT created. The old shape unlocked and
			// re-read the map, and a wake that FAILED inside that one-
			// preemption window had already deleted its entry: the initiator
			// found nothing and started a second wake — two lease acquires
			// and two restore attempts per request (#184, seen only as a
			// loaded-suite test flake because the window is that narrow).
			e = &actEntry{host: rt.Host, route: rt, state: actWaking, ready: make(chan struct{})}
			a.entries[rt.Host] = e
			go a.wake(e)
		}

		switch e.state {
		case actAwake:
			// Stand down synchronously-detected failure: a dead child or a
			// lost lease found at request time turns into a stop, and the
			// request waits for it then re-wakes — recovery is the routine
			// wake path.
			if repErr := e.rep.Err(); repErr != nil || e.proc.Exited() {
				if repErr != nil {
					log.Printf("activator: LEASE LOST for %s (%v) — standing down", e.host, repErr)
				} else {
					log.Printf("activator: instance %s exited unexpectedly — recycling", e.host)
				}
				a.beginStopLocked(e)
				a.mu.Unlock()
				continue
			}
			e.inflight++
			a.mu.Unlock()
			return a.releaseFunc(e, stamp), nil

		case actWaking:
			ready := e.ready
			a.mu.Unlock()
			select {
			case <-ready:
				// A failed wake reports to every coalesced waiter (retrying
				// here would turn one bad wake into a storm); a successful
				// one loops to register against the now-awake entry.
				if e.err != nil {
					return nil, e.err
				}
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-deadline.C:
				return nil, errWakeTimeout
			}

		case actStopping:
			stopped := e.stopped
			a.mu.Unlock()
			select {
			case <-stopped:
				continue // entry is gone; loop wakes it fresh
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-deadline.C:
				return nil, errWakeTimeout
			}
		}
	}
}

// beginRequest is begin for member traffic: activity counts.
func (a *Service) beginRequest(ctx context.Context, rt registry.Route) (release func(), err error) {
	return a.begin(ctx, rt, true)
}

// errSidecarAsleep: a sidecar-marked request arrived for a host with no awake
// instance. Sidecar traffic never wakes anything — the activator itself spawns
// the sidecar as part of a wake, so a marked request for a sleeping host is
// either a stray reconnect racing a stop or an outsider spoofing the marker;
// both get a 503 and change nothing.
var errSidecarAsleep = errors.New("instance asleep; sidecar requests do not wake it")

// BeginSidecarRequest is beginRequest for sidecar-marked traffic: pass it
// through to an awake instance WITHOUT registering activity — no in-flight
// count, no lastActive stamp (the sidecar's own long-lived WebSocket must not
// hold its instance awake; that non-count is the whole reason the pair can
// sleep) — and refuse, rather than wake, when the instance is asleep or
// stopping.
func (a *Service) BeginSidecarRequest(ctx context.Context, rt registry.Route) error {
	deadline := time.NewTimer(wakeWaitBound)
	defer deadline.Stop()
	for {
		a.mu.Lock()
		if a.fences[rt.Host] != 0 {
			a.mu.Unlock()
			return ErrFenced
		}
		e := a.entries[rt.Host]
		if e == nil {
			a.mu.Unlock()
			return errSidecarAsleep
		}
		switch e.state {
		case actAwake:
			// Same dead-child / lost-lease detection as a member request, but
			// the recovery stops at the stop: the loop then finds a stopping
			// (or absent) entry and turns this request away instead of
			// chaining into a re-wake.
			if repErr := e.rep.Err(); repErr != nil || e.proc.Exited() {
				if repErr != nil {
					log.Printf("activator: LEASE LOST for %s (%v) — standing down", e.host, repErr)
				} else {
					log.Printf("activator: instance %s exited unexpectedly — recycling", e.host)
				}
				a.beginStopLocked(e)
				a.mu.Unlock()
				continue
			}
			a.mu.Unlock()
			return nil

		case actWaking:
			// Joining a wake someone else started is fine — the co-spawned
			// sidecar boots moments before its entry flips awake, so its first
			// dial can land in that sliver; joining can't initiate anything.
			// A failed wake just reads as asleep (the member path already
			// logged it).
			ready := e.ready
			a.mu.Unlock()
			select {
			case <-ready:
				if e.err != nil {
					return errSidecarAsleep
				}
				continue
			case <-ctx.Done():
				return ctx.Err()
			case <-deadline.C:
				return errWakeTimeout
			}

		default: // actStopping — the stop exists to shed exactly this connection
			a.mu.Unlock()
			return errSidecarAsleep
		}
	}
}

// mesh seam: Eleven exposed hasLiveEntry(host) here — the mesh's "already
// living here" check (waking and stopping both counted: a waking host is
// committed to this box, and a stopping one still holds the lease, so
// proxying it away would only trade a short wait for a loud lease race) —
// and awakeCount() for the fleet status page.

func (a *Service) releaseFunc(e *actEntry, stamp bool) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			a.mu.Lock()
			e.inflight--
			if stamp {
				e.lastActive = a.now()
			}
			a.mu.Unlock()
		})
	}
}

// wake drives asleep→awake: lease, restore-if-missing, spawn, replicate,
// co-spawn the sidecar. It runs on the first requester's goroutine but under
// its own generous timeout, detached from that request's context — queued
// requests still need the wake to finish even if the requester who started it
// hangs up.
func (a *Service) wake(e *actEntry) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	a.mu.Lock()
	e.wakeCancel = cancel
	if a.fences[e.host] != 0 {
		cancel()
	}
	a.mu.Unlock()
	wakeStart := a.now()
	w, err := a.doWake(ctx, e.route)
	if w != nil {
		w.wakeTook = a.now().Sub(wakeStart)
	}

	// The member-facing record of this wake (spec §5): composed here, where
	// the route and the whole error are in hand — the journal line below the
	// backends already write stays exactly as it was.
	if err != nil {
		emitEvent(a.Logs, e.route, "error", memberSafeWakeReason(err))
	} else {
		emitEvent(a.Logs, e.route, "info", wakeEventMessage(w))
	}

	a.mu.Lock()
	if err != nil {
		e.err = err
		outcome := &stopObservation{uncertain: true}
		if w != nil && w.stopOutcome != nil {
			outcome = w.stopOutcome
		}
		a.rememberStopLocked(e.host, outcome)
		delete(a.entries, e.host) // next request retries from scratch
	} else {
		e.state = actAwake
		e.rep, e.proc = w.rep, w.proc
		e.sidecar, e.sidecarWanted = w.sidecar, w.sidecarWanted
		e.sidecarUncertain = w.sidecarUncertain
		e.sidecarStarted = a.now()
		e.sidecarBackoff = 0
		e.sidecarRetryAt = time.Time{} // a wake-time spawn failure retries on the next sweep
		e.lastActive = a.now()
		// The build this child actually execed, captured at Start() inside the
		// backend (not re-read here — a ship during the wake window would make a
		// re-read name the new target while the process runs the old binary, and
		// the sweep would never converge it). Empty = unknown → the sweep won't
		// cycle. Fresh wake, so it can't be stale yet.
		e.spawnVersion = w.spawnVersion
		e.staleSince = time.Time{}
		if a.fences[e.host] != 0 {
			a.beginStopLocked(e)
		}
		if a.OnWake != nil && a.fences[e.host] == 0 {
			// Fire-and-forget, off this goroutine: e.host is read once here,
			// before this goroutine can be reused for anything else — the
			// hook must never share e.host's own goroutine's fate (a wedged
			// bucket Put must not hold e.ready closed any longer than the
			// wake itself already takes).
			host := e.host
			go a.OnWake(host)
		}
	}
	a.mu.Unlock()
	close(e.ready)
}

// wakeEventMessage is the member-facing wake line, split out so the one thing
// an app can actually scrape has a test of its own.
//
// It carries the wake's timing because an instance cannot time its own wake:
// the activator execs the binary, the process starts, opens SQLite, runs its
// migrations and parses its templates, and only THEN can the app's own code
// observe anything. So a cold-start budget's most important number is the one
// the app structurally cannot produce, and every app on the platform meets
// the same wall (discussion #6).
//
// Two figures, because one would not settle the question the budget is
// really asking. `spawn` is Backend.Start alone — exec to the socket
// accepting, which is the app's OWN boot and none of the platform's work.
// The total around it is the lease, the restore, the seed and replication.
// An app reading "woke in 1.4s (spawn 1.2s)" knows its boot is the problem;
// reading "woke in 1.4s (spawn 200ms)" knows it is not, which is the
// distinction #6 says cannot be made at all today.
//
// Rounded to a millisecond: this is a log line a person reads and a script
// greps, and microseconds of a multi-hundred-millisecond wake are noise that
// makes both harder.
func wakeEventMessage(w *wokenInstance) string {
	msg := "instance woke"
	if w == nil {
		return msg
	}
	if w.wakeTook > 0 {
		msg += " in " + w.wakeTook.Round(time.Millisecond).String()
		if w.spawnTook > 0 {
			msg += " (spawn " + w.spawnTook.Round(time.Millisecond).String() + ")"
		}
	}
	if w.spawnVersion != "" {
		msg += " (version " + w.spawnVersion + ")"
	}
	return msg
}

// wokenInstance is a successful wake's yield. sidecar is nil when the host has
// none staged — or when the spawn failed, which is deliberately not an error:
// members > bots, so a host whose sidecar won't start still serves (the
// sweeper retries via sidecarWanted).
type wokenInstance struct {
	stopOutcome      *stopObservation
	sidecarUncertain bool
	rep              Rep
	proc             Proc
	sidecar          Proc
	sidecarWanted    bool
	spawnVersion     string // live/<host> target read at exec — for build convergence
	// spawnTook is how long Backend.Start took: exec to the socket accepting,
	// which is the instance's OWN boot and nothing of the platform's. wakeTook
	// is the whole wake around it, filled in by wake() rather than here
	// because the caller owns the clock that bounds it.
	//
	// They exist because an instance cannot time its own wake — almost all of
	// it happens before the app's code can observe anything — so the figure
	// an app most wants for a cold-start budget is the one it structurally
	// cannot produce (discussion #6). Reported on the wake event, where
	// `carlos logs` already carries the line.
	spawnTook time.Duration
	wakeTook  time.Duration
}

func (a *Service) doWake(ctx context.Context, rt registry.Route) (*wokenInstance, error) {
	host := rt.Host
	w := &wokenInstance{stopOutcome: &stopObservation{}}
	if ctx.Err() != nil || !a.wakeAllowed(host) {
		return w, ErrFenced
	}

	// 0. Refresh against the registry's committed row (design §6.8): the
	// edge cached rt at request time, and a config edit (provision, a path
	// change, a residence move) can land between that cache and this wake
	// actually running. Spawning against a stale DBPath/Socket would boot
	// the instance onto the wrong place on disk or bind the wrong socket, so
	// the wake re-reads the row it's actually about to spawn and carries
	// that forward. Every step below reads rt, not the edge's copy.
	if a.Routes != nil {
		fresh, err := a.Routes.Get(rt.Host)
		if err != nil {
			return w, fmt.Errorf("%s: route lookup: %w", rt.Host, err)
		}
		if fresh == nil {
			return w, fmt.Errorf("%s: no route", rt.Host)
		}
		if fresh.DBPath != rt.DBPath || fresh.Socket != rt.Socket {
			log.Printf("activator: %s: route refreshed: db %q -> %q socket %q -> %q", rt.Host, rt.DBPath, fresh.DBPath, rt.Socket, fresh.Socket)
		}
		rt = *fresh
		a.mu.Lock()
		if e := a.entries[rt.Host]; e != nil {
			e.route = rt
		}
		a.mu.Unlock()
	}

	// 0.5. Refuse a fenced or conflicting row before it ever reaches Acquire
	// or Restore (design §6.8). The in-Start/in-Seed refusal below still
	// exists as the second line of defense, but by the time either of those
	// runs the lease is already held and Restore has already written to
	// disk. For a fenced row that means restoring into a database a
	// migration journal says is being vacated, and for a conflict row it
	// means writing one host's database into another host's instance
	// directory. Checking here, on the row this wake just refreshed against,
	// closes both before either write happens.
	if c, ok := a.backend.(Classifier); ok {
		if layout, reason := c.Layout(rt); layout == LayoutFenced || layout == LayoutConflict {
			return w, fmt.Errorf("%s: refusing to wake: %s", rt.Host, reason)
		}
	}

	// 1. The lease first: everything after this line is done as the prefix's
	// single writer. Contention is not retried here — on one box it means a
	// previous incarnation hasn't released; tell the client to come back after
	// the TTL instead of stalling its request.
	lease, err := a.backend.Acquire(ctx, rt)
	if err != nil {
		if lease != nil {
			w.stopOutcome.uncertain = true
			w.stopOutcome.leaseReleased = lease.Release(ctx) == nil
		}
		var held *errLeaseHeld
		if errors.As(err, &held) {
			log.Printf("activator: LEASE HELD for %s by %q — a previous incarnation hasn't released; refusing to wake (retry after %s)",
				host, held.holder, held.retryAfter)
		}
		return w, err
	}

	if ctx.Err() != nil || !a.wakeAllowed(host) {
		w.stopOutcome.leaseReleased = lease.Release(ctx) == nil
		return w, ErrFenced
	}
	// 2. Restore the DB from S3 when the local copy is gone — the restore must
	// happen *under* the lock (restoring without it could later shadow newer
	// S3 state written by the true holder). When it's still on disk it is the
	// warm cache: on one box, with the lease held, the local copy can only be
	// what we ourselves checkpointed at the last sleep.
	fresh, err := a.backend.Restore(ctx, rt)
	if err != nil {
		w.stopOutcome.leaseReleased = lease.Release(ctx) == nil
		return w, fmt.Errorf("restore %s: %w", host, err)
	}

	// 3. First-boot seed, strictly between the restore and the spawn — so it
	// runs before Start's first health probe, and a brand-new instance is born
	// seeded rather than briefly serving an empty database. fresh is the
	// backend's one fact worth keeping: the local DB was absent AND no replica
	// existed, so a restore can never be mistaken for a first boot and a seed
	// can never run over recovered data. A seed that fails fails the WHOLE
	// wake (the Start-failure precedent: release the lease, surface the
	// error) — a half-seeded instance must not serve.
	if ctx.Err() != nil || !a.wakeAllowed(host) {
		w.stopOutcome.leaseReleased = lease.Release(ctx) == nil
		return w, ErrFenced
	}
	if fresh && rt.Seed != "" {
		w.stopOutcome.uncertain = true
		if err := a.backend.Seed(ctx, rt); err != nil {
			if errors.Is(err, ErrSeedUnproven) {
				// A SIGKILL survivor of the seed may still be writing the
				// database: releasing the lease here would be exactly the
				// write-after-release hazard the lease exists to prevent
				// (design §6.2), so it is left for its own TTL to expire,
				// the same way stop() leaves ErrStillRunning.
				log.Printf("activator: %s: %v; leaving the lease to its TTL", host, err)
			} else {
				w.stopOutcome.leaseReleased = lease.Release(ctx) == nil
			}
			return w, fmt.Errorf("seed %s: %w", host, err)
		}
		w.stopOutcome.uncertain = false
	}

	// 4. Spawn before replication starts: a fresh instance creates its own DB
	// on boot, so waiting for the socket guarantees the file exists for
	// litestream to open. Writes that land in the gap are picked up by the
	// replica's first sync.
	// Timed, because this is the half an app CANNOT see. Backend.Start execs
	// the binary and waits until its socket accepts, so it contains the whole
	// of the instance's own boot — opening SQLite, running migrations,
	// parsing templates — and none of the platform's lease, restore or
	// replication work. An app measuring its own TTFB starts the clock after
	// all of it (discussion #6).
	if ctx.Err() != nil || !a.wakeAllowed(host) {
		w.stopOutcome.leaseReleased = lease.Release(ctx) == nil
		return w, ErrFenced
	}
	w.stopOutcome.uncertain = true
	spawnStart := a.now()
	proc, spawnVer, err := a.backend.Start(ctx, rt)
	spawnTook := a.now().Sub(spawnStart)
	w.proc = proc
	if err != nil {
		if proc != nil {
			a.cleanupFailedWake(ctx, w, lease)
		} else {
			w.stopOutcome.leaseReleased = lease.Release(ctx) == nil
		}
		return w, fmt.Errorf("start %s: %w", host, err)
	}

	if ctx.Err() != nil || !a.wakeAllowed(host) {
		a.cleanupFailedWake(ctx, w, lease)
		return w, ErrFenced
	}
	// 5. Trade the held lease for running replication, at the route's
	// replication-class sync interval (the per-plan durability ladder).
	// The DB path rides the route; when empty the backend defaults it to
	// <DataDir>/<host>.db internally (Eleven defaulted here via a package
	// global — base dirs are backend fields now).
	rep, err := lease.Replicate(ctx, rt.DBPath, replicationSyncInterval(rt.Replication))
	w.rep = rep
	if err != nil {
		a.cleanupFailedWake(ctx, w, lease)
		return w, fmt.Errorf("replicate %s: %w", host, err)
	}

	// 6. Co-spawn the sidecar, last — only once the instance is healthy and
	// replicating, so the sidecar always boots against a live instance (its
	// marked requests pass through the edge while we're awake). A spawn
	// failure is loud but never fails the wake: members come before bots, and
	// the sweeper retries with backoff.
	w.rep, w.spawnVersion, w.spawnTook = rep, spawnVer, spawnTook
	w.stopOutcome = nil
	if ctx.Err() != nil || !a.wakeAllowed(host) {
		return w, nil
	}
	if a.backend.HasSidecar(rt) {
		w.sidecarWanted = true
		if sc, err := a.backend.StartSidecar(ctx, rt); err != nil {
			w.sidecarUncertain = true
			w.sidecar = sc
			if sc == nil {
				log.Printf("activator: SIDECAR for %s failed to start: %v — serving without it (the sweep retries)", host, err)
			} else {
				log.Printf("activator: SIDECAR for %s failed to start: %v — retaining returned process", host, err)
			}
		} else {
			w.sidecar = sc
		}
	}
	return w, nil
}

// actStopTimeout bounds a graceful instance stop (the instance's own SIGTERM
// drain is expected ~10s; leave headroom before the SIGKILL).
const actStopTimeout = 20 * time.Second

// beginStopLocked flips an awake entry to stopping and kicks the stop off; the
// caller holds a.mu. In-flight requests are not waited for (the caller's
// SIGTERM drain inside actStopTimeout is what covers them). Callers: the
// idle sweep (instance has been idle past cfg.Idle), a dead child, a lost
// lease (open requests on either of the last two are already doomed), and
// Bounce (config changed — the instance may be mid-request, but the drain
// still gives it actStopTimeout to finish before SIGKILL).
func (a *Service) beginStopLocked(e *actEntry) {
	e.state = actStopping
	e.stopped = make(chan struct{})
	go a.stop(e)
}

// Owns reports whether host has a live entry in ANY state — waking,
// awake, or stopping. This is the external-socket advisory's predicate
// (issue #17): while an entry exists, whatever is serving the host's
// socket is this activator's own child — possibly still binding its
// listener, or draining SIGTERM — so any-state presence, not awake-only,
// is what keeps the advisory from calling the activator's own children
// strays.
func (a *Service) Owns(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.entries[host] != nil
}

// IdleWindow is cfg.Idle, for the box-side reporters that must tell a member
// whether their schedule is tight enough to hold the instance resident. Read
// only; the window is fixed at construction from CARLOS_HIBERNATE_IDLE.
func (a *Service) IdleWindow() time.Duration { return a.cfg.Idle }

// Bounce initiates a graceful stop of host's RUNNING instance so that
// its next wake — the next request, or its schedule — respawns it with
// a freshly composed environment. This is config delivery's restart
// half: the analogue of the unit path's try-restart, with the same
// caveat that in-flight requests are not waited for. It never starts
// anything: not-awake (waking, stopping, asleep, unknown) is a no-op,
// and the instance picks the new config up at its natural next wake.
func (a *Service) Bounce(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entries[host]
	if e == nil || e.state != actAwake {
		return false
	}
	emitEvent(a.Logs, e.route, "info", "instance restarting (carlos restart)")
	a.beginStopLocked(e)
	return true
}

// stop drives awake→asleep: stop the child (its SIGTERM drain is the final
// write), checkpoint what's on disk to S3 and release the lease, then forget
// the entry. The local DB stays in place — it's the warm cache for the next
// wake; S3 is the durable truth under the lease.
func (a *Service) stop(e *actEntry) {
	outcome := &stopObservation{sidecarStop: e.sidecar == nil, sidecarExited: e.sidecar == nil, uncertain: e.sidecarUncertain}
	// The deliberate-stop marker for the member's timeline: hibernation,
	// convergence cycling, bounce, shutdown all pass through here, so an
	// "exited" line WITHOUT this line before it reads as what it is — a
	// crash.
	emitEvent(a.Logs, e.route, "info", "instance stopping")

	// A sidecar restart (sweepOnce) runs its backend.StartSidecar call off
	// a.mu (design §6.7) and may still be in flight when a stop begins. Wait,
	// bounded by sidecarStopTimeout, for it to land: either it installs a
	// fresh e.sidecar in time and the co-stop below stops that one directly,
	// or it doesn't and the restart goroutine's own entry-identity check (it
	// re-reads a.entries[host] on the far side of the call) finds this entry
	// gone or stopping and stops whatever it started instead. Either way
	// nothing is left orphaned; this wait only decides which of the two
	// stops it. sidecarStartDone is closed by the restart goroutine when it
	// finishes, however it finishes, so this waits on that signal directly
	// rather than polling sidecarStarting on a timer.
	a.mu.Lock()
	startDone := e.sidecarStartDone
	a.mu.Unlock()
	if startDone != nil {
		select {
		case <-startDone:
		case <-time.After(sidecarStopTimeout):
		}
	}

	// Co-stop, sidecar FIRST — before the next-due probe and the instance's
	// own SIGTERM. Two reasons: the sidecar must never outlive its instance
	// (an orphan's reconnect loop would be a standing wake source — the
	// ping-pong this feature exists to prevent — and its scheduled work would
	// keep firing into a host we're about to stop), and with the sidecar gone
	// first, the schedule the next-due probe reads can't shift under it.
	if e.sidecar != nil {
		scCtx, scCancel := context.WithTimeout(context.Background(), sidecarStopTimeout)
		err := e.sidecar.Stop(scCtx)
		outcome.sidecarStop, outcome.sidecarExited = err == nil, e.sidecar.Exited()
		if err != nil {
			log.Printf("activator: stop sidecar %s: %v", e.host, err)
		}
		scCancel()
	}

	// The due-time index: ask the instance for its earliest pending scheduled
	// delivery BEFORE stopping it — the socket dies with the process. (When the
	// stop was triggered by a dead child, the query just fails fast.) Any
	// failure records 0, i.e. "sleeps until a request": a missed probe must
	// degrade to pre-index behavior, never block or crash the sleep. A due time
	// already in the past is recorded as-is and the sweeper wakes the host on
	// its next tick — there is deliberately no minimum-sleep guard beyond
	// that. The idle sweep alone would make thrash impossible (an awake
	// instance only sleeps after a full idle window), but Bounce breaks that
	// bound on purpose: it can stop an instance shortly after it woke, so
	// consecutive wake/sleep cycles are bounded by config-change frequency,
	// not cfg.Idle. That's accepted — a bounce is rare relative to request
	// traffic, and each cycle is still a bounded SIGTERM drain, not a busy
	// spin.
	dueCtx, cancelDue := context.WithTimeout(context.Background(), 5*time.Second)
	due, err := a.backend.NextDue(dueCtx, e.route)
	cancelDue()
	if err != nil {
		log.Printf("activator: next-due probe %s: %v — recording none (it sleeps until a request)", e.host, err)
		due = 0
	}
	if err := a.due.SetNextDue(e.host, due); err != nil {
		log.Printf("activator: record next-due %s: %v", e.host, err)
	} else if due > 0 {
		log.Printf("activator: %s next scheduled delivery at %s — will wake for it", e.host, time.Unix(due, 0).UTC().Format(time.RFC3339))
	}

	// Separate budgets: a SIGTERM drain that runs long must not eat the final
	// checkpoint's time — the S3 sync is the part that makes sleep durable.
	procCtx, cancelProc := context.WithTimeout(context.Background(), actStopTimeout)
	defer cancelProc()
	if e.proc != nil {
		err = e.proc.Stop(procCtx)
		if errors.Is(err, ErrStillRunning) {
			// The lease is never released over an unproven termination
			// (design §6.3, codex R2-5): stop() bails out here rather than
			// falling through to the checkpoint and lease release below,
			// leaving the entry in stopping with pendingStop set.
			// sweepOnce polls proc.Exited() for it and calls finishStop,
			// the rest of what this function would have done, the moment
			// termination is actually proven.
			log.Printf("activator: stop %s: %v; keeping the lease until termination is proven", e.host, err)
			a.mu.Lock()
			e.pendingStop = true
			e.stopOutcome = outcome
			// The call just above is this entry's first stop attempt, and it
			// was already bounded by actStopTimeout. Recording it here is
			// what makes finishPendingStops' own cadence a true actStopTimeout
			// apart from THIS attempt, rather than firing a redundant retry
			// the moment pendingStop becomes visible to it.
			e.stopRetriedAt = a.now()
			a.mu.Unlock()
			return
		}
		outcome.mainStop, outcome.mainExited = err == nil, e.proc.Exited()
	} else {
		err = ErrStopUnproven
	}
	if err != nil {
		log.Printf("activator: stop %s: %v", e.host, err)
	}
	a.finishStop(e, outcome)
}

// finishPendingStop finishes a stop that was left pending because proc.Stop
// returned ErrStillRunning (design §6.3): now that proc.Exited() has proven
// termination, spec §6.3 calls for retrying proc.Stop once more before
// declaring the main process closed. Spec §6.3 says "sweepOnce retries
// proc.Stop on its cadence until done closes", so outcome.mainStop reflects
// an actual observation rather than an assumption baked in at the
// ErrStillRunning return. A unitProc that has already exited takes its
// done branch and returns nil immediately; a childProc's Stop is a no-op
// on an already-exited process either way, so retrying costs nothing once
// the process is well and truly gone. mainExited is unconditionally true:
// the exit that made this entry eligible for this pass IS that proof,
// whatever this retried Stop call itself reports.
func (a *Service) finishPendingStop(e *actEntry, outcome *stopObservation) {
	ctx, cancel := context.WithTimeout(context.Background(), actStopTimeout)
	err := e.proc.Stop(ctx)
	cancel()
	outcome.mainStop, outcome.mainExited = err == nil, true
	if err != nil {
		log.Printf("activator: stop %s: %v", e.host, err)
	}
	a.finishStop(e, outcome)
}

// finishPendingStops scans for entries left pending because proc.Stop
// returned ErrStillRunning (design §6.3, codex R2-5) and finishes every one
// whose proc has since exited, via finishPendingStop. Called from
// sweepOnce's own tick and, once more, from Shutdown. The sweeper is
// stopped by the time Shutdown runs, so without this second call a process
// that exits during shutdown would never get its final checkpoint. The
// caller holds a.mu.
func (a *Service) finishPendingStops() {
	for _, e := range a.entries {
		if !e.pendingStop || e.proc == nil {
			continue
		}
		if e.proc.Exited() {
			e.pendingStop = false
			outcome := e.stopOutcome
			if outcome == nil {
				outcome = &stopObservation{}
			}
			go a.finishPendingStop(e, outcome)
			continue
		}
		// Still running: spec §6.3 says sweepOnce retries proc.Stop on its
		// own cadence until done closes, and that applies here too, not only
		// once termination has already been proven some other way. Without
		// this, a stop whose first Control.Stop was itself lost (the socket
		// refused, a 502 mid-roll) never asks again, and the entry sits in
		// stopping holding the lease until the agent restarts.
		if e.stopRetrying || a.now().Sub(e.stopRetriedAt) < actStopTimeout {
			continue
		}
		e.stopRetrying = true
		e.stopRetriedAt = a.now()
		go a.retryPendingStop(e)
	}
}

// retryPendingStop re-issues proc.Stop for a pendingStop entry that is
// still running, off a.mu like finishPendingStop's own call. Unlike that
// one, a return here proves nothing by itself. Done closing is still what
// proves termination, and the next finishPendingStops pass is what notices
// it and calls finishPendingStop. This only clears the in-flight guard so a
// later pass can try again.
func (a *Service) retryPendingStop(e *actEntry) {
	ctx, cancel := context.WithTimeout(context.Background(), actStopTimeout)
	err := e.proc.Stop(ctx)
	cancel()
	if err != nil && !errors.Is(err, ErrStillRunning) {
		log.Printf("activator: retry stop %s: %v", e.host, err)
	}
	a.mu.Lock()
	e.stopRetrying = false
	a.mu.Unlock()
}

// finishStop is stop()'s (and finishPendingStop's) tail: the final
// checkpoint, lease release, and forgetting the entry. Split out (design
// §6.3, codex R2-5) so a pendingStop entry's eventual finish shares it with
// stop()'s own ordinary path. outcome carries forward whatever stop() had
// already observed (the sidecar co-stop, the due-time probe) before it hit
// ErrStillRunning and returned, plus whatever finishPendingStop's own
// retried proc.Stop just added.
func (a *Service) finishStop(e *actEntry, outcome *stopObservation) {
	// Close = final sync + lease release. After a lost lease the release part
	// fails harmlessly (someone else owns the lock); the sync still preserves
	// a local checkpoint.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repErr := ErrStopUnproven
	if e.rep != nil {
		repErr = e.rep.Close(ctx)
	}
	outcome.replicaClosed = repErr == nil
	if repErr != nil {
		log.Printf("activator: final checkpoint %s: %v", e.host, repErr)
	}
	a.mu.Lock()
	outcome.uncertain = !outcome.complete()
	e.stopOutcome = outcome
	a.rememberStopLocked(e.host, outcome)
	delete(a.entries, e.host)
	a.mu.Unlock()
	close(e.stopped)
	log.Printf("activator: %s hibernated", e.host)
}

// Start launches the background sweeper that puts idle instances to sleep and
// stands down lost leases/dead children between requests.
func (a *Service) Start() {
	a.sweepStop = make(chan struct{})
	a.sweepDone = make(chan struct{})
	// Sweep well inside the idle window so a sleep happens promptly after it
	// elapses; clamp so second-granular test idles still sweep sanely.
	interval := a.cfg.Idle / 4
	if interval < 100*time.Millisecond {
		interval = 100 * time.Millisecond
	}
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	go func() {
		defer close(a.sweepDone)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-a.sweepStop:
				return
			case <-t.C:
				a.sweepOnce()
			}
		}
	}()
}

// sweepOnce examines every awake instance once: idle ones hibernate; a lost
// lease or dead child stands down immediately regardless of activity. It then
// checks the due-time index and wakes any sleeping host whose scheduled
// delivery has come due.
func (a *Service) sweepOnce() {
	now := a.now()
	// The due query runs before the lock — it's a registry read, and nothing
	// under a.mu should wait on SQLite.
	dueRoutes, err := a.due.DueInstances(now.Unix())
	if err != nil {
		log.Printf("activator: due-time sweep: %v", err)
	}
	// The guard's input, read here for the same reason the due query is:
	// nothing under a.mu may wait on SQLite. A failure does NOT degrade to
	// today's behaviour: earliest ends up nil, so no host is held, and a
	// host with a schedule tighter than the idle window flips from one
	// resident process into a wake/sleep pair every tick — a 5m schedule
	// becomes ~288 checkpoint-and-restore traversals a day, precisely the
	// trade the guard exists to refuse. Fail open anyway: refusing to
	// hibernate anything until the query recovers would hold every
	// instance on the box awake, which is worse than losing the guard for
	// the instances that have one.
	earliest, err := a.due.EarliestTimers()
	if err != nil {
		log.Printf("activator: earliest-timer sweep: %v — hibernating without the schedule guard", err)
		earliest = nil
	}
	a.mu.Lock()
	// Finish stops that were left pending because proc.Stop returned
	// ErrStillRunning (design §6.3, codex R2-5): termination wasn't proven
	// at the time, so stop() kept the lease and returned without forgetting
	// the entry. Checked before the idle pass below for the same reason it's
	// a separate call at all: a pendingStop entry is in actStopping, not
	// actAwake, so the idle pass would never reach it.
	a.finishPendingStops()
	cycled := 0 // build-convergence cycles started this tick (rate-limited)
	for _, e := range a.entries {
		if a.fences[e.host] != 0 {
			continue
		}
		if e.state != actAwake {
			continue
		}
		if err := e.rep.Err(); err != nil {
			log.Printf("activator: LEASE LOST for %s (%v) — standing down", e.host, err)
			a.beginStopLocked(e)
			continue
		}
		if e.proc.Exited() {
			log.Printf("activator: instance %s exited unexpectedly — recycling", e.host)
			a.beginStopLocked(e)
			continue
		}
		if e.inflight == 0 && now.Sub(e.lastActive) >= a.cfg.Idle {
			// Don't sleep into an imminent tick. A wake/sleep pair is a full
			// checkpoint-and-restore round trip; spending one to be absent
			// for less time than we would have idled anyway is a straight
			// loss. The threshold is the idle window itself rather than a
			// constant of its own: it is already the deployment's stated
			// opinion about how long residency is worth holding.
			next, ok := earliest[e.host]
			heldForTick := ok && time.Unix(next, 0).Sub(now) <= a.cfg.Idle
			if !heldForTick {
				log.Printf("activator: %s idle %s — hibernating", e.host, now.Sub(e.lastActive).Truncate(time.Second))
				a.beginStopLocked(e)
				continue
			}
			// Fall through to the convergence check below: a host held awake
			// for its schedule never reaches a "next wake" to converge on, so
			// it is now one of the always-awake hosts that arm was written
			// for — the same class as a sidecar host that never sleeps.
		}
		// Converge onto a shipped build. A running child never re-reads
		// live/<host>, so once a ship repoints the symlink this awake child is
		// serving a stale binary. Idle hosts converge for free on their next
		// wake; this cycle is for the always-awake ones — notably every
		// sidecar host, which never sleeps — that otherwise serve the old
		// build indefinitely. Gracefully cycle: beginStopLocked drains via
		// SIGTERM, takes the final checkpoint, releases the lease, and leaves
		// the host asleep; a member request (or the due-time index) then wakes
		// it onto the new binary — the same clean cycle `systemctl restart`
		// gives a unit-managed host. Unlike idle hibernation this can fire
		// with a request in flight; the stop still drains HTTP gracefully and
		// reconnecting clients coalesce onto the fresh wake, so a long upload
		// past the drain is cut exactly as a restart would cut it. A pinned
		// canary never trips this: the updater leaves its symlink alone, so
		// spawnVersion still matches.
		cur, readErr := a.liveVer(e.host)
		cycle, next := ConvergeDecision(cur, readErr, e.spawnVersion, e.staleSince, now, ConvergeGrace)
		e.staleSince = next
		if cycle && cycled < maxConvergeCyclesPerSweep {
			log.Printf("activator: %s serving %s but live symlink is now %s — cycling onto the new build", e.host, e.spawnVersion, cur)
			a.beginStopLocked(e)
			cycled++
			continue
		}
		// Sidecar supervision — Restart=always, sweep-driven, no supervisor
		// goroutine: a sidecar that died (or failed to spawn at wake) while
		// its instance stays awake is respawned with doubling, capped backoff;
		// a run past sidecarHealthyRun resets it. Spawned under a.mu
		// deliberately: an exec is quick, and the lock is what makes a restart
		// impossible to race with a stop (sidecar fields only change in the
		// awake state, and every stop flips the state under this same lock
		// first).
		//
		// A sidecar env staged MID-FLIGHT (attached to an awake child — the
		// opt-in path) is ADOPTED here rather than waiting for the next wake,
		// so opting in takes effect in seconds. Safe against double-running:
		// only hibernating hosts are activator children and their systemd
		// sidecar units stay disabled — the staged sidecar has exactly one
		// possible runner.
		if !e.sidecarWanted && a.backend.HasSidecar(e.route) {
			e.sidecarWanted = true
			log.Printf("activator: sidecar staged for awake %s — adopting", e.host)
		}
		if e.sidecarWanted && (e.sidecar == nil || e.sidecar.Exited()) && !now.Before(e.sidecarRetryAt) {
			if e.sidecar != nil && now.Sub(e.sidecarStarted) >= sidecarHealthyRun {
				e.sidecarBackoff = 0
			}
			if e.sidecarBackoff == 0 {
				e.sidecarBackoff = sidecarRestartBase
			} else {
				e.sidecarBackoff = min(e.sidecarBackoff*2, sidecarRestartMax)
			}
			e.sidecarRetryAt = now.Add(e.sidecarBackoff)
			// The restart call itself runs off a.mu (design §6.7, codex
			// R2-6): held under the lock, a stalled StartSidecar (a hung
			// exec, a wedged control socket) would block every other host's
			// wake and sweep behind it. sidecarStarting keeps a second
			// attempt from launching while one is already in flight.
			//
			// The far side re-checks by ENTRY IDENTITY (e0, the *actEntry
			// itself), not a generation counter: a per-entry counter that
			// starts at 0 and is bumped once when an entry becomes awake
			// reads 1 for every entry's first wake, so it can never tell
			// "this entry" apart from "a completely different entry, for
			// the same host, after a stop and rewake, that also just had
			// its first wake". A pointer
			// comparison against a.entries[host] has no such collision: a
			// fresh wake always allocates a brand new *actEntry (begin() and
			// the due-wake path both do `&actEntry{...}`), so identity alone
			// says whether this attempt's wake is still the current one.
			if !e.sidecarStarting {
				e.sidecarStarting = true
				done := make(chan struct{})
				e.sidecarStartDone = done
				e0 := e
				host := e.host
				route := e.route
				backoff := e.sidecarBackoff
				go func() {
					defer close(done)
					ctx, cancel := context.WithTimeout(context.Background(), instancectl.DeadlineControl)
					sc, err := a.backend.StartSidecar(ctx, route)
					cancel()
					a.mu.Lock()
					defer a.mu.Unlock()
					if a.entries[host] != e0 {
						// This host's map slot no longer holds e0 at all:
						// forgotten (stopped and deleted) or replaced by an
						// entirely different entry from a fresh wake. e0 is
						// unreachable from here on, so there's nothing left
						// on it to update; just stop whatever came back so
						// it doesn't outlive the wake it doesn't belong to,
						// or clobber a fresh wake's own sidecar.
						stopDiscardedSidecar(sc)
						return
					}
					// Still e0: this attempt owns its sidecarStarting flag
					// and clears it (and the done channel already closing
					// via the defer above) unconditionally, regardless of
					// what state e0 is in now: a stop may have begun
					// (flipping e0 to actStopping) while the call was in
					// flight, and stop()'s own wait on sidecarStartDone
					// must not run the full sidecarStopTimeout for nothing.
					e0.sidecarStarting = false
					e0.sidecarStartDone = nil
					if e0.state != actAwake {
						// Stopped mid-call, not yet forgotten: don't install
						// onto a wake that's on its way out.
						stopDiscardedSidecar(sc)
						return
					}
					if err != nil {
						e0.sidecarUncertain = true
						if sc == nil {
							log.Printf("activator: SIDECAR restart for %s failed: %v (next attempt in %s)", host, err, backoff)
						} else {
							log.Printf("activator: SIDECAR restart for %s failed: %v — retaining returned process", host, err)
						}
						e0.sidecar = sc
						return
					}
					log.Printf("activator: sidecar for %s was down — restarted (backoff now %s)", host, backoff)
					e0.sidecar = sc
					e0.sidecarStarted = a.now()
				}()
			}
		}
	}
	// Due-time wakes: a request-less wake through the same singleflight state
	// machine, so a client request arriving mid-wake just coalesces. Only hosts
	// with NO live entry are woken — an awake host is already serving its
	// schedule; a waking one is on its way; a stopping one will re-record its
	// next_due when the stop completes and be picked up on a later tick. The
	// registry's stale past value while the host is up is harmless for the same
	// reason. A failed due wake (e.g. a lease still held by a crashed
	// incarnation) removes the entry, and the index — only rewritten at the
	// next successful sleep — naturally retries it every tick until it works.
	for _, rt := range dueRoutes {
		// Only hibernating, ready hosts: the index exists to wake sleeping
		// instances, and a systemd-managed host is always on — spawning a
		// child for it would fight its unit over the socket. This also makes
		// a leftover next_due inert on a host flipped back to systemd (the
		// flip-off's release re-records one after the flag is already clear).
		// The registry's DueInstances is deliberately broader (no hibernate
		// filter), so the gate lives here, with the machine it protects.
		if !rt.Hibernate || rt.Status != "ready" {
			continue
		}
		if a.fences[rt.Host] != 0 {
			continue
		}
		if _, live := a.entries[rt.Host]; live {
			continue
		}
		// mesh seam: in the multi-box mesh only the HRW owner due-wakes a host —
		// otherwise every box sweeping a due entry would race a wake per tick
		// (the lease would let exactly one win, but loudly, forever). Eleven:
		// `if a.mesh != nil && !a.mesh.owns(rt.Host) { continue }`.
		log.Printf("activator: %s has a scheduled delivery due — waking it", rt.Host)
		e := &actEntry{host: rt.Host, route: rt, state: actWaking, ready: make(chan struct{})}
		a.entries[rt.Host] = e
		go a.wake(e)
	}
	a.mu.Unlock()
}

// RetireExcept stops (final checkpoint + lease release) every live entry whose
// host is not in keep — the reload-time reconcile behind flipping a host's
// hibernate flag off (and, as a bonus, route removal while awake). The flip
// clears the route's flag and reloads the edge; the map swap stops routing
// requests through the activator, and this puts the child down and gives the
// S3 lease back so the host's systemd unit can bind the socket. It reuses the
// ordinary stop path — the narrowest hook that exists — so the release still
// records next_due and checkpoints to S3 like any sleep. In-flight requests on
// a retired child are cut off as a deploy restart would cut them — the flip is
// a deliberate operator action.
func (a *Service) RetireExcept(keep map[string]bool) {
	a.mu.Lock()
	var waking []*actEntry
	for _, e := range a.entries {
		if keep[e.host] {
			continue
		}
		switch e.state {
		case actAwake:
			log.Printf("activator: %s is no longer hibernate-managed — releasing", e.host)
			a.beginStopLocked(e)
		case actWaking:
			// A wake can't be stopped mid-flight; finish the retire once it
			// resolves (below, off-lock).
			waking = append(waking, e)
		case actStopping:
			// Already on its way out.
		}
	}
	a.mu.Unlock()
	for _, e := range waking {
		go func(e *actEntry) {
			<-e.ready
			a.mu.Lock()
			defer a.mu.Unlock()
			// Only if THIS entry is still the live one and its wake succeeded —
			// a failed wake already removed itself, and a fresh entry for the
			// same host means the route was re-flagged in the meantime.
			if a.entries[e.host] == e && e.state == actAwake {
				log.Printf("activator: %s is no longer hibernate-managed — releasing (wake finished first)", e.host)
				a.beginStopLocked(e)
			}
		}(e)
	}
}

// Quiesced answers whether a host currently has NO live activator entry —
// no child running, none waking, none mid-stop. The residence-move cut
// (internal/host's move worker) gates its final mirror round on this: the
// route's Status change retires the entry through RetireExcept, and only a
// quiet host's replica prefix is byte-final.
func (a *Service) Quiesced(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, live := a.entries[host]
	return !live
}

// Shutdown checkpoints and stops every child — the agent going down takes its
// instances with it (they're its children; leaving them orphaned would strand
// the leases until TTL expiry and leave the sockets bound against the next
// incarnation's spawns). Blocks until all stops complete or ctx expires.
func (a *Service) Shutdown(ctx context.Context) {
	// mesh seam — drain step 1, order-pinned: Eleven left the mesh membership
	// FIRST — the heartbeat is deleted before any checkpoint or lease release
	// below, so peers stop proxying here immediately and their wakes succeed
	// the moment each lease releases. Deploys, box failure drills, and
	// scale-down all ride this same path. (`a.mesh.stop(ctx)` went here.)
	if a.sweepStop != nil {
		close(a.sweepStop)
		<-a.sweepDone
	}
	a.mu.Lock()
	// The sweeper is stopped as of the line above, so nothing else will ever
	// poll a pendingStop entry (design §6.3) again on its own. Run the same
	// pass once here, and again on the ticker below while waiting, so a
	// process that finally exits during shutdown still gets its final
	// checkpoint instead of being abandoned mid-drain.
	a.finishPendingStops()
	var waits []chan struct{}
	for _, e := range a.entries {
		switch e.state {
		case actAwake:
			a.beginStopLocked(e)
			waits = append(waits, e.stopped)
		case actStopping:
			waits = append(waits, e.stopped)
		case actWaking:
			// A mid-flight wake resolves on its own; its instance will be
			// orphaned only if it wins the race with process exit — acceptable
			// for the rare shutdown-during-wake, and the lease TTL still
			// bounds the damage.
		}
	}
	a.mu.Unlock()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for _, w := range waits {
		for done := false; !done; {
			select {
			case <-w:
				done = true
			case <-poll.C:
				a.mu.Lock()
				a.finishPendingStops()
				a.mu.Unlock()
			case <-ctx.Done():
				return
			}
		}
	}
}

// ServeHTTP answers one proxied request for a hibernating instance: wake (or
// join a wake), proxy, stamp activity. Lease contention and wake timeouts are
// 503s — "sleeping hosts are slow to wake", never a 5xx cascade of retries.
// It reports whether it handled the request (wrote the response or proxied
// it); false means "not activator-managed — proxy straight", so the edge can
// call it unconditionally.
func (a *Service) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	return a.serve(w, r, rt, proxy, true)
}

// ServeScheduled is ServeHTTP for a platform-delivered scheduled tick: same
// wake, same in-flight hold, same error mapping — no activity credit.
//
// A dedicated method rather than a wire marker like SidecarHeader, and the
// difference is the delivery path, not taste. The sidecar dials its
// instance's public URL, so its traffic arrives through the edge and the
// request is the only place a signal could ride. A tick never leaves the
// process (schedule_wiring.go: "the tick never leaves the box"), so the call
// site IS the signal, and there is no header for an outsider to send.
func (a *Service) ServeScheduled(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	return a.serve(w, r, rt, proxy, false)
}

func (a *Service) serve(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler, stamp bool) bool {
	a.mu.Lock()
	fenced := a.fences[rt.Host] != 0
	a.mu.Unlock()
	if fenced {
		maintenanceResponse(w, r)
		return true
	}
	// Per-host gating: only a hibernate-flagged instance is activator-managed;
	// unflagged instances and sibling services are the edge's to proxy
	// straight — the deploy-safety property that lets the bucket env ship
	// fleet-wide as a no-op before any host is flagged.
	if rt.Kind != "instance" || !rt.Hibernate {
		return false
	}

	// Sidecar-marked traffic (SidecarHeader — the sidecar stamps every REST
	// call and its WebSocket dial) is activity-invisible: proxied while the
	// instance is awake, refused while it isn't, never a wake. The co-spawned
	// sidecar dials its instance's public URL through this very edge (the box
	// pins its hosted names to loopback), so without this its keepalives
	// would read as member activity — the instance could never idle — and
	// after a sleep its reconnect loop would be the wake source: ping-pong
	// forever. Spoofing the marker is harmless by construction: it only
	// DOWNGRADES the sender's own requests (no activity credit; 503 while
	// asleep). It cannot suppress other clients' activity stamps and cannot
	// wake a sleeping host, so an outsider sending it gains nothing.
	if r.Header.Get(SidecarHeader) != "" {
		// The marker is an edge-side signal only (activity exclusion, above);
		// strip it so nothing downstream can ever grow a meaning an outsider
		// could spoof.
		r.Header.Del(SidecarHeader)
		if err := a.BeginSidecarRequest(r.Context(), rt); err != nil {
			if errors.Is(err, ErrFenced) {
				maintenanceResponse(w, r)
				return true
			}
			if errors.Is(err, context.Canceled) {
				return true // the sidecar hung up while queued on a wake
			}
			w.Header().Set("Retry-After", "5")
			// Ours, not the app's: the edge must not file this 503 as an
			// edge error (edge/answered.go; spec 2026-09-07 §3.2).
			edge.MarkAnswered(r)
			http.Error(w, "instance is asleep; sidecar requests do not wake it", http.StatusServiceUnavailable)
			return true
		}
		proxy.ServeHTTP(w, r)
		return true
	}

	// mesh seam: Eleven proxied a member request for a host with no live
	// local entry and an HRW owner on another live box to that peer here (one
	// hop max, guarded by a forwarded marker); a host with ANY live local
	// entry stayed local — placement converges at the next sleep boundary,
	// since its state is already in S3. Single-box v1 always wakes locally.

	release, err := a.begin(r.Context(), rt, stamp)
	if err != nil {
		var held *errLeaseHeld
		switch {
		case errors.Is(err, ErrFenced):
			maintenanceResponse(w, r)
		case errors.As(err, &held):
			retry := int(held.retryAfter/time.Second) + 1
			w.Header().Set("Retry-After", strconv.Itoa(retry))
			edge.MarkAnswered(r)
			http.Error(w, "instance is waking elsewhere; retry shortly", http.StatusServiceUnavailable)
		case errors.Is(err, errWakeTimeout):
			w.Header().Set("Retry-After", "5")
			edge.MarkAnswered(r)
			http.Error(w, "instance is waking; retry shortly", http.StatusServiceUnavailable)
		case errors.Is(err, context.Canceled):
			// The client hung up while queued; nothing to write.
		default:
			// The wake failure is already the member's platform log error
			// (this log line, shipped by logsink.go); marking it keeps the
			// edge from filing the same failure a second time.
			log.Printf("activator: wake %s: %v", rt.Host, err)
			edge.MarkAnswered(r)
			http.Error(w, "instance failed to wake", http.StatusServiceUnavailable)
		}
		return true
	}
	defer release()
	proxy.ServeHTTP(w, r)
	return true
}
