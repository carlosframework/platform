package lease

import (
	"context"
	"errors"
	"sync"
	"time"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/benbjohnson/litestream"

	"github.com/carlosframework/platform/internal/hafresh"
)

// NewVersionedS3WithClients is the test-only constructor: tests bind
// buckets to clients pointed at leasetest.NewS3Server.
func NewVersionedS3WithClients(clients map[string]*awss3.Client) VersionedStore {
	return &versionedS3{clients: clients}
}

// Narrow access for the external (package lease_test) HA tests.
var (
	LockHeldForTest  = lockHeld
	LeaseFreeForTest = leaseFree
	AcquireHATTL     = acquireHATTL
	// WaitDescriptorsForTest waits on this process's open descriptors on
	// a path, with a guard that fires only on a real bug.
	WaitDescriptorsForTest = waitDescriptors
)

// AcquireHAOptsForTest is acquireHATTL with the acquire's switches.
func AcquireHAOptsForTest(ctx context.Context, bucket, prefix, region string, base hafresh.Marker, p hafresh.Proofs, ttl time.Duration, opts AcquireOptions) (*Held, error) {
	return acquireHARestricted(ctx, bucket, prefix, region, base, p, ttl, nil, opts)
}

// ResetForTest is a fresh process's lease state: no self, no obligation
// store, nothing pending.
func ResetForTest() {
	self.Store(nil)
	owed.mu.Lock()
	owed.dir, owed.pending = "", nil
	owed.mu.Unlock()
}

// SetReplicaClientForTest points h's replication at c (a local directory
// replica), so a lock fixture sees only the lock's requests.
func SetReplicaClientForTest(h *Held, c litestream.ReplicaClient) { h.replicaClient = c }

// MonitorIntervalForTest is the DB monitor interval of the store r runs.
func MonitorIntervalForTest(r *Replicator) time.Duration { return r.db.MonitorInterval }

// SetOwedClockForTest replaces the obligation store's clock and returns
// the restore.
func SetOwedClockForTest(now func() time.Time) func() {
	prev := owedNow
	owedNow = now
	return func() { owedNow = prev }
}

// SetFinalSyncHookForTest runs hook inside the HA finalization, before its
// forced sync, and returns the restore.
func SetFinalSyncHookForTest(hook func()) func() {
	prev := finalSyncHook
	finalSyncHook = hook
	return func() { finalSyncHook = prev }
}

// SetCloseWriteHookForTest runs hook before each disk write a close makes of
// its own, and returns the restore.
func SetCloseWriteHookForTest(hook func(write string)) func() {
	prev := closeWriteHook
	closeWriteHook = hook
	return func() { closeWriteHook = prev }
}

// StoreMonitorsForTest reports whether r's litestream store starts the
// compaction and snapshot monitors, and its L0 retention check interval
// (0: no L0 retention monitor).
func StoreMonitorsForTest(r *Replicator) (compaction bool, l0RetentionCheck time.Duration) {
	return r.store.CompactionMonitorEnabled, r.store.L0RetentionCheckInterval
}

// SetFenceTicksForTest drives every fence Replicate arms from ticks (each
// value is the sample's now) instead of a 1 s ticker; after each sample
// the fence sends on sampled whether it tripped. It returns the restore.
func SetFenceTicksForTest(ticks <-chan time.Time, sampled chan<- bool) (restore func()) {
	prevTicks, prevSampled := fenceTicks, fenceSampled
	fenceTicks = func() (<-chan time.Time, func()) { return ticks, func() {} }
	fenceSampled = sampled
	return func() { fenceTicks, fenceSampled = prevTicks, prevSampled }
}

// CaptureForTest is litestream's WAL capture of r's database (DB.Sync),
// with no replica upload.
func CaptureForTest(r *Replicator) error { return r.db.Sync(context.Background()) }

// HoldSnapshotsForTest keeps r's daily snapshot from beginning until release.
func HoldSnapshotsForTest(r *Replicator) (release func()) { return r.db.HoldSnapshots() }

// CheckpointForTest checkpoints r's database through litestream.
func CheckpointForTest(r *Replicator, mode string) error {
	return r.db.Checkpoint(context.Background(), mode)
}

// FinalizingForTest reports whether a replica call's context is the
// finalization's (the fence gate lets those through).
var FinalizingForTest = finalizing

// SetMarkerPutHookForTest runs hook as each release marker write is
// submitted (the release's and every retry's), and returns the restore.
func SetMarkerPutHookForTest(hook func()) func() {
	prev := markerPutHook
	markerPutHook = hook
	return func() { markerPutHook = prev }
}

// SetFenceTripHooksForTest runs entry as a trip begins (before it is
// ordered against the finalization) and marked once it has marked itself
// first (before it acts), and returns the restore.
func SetFenceTripHooksForTest(entry, marked func()) func() {
	prevEntry, prevMarked := fenceTripEntryHook, fenceTripMarkedHook
	fenceTripEntryHook, fenceTripMarkedHook = entry, marked
	return func() { fenceTripEntryHook, fenceTripMarkedHook = prevEntry, prevMarked }
}

// PoisonForTest poisons h, as a failed checkpoint does.
func PoisonForTest(h *Held, err error) {
	h.mu.Lock()
	h.poison = err
	h.mu.Unlock()
}

// LoseHeldLeaseForTest latches h's renewer as lost, as a failed renewal
// does (LoseLeaseForTest is the Replicator's).
func LoseHeldLeaseForTest(h *Held) {
	h.rn.mu.Lock()
	h.rn.loseLocked(errors.New("lease: lost (test)"))
	h.rn.mu.Unlock()
}

// CompactForTest compacts r's database into level, through its replica.
func CompactForTest(r *Replicator, level int) error {
	_, err := r.db.Compact(context.Background(), level)
	return err
}

// EnforceL0RetentionForTest runs litestream's L0 retention on r's
// database with a retention of a nanosecond: every L0 file at or below
// the newest L1 TXID is expired (the newest L0 file is kept).
func EnforceL0RetentionForTest(r *Replicator) error {
	r.db.L0Retention = time.Nanosecond
	return r.db.EnforceL0RetentionByTime(context.Background())
}

// RetentionEnabledForTest reports whether r's store deletes remotely.
func RetentionEnabledForTest(r *Replicator) bool { return r.db.RetentionEnabled }

// SwitchedTakeForTest gives h a take of its lock's generation that has
// switched, without any storage request: for tests of the lock and its
// markers that replicate a generations Held through the local-replica
// seam (SetReplicaClientForTest).
func SwitchedTakeForTest(h *Held) {
	h.mu.Lock()
	h.take = &Take{Generation: h.rn.genName, h: h, loc: h.leaser.Path, state: takeSwitched}
	h.mu.Unlock()
}

// AbandonHeldForTest is a crash of h's process: its renewer stops and
// nothing is released, so the lock stays h's held lock until it expires.
func AbandonHeldForTest(h *Held) { h.rn.stop() }

// SetBoxNowForTest moves the box's wall clock (boxNow) for a test: the
// acquire table and release markers read it; retirement must not.
func SetBoxNowForTest(now func() time.Time) (restore func()) {
	saved := boxNow
	boxNow = now
	return func() { boxNow = saved }
}

// NewReplicaClientForTest builds the writable S3 replica client at prefix
// that Held.newStore builds, for tests that wrap it. Production readers
// resolve through ResolveReplica (the G4 guard covers non-test files only).
func NewReplicaClientForTest(bucket, prefix, region string) (litestream.ReplicaClient, error) {
	return newReplicaClient(bucket, prefix, region)
}

// setContinuityDirForTest sets the continuity directory without creating
// it; "" is none.
func setContinuityDirForTest(dir string) {
	continuityDir.Lock()
	continuityDir.dir = dir
	continuityDir.Unlock()
}

// SetContinuityDirForTest is setContinuityDirForTest for the external
// tests.
var SetContinuityDirForTest = setContinuityDirForTest

// SetImageBudgetForTest bounds a full image's upload at d, whatever the
// database's size, for the test.
func SetImageBudgetForTest(t interface{ Cleanup(func()) }, d time.Duration) {
	prev, prevRate := gapSnapshotTimeout, gapSnapshotMinRate
	gapSnapshotTimeout, gapSnapshotMinRate = d, 1<<40
	t.Cleanup(func() { gapSnapshotTimeout, gapSnapshotMinRate = prev, prevRate })
}

// FullImageForTest is fullImage: whether the LTX file at path holds every
// page of its database (#1786).
func FullImageForTest(path string) bool { return fullImage(path) }

// ReheadedImageForTest is reheadedImage: the full image raw as a snapshot
// of 1 to max.
var ReheadedImageForTest = reheadedImage

// SetContinuityDecidedForTest runs f once, between a start's continuity
// decision and its replication.
func SetContinuityDecidedForTest(t interface{ Cleanup(func()) }, f func()) {
	prev := continuityDecided
	var once sync.Once
	continuityDecided = func() { once.Do(f) }
	t.Cleanup(func() { continuityDecided = prev })
}

// SetBeforeImageSyncForTest runs f before each wait for a full image's
// upload.
func SetBeforeImageSyncForTest(t interface{ Cleanup(func()) }, f func()) {
	prev := beforeImageSync
	beforeImageSync = f
	t.Cleanup(func() { beforeImageSync = prev })
}

// SetFirstSyncTimeoutForTest sets how long a start retries its first sync,
// and then its first upload.
func SetFirstSyncTimeoutForTest(t interface{ Cleanup(func()) }, d time.Duration) {
	prev := firstSyncTimeout
	firstSyncTimeout = d
	t.Cleanup(func() { firstSyncTimeout = prev })
}
