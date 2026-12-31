// Ported from lchat internal/activator/replica.go.
//
// Package lease holds the replication primitives for instance
// hibernation (issue #550 Part 4 v2): litestream embedded as a library — pure
// modernc.org/sqlite, no cgo — with its S3 lease (lock.json via conditional
// writes) wrapped around replication as a single-writer lock. The lease is
// the truth of ownership: a second claimant fails loudly with a typed
// *HeldError (the CLI, by contrast, silently absorbs a
// second replicator — proven on #550), and a failed renewal means leadership
// is lost and the caller must stand down. The activator (wake/sleep)
// builds on these primitives.
package lease

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/replicagen"
)

// LeaseTTL is deliberately long — 30× litestream's 30s default. Renewal runs
// at TTL/3 and each renewal is one S3 Tier-1 PUT, so at the old 30s TTL the
// lease heartbeat alone was 8,640 PUTs/day per awake instance (~$16/yr —
// ~70% of the fleet's entire S3 bill, and more than a €5/y space's revenue);
// at 15m it's 288/day (~$0.50/yr). The price is the failover window: a
// HARD-crashed holder (kill -9, box death) strands the lease until expiry,
// so a peer's takeover — or a re-wake on the same box — can stall up to
// ~15m. Every graceful path (sleep, deploy, shutdown) releases the lease
// explicitly and is unaffected. Shorten this only if fast crash-failover
// ever outranks per-instance cost.
const LeaseTTL = 15 * time.Minute

// compactionLevels replaces litestream.DefaultCompactionLevels (L1 30s /
// L2 5m / L3 1h) with a far gentler ladder. The defaults are tuned for a
// long-lived replicator where background compaction promptness matters; a
// hibernating instance instead checkpoints deterministically at sleep via
// SyncAndWait (which calls db.Sync + Replica.Sync directly, independent of
// every interval here), so aggressive background compaction buys nothing —
// it only burns S3 Tier-1 LISTs: each level's monitor tick costs up to two
// LISTs per DB even with zero writes — L1 at 30s dominated the fleet's idle
// request bill, and the first fix (5m/30m/3h) still left ~1.3k LISTs/day per
// awake instance once the lease PUTs were tamed.
// Correctness is untouched — compaction is purely a restore-time
// read-amplification optimisation (restore replays snapshot + whatever L0
// files exist), and each level's monitor still runs one immediate pass at
// store.Open, so every wake compacts anything a previous short awake window
// left pending. Same three-level geometric shape, so restore reads stay
// bounded: worst case a hard crash replays up to ~an hour of L0 files.
var compactionLevels = litestream.CompactionLevels{
	{Level: 0, Interval: 0},
	{Level: 1, Interval: 1 * time.Hour},
	{Level: 2, Interval: 6 * time.Hour},
	{Level: 3, Interval: 24 * time.Hour},
}

// SnapshotInterval and SnapshotRetention are the fleet's point-in-time
// recovery window, for every replica the platform writes: this store (a
// hibernating instance's) and the box-wide /etc/litestream.yml, which
// internal/ops writes from these same two constants so they cannot drift.
//
// litestream 0.5's DefaultSnapshotRetention is 24h. That covers a dead box;
// it does not cover LOGICAL corruption, where integrity_check says "ok" and
// the data is simply wrong. A bad migration or an errant DELETE is
// typically noticed days later, and by then the only copy is the
// faithfully-replicated bad one. Here the default was worse than a stated
// day: retention runs in the snapshot monitor, which runs only while the
// instance is awake, so each wake pruned every snapshot older than a day
// (#263), and `carlos db pull --at` reached back about a day.
//
// A week is the deliberate choice. It adds no requests: the snapshot
// monitor's cadence is SnapshotInterval either way, and only how far back
// its deletes reach changes. It does add storage, and more than the seven
// snapshots: retention keeps every L1-L3 file (compactionLevels: hourly,
// 6-hourly, daily) back to the oldest kept snapshot too. Each holds only
// the pages that changed in its window, so a typical small, lightly
// written database adds little. The worst case is a database rewriting
// most of its pages every hour: about 168 L1 + 28 L2 + 7 L3 files plus 7
// snapshots, some 200 database sizes (100 MiB -> ~20 GiB, ~$0.50/mo at
// ~$0.023/GB-mo), against about 30 under the old 24h. Lengthen it if a
// restore is ever wanted from further back than "we noticed within the
// week"; shorten it if the bucket's size says the worst case is common.
// (Astra's review of #263 corrected an estimate that counted only the
// snapshots.)
const (
	SnapshotInterval  = 24 * time.Hour
	SnapshotRetention = 7 * 24 * time.Hour
)

// dbMonitorInterval slows litestream's DB monitor (default 1s) — the local
// WAL poll that shovels new frames into shadow LTX. It makes no S3 calls,
// but 1s polling per awake instance is pointless churn when the sleep-time
// SyncAndWait ships everything regardless; 10s bounds an awake instance's
// crash-loss window to ~10s, plenty tight for chat.
// (Replica.SyncInterval stays at its 1s default on purpose: idle replica
// ticks make zero S3 calls — the upload loop no-ops when the local TXID
// hasn't moved — and while awake it bounds crash-loss to ~1s.)
const dbMonitorInterval = 10 * time.Second

// l0RetentionCheckInterval slows the store's L0 retention monitor (default
// 15s — tuned for litestream's VFS read replicas, which we don't run). Every
// tick LISTs L1 and usually L0 per DB even with zero writes — the single
// biggest idle-request source. L0 files only become reclaimable after an L1
// compaction, so checking more often than the L1 interval (1h above) is pure
// waste; matching it cuts the LISTs 240× vs the default with no change to
// what gets deleted.
const l0RetentionCheckInterval = 1 * time.Hour

// HeldError reports that another process holds the single-writer lease. It
// wraps litestream's *LeaseExistsError so callers of this package never need
// to import litestream to react to a contested lease (check with errors.As).
type HeldError struct {
	Owner     string
	ExpiresAt time.Time
	// Generation is the held lock's generation, when the HA acquire read
	// it (0 otherwise). Diagnostic: the take request reports it.
	Generation int64
}

func (e *HeldError) Error() string {
	if e.Owner != "" {
		return fmt.Sprintf("lease already held by %s until %s", e.Owner, e.ExpiresAt.Format(time.RFC3339))
	}
	return fmt.Sprintf("lease already held until %s", e.ExpiresAt.Format(time.RFC3339))
}

// Held is an acquired single-writer lease that is not yet coupled to
// replication. The wake path needs this split: the DB restore must happen
// *under* the lock (restoring without it could later shadow newer S3 state
// written by the true holder), but replication can only start once the DB
// file exists. Renewal runs from acquisition, so a slow restore can't silently
// outlive the TTL.
type Held struct {
	leaser           *lss3.Leaser
	region           string // the leaser's client keeps its region private; carry it for Replicate
	rn               *renewer
	mu               sync.Mutex
	busy             bool
	spent            bool
	poison           error
	replicaClient    litestream.ReplicaClient // private local-replica test seam
	generationPrefix string
	// take is the handle's storage-generations take (StartGeneration):
	// once set, a store writes only through its generation writer, and
	// only after its Switch. Guarded by mu.
	take *Take
	// owed is the lease record a failed Release could not delete (#292).
	// Release spends the handle either way; RetryRelease re-issues the
	// same conditional delete until it lands or the lease is no longer
	// ours. Guarded by mu. An HA handle never owes a delete: its failed
	// releases are obligations in the package's store (owed.go).
	owed *litestream.Lease
	// ha, view and base are an HA handle's (AcquireHA): the lock as it was
	// classified before the take, and the box, instance id and lifetime its
	// unclean releases name.
	ha   bool
	view hafresh.View
	base hafresh.Marker
	// lockGen is the lock generation the take wrote (LockGeneration).
	lockGen int64
	// monitor is the DB monitor interval Replicate's store runs at; 0
	// keeps dbMonitorInterval. Guarded by mu.
	monitor time.Duration
	// oneShot is a replicator that only syncs and closes (ReplicateWithLease,
	// the moves checkpoint): its store starts no compaction, snapshot or L0
	// retention monitor. Guarded by mu.
	oneShot bool
	// stored is set once this handle has built a litestream store
	// (Replicate, Checkpoint), successful or not: from then on a replica
	// write it sent may still be in flight, so its own releases write
	// markers that are not settled. Guarded by mu.
	stored bool
}

// Acquire claims the single-writer lease at s3://bucket/prefix/lock.json
// and starts renewing it. If another process holds the lease it fails LOUDLY
// with a *HeldError (check with errors.As) — this is the
// signal the activator reacts to. Region may be empty; the AWS default chain
// (env/profile) resolves it, or — under a CARLOS_S3_ENDPOINT override, where
// there is no chain to resolve from — endpoint.go's non-AWS default.
func Acquire(ctx context.Context, bucket, prefix, region string) (*Held, error) {
	return AcquireTTL(ctx, bucket, prefix, region, LeaseTTL)
}

// AcquireTTL is Acquire with the lease TTL as a parameter. Production
// Acquire passes LeaseTTL; the moves staging-work lease passes its longer
// term (moves.StagingLeaseTTL, whose renewals have to leave a SigV4
// signature's whole life in front of SafeUntil); tests pass a short TTL so
// an expiry-and-takeover sequence (the failover race) fits inside a test
// run instead of 15 minutes. The TTL governs renewal spacing too:
// startRenewer ticks at leaser.TTL/3, so a short-TTL lease is renewed
// proportionally often and lapses proportionally fast, which is what
// makes "the holder went dark" observable.
func AcquireTTL(ctx context.Context, bucket, prefix, region string, ttl time.Duration) (*Held, error) {
	return AcquireAs(ctx, bucket, prefix, region, ttl, nil)
}

// AcquireAs is AcquireTTL with the box the lock names given, instead of the
// process's own (SetSelf). nil is the process's own, exactly AcquireTTL:
// the owner currentOwner writes, and the previous-boot take judged against
// CurrentSelf. Production passes nil everywhere. A non-nil self is for a
// process that stands in for more than one box (the two-box fleet test),
// where the process-global identity cannot say which box is taking the
// lock: the lock names self, and only self's earlier boot is taken early.
func AcquireAs(ctx context.Context, bucket, prefix, region string, ttl time.Duration, self *hafresh.Self) (*Held, error) {
	// The leaser wants a ready-made S3 client (unlike the replica client,
	// which builds its own). Default AWS credential chain, and the
	// CARLOS_S3_ENDPOINT override applied — see endpoint.go for why the lock
	// and the data it guards must resolve to the same store. The region is
	// resolved ONCE, here, and carried on the Held: Replicate's replica client
	// has to sign for whatever this client signed for.
	began := time.Now()
	client, region, err := newLeaserClient(ctx, region)
	if err != nil {
		return nil, err
	}
	built := time.Now()

	leaser := lss3.NewLeaser()
	leaser.SetClient(client)
	leaser.Bucket = bucket
	leaser.Path = prefix // lock lives at <prefix>/lock.json, colocated with the replica
	leaser.TTL = ttl
	leaser.Owner = currentOwner(false) // the box, once agentEntry named it (self.go)
	judgeAs := CurrentSelf()
	if self != nil {
		leaser.Owner, judgeAs = hafresh.OwnerFor(*self, os.Getpid(), false), *self
	}

	started := time.Now()
	lease, err := createLease(ctx, client, leaser)
	if errors.Is(err, errLockPresent) {
		// A lock is there. takeLegacy classifies it, as every acquire
		// does (legacytake.go): an HA-format lock is *HALockError and a
		// live one *HeldError, both with nothing written; an expired one
		// is taken conditional on the ETag it was read at.
		lease, err = takeLegacy(ctx, client, leaser, judgeAs)
	}
	if err != nil {
		return nil, fmt.Errorf("acquire lease: %w", err)
	}
	rn := startRenewer(client, leaser, lease, started, marginForTTL(ttl))
	if err := rn.Err(); err != nil {
		cur := rn.stop()
		relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = leaser.ReleaseLease(relCtx, cur)
		return nil, err
	}
	// Journal only: the wake's lease step, split into the client and the
	// lock's own read and conditional write.
	log.Printf("lease: %s: acquired in %s (client %s, lock read and write %s)", prefix,
		time.Since(began).Round(time.Millisecond), built.Sub(began).Round(time.Millisecond), time.Since(started).Round(time.Millisecond))
	return &Held{leaser: leaser, region: region, rn: rn, lockGen: lease.Generation}, nil
}

// LockGeneration is the lock generation the take wrote: the classified
// generation plus one, or 1 on a first wake. Renewals keep it.
func (h *Held) LockGeneration() int64 { return h.lockGen }

// GenName is the held lock's carlos_generation, replicagen.Name of
// LockGeneration on a storage-generations host, "" otherwise. Renewals keep
// it, and the handle's releases write the generations marker format.
func (h *Held) GenName() string { return h.rn.genName }

// Err refuses a spent or failed handle as well as lost ownership.
func (h *Held) Err() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.spent {
		return ErrSpent
	}
	if h.poison != nil {
		return h.poison
	}
	return h.rn.Err()
}

// Lost closes once on renewal failure or the safety deadline. Healthy transfer
// and explicit release do not close it. A worker must recheck Err/SafeUntil and
// prove its process tree stopped before the deadline; notification is not proof.
func (h *Held) Lost() <-chan struct{} { return h.rn.lost }

// SafeUntil retains Go's monotonic clock component. It must not be serialized
// and later treated as ownership evidence; callers must keep checking health.
func (h *Held) SafeUntil() (time.Time, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.spent {
		return time.Time{}, ErrSpent
	}
	if h.poison != nil {
		return time.Time{}, h.poison
	}
	return h.rn.SafeUntil()
}

func (h *Held) begin(release bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.spent {
		return ErrSpent
	}
	if h.busy {
		return ErrBusy
	}
	if !release {
		if h.poison != nil {
			return h.poison
		}
		if err := h.rn.Err(); err != nil {
			return err
		}
	}
	h.busy = true
	return nil
}
func (h *Held) finish(spent bool, poison error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.busy = false
	h.spent = spent
	if poison != nil {
		h.poison = poison
	}
}

// Release is the only operation allowed after a failed checkpoint. A failed
// remote release still spends this handle; it cannot authorize more work.
//
// An HA handle is never deleted: Release writes the unclean marker
// (releaseWithMarker), and a failure is a persisted *ObligationError.
func (h *Held) Release(ctx context.Context) error {
	if err := h.begin(true); err != nil {
		return err
	}
	defer h.finish(true, nil)
	lease := h.rn.stop()
	if lease == nil {
		return nil
	}
	if h.ha {
		m := uncleanMarker(h.base, 0, !h.wroteReplica())
		m.MinTXID = h.preSwitchBound()
		return releaseWithMarker(ctx, h.rn, h.region, lease, m)
	}
	err := h.leaser.ReleaseLease(ctx, lease)
	if err != nil && !releaseSettled(err) {
		// The handle is spent, but the lease record may still stand: keep
		// it so RetryRelease can delete it, on the same condition (#292).
		h.mu.Lock()
		h.owed = lease
		h.mu.Unlock()
	}
	return err
}

// releaseSettled reports whether a release error still leaves nothing of
// this lease to delete: the record is already gone, or its ETag no longer
// matches (the lease lapsed and is someone else's now).
func releaseSettled(err error) bool {
	return errors.Is(err, lss3.ErrLeaseAlreadyReleased) || errors.Is(err, litestream.ErrLeaseNotHeld)
}

// ReleaseOwed reports whether a failed Release left the lease record
// standing for RetryRelease.
func (h *Held) ReleaseOwed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.owed != nil
}

// ErrReleaseLapsed is RetryRelease's answer when the delete failed again
// but the owed record has passed its own expiry: the lease is free to any
// acquirer by then, so the obligation is retired rather than retried
// forever (#292). It wraps the delete's own error.
var ErrReleaseLapsed = errors.New("lease release retired: the lease record has passed its expiry")

// RetryRelease discharges what a failed Release left owed (#292): the same
// conditional delete (If-Match on the lease's ETag), so it can never delete
// a lease someone else has taken since. nil once nothing is owed, including
// when the record is already gone or is no longer ours. A delete that fails
// again once the record has passed its own expiry retires the obligation
// with ErrReleaseLapsed: under a persistent refusal (AccessDenied, say)
// obligations would otherwise pile up and be retried forever. Callers do
// not run it concurrently with itself.
func (h *Held) RetryRelease(ctx context.Context) error {
	h.mu.Lock()
	lease := h.owed
	h.mu.Unlock()
	if lease == nil {
		return nil
	}
	if err := h.leaser.ReleaseLease(ctx, lease); err != nil && !releaseSettled(err) {
		if lease.ExpiresAt.IsZero() || time.Now().Before(lease.ExpiresAt) {
			return err
		}
		h.mu.Lock()
		if h.owed == lease {
			h.owed = nil
		}
		h.mu.Unlock()
		return fmt.Errorf("%w (expired %s): %w", ErrReleaseLapsed, lease.ExpiresAt.UTC().Format(time.RFC3339), err)
	}
	h.mu.Lock()
	if h.owed == lease {
		h.owed = nil
	}
	h.mu.Unlock()
	return nil
}

// Replicate trades the held lease for running replication of dbPath to the
// lease's S3 prefix. On success the Held is spent — renewal duty moves to
// the returned Replicator (Close it to release). On failure the lease is
// STILL HELD; the caller decides whether to retry or Release.
//
// syncInterval sets litestream's replica sync tick — the per-plan durability
// ladder's one knob. It is a MINIMUM spacing between S3 syncs (the monitor's
// change-notify only short-circuits the idle wait, never this spacing), so 5m
// bounds an awake host's hard-crash loss to ~5m and 24h to ~a day, while the
// wake-time initial pass and the sleep-time SyncAndWait/Close flush in full
// regardless — the interval never weakens hibernation's parked copy. 0 keeps
// litestream's 1s default (the stream class): idle ticks make zero S3 calls,
// so stream's request bill is change-driven, not clock-driven.
func (h *Held) Replicate(ctx context.Context, dbPath string, syncInterval time.Duration) (*Replicator, error) {
	if err := h.begin(false); err != nil {
		return nil, err
	}
	transferred := false
	defer func() { h.finish(transferred, nil) }()
	opCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(h.rn.ctx, cancel)
	defer stop()
	defer cancel()
	store, db, err := h.newStore(dbPath, syncInterval)
	if err != nil {
		return nil, err
	}
	// The write fence (G6) is armed only for an HA lease at the stream
	// class (sync interval 0). Its gate wraps the replica client before
	// Open hands that client to the compactor and the monitors.
	var gate *fenceGate
	if h.ha && syncInterval == 0 {
		gate = newFenceGate(db.Replica.Client)
		db.Replica.Client = gate
	}
	// Replicate before start (continuity.go): the pin a ProtectStart left,
	// or the files' own state, decides whether the replica can continue.
	pin, continuous, err := beginContinuity(dbPath)
	if err != nil {
		return nil, err
	}
	defer pin.Release()
	if _, serr := os.Stat(dbPath); errors.Is(serr, os.ErrNotExist) {
		// A first start: no history of this file can be continued.
		if err := db.ResetLocalState(opCtx); err != nil {
			return nil, err
		}
	}
	if !continuous {
		// #1786: the first sync is a full image, so the replica's L0
		// continues whole and a later compaction never merges a partial
		// delta with older L0 files.
		db.ForceFullSync()
	}
	before := newestLocalL0(db)
	// The store's daily snapshot can be due at once. It waits for the start's.
	release := db.HoldSnapshots()
	defer release()
	if err := store.Open(opCtx); err != nil {
		cancel()
		closeErr := store.Close(opCtx)
		return nil, errors.Join(fmt.Errorf("open litestream store: %w", err), closeErr)
	}
	if err := startProtected(opCtx, db, before, continuous, gate != nil); err != nil {
		cancel()
		closeErr := store.Close(opCtx)
		return nil, errors.Join(err, closeErr)
	}
	if err := h.rn.Err(); err != nil {
		cancel()
		closeErr := store.Close(opCtx)
		return nil, errors.Join(err, closeErr)
	}
	transferred = true
	r := &Replicator{leaser: h.leaser, store: store, db: db, rn: h.rn, ha: h.ha, base: h.base, region: h.region,
		gate: gate, done: make(chan struct{}), fenced: make(chan struct{})}
	if gate != nil {
		ticks, stop := fenceTicks()
		go r.runFence(db.WALPath(), ticks, stop, fenceSampled)
	}
	return r, nil
}

func (h *Held) newStore(dbPath string, syncInterval time.Duration) (*litestream.Store, *litestream.DB, error) {
	// A take's handle writes only into its switched generation (§5.1);
	// refused before anything is built, so a refusal leaves the handle's
	// releases settled.
	takeClient, err := h.takeWriter()
	if err != nil {
		return nil, nil, err
	}
	db := litestream.NewDB(dbPath)
	// Preserve the activator namespace: sharing the default metadata directory
	// with another replicator corrupts shadow state even across sequential runs.
	db.SetMetaPath(metaPathOf(dbPath))
	db.MonitorInterval = dbMonitorInterval
	h.mu.Lock()
	h.stored = true
	if h.monitor > 0 {
		db.MonitorInterval = h.monitor
	}
	h.mu.Unlock()
	client := h.replicaClient
	if takeClient != nil {
		client = takeClient
	}
	if client == nil {
		client, err = newReplicaClient(h.leaser.Bucket, h.leaser.Path, h.region)
		if err != nil {
			return nil, nil, err
		}
	}
	// A snapshot whose upload fails must not keep the WAL open (#811).
	db.Replica = litestream.NewReplicaWithClient(db, pipeClosingClient{client})
	if syncInterval > 0 {
		db.Replica.SyncInterval = syncInterval
	}
	store := litestream.NewStore([]*litestream.DB{db}, compactionLevels)
	quietStoreLogs(store, db)
	if d := time.Duration(shutdownSyncTimeout.Load()); d != litestream.DefaultShutdownSyncTimeout {
		store.SetShutdownSyncTimeout(d)
	}
	store.SnapshotInterval = SnapshotInterval
	store.SnapshotRetention = SnapshotRetention
	// A claim binding keeps retention off; a take's generation writer
	// (generationPrefix unset) keeps it on: its deletes stay inside g-N.
	if h.generationPrefix != "" {
		// NewStore resets the DB flag. Set all three store/DB/compactor flags
		// afterward, before Open starts any monitor or compaction work.
		store.SetRetentionEnabled(false)
	}
	store.L0RetentionCheckInterval = l0RetentionCheckInterval
	h.mu.Lock()
	oneShot := h.oneShot
	h.mu.Unlock()
	if storeMonitorsOff.Load() > 0 {
		// SetStoreMonitorsOffForTest: no background compaction, snapshot
		// or retention pass.
		store.CompactionMonitorEnabled = false
		store.L0RetentionCheckInterval = 0
	}
	if oneShot {
		// A checkpoint writes its L0 sync and nothing else. Each monitor
		// runs one pass at store.Open, concurrently with the sync, and
		// Close cancels a pass still in flight; S3 can apply that request
		// after Close returns, so a late compaction or snapshot lands
		// while the moves pass mirrors the prefix ("final mirror round:
		// changed at the source"), after the lease is released. The next
		// wake's replicator compacts at its own Open. Held.Checkpoint
		// builds its store the same way.
		store.CompactionMonitorEnabled = false
		store.L0RetentionCheckInterval = 0
		store.SetRetentionEnabled(false)
	}
	return store, db, nil
}

// Replicator couples an exclusive S3 lease with a running litestream
// replication of one SQLite database to the same S3 prefix. The lease is
// acquired *before* replication starts and renewed on a ticker; Close stops
// replication and releases the lease.
type Replicator struct {
	leaser   *lss3.Leaser
	store    *litestream.Store
	db       *litestream.DB
	rn       *renewer
	mu       sync.Mutex
	busy     bool
	spent    bool
	tornDown bool // a non-HA teardown has begun (claimTeardown); guarded by mu
	closing  bool // a non-HA Close or CloseProven is syncing (beginClose); guarded by mu
	// No lock is held across a sync (M1 cut, 8a3d302; Astra N1):
	// litestream's DB.Sync can wait on the bucket behind the monitor, and
	// no other path may wait with it. A teardown is terminal through mu
	// alone (tornDown, beginClose). Production never tears a replicator
	// down while one of its syncs runs: Close and CloseProven tear down
	// only after their own sync (beginClose serialises them), and nothing
	// abandons one from outside. Only a test's Abandon (a box's crash)
	// can race a sync in flight.
	poison        error
	replicaClient litestream.ReplicaClient // private local-replica test seam
	// An HA replicator's (Held.Replicate carries them over): it releases
	// through the marker only. released is set by the first release
	// (guarded by mu). finMu serializes the one finalization (finalize)
	// and guards its cached answer.
	ha         bool
	base       hafresh.Marker
	region     string
	released   bool
	finMu      sync.Mutex
	finalized  bool
	finishTXID uint64
	finishErr  error
	// snapErr is the finalization's snapshot outcome (FinishSnapshot):
	// nil for a snapshot written at the final TXID.
	snapErr  error
	closeErr error
	// gate is the write fence's replica-client gate, nil when the fence
	// is not armed (FenceArmed). fenced closes once, at the fence's event
	// (tripFence, under fenceOnce); done closes once the replicator has
	// ended (closeDone, under doneOnce) and stops the fence.
	gate      *fenceGate
	fenced    chan struct{}
	fenceOnce sync.Once
	done      chan struct{}
	doneOnce  sync.Once
	// stateMu orders the fence's event against the finalization's
	// terminal decision (Astra branch R1 P1): whichever marks first
	// wins. A fence that marked first (fenceFired) poisons the
	// finalization's answer with ErrReplicaStale; a finalization that
	// decided first (finalDecided) makes a later trip a no-op. Held only
	// to read and set these two flags: never across I/O, never with
	// finMu needed to release it.
	stateMu      sync.Mutex
	fenceFired   bool
	finalDecided bool
}

// Done closes once the replicator has ended: at the end of an HA
// replicator's finalization, after the store's close for any other.
func (r *Replicator) Done() <-chan struct{} { return r.done }

// Fenced closes once, at the write fence's event: a write has waited
// longer than fenceLimit to reach storage. It never closes on a
// replicator whose fence is not armed.
func (r *Replicator) Fenced() <-chan struct{} { return r.fenced }

// FenceArmed reports whether the write fence runs on this replicator: an
// HA lease at the stream class.
func (r *Replicator) FenceArmed() bool { return r.gate != nil }

func (r *Replicator) closeDone() { r.doneOnce.Do(func() { close(r.done) }) }

// ReplicateWithLease acquires the single-writer lease at
// s3://bucket/prefix/lock.json and, only if that succeeds, starts litestream
// replication of dbPath to s3://bucket/prefix at the default (stream-class)
// sync interval, for a one-shot checkpoint: sync, then Close. Its store
// runs no compaction, snapshot or retention monitor (Held.oneShot). If another process holds the lease it fails LOUDLY with a
// *HeldError (check with errors.As) — this is the signal
// the activator reacts to.
func ReplicateWithLease(ctx context.Context, dbPath, bucket, prefix, region string) (*Replicator, error) {
	held, err := Acquire(ctx, bucket, prefix, region)
	if err != nil {
		return nil, err
	}
	held.mu.Lock()
	held.oneShot = true
	held.mu.Unlock()
	r, err := held.Replicate(ctx, dbPath, 0)
	if err != nil {
		_ = held.Release(ctx)
		return nil, err
	}
	return r, nil
}

// SyncAndWait forces a full sync of the database to the replica and blocks
// until the remote position catches up — used by tests to make replication
// observable without waiting on monitor intervals. On an HA replicator it
// is serialized with the finalization and refused once that has run.
func (r *Replicator) SyncAndWait(ctx context.Context) error {
	if r.ha {
		r.finMu.Lock()
		defer r.finMu.Unlock()
		if r.finalized {
			return ErrSpent
		}
		return r.db.SyncAndWait(ctx)
	}
	// A non-HA replicator syncs nothing once torn down (ErrSpent).
	return r.guardedSync(ctx, false)
}

// Err reports whether lease renewal has failed (leadership lost).
func (r *Replicator) Err() error { return r.rn.Err() }

func (r *Replicator) SafeUntil() (time.Time, error) { return r.rn.SafeUntil() }

// Lost is the same loss notification channel held before replication began.
// Normal Close does not signal loss; SafeUntil refuses the stopped handle.
func (r *Replicator) Lost() <-chan struct{} { return r.rn.lost }

// Abandon stops lease renewal and replication WITHOUT the final sync or the
// lease release — the wreckage a crashed box leaves behind: lock.json simply
// expires on its TTL, and the replica holds whatever was last synced. Tests
// use it to simulate hard box death in-process. In production only
// CloseProven calls it, over a failed checkpoint whose lease no longer
// renews (ErrCheckpointAbandoned). An agent's Shutdown never does: it
// leaves an unproven fleet checkpoint as it is, and renewal ends with the
// process (M1 cut, 8a3d302). Pass a context that is already done for no
// further sync attempt at all.
//
// A non-HA replicator is torn down once: an Abandon after Close or another
// Abandon does nothing (claimTeardown), and a Close or CloseProven after it
// answers ErrSpent with no I/O.
func (r *Replicator) Abandon(ctx context.Context) { r.abandon(ctx) }

// abandon is Abandon, reporting whether this call is the one that tore a
// non-HA replicator down: false when a teardown had already begun. An HA
// replicator always answers true.
func (r *Replicator) abandon(ctx context.Context) bool {
	if r.ha {
		r.rn.stop()                          // deliberately no ReleaseLease — the TTL is the point
		_, _ = r.finalize(ctx, false, false) // the one teardown; a later release never syncs
		return true
	}
	if !r.claimTeardown() {
		return false
	}
	r.rn.stop() // deliberately no ReleaseLease — the TTL is the point
	// litestream's only teardown is Close, which includes a sync a real crash
	// would skip; it ships nothing as long as the caller killed the writer
	// first, and reclaims the replication goroutines either way.
	_ = r.store.Close(ctx)
	r.closeDone()
	return true
}

// claimTeardown reports whether the caller is the one to tear a non-HA
// replicator down (Close or Abandon); false once another has. It ends any
// close's sync phase (closing). It takes mu only, never a lock a sync
// holds.
func (r *Replicator) claimTeardown() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tornDown {
		return false
	}
	r.tornDown, r.closing = true, false
	return true
}

// beginClose claims a non-HA Close's or CloseProven's sync phase, before
// any sync: false once a teardown has begun or another close is syncing,
// and the caller then does nothing at all (ErrSpent). A close whose
// checkpoint stays unproven ends the phase (endClose) so it can be tried
// again; one that tears down ends it in claimTeardown.
func (r *Replicator) beginClose() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tornDown || r.closing {
		return false
	}
	r.closing = true
	return true
}

func (r *Replicator) endClose() {
	r.mu.Lock()
	r.closing = false
	r.mu.Unlock()
}

func (r *Replicator) isTornDown() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tornDown
}

// Close stops replication (final sync included via litestream's DB.Close)
// and releases the lease so the next claimant can acquire immediately. An
// HA replicator releases through the unclean marker instead (closeHA).
func (r *Replicator) Close(ctx context.Context) error {
	if r.ha {
		return r.closeHA(ctx)
	}
	// A teardown is terminal: once one has begun (or another close is
	// syncing), nothing is synced, reopened or released (M1 review Astra
	// P2-1).
	if !r.beginClose() {
		return ErrSpent
	}
	// Force one full sync before teardown. litestream's DB.Close only
	// final-syncs an *initialized* DB, and initialization happens on the
	// monitor's first pass — so a checkpoint within ~a second of Replicate
	// could silently ship nothing (a drain right after a wake, caught by the
	// mesh live test: the replica held no restorable snapshot). The sync
	// forces init + a replica sync; its error is deliberately dropped — with
	// the DB now initialized, store.Close's own final sync is the one that
	// counts, and its error is returned.
	synced := r.guardedSync(ctx, false) == nil
	return r.teardownAndRelease(ctx, synced)
}

// teardownAndRelease is a non-HA close's teardown once its sync phase is
// over: the store closed (its own final sync included), then the lease
// released under a budget of its own. ErrSpent, with nothing released,
// when an abandonment tore the replicator down meanwhile.
// synced is whether that phase proved the last changes uploaded, or that
// there are none: only then does the open save mark go.
func (r *Replicator) teardownAndRelease(ctx context.Context, synced bool) error {
	if !r.claimTeardown() {
		return ErrSpent // abandoned meanwhile: nothing is released
	}
	err := r.store.Close(ctx)
	r.closeDone()
	if err == nil {
		// The final sync and the close succeeded: the files as they are
		// now are what the replica holds (continuity.go).
		closedProven(r.db.Path(), func() bool { return synced && r.rn.Err() == nil })
	}

	lease := r.rn.stop()
	if lease != nil {
		// The release gets its OWN budget, never the caller's: a wedged final
		// sync exhausts ctx, and releasing under a dead context leaves the
		// lease held until TTL — the next wake then 503s for up to the full
		// TTL over nothing (hit live on the first real instance flip). The
		// release is
		// one small S3 DELETE; five seconds is generous.
		relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if e := r.leaser.ReleaseLease(relCtx, lease); e != nil && err == nil {
			err = e
		}
	}
	return err
}

// ErrCheckpointUnproven is CloseProven's answer when the forced final sync
// failed: the replica may not hold the last writes, so the lease was not
// released. Replication still runs and the lease is still held and
// renewing, so a later CloseProven can prove the checkpoint and release.
var ErrCheckpointUnproven = errors.New("lease: final checkpoint not confirmed")

// ErrCheckpointAbandoned is CloseProven's answer when the forced final sync
// failed and the lease's renewal had already failed (Err): the replicator
// is torn down without releasing the lease, which frees at its expiry. The
// stop can finish, unclean; a retry could neither renew the lease nor
// prove anything a successor could rely on.
var ErrCheckpointAbandoned = errors.New("lease: final checkpoint not confirmed and the lease no longer renews; left to expire")

// CloseProven is Close for a stop whose release must prove its final
// checkpoint first (fleet record labels R2): the forced sync that Close
// runs and ignores (guardedSync) is load-bearing. When it fails, nothing is
// torn down and nothing released: the answer wraps ErrCheckpointUnproven
// and the cause, replication keeps running and the lease stays held and
// renewing, so the caller can call CloseProven again. When it succeeds,
// CloseProven does exactly what Close does. So it does over a failed sync
// that is a proven-empty checkpoint (provenEmpty: no local database file,
// and nothing ever shipped to the prefix), the one failure that releases.
//
// A failed sync over a lease whose renewal has already failed (Err) is
// different: that error latches on one failed renewal or a local pause,
// and does not mean another box holds the lock. lock.json may still be
// ours and unexpired, so releasing it would hand over unproven state. The
// replicator is abandoned instead (Abandon: renewal and replication
// stopped, no further sync, no release), the lock runs to its TTL, and the
// answer wraps ErrCheckpointAbandoned, the prefix and the cause. An HA
// replicator releases through its marker (closeHA) either way.
//
// Once a teardown has begun (a Close, an abandonment) CloseProven answers
// ErrSpent before any sync, as Close does; an abandonment that lands while
// its sync is in flight (a test's Abandon; production has none) makes it
// answer ErrSpent too, with nothing released.
func (r *Replicator) CloseProven(ctx context.Context) error {
	if r.ha {
		return r.closeHA(ctx)
	}
	if !r.beginClose() {
		return ErrSpent // torn down, or another close is syncing: nothing more
	}
	err := r.guardedSync(ctx, true)
	if err == nil {
		return r.teardownAndRelease(ctx, true)
	}
	if r.isTornDown() {
		// Abandoned while the checkpoint was in flight, which answers for
		// the lease.
		return fmt.Errorf("%w: the final checkpoint failed and the replicator was torn down meanwhile: %w", ErrSpent, err)
	}
	if empty, eerr := r.provenEmpty(ctx); eerr == nil && empty {
		// Nothing to checkpoint: a proven-empty checkpoint, released as
		// Close releases (M1 review Astra P1-2).
		return r.teardownAndRelease(ctx, true)
	}
	r.endClose()
	if lost := r.rn.Err(); lost != nil {
		done, cancel := context.WithCancel(context.Background())
		cancel() // no further sync: the checkpoint just failed
		if !r.abandon(done) {
			// Torn down meanwhile by another caller, which answers for
			// the lease.
			return fmt.Errorf("%w: the final checkpoint failed and the replicator was torn down meanwhile: %w", ErrSpent, err)
		}
		return fmt.Errorf("%w: %s (renewal: %v): %w", ErrCheckpointAbandoned, r.leaser.Path, lost, err)
	}
	return fmt.Errorf("%w: %w", ErrCheckpointUnproven, err)
}

// provenEmpty reports whether a replicator positively has nothing
// to checkpoint (M1 review Astra P1-2, controller ruling): a fleet binary
// that never creates its database leaves litestream's DB uninitialized,
// and its replica sync can never succeed (no position, waiting for data),
// so without this its stop would stay pending forever. Both halves are
// observed, never inferred from the sync's error:
//
//   - the local database file does not exist now, at stop time (the
//     writer is already stopped): there is nothing on disk to ship;
//   - the replica prefix holds no LTX file at any level, 0 to
//     litestream.SnapshotLevel: nothing was ever shipped there, by this
//     lease or any other, so this lease neither shipped nor restored a
//     generation (a wake restores only from this prefix, and a restore
//     would have created the file).
//
// Any error, or any file found, is false: the checkpoint stays unproven.
// It costs one LIST per level, and runs only after a failed final sync
// over a missing database.
func (r *Replicator) provenEmpty(ctx context.Context) (bool, error) {
	if _, err := os.Stat(r.db.Path()); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if r.db.Replica == nil || r.db.Replica.Client == nil {
		return false, fmt.Errorf("no replica configured")
	}
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		itr, err := r.db.Replica.Client.LTXFiles(ctx, level, 0, false)
		if err != nil {
			return false, err
		}
		found := itr.Next()
		err = itr.Close()
		if found {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

// guardedSync is litestream's DB.SyncAndWait, the database sync and then
// the replica sync, for a non-HA replicator, guarded against its teardown:
// ErrSpent, with nothing synced, once a teardown has begun (a completed
// teardown is terminal; litestream's DB.init would reopen a closed
// database, and nothing would close it again). No lock is held across
// either sync (M1 cut, Astra N1): DB.Sync waits for the database's exec
// lock, which the monitor can hold while it waits on the bucket. hook runs
// the test seams, CloseProven's: closeProvenDBSync just before the
// database sync and closeProvenReplicaSync between the two. The replica
// sync waits for any replication already in flight whatever ctx says.
func (r *Replicator) guardedSync(ctx context.Context, hook bool) error {
	if r.db.Replica == nil {
		return fmt.Errorf("no replica configured")
	}
	if r.isTornDown() {
		return ErrSpent
	}
	if h := closeProvenDBSync.Load(); hook && h != nil {
		(*h)()
	}
	err := r.db.Sync(ctx)
	if err != nil {
		return fmt.Errorf("db sync: %w", err)
	}
	if h := closeProvenReplicaSync.Load(); hook && h != nil {
		(*h)()
	}
	if r.isTornDown() {
		return ErrSpent
	}
	if err := r.db.Replica.Sync(ctx); err != nil {
		return fmt.Errorf("replica sync: %w", err)
	}
	return nil
}

// closeProvenReplicaSync, when set, runs in CloseProven between its
// database sync and its replica sync. A test seam; nil in production.
var closeProvenReplicaSync atomic.Pointer[func()]

// SetCloseProvenReplicaSyncHookForTest sets the hook CloseProven runs
// between its database sync and its replica sync, and returns the
// restore. Process-global, like SetShutdownSyncTimeoutForTest.
func SetCloseProvenReplicaSyncHookForTest(hook func()) (restore func()) {
	var p *func()
	if hook != nil {
		p = &hook
	}
	prev := closeProvenReplicaSync.Swap(p)
	return func() { closeProvenReplicaSync.Store(prev) }
}

// closeProvenDBSync, when set, runs in CloseProven just before its
// database sync: where litestream's DB.Sync waits for the database's
// exec lock, which its background monitor can hold while it waits on the
// bucket (M1 review Astra N1). A test seam; nil in production.
var closeProvenDBSync atomic.Pointer[func()]

// SetCloseProvenDBSyncHookForTest sets the hook CloseProven runs just
// before its database sync, and returns the restore. A hook that blocks
// stands in for a DB.Sync held behind a monitor waiting on the bucket.
// Process-global, like SetCloseProvenReplicaSyncHookForTest.
func SetCloseProvenDBSyncHookForTest(hook func()) (restore func()) {
	var p *func()
	if hook != nil {
		p = &hook
	}
	prev := closeProvenDBSync.Swap(p)
	return func() { closeProvenDBSync.Store(prev) }
}

// LoseLeaseForTest latches r's lease as lost with err, as a failed renewal
// does, without touching lock.json. A test seam: a witness needs the loss
// at a known point, not at the next renewal tick.
func LoseLeaseForTest(r *Replicator, err error) {
	r.rn.mu.Lock()
	defer r.rn.mu.Unlock()
	r.rn.loseLocked(err)
}

// shutdownSyncTimeout is how long a store's Close retries its final sync
// (litestream's ShutdownSyncTimeout), in nanoseconds. Production keeps
// litestream's default; SetShutdownSyncTimeoutForTest changes it.
var shutdownSyncTimeout atomic.Int64

func init() { shutdownSyncTimeout.Store(int64(litestream.DefaultShutdownSyncTimeout)) }

// SetShutdownSyncTimeoutForTest sets how long the stores of replicators
// created from now on retry their final sync at Close; 0 tries once. It
// returns the restore. A test seam: a test whose final sync fails on
// purpose need not wait out litestream's default 30 seconds of retries.
// The setting is process-global, so it is safe only while no t.Parallel
// test in the calling package (or in package lease) creates replicators.
func SetShutdownSyncTimeoutForTest(d time.Duration) (restore func()) {
	prev := shutdownSyncTimeout.Swap(int64(d))
	return func() { shutdownSyncTimeout.Store(prev) }
}

// storeMonitorsOff counts the callers that turned off the background
// passes of stores created from now on (SetStoreMonitorsOffForTest).
var storeMonitorsOff atomic.Int32

// SetStoreMonitorsOffForTest turns off the background compaction,
// snapshot and L0 retention passes of the stores of replicators created
// from now on, until every caller has run its restore. A test seam: with
// the store ready inside a wake (replicate before start, #1290), those
// passes can run while a test counts the wake's requests or tears its
// replicator down, and litestream v0.5.14 lets a store close while its
// own snapshot is still reading the database (a race the race detector
// reports). Process-global, counted, so parallel callers nest.
func SetStoreMonitorsOffForTest() (restore func()) {
	storeMonitorsOff.Add(1)
	var once sync.Once
	return func() { once.Do(func() { storeMonitorsOff.Add(-1) }) }
}

// Restore pulls the newest replicated state of s3://bucket/prefix into
// dbPath via litestream's restore API — the cold-wake path when the local DB
// is missing. prefix is the instance's location: the replica is the
// generation its head.json names, or the root layout when it has none
// (ResolveReplica, spec 2026-11-12 §6.1). Returns restored=false with a
// nil error when that replica holds no backup at all (a brand-new instance
// that has never replicated boots fresh instead). The caller must hold the
// prefix's lease: restoring outside it could resurrect a stale copy that
// later shadows the true holder's newer state.
func Restore(ctx context.Context, dbPath, bucket, prefix, region string) (bool, error) {
	// The resolver signs for the region the leaser's client resolves — a
	// restore that signed for a different region than the lease guarding it
	// would be a silent split against a store that checks.
	r, err := ResolveReplica(ctx, bucket, prefix, region)
	if err != nil {
		return false, err
	}
	return restoreResolved(ctx, r, dbPath, func() error { return nil })
}

// RestoreRoot is Restore from the root layout, without reading head.json:
// for a caller that holds prefix's lease and has itself just read
// head.json and found none (an HA wake whose lock is not in generations
// mode, refuseHeadWithoutGenerations), so a switch-off HA wake reads
// head.json once, not twice (storage generations request budget). None
// can appear meanwhile: only a generations take writes head.json, and it
// needs the lock the caller holds.
//
// clear, which moves the box's own copy out of the way, runs once the backup
// isn't refused and before anything is restored: a start that is refused for the
// files the backup holds, the first time or again, leaves that copy where it is.
// It can be the only whole one. A restore that fails later on, at a file that is
// damaged inside or on a full disk, has moved it.
func RestoreRoot(ctx context.Context, dbPath, bucket, prefix, region string, clear func() error) (bool, error) {
	r, err := BindReplica(ctx, bucket, prefix, region, replicagen.Root)
	if err != nil {
		return false, err
	}
	return restoreResolved(ctx, r, dbPath, clear)
}

// restoreResolved is Restore's tail over a resolved or bound replica.
func restoreResolved(ctx context.Context, r Resolved, dbPath string, clear func() error) (bool, error) {
	held, _, err := judged(ctx, r.Client, 0, time.Time{})
	if err != nil {
		return false, err
	}
	if err := refuseNoPlan(ctx, held, r.Client); err != nil {
		return false, err
	}
	if err := clear(); err != nil {
		return false, err
	}
	// A nested row's instance directory may not exist yet the first time it
	// wakes: the directory is created by the spawn path (isolated-exec
	// design §3.1), which runs AFTER this restore. Without this, a fresh
	// nested row's very first wake fails with ENOENT before it ever gets to
	// create anything.
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return false, fmt.Errorf("create %s: %w", filepath.Dir(dbPath), err)
	}

	return restoreHeld(ctx, held, r.Client, dbPath, 0)
}
