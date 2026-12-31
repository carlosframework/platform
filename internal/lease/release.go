package lease

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/hafresh"
)

// snapshotWithin writes the release's snapshot within half of what is left
// of ctx's budget, so a slow one never leaves the store's close (its own
// final sync, which decides the release's clean flag) a spent context.
//
// It is not litestream's DB.Snapshot, which commits a row of its own and so
// needs a database that goes on: this reads one that no app writes to any more.
// Like that one, it closes the reader on every outcome. The reader is a pipe
// whose encoder holds the WAL open and keeps checkpoints out: left open after
// an upload that failed without draining it, the encoder waits on the pipe for
// good (generationClient's WriteLTXFile closes it the same way,
// claimgeneration.go). Skipping
// DB.Snapshot's update of the DB's cached level-9 info is harmless: the
// store closes right after.
func (r *Replicator) snapshotWithin(ctx context.Context) (*ltx.FileInfo, error) {
	if d, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(d)/2)
		defer cancel()
	}
	_, info, err := writeSnapshot(ctx, r.db)
	return info, err
}

// releaseWithMarker is the one HA release. lease never deletes an HA lock:
// it rewrites it as a release marker, MarkerBody(cur.Generation, m), If-Match
// cur's ETag. The caller has stopped the renewer rn and passes the lease it
// returned. The marker's format is the held lock's, whatever m says: a
// generations marker (m.Gen, carlos_release_g, owner ;gen=1) when the take
// wrote carlos_generation (rn.genName), an ordinary one otherwise.
//
//   - written: nil;
//   - 412: nil (the lock changed since cur; someone else holds it now),
//     unless the lock is rn's own last renewal, whose answer was lost
//     (renewer.sent): then that one is released;
//   - anything else: the obligation is persisted (owe) and returned as
//     *ObligationError.
func releaseWithMarker(ctx context.Context, rn *renewer, region string, cur *litestream.Lease, m hafresh.Marker) error {
	if cur == nil || cur.ETag == "" {
		return errors.New("lease: no lease to release")
	}
	leaser := rn.leaser
	m.Gen = rn.genName != ""
	if m.V == 0 {
		m.V = 1
	}
	if m.At.IsZero() {
		m.At = boxNow().UTC()
	}
	body, err := hafresh.MarkerBody(cur.Generation, m)
	if err != nil {
		return err
	}
	key := lss3.DefaultLeasePath
	if leaser.Path != "" {
		key = leaser.Path + "/" + lss3.DefaultLeasePath
	}
	rn.mu.Lock()
	sent := rn.sent
	rn.mu.Unlock()
	o := Obligation{Bucket: leaser.Bucket, Region: region, Key: key, ETag: cur.ETag, Body: body, Sent: sent}
	err = putMarker(ctx, leaser.Client(), o)
	if err == nil || errors.Is(err, ErrObligationVoid) {
		return nil
	}
	return owe(o, err)
}

// putMarker is one attempt at an obligation's marker, with the SDK's own
// retries off. The obligation queue owns the retries (RetryPending's
// spacing, AcquireHA's settle), so a 503 costs one request per attempt, not
// the SDK's three.
//
// It is one PUT, conditional on o.ETag. When that condition fails and
// o.Sent is a renewal whose answer was lost, the lock is read, and if it is
// that renewal the marker is written over it. For takes in doubt (o.Takes)
// the lock is always read first: the one they were conditional on is not
// this process's to release. The marker is the one of the take that landed.
func putMarker(ctx context.Context, client lss3.S3API, o Obligation) error {
	if len(o.Takes) == 0 {
		err := putMarkerIf(ctx, client, o, o.Body, o.ETag)
		if len(o.Sent) == 0 || !errors.Is(err, ErrObligationVoid) {
			return err
		}
	}
	v, body, err := readLockBody(ctx, client, o.Bucket, o.Key, nil, noRetries)
	if err != nil {
		return err
	}
	if marker := o.markerOver(body); marker != nil {
		return putMarkerIf(ctx, client, o, marker, v.ETag)
	}
	if len(o.Takes) > 0 && sameLock(v, hafresh.View{Absent: o.ETag == "", ETag: o.ETag}) {
		return errNotLanded
	}
	return ErrObligationVoid
}

// putMarkerIf writes marker at o's key if the lock is still at etag.
func putMarkerIf(ctx context.Context, client lss3.S3API, o Obligation, marker []byte, etag string) error {
	markerPutHook()
	_, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:      aws.String(o.Bucket),
		Key:         aws.String(o.Key),
		Body:        bytes.NewReader(marker),
		ContentType: aws.String("application/json"),
		IfMatch:     aws.String(etag),
	}, noRetries)
	if err == nil {
		return nil
	}
	if conditionFailed(err) {
		return fmt.Errorf("%w: %w", ErrObligationVoid, err)
	}
	return fmt.Errorf("lease: write release marker: %w", err)
}

// markerPutHook runs as each marker write is submitted, the release's
// and every retry's (a test seam for the order of replica writes and
// marker attempts).
var markerPutHook = func() {}

// noRetries turns the SDK's automatic retries off for one call.
func noRetries(o *awss3.Options) { o.Retryer = aws.NopRetryer{} }

// conditionFailed is a 412 only. A 409 (two conditional writes racing)
// says nothing about whose the lock is, so the marker is retried.
func conditionFailed(err error) bool {
	code, status := apiCode(err)
	return code == "PreconditionFailed" || status == http.StatusPreconditionFailed
}

// uncleanMarker is the marker every release but the clean one writes: the
// handle's base (box, instance id, lifetime), Clean false, at txid.
// settled says the handle never replicated (hafresh.Marker.Settled).
func uncleanMarker(base hafresh.Marker, txid uint64, settled bool) hafresh.Marker {
	m := base
	m.V, m.TXID, m.FilesGen, m.Clean, m.Settled, m.Finalized, m.MinTXID, m.At = 1, txid, "", false, settled, false, 0, boxNow().UTC()
	return m
}

// wroteReplica reports whether h has built a litestream store, so that a
// replica write it sent may still be in flight (Held.stored).
func (h *Held) wroteReplica() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stored
}

// ErrNotHA refuses a marker release on a legacy handle.
var ErrNotHA = errors.New("lease: not an HA lease")

// withBase fills what m leaves empty (box, instance id, lifetime) from the
// handle's base.
func withBase(base, m hafresh.Marker) hafresh.Marker {
	if m.Box == "" {
		m.Box = base.Box
	}
	if m.IID == "" {
		m.IID = base.IID
	}
	if m.Lifetime == "" {
		m.Lifetime = base.Lifetime
	}
	return m
}

// SetMonitorInterval sets the DB monitor interval (litestream's local WAL
// capture) of the store Replicate builds: 0 keeps dbMonitorInterval (10 s).
// The HA stream class runs at 1 s.
func (h *Held) SetMonitorInterval(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.monitor = d
}

// ReleaseMarker releases an HA lease that never replicated, through the
// marker, and spends the handle. Nothing was synced under this handle, so
// the marker is never clean, whatever m says. It is settled unless the
// handle built a store (a failed Replicate, a Checkpoint): only then can a
// replica write of its own still be in flight.
func (h *Held) ReleaseMarker(ctx context.Context, m hafresh.Marker) error {
	if !h.ha {
		return ErrNotHA
	}
	if err := h.begin(true); err != nil {
		return err
	}
	defer h.finish(true, nil)
	lease := h.rn.stop()
	m = withBase(h.base, m)
	m.Clean, m.Finalized = false, false
	m.Settled = !h.wroteReplica()
	if b := h.preSwitchBound(); b > m.MinTXID {
		m.MinTXID = b
	}
	return releaseWithMarker(ctx, h.rn, h.region, lease, m)
}

// HA reports whether the replicator holds an HA lease.
func (r *Replicator) HA() bool { return r.ha }

// MonitorInterval is the interval litestream's monitor captures the
// database's WAL at, as Replicate built it (Held.SetMonitorInterval, else
// the 10 s default).
func (r *Replicator) MonitorInterval() time.Duration { return r.db.MonitorInterval }

// Finish is the clean release's first half: a forced full sync, then the
// store's close (its own final sync), with the lease still held and
// renewing. txid is the replica's position after the close. err is
// non-nil if either sync failed or the lease's health did: such a
// release is never clean. It is the replicator's one finalization
// (finalize), shared with Close and ReleaseMarker: it runs once, and
// later calls return its answer without syncing again.
func (r *Replicator) Finish(ctx context.Context) (txid uint64, err error) {
	return r.finalize(ctx, true, false)
}

// FinishSnapshot is Finish for a planned handover's release (the drain,
// region HA §25.4 step 3.3): after the forced full sync has succeeded,
// and before the store's close, it writes a snapshot of the database at
// the final position (litestream's level 9), so the successor's restore
// reads that one file and no L0 tail. Nothing writes the database by
// then (the app is proven stopped), so the snapshot's TXID is the final
// TXID the marker records; snapErr says if it is not.
//
// snapErr is the snapshot's own failure, and changes nothing else: txid
// and err are Finish's, the release is as clean as it would have been
// without it, and the restore replays the L0 files as before. Like Finish
// it is the replicator's one finalization: if a finalization already ran,
// it returns that answer and writes no snapshot (snapErr ErrNoSnapshot).
func (r *Replicator) FinishSnapshot(ctx context.Context) (txid uint64, snapErr, err error) {
	txid, err = r.finalize(ctx, true, true)
	r.finMu.Lock()
	snapErr = r.snapErr
	r.finMu.Unlock()
	return txid, snapErr, err
}

// ErrNoSnapshot is FinishSnapshot's snapErr when no snapshot was written:
// the final sync failed, or the finalization had already run without one.
var ErrNoSnapshot = errors.New("lease: no snapshot written at the release")

// errAbandoned is the finalization answer of a replicator Abandon tore
// down: no final sync ran, so no marker it writes is clean.
var errAbandoned = errors.New("lease: replication abandoned without a final sync")

// finalSyncHook runs inside finalize, before the forced sync (a test seam
// for the interleaving with a concurrent release).
var finalSyncHook = func() {}

// finalize is the HA replicator's one finalization, serialized and
// cached: the forced sync (when sync is set) and the store's close, under
// finMu. Every release calls it before it writes the marker, and waits
// for one already running, so no replica request is *sent* after the
// marker. That is not a completion barrier: a request the close cancelled
// (a timed-out final sync's upload, a compaction, snapshot or retention
// pass of the store's monitors) got no answer, and S3 can still apply it
// after the marker. A finalization that fails therefore leaves the marker
// unclean, and one that succeeds can still have cancelled a monitor
// pass: no marker of a replicator is ever settled
// (hafresh.Marker.Settled), so after an unclean one the successor waits a
// lease term (hafresh.DecideAcquire). A clean marker carries the monitor
// exposure too, until storage generations close it (N-HA9). Once it has
// run, nothing syncs again: later calls, SyncAndWait included, get its
// answer or ErrSpent.
func (r *Replicator) finalize(ctx context.Context, sync, snapshot bool) (uint64, error) {
	ctx = withFinalization(ctx) // the fence gate lets these replica calls through
	r.finMu.Lock()
	defer r.finMu.Unlock()
	defer r.closeDone()
	if r.finalized {
		return r.finishTXID, r.finishErr
	}
	r.finalized = true
	if r.gate != nil {
		// The finalization owns the replica from here (Astra branch R1
		// P2): cancel the monitor's work in flight and refuse it from
		// now on, so the forced sync below never waits behind a hung
		// upload past this release's own deadline. Its own calls pass.
		r.gate.close()
	}
	syncErr := errAbandoned
	if sync {
		finalSyncHook()
		if syncErr = r.db.SyncAndWait(ctx); syncErr != nil {
			// An instance that never made a database has nothing to sync,
			// and an unfinished release would hold its next wake back for a
			// lease term (#2202).
			if empty, err := r.provenEmpty(ctx); err == nil && empty {
				syncErr = nil
			}
		}
	}
	// The drain's snapshot (FinishSnapshot): only over a final sync that
	// succeeded, and before the store's close, which closes the database
	// the snapshot reads. Still inside the finalization, so it is never
	// after the marker.
	var snapTXID uint64
	r.snapErr = ErrNoSnapshot
	if snapshot && syncErr == nil {
		info, err := r.snapshotWithin(ctx)
		switch {
		case err != nil:
			r.snapErr = fmt.Errorf("lease: snapshot at the release: %w", err)
		default:
			r.snapErr, snapTXID = nil, uint64(info.MaxTXID)
		}
	}
	r.closeErr = r.store.Close(ctx)
	if sync && syncErr == nil && r.closeErr == nil {
		noteClean(r.db.Path())
	}
	r.finishTXID = uint64(r.db.Replica.Pos().TXID)
	// Read after the disk write above, which can take long enough for a
	// renewal to fail: a clean marker lets the next box start at once.
	r.finishErr = errors.Join(syncErr, r.closeErr, r.rn.Err(), r.decideFinal())
	if sync && r.finishErr == nil && keepsOpenSaves() {
		noteSaved(r.db.Path())
		r.finishErr = r.rn.Err() // and after this one
	}
	if r.snapErr == nil && snapTXID != r.finishTXID {
		// Harmless for a restore (the snapshot, then the L0 files after
		// it), but not the one-file restore this was for.
		r.snapErr = fmt.Errorf("lease: snapshot at txid %d, final txid %d", snapTXID, r.finishTXID)
	}
	return r.finishTXID, r.finishErr
}

// decideFinal is the finalization's terminal decision, ordered against
// the fence's event under stateMu: ErrReplicaStale if the fence marked
// first (the release is poisoned for good: finishErr is cached), nil if
// not, and from here a trip is a no-op.
func (r *Replicator) decideFinal() error {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.finalDecided = true
	if r.fenceFired {
		return ErrReplicaStale
	}
	return nil
}

// ReleaseMarker writes m as the release marker and spends the replicator.
// It finalizes first (waiting for a Finish already running) if Finish has
// not run. The TXID is always the finalization's, and a marker is clean
// only if m says so and the finalization succeeded. It is never settled,
// whatever m says (hafresh.Marker.Settled), and finalized only if m says
// so (the caller's files commit succeeded) and the finalization did too
// (hafresh.Marker.Finalized). Otherwise the marker written
// is m: pool withdrawal compares it with the local release record built
// from the same m. A failure is a persisted *ObligationError.
func (r *Replicator) ReleaseMarker(ctx context.Context, m hafresh.Marker) error {
	if !r.ha {
		return ErrNotHA
	}
	r.mu.Lock()
	if r.released {
		r.mu.Unlock()
		return ErrSpent
	}
	r.released = true
	r.mu.Unlock()
	txid, err := r.finalize(ctx, true, false)
	m = withBase(r.base, m)
	m.TXID = txid
	m.Settled = false
	if err != nil {
		m.Clean, m.Finalized = false, false
	}
	return releaseWithMarker(ctx, r.rn, r.region, r.rn.stop(), m)
}

// closeHA is Close for an HA replicator: the shared finalization (as
// Close syncs: the forced sync initializes the DB, the store's close is
// the sync that counts), then the unclean marker at the replica's
// position, on its own budget, never settled. A second release is a
// no-op.
func (r *Replicator) closeHA(ctx context.Context) error {
	r.mu.Lock()
	if r.released {
		r.mu.Unlock()
		return nil
	}
	r.released = true
	r.mu.Unlock()
	txid, _ := r.finalize(ctx, true, false)
	lease := r.rn.stop()
	relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return errors.Join(r.storeCloseErr(), releaseWithMarker(relCtx, r.rn, r.region, lease, uncleanMarker(r.base, txid, false)))
}

func (r *Replicator) storeCloseErr() error {
	r.finMu.Lock()
	defer r.finMu.Unlock()
	return r.closeErr
}
