package activator

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// Region HA P1a, the clean release (spec §5.2, r3.2): an HA entry's stop
// ends with a release marker, never a delete, and the marker is the last
// write the box makes for the host. It is written only after the entry's
// stop has been proven (finishStop runs only then) and the host's slice is
// read empty, and after the files publisher has stopped and made its final
// publish and the replica its final sync.

// errHostSliceUnproven is a release held back because the host's slice was
// not read empty: something of the host may still run. The stop stays
// pending, with the lease held and renewing, and the sweep tries again.
var errHostSliceUnproven = errors.New("the host's slice is not proven empty")

// The release's budgets, each its own and each started when its step
// starts: the final files publish, the replica's final sync, and the
// marker's PUT.
const (
	haFinalFilesBudget = 2 * time.Minute
	haFinalSyncBudget  = 30 * time.Second
	haMarkerBudget     = 10 * time.Second

	haShutdownSyncReserve   = 30 * time.Second
	haShutdownMarkerReserve = 10 * time.Second
)

// haReleaser is the backend half of an HA release (ExecBackend's;
// SplitBackend dispatches it).
type haReleaser interface {
	hostSliceEmpty(rt registry.Route) (bool, error)
	haReleaseBase(rt registry.Route) hafresh.Marker
	writeHARecord(rt registry.Route, m hafresh.Marker, files hostfiles.Baseline) error
}

// hostSliceEmpty reads the cgroup.events of every slice of the host's copy
// (hostSlicesEvents): its own slice, which every nested unit of the host
// runs under unless it is a capped worker, and each capped worker's slice
// physically present, whatever the process-size setting says (spec §6.5).
// Root checks systemd placed a unit in the slice it asked for before it
// starts anything, so those reads cover them all. An absent slice holds
// nothing: systemd removes a slice once its last unit is gone. A listing
// or read error is not empty. A row outside the nested layout has no
// slice that proves anything, and is an error.
func (b *ExecBackend) hostSliceEmpty(rt registry.Route) (bool, error) {
	if rt.Backing == registry.BackingUnit {
		return false, errors.New("the row is unit-backed")
	}
	if p := b.pathsFor(rt); p.layout != LayoutNested {
		return false, fmt.Errorf("the row's layout is %s, not nested", p.layout)
	}
	exists, populated, err := b.hostSlicesEvents(rt)
	if err != nil {
		return false, err
	}
	return !exists || !populated, nil
}

// haReleaseBase is the marker's identity for rt: this box (its reference
// and instance id now) and the lifetime the host's HA acquire classified
// with. An empty field is filled from the lease's own base by
// ReleaseMarker.
func (b *ExecBackend) haReleaseBase(rt registry.Route) hafresh.Marker {
	self := b.self()
	m := hafresh.Marker{V: 1, Box: self.Ref, IID: self.IID}
	if s, ok := b.haAcquired(rt.Host); ok {
		m.Lifetime = s.entry.ID
	}
	return m
}

// writeHARecord writes the host's local release record for m: the marker,
// the database, WAL and files tree as they are now (readLocalNow); and,
// beside it in a file of its own, files, the manifest the release
// committed last (a keep continues from it without reading it,
// keptBaseline; a failure there is logged and costs only that read). A
// clean release first checkpoints the WAL into the database and truncates
// it (lease.TruncateWAL; every writer is proven stopped and the replica
// closed by now), so the record can show it empty, as a keep needs. A
// checkpoint that fails is logged and the record says the WAL is not
// empty: that copy is never kept.
func (b *ExecBackend) writeHARecord(rt registry.Route, m hafresh.Marker, files hostfiles.Baseline) error {
	p := b.pathsFor(rt)
	if m.Finalized {
		if w, ok := b.haWakes.get(rt.Host); ok && w.held != nil {
			b.noteOver(rt.Host, w.held.GenName())
		}
	}
	// No database, nothing to checkpoint; opening it would create one.
	if _, err := os.Lstat(p.dbPath); m.Clean && !errors.Is(err, fs.ErrNotExist) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := lease.TruncateWAL(ctx, p.dbPath)
		cancel()
		if err != nil {
			log.Printf("activator: %s: checkpoint the database before its release record: %v (this copy will not be kept)", rt.Host, err)
		}
	}
	now, err := readLocalNow(p, rt.Host)
	if err != nil {
		return err
	}
	if err := writeFilesBaseline(p, files); err != nil {
		log.Printf("activator: %s: keep the files manifest beside the release record: %v (a keep reads it again)", rt.Host, err)
	}
	return writeReleaseRecord(p, rt.Host, hafresh.LocalRecord{Marker: m, DB: now.DB, WALEmpty: now.WALEmpty, TreeDigest: now.TreeDigest})
}

// haHostEmpty is the one whole-host emptiness proof every HA release
// after a start makes (r3.2, final review F1): the sleep's
// (releaseHAClean), a failed wake's (cleanupFailedWake, giveBackAfterStart)
// and its reaper's (reapUnprovenWake). A process's own proof (its exit, its
// generation's cgroup) is not enough: a replacement invocation, or anything
// else of the host, may still run in the host's slice. nil only when the
// slice reads absent or unpopulated; otherwise an errHostSliceUnproven,
// and the caller keeps ownership: no marker, the lease held, a retry later.
func (a *Service) haHostEmpty(rt registry.Route) error {
	hb, ok := a.backend.(haReleaser)
	if !ok {
		return fmt.Errorf("%w: this backend cannot read it", errHostSliceUnproven)
	}
	empty, err := hb.hostSliceEmpty(rt)
	if err != nil {
		return fmt.Errorf("%w: %v", errHostSliceUnproven, err)
	}
	if !empty {
		return fmt.Errorf("%w: it holds a process", errHostSliceUnproven)
	}
	return nil
}

// haHeld reports whether a wake's lease or replica is an HA one: its
// release is a marker, and goes only over haHostEmpty.
func haHeld(l Lease, r Rep) bool {
	if hr, ok := r.(haRep); ok && hr.HA() {
		return true
	}
	hl, ok := l.(haLease)
	return ok && hl.HA()
}

// haEntryRep is e's replica as an HA one, if it is.
func haEntryRep(e *actEntry) (haRep, bool) {
	r, ok := e.rep.(haRep)
	return r, ok && r.HA()
}

// releaseHAClean is an HA entry's release, in this order (r3.2):
//
//  1. the entry's stop has returned nil: finishStop runs only then;
//  2. hostSliceEmpty is true. If not, or on a read error, nothing is
//     written and errHostSliceUnproven is returned: the lease stays held
//     and renewing, and the stop stays pending;
//  3. stopFiles, then Final;
//  4. Finish, then the local release record. The drain's release
//     (DrainStop) finishes with FinishSnapshot instead: the same final
//     sync, then a snapshot at the final position before the store's
//     close, so the successor restores one file (§25.4 step 3.3). A
//     snapshot that fails is logged and changes nothing else;
//  5. ReleaseMarker, clean only when Final was complete, Finish succeeded
//     and the record was written; finalized when Final's commit and Finish
//     succeeded (it then opens at once even if unclean).
//
// Any other error is returned for the log: the marker was still written,
// or, if its PUT failed, lease has persisted the obligation
// (*lease.ObligationError) and retries it.
func (a *Service) releaseHAClean(ctx context.Context, e *actEntry) error {
	a.mu.Lock()
	rt, rep, drain := e.route, e.rep, e.drainRelease
	a.mu.Unlock()
	hr, ok := rep.(haRep)
	if !ok || !hr.HA() {
		return errors.New("not an HA replica")
	}
	if err := a.haHostEmpty(rt); err != nil {
		return err
	}
	hb := a.backend.(haReleaser) // haHostEmpty has checked it is one
	// Phase times for the marker's log line: a slow T1 marker (#421, the
	// v0.34.40 flagship roll) names the phase that took the time.
	start := time.Now()
	a.stopFiles(e)
	a.mu.Lock()
	f := e.files
	a.mu.Unlock()
	gen, complete, ferr := "", false, errors.New("the entry has no files publisher")
	var files hostfiles.Baseline
	if f != nil {
		// A budget of its own: a large tree's final read must not eat the
		// final sync's.
		fctx, cancel := a.haReleaseContext(ctx, haFinalFilesBudget, haShutdownSyncReserve+haShutdownMarkerReserve)
		gen, complete, ferr = f.Final(fctx)
		cancel()
		files = f.baseline()
	}
	// The final sync's budget starts now, never before the files publish:
	// a long one must not leave it a spent context, and the database's
	// last writes unsynced.
	filesDone := time.Now()
	sctx, scancel := a.haReleaseContext(ctx, haFinalSyncBudget, haShutdownMarkerReserve)
	var txid uint64
	var finErr error
	if sr, ok := hr.(haSnapshotRep); ok && drain {
		var snapErr error
		txid, snapErr, finErr = sr.FinishSnapshot(sctx)
		if snapErr != nil && finErr == nil {
			log.Printf("activator: %s: no snapshot at the drain's release (%v); the successor's restore replays the replica's files instead", rt.Host, snapErr)
		}
	} else {
		txid, finErr = hr.Finish(sctx)
	}
	scancel()
	syncDone := time.Now()
	m := hb.haReleaseBase(rt)
	m.TXID, m.FilesGen, m.At = txid, gen, time.Now().UTC()
	m.Clean = complete && ferr == nil && finErr == nil
	// Finalized (hafresh.Marker.Finalized): the files commit and the
	// replica finalization both succeeded, so an incomplete tree or a
	// failed record leaves the marker unclean but opening at once.
	m.Finalized = ferr == nil && finErr == nil
	rerr := hb.writeHARecord(rt, m, files)
	if rerr != nil {
		// Without the record nothing could keep on this copy: the marker
		// says so too.
		m.Clean = false
		rerr = fmt.Errorf("release record: %w", rerr)
	}
	// The marker's PUT gets its own budget too, as Close's release does:
	// a final sync that ran long must not leave it a dead context.
	recordDone := time.Now()
	mctx, mcancel := a.haReleaseContext(ctx, haMarkerBudget, 0)
	a.mu.Lock()
	if haUnexpectedLoss(e, servingError(e)) {
		a.latchHALossLocked(e)
	}
	// After this point ErrSpent is the normal marker release's own result.
	e.haReleasing = true
	a.mu.Unlock()
	merr := hr.ReleaseMarker(mctx, m)
	mcancel()
	if merr == nil {
		a.mu.Lock()
		e.haReleased, e.haReleaseClean = true, m.Clean
		a.mu.Unlock()
		a.rememberDutyRelease(ctx, rt, m)
		now := time.Now()
		log.Printf("activator: %s: released with a marker (clean %v, txid %d, files %s) in %s: files %s, sync %s, record %s, marker %s",
			rt.Host, m.Clean, txid, gen, releaseMS(now.Sub(start)), releaseMS(filesDone.Sub(start)), releaseMS(syncDone.Sub(filesDone)),
			releaseMS(recordDone.Sub(syncDone)), releaseMS(now.Sub(recordDone)))
	}
	if ferr != nil {
		ferr = fmt.Errorf("files: %w", ferr)
	}
	if finErr != nil {
		finErr = fmt.Errorf("final sync: %w", finErr)
	}
	return errors.Join(ferr, finErr, rerr, merr)
}

func (a *Service) haReleaseContext(ctx context.Context, cap, reserve time.Duration) (context.Context, context.CancelFunc) {
	a.mu.Lock()
	shutdown := a.shutdownCtx
	shuttingDown := a.shuttingDown
	a.mu.Unlock()
	now := time.Now()
	deadline := now.Add(cap)
	if shuttingDown && shutdown != nil {
		if d, ok := shutdown.Deadline(); ok {
			cutoff := d.Add(-reserve)
			floor := now.Add(time.Second)
			if cutoff.Before(floor) {
				cutoff = floor
			}
			if cutoff.Before(deadline) {
				deadline = cutoff
			}
		}
	}
	return context.WithDeadline(context.WithoutCancel(ctx), deadline)
}

// retryPendingMarkers is the sweep's retry of every owed release marker
// (lease.RetryPending: one PUT each, a minute after its failure, doubling
// to ten minutes apart, the in-memory-only ones written to disk first).
// A seam, so a test can see the sweep call it.
var retryPendingMarkers = lease.RetryPending

// markerRetry is the sweep's one RetryPending in flight, and when it last
// logged a failure.
type markerRetry struct {
	running atomic.Bool
	lastLog atomic.Int64
}

// retryOwedMarkers starts one RetryPending off the sweep, unless one is
// still running. Never called with a.mu held.
func (a *Service) retryOwedMarkers() {
	if !a.markers.running.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer a.markers.running.Store(false)
		ctx, cancel := context.WithTimeout(a.life(), time.Minute)
		defer cancel()
		if err := retryPendingMarkers(ctx); err != nil {
			now := time.Now().UnixNano()
			if last := a.markers.lastLog.Load(); now-last >= int64(time.Minute) {
				a.markers.lastLog.Store(now)
				log.Printf("activator: owed release markers: %v", err)
			}
		}
	}()
}

// releaseMS is a release phase's duration for its log line, to the
// millisecond.
func releaseMS(d time.Duration) time.Duration { return d.Round(time.Millisecond) }
