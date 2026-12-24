package lease

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/benbjohnson/litestream"
	"github.com/carlosframework/platform/internal/replicagen"
	"github.com/superfly/ltx"
	"modernc.org/sqlite"
)

// A trial restore (ProveRestore) proves a copy before anything is
// destroyed for it (#2053, review round 5): a move's staged copy is
// restored into a private file and checked before it may replace the
// instance's own backup. Its two refusals are ErrNoRestorableBackup, so a
// caller pages them and keeps the instance stopped. Everything else that
// can go wrong (storage, transport, this box's own disk, a cancelled
// context) is an ordinary error, which retries and never pages.
var (
	// ErrTrialRestoreFailed: litestream's restore of the copy failed with
	// no storage or local error behind it, so on the copy's own bytes or
	// its chain: a file that does not decode, a chain the planner refuses,
	// a v0.3 WAL index that is missing.
	ErrTrialRestoreFailed = fmt.Errorf("%w: a trial restore of it failed", ErrNoRestorableBackup)
	// ErrRestoredCopyDamaged: the restore completed, and CheckDB proved
	// the database it made damaged (ErrCheckFailed).
	ErrRestoredCopyDamaged = fmt.Errorf("%w: the database restored from it failed its check", ErrNoRestorableBackup)
)

// proveReplicaClient is the replica client a trial restore reads: the root
// layout of s3://bucket/loc, read-only, with the v0.3 path litestream takes
// for a root (BindReplica). Behind a var so tests hand it a file replica.
var proveReplicaClient = func(ctx context.Context, bucket, loc, region string) (litestream.ReplicaClient, error) {
	r, err := BindReplica(ctx, bucket, loc, region, replicagen.Root)
	if err != nil {
		return nil, err
	}
	return r.Client, nil
}

// ProveRestore restores the newest copy at s3://bucket/loc (no trailing
// slash, root layout: a staged copy never carries head.json) into
// dir/<name>.db, checks it with CheckDBContext and removes it, with
// litestream's temporary and sidecar files, on every path. dir must be
// the caller's own, never a directory a tenant can write. nil means the
// copy restored and the database passed its check.
//
// ErrTrialRestoreFailed or ErrRestoredCopyDamaged (both
// ErrNoRestorableBackup) prove the copy cannot be restored, and so does an
// ErrNoRestorableBackup the restore itself classified (no chain start, a
// gap). An error the replica's storage gave at any point of the restore
// (an Init, a listing, an open, a read) makes the whole result an ordinary
// error, whatever litestream made of it afterwards, and so does an error
// from this box's filesystem (a full disk, permissions), a SQLite error
// that is not SQLite's own verdict of damage, a context that ended, and a
// copy with nothing in it to restore (ErrNoReplica).
func ProveRestore(ctx context.Context, bucket, loc, region, dir, name string) error {
	client, err := proveReplicaClient(ctx, bucket, loc, region)
	if err != nil {
		return fmt.Errorf("lease: open %s for a trial restore: %w", loc, err)
	}
	return proveFrom(ctx, client, filepath.Join(dir, name+".db"))
}

// ProveRestoreAt is ProveRestore for a caller that keeps the database: it
// restores exactly transaction txid, never the newest copy, into out, and
// leaves the checked file there. After an error, what is left at and beside
// out is the caller's to remove. It takes no lease, so out must not be a path
// an instance runs from: that is Restore's work.
func ProveRestoreAt(ctx context.Context, bucket, loc, region, out string, txid uint64) error {
	if txid == 0 {
		return errors.New("lease: a pinned restore needs a transaction")
	}
	client, err := proveReplicaClient(ctx, bucket, loc, region)
	if err != nil {
		return fmt.Errorf("lease: open %s for a pinned restore: %w", loc, err)
	}
	return proveInto(ctx, client, out, ltx.TXID(txid))
}

func proveFrom(ctx context.Context, client litestream.ReplicaClient, out string) error {
	defer sweepProof(out)
	return proveInto(ctx, client, out, 0)
}

// sweepProof removes a trial restore's database, with litestream's temporary
// and sidecar files.
func sweepProof(out string) {
	for _, p := range []string{out, out + ".tmp", out + ".tmp-wal", out + ".tmp-shm", out + "-wal", out + "-shm"} {
		_ = os.Remove(p)
	}
}

// proveInto restores client's copy through txid (0: the newest) into out and
// checks it. The caller sweeps out.
func proveInto(ctx context.Context, client litestream.ReplicaClient, out string, txid ltx.TXID) error {
	sweepProof(out) // a crashed attempt's file: litestream refuses an existing output
	rec := recordStorage(client)
	restored, err := restoreFrom(ctx, rec.client(), out, txid)
	if err != nil {
		return classifyTrialRestore(ctx, err, rec.last())
	}
	if !restored {
		return fmt.Errorf("lease: a trial restore found nothing to restore: %w", ErrNoReplica)
	}
	if err := CheckDBContext(ctx, out); err != nil {
		if ctx.Err() == nil && CheckSaysDamaged(err) {
			return fmt.Errorf("%w: %w", ErrRestoredCopyDamaged, err)
		}
		return fmt.Errorf("lease: check a trial restore: %w", err)
	}
	return nil
}

// classifyTrialRestore is ProveRestore's verdict on a failed restore,
// given the last error the replica's storage returned (nil if none). The
// order matters: storage first, because litestream turns a storage
// failure into words of its own ("decode header: EOF") or into "no
// chain start" over a listing cut short, and a storage failure is never a
// verdict on the copy.
func classifyTrialRestore(ctx context.Context, err, storage error) error {
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("lease: trial restore stopped: %w (%v)", ctx.Err(), err)
	case storage != nil:
		// %v, not %w: an ErrNoRestorableBackup litestream's answer
		// carries must not survive into an error that is not a verdict.
		return fmt.Errorf("lease: trial restore: %v (the replica's storage failed: %w)", err, storage)
	case errors.Is(err, ErrNoRestorableBackup):
		return err
	case localFault(err):
		return fmt.Errorf("lease: trial restore: %w", err)
	}
	return fmt.Errorf("%w: %w", ErrTrialRestoreFailed, err)
}

// localFault reports whether err came from this box rather than from the
// copy: a filesystem error (a full disk, a quota, permissions, a missing
// directory), a raw system error, or a SQLite error that is not its own
// verdict of damage.
func localFault(err error) bool {
	var (
		pe    *fs.PathError
		le    *os.LinkError
		se    *os.SyscallError
		errno syscall.Errno
		sq    *sqlite.Error
	)
	switch {
	case errors.As(err, &pe), errors.As(err, &le), errors.As(err, &se), errors.As(err, &errno):
		return true
	case errors.As(err, &sq):
		return !sqliteSaysDamaged(err)
	}
	return false
}

// storageRecorder wraps a replica client for a trial restore: it forwards
// the reads, refuses the writes (ErrReadOnly), and remembers the last error
// any read gave: Init, a listing or its iterator, an open, a read of an
// open file (io.EOF is a read's normal end), and the same for v0.3 reads
// when the client has them, so the v0.3 path stays open to litestream.
type storageRecorder struct {
	c   litestream.ReplicaClient
	v3  litestream.ReplicaClientV3 // nil when c has no v0.3 reads
	mu  sync.Mutex
	err error
}

func recordStorage(c litestream.ReplicaClient) *storageRecorder {
	r := &storageRecorder{c: c}
	if v3, ok := c.(litestream.ReplicaClientV3); ok {
		r.v3 = v3
	}
	return r
}

// client is the recorder as litestream must see it: with the v0.3 reads
// only when the wrapped client has them (litestream takes its v0.3 path
// on the interface alone).
func (r *storageRecorder) client() litestream.ReplicaClient {
	if r.v3 != nil {
		return recordedV3{recordedClient{r}}
	}
	return recordedClient{r}
}

func (r *storageRecorder) note(err error) error {
	if err != nil {
		r.mu.Lock()
		r.err = err
		r.mu.Unlock()
	}
	return err
}

func (r *storageRecorder) last() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

type recordedClient struct{ r *storageRecorder }

func (c recordedClient) Type() string                   { return c.r.c.Type() }
func (c recordedClient) Init(ctx context.Context) error { return c.r.note(c.r.c.Init(ctx)) }
func (c recordedClient) SetLogger(l *slog.Logger)       { c.r.c.SetLogger(l) }

func (c recordedClient) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	itr, err := c.r.c.LTXFiles(ctx, level, seek, useMetadata)
	if err != nil {
		return nil, c.r.note(err)
	}
	return recordedIterator{FileIterator: itr, r: c.r}, nil
}

func (c recordedClient) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	rc, err := c.r.c.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
	if err != nil {
		return nil, c.r.note(err)
	}
	return recordedBody{ReadCloser: rc, r: c.r}, nil
}

func (recordedClient) WriteLTXFile(context.Context, int, ltx.TXID, ltx.TXID, io.Reader) (*ltx.FileInfo, error) {
	return nil, ErrReadOnly
}
func (recordedClient) DeleteLTXFiles(context.Context, []*ltx.FileInfo) error { return ErrReadOnly }
func (recordedClient) DeleteAll(context.Context) error                       { return ErrReadOnly }

type recordedV3 struct{ recordedClient }

func (c recordedV3) GenerationsV3(ctx context.Context) ([]string, error) {
	g, err := c.r.v3.GenerationsV3(ctx)
	return g, c.r.note(err)
}

func (c recordedV3) SnapshotsV3(ctx context.Context, generation string) ([]litestream.SnapshotInfoV3, error) {
	s, err := c.r.v3.SnapshotsV3(ctx, generation)
	return s, c.r.note(err)
}

func (c recordedV3) WALSegmentsV3(ctx context.Context, generation string) ([]litestream.WALSegmentInfoV3, error) {
	s, err := c.r.v3.WALSegmentsV3(ctx, generation)
	return s, c.r.note(err)
}

func (c recordedV3) OpenSnapshotV3(ctx context.Context, generation string, index int) (io.ReadCloser, error) {
	rc, err := c.r.v3.OpenSnapshotV3(ctx, generation, index)
	if err != nil {
		return nil, c.r.note(err)
	}
	return recordedBody{ReadCloser: rc, r: c.r}, nil
}

func (c recordedV3) OpenWALSegmentV3(ctx context.Context, generation string, index int, offset int64) (io.ReadCloser, error) {
	rc, err := c.r.v3.OpenWALSegmentV3(ctx, generation, index, offset)
	if err != nil {
		return nil, c.r.note(err)
	}
	return recordedBody{ReadCloser: rc, r: c.r}, nil
}

type recordedIterator struct {
	ltx.FileIterator
	r *storageRecorder
}

func (i recordedIterator) Err() error   { return i.r.note(i.FileIterator.Err()) }
func (i recordedIterator) Close() error { return i.r.note(i.FileIterator.Close()) }

// recordedBody is an open file's reader. Its reads are the storage's,
// with one exception the v0.3 path has: the client decompresses LZ4 inside
// the reader, so damaged v0.3 bytes read as a storage error too, and are
// retried rather than paged.
type recordedBody struct {
	io.ReadCloser
	r *storageRecorder
}

func (b recordedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.r.note(err)
	}
	return n, err
}

var (
	_ litestream.ReplicaClient   = recordedClient{}
	_ litestream.ReplicaClientV3 = recordedV3{}
)
