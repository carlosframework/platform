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

	"github.com/carlosframework/platform/internal/hafresh"
)

// releaseWithMarker is the one HA release. lease never deletes an HA lock:
// it rewrites it as a release marker, MarkerBody(cur.Generation, m), If-Match
// cur's ETag. The caller has stopped the renewer and passes the lease it
// returned.
//
//   - written: nil;
//   - 412: nil (the lock changed since cur; someone else holds it now);
//   - anything else: the obligation is persisted (owe) and returned as
//     *ObligationError.
func releaseWithMarker(ctx context.Context, leaser *lss3.Leaser, region string, cur *litestream.Lease, m hafresh.Marker) error {
	if cur == nil || cur.ETag == "" {
		return errors.New("lease: no lease to release")
	}
	if m.V == 0 {
		m.V = 1
	}
	if m.At.IsZero() {
		m.At = time.Now().UTC()
	}
	body, err := hafresh.MarkerBody(cur.Generation, m)
	if err != nil {
		return err
	}
	key := lss3.DefaultLeasePath
	if leaser.Path != "" {
		key = leaser.Path + "/" + lss3.DefaultLeasePath
	}
	o := Obligation{Bucket: leaser.Bucket, Region: region, Key: key, ETag: cur.ETag, Body: body}
	err = putMarker(ctx, leaser.Client(), o)
	if err == nil || errors.Is(err, ErrObligationVoid) {
		return nil
	}
	return owe(o, err)
}

// putMarker is one conditional write of an obligation's marker: one PUT,
// with the SDK's own retries off. The obligation queue owns the retries
// (RetryPending's spacing, AcquireHA's settle), so a 503 costs one request
// per attempt, not the SDK's three.
func putMarker(ctx context.Context, client lss3.S3API, o Obligation) error {
	_, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:      aws.String(o.Bucket),
		Key:         aws.String(o.Key),
		Body:        bytes.NewReader(o.Body),
		ContentType: aws.String("application/json"),
		IfMatch:     aws.String(o.ETag),
	}, noRetries)
	if err == nil {
		return nil
	}
	if conditionFailed(err) {
		return fmt.Errorf("%w: %w", ErrObligationVoid, err)
	}
	return fmt.Errorf("lease: write release marker: %w", err)
}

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
func uncleanMarker(base hafresh.Marker, txid uint64) hafresh.Marker {
	m := base
	m.V, m.TXID, m.FilesGen, m.Clean, m.At = 1, txid, "", false, time.Now().UTC()
	return m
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
// the marker is never clean, whatever m says.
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
	m.Clean = false
	return releaseWithMarker(ctx, h.leaser, h.region, lease, m)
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
	return r.finalize(ctx, true)
}

// errAbandoned is the finalization answer of a replicator Abandon tore
// down: no final sync ran, so no marker it writes is clean.
var errAbandoned = errors.New("lease: replication abandoned without a final sync")

// finalSyncHook runs inside finalize, before the forced sync (a test seam
// for the interleaving with a concurrent release).
var finalSyncHook = func() {}

// finalize is the HA replicator's one finalization, serialized and
// cached: the forced sync (when sync is set) and the store's close, under
// finMu. Every release calls it before it writes the marker, and waits
// for one already running, so no replica write can follow the marker.
// Once it has run, nothing syncs again: later calls, SyncAndWait
// included, get its answer or ErrSpent.
func (r *Replicator) finalize(ctx context.Context, sync bool) (uint64, error) {
	r.finMu.Lock()
	defer r.finMu.Unlock()
	if r.finalized {
		return r.finishTXID, r.finishErr
	}
	r.finalized = true
	syncErr := errAbandoned
	if sync {
		finalSyncHook()
		syncErr = r.db.SyncAndWait(ctx)
	}
	r.closeErr = r.store.Close(ctx)
	r.finishTXID = uint64(r.db.Replica.Pos().TXID)
	r.finishErr = errors.Join(syncErr, r.closeErr, r.rn.Err())
	return r.finishTXID, r.finishErr
}

// ReleaseMarker writes m as the release marker and spends the replicator.
// It finalizes first (waiting for a Finish already running) if Finish has
// not run. The TXID is always the finalization's, and a marker is clean
// only if m says so and the finalization succeeded. A failure is a
// persisted *ObligationError.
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
	txid, err := r.finalize(ctx, true)
	m = withBase(r.base, m)
	m.TXID = txid
	if err != nil {
		m.Clean = false
	}
	return releaseWithMarker(ctx, r.leaser, r.region, r.rn.stop(), m)
}

// closeHA is Close for an HA replicator: the shared finalization (as
// Close syncs: the forced sync initializes the DB, the store's close is
// the sync that counts), then the unclean marker at the replica's
// position, on its own budget. A second release is a no-op.
func (r *Replicator) closeHA(ctx context.Context) error {
	r.mu.Lock()
	if r.released {
		r.mu.Unlock()
		return nil
	}
	r.released = true
	r.mu.Unlock()
	txid, _ := r.finalize(ctx, true)
	lease := r.rn.stop()
	relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return errors.Join(r.storeCloseErr(), releaseWithMarker(relCtx, r.leaser, r.region, lease, uncleanMarker(r.base, txid)))
}

func (r *Replicator) storeCloseErr() error {
	r.finMu.Lock()
	defer r.finMu.Unlock()
	return r.closeErr
}
