package democlaim

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// RunSnapshotWorker is the private unit entry point. Neither argv nor the
// environment can choose its files. Root supplies bytes in this unit's /work.
func RunSnapshotWorker(ctx context.Context) error {
	return RunSnapshotWorkerIn(ctx, "/work")
}

// RunSnapshotWorkerIn runs the same worker on an already private copy. The
// private command always supplies /work; in-process tests supply a temp directory.
// Root is refused here too. No root control handler calls this function.
func RunSnapshotWorkerIn(ctx context.Context, dir string) (err error) {
	if os.Geteuid() == 0 {
		return ErrSnapshot
	}
	ctx, cancel := context.WithTimeout(ctx, SnapshotWindow)
	defer cancel()
	if err = ctx.Err(); err != nil {
		return err
	}
	// Reserve the result name before SQLite touches anything. A failed worker
	// leaves no result; the root controller owns termination and scratch removal.
	result, err := os.OpenFile(filepath.Join(dir, "result.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, result.Close())
		if err != nil {
			_ = os.Remove(filepath.Join(dir, "result.json"))
		}
	}()
	source, err := OpenWorkerSource(dir, "snapshot.db")
	if err != nil {
		return err
	}
	err = source.VerifyUnchanged()
	err = errors.Join(err, source.Close())
	if err != nil {
		return err
	}
	snapshot, err := finishSnapshot(ctx, filepath.Join(dir, "snapshot.db"))
	if err != nil {
		return err
	}
	if err = json.NewEncoder(result).Encode(snapshot); err != nil {
		return err
	}
	if err = result.Sync(); err != nil {
		return err
	}
	return ctx.Err()
}
