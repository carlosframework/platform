package lease

import (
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
