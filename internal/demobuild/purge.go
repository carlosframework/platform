package demobuild

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/carlosframework/platform/internal/instancefs"
)

// PurgeDemo waits for running builds (including their cleanup defers) before
// reopening scratch. Only root's own job marker binds a directory to a demo.
// Replay markers remain until their original grant deadline has passed.
func (w *Worker) PurgeDemo(ctx context.Context, demoID, host string, ids []string) error {
	if demoID == "" || host == "" || len(ids) > 61 {
		return ErrJob
	}
	w.buildPurge.Lock()
	defer w.buildPurge.Unlock()
	for _, id := range ids {
		if !ValidJobID(id) || ctx.Err() != nil {
			return ErrJob
		}
		f, err := instancefs.OpenBeneath(w.root, "seen/"+id, os.O_RDONLY, 0)
		if errors.Is(err, os.ErrNotExist) {
			if _, e := os.Lstat(filepath.Join(w.root, id)); !errors.Is(e, os.ErrNotExist) {
				return ErrBuild
			}
			continue
		}
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(f, MaxJobWire+1))
		f.Close()
		var j Job
		if err != nil || DecodeMessage(b, &j) != nil || j.validate() != nil || j.ID != id || j.DemoID != demoID || j.Host != host || j.Box != w.box {
			return ErrJob
		}
		dir := filepath.Join(w.root, id, strconv.FormatUint(uint64(j.Attempt), 10))
		if _, err = os.Lstat(filepath.Join(w.root, id)); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if w.purgeUnit != nil {
			err = w.purgeUnit(ctx, dir)
		} else {
			var l buildLayout
			l, err = layoutFor(w.root, dir, w.SandboxFamily())
			if err == nil {
				err = w.cleanUnit(ctx, l)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// The existing reconnect readiness check retries failed root cleanup. It
// cannot make a poisoned worker available while any build is still active.
func (w *Worker) recoverPurge(ctx context.Context) error {
	w.mu.Lock()
	poisoned, snapshotPoisoned := w.poisoned, w.snapshotPoisoned
	w.mu.Unlock()
	if snapshotPoisoned {
		return ErrBuild
	}
	if !poisoned {
		return nil
	}
	if w.retryCleanup == nil {
		return ErrBuild
	}
	w.buildPurge.Lock()
	defer w.buildPurge.Unlock()
	w.mu.Lock()
	poisoned = w.poisoned
	w.mu.Unlock()
	if !poisoned {
		return nil
	}
	if err := w.retryCleanup(ctx); err != nil {
		return err
	}
	w.mu.Lock()
	w.poisoned = false
	w.mu.Unlock()
	return nil
}
