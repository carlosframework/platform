package lease

import (
	"context"
	"time"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/benbjohnson/litestream"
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
