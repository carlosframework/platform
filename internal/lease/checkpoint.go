package lease

import (
	"context"
	"errors"
	"log"
	"time"
)

// CheckpointReceipt describes a completed sync and close under a healthy
// lease. It does not prove restored database semantics or authorize a command.
// SafeUntil is useful only in-process, with its monotonic clock component.
type CheckpointReceipt struct {
	CompletedAt time.Time
	SafeUntil   time.Time
}

// Checkpoint keeps the same renewal running while one temporary replica store
// opens, syncs and closes. Failure poisons the handle but does not release it;
// the caller must retain its fence, record the failure and explicitly Release.
func (h *Held) Checkpoint(ctx context.Context, dbPath string) (receipt CheckpointReceipt, err error) {
	if err = h.begin(false); err != nil {
		return receipt, err
	}
	defer func() { h.finish(false, err) }()
	opCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(h.rn.ctx, cancel)
	defer stop()
	defer cancel()
	store, db, err := h.newStore(dbPath, 0)
	if err != nil {
		return receipt, err
	}
	// Short checkpoints need only the explicit L0 sync. Background snapshots
	// are unnecessary and v0.5.14 closes the DB before joining those monitors.
	db.MonitorInterval = 0
	db.Replica.MonitorEnabled = false
	store.CompactionMonitorEnabled = false
	store.L0RetentionCheckInterval = 0
	store.SetRetentionEnabled(false)
	// Replicate before start (continuity.go): a checkpoint that cannot
	// prove the files continue the replica's last clean close snapshots
	// before its receipt.
	pin, continuous, err := beginContinuity(dbPath)
	if err != nil {
		return receipt, err
	}
	defer pin.Release()
	if !continuous {
		// #1786: the first sync is a full image, so the replica's L0
		// continues whole and a later compaction never merges a partial
		// delta with older L0 files.
		db.ForceFullSync()
	}
	before := newestLocalL0(db)
	openErr := store.Open(opCtx)
	var syncErr error
	if openErr == nil {
		syncErr = startProtected(opCtx, db, before, continuous, false)
		if syncErr == nil {
			syncErr = db.SyncAndWait(opCtx)
		}
	}
	if openErr != nil || syncErr != nil {
		cancel()
	}
	closeErr := store.Close(opCtx)
	if openErr == nil && syncErr == nil && closeErr == nil {
		if rerr := recordClean(dbPath); rerr != nil {
			log.Printf("lease: %s: clean record: %v (the next start snapshots)", dbPath, rerr)
		}
	}
	until, healthErr := h.rn.SafeUntil()
	err = errors.Join(openErr, syncErr, closeErr, healthErr, opCtx.Err())
	if err != nil {
		return CheckpointReceipt{}, err
	}
	completed := time.Now()
	if !completed.Before(until) {
		return CheckpointReceipt{}, ErrLost
	}
	return CheckpointReceipt{CompletedAt: completed, SafeUntil: until}, nil
}
