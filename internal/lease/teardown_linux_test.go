//go:build linux

package lease_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

// openDBFiles counts this process's open file descriptors on the database
// at path and its -wal and -shm files: litestream's DB.init opens the
// database (sql.DB and a long-running descriptor), its Close closes them.
func openDBFiles(t *testing.T, path string) int {
	t.Helper()
	return openFiles(t, path, path+"-wal", path+"-shm")
}

// openFiles counts this process's open file descriptors on any of paths.
func openFiles(t *testing.T, paths ...string) int {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, fd := range fds {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name()))
		if err != nil {
			continue // closed since the listing
		}
		if slices.Contains(paths, target) {
			n++
		}
	}
	return n
}

// tornDownFiles fails t unless the teardown that just returned closes
// every descriptor on the database at path: the database file, its -wal
// and its -shm. Each check waits for the descriptor itself (#1193), with
// a guard only a descriptor that never closes meets. Two goroutines that
// nothing joins can close one a moment after the teardown returns:
//
//   - litestream's snapshot encoder (DB.SnapshotReader). The store's
//     snapshot monitor runs a pass at Open, concurrently with the test's
//     first sync. The encoder opens the WAL read-only and closes it in a
//     defer that runs after it has closed its pipe, and the store's Close
//     waits for the upload reading that pipe, not for the encoder. An
//     encoder that never lets go (#811, pipeClosingClient) meets the
//     guard.
//   - database/sql's rollback of litestream's long-running read
//     transaction, which runs under the DB's context: DB.Close cancels
//     it, the rollback starts in Tx.awaitDone, and sql.DB.Close does not
//     wait for a connection that transaction still has checked out, so
//     the connection's database and -shm descriptors can outlive it.
func tornDownFiles(t *testing.T, path string) {
	t.Helper()
	for _, p := range []string{path, path + "-shm", path + "-wal"} {
		lease.WaitDescriptorsForTest(t, p, "the teardown left "+filepath.Base(p)+" open",
			func(open int) bool { return open == 0 })
	}
}

// replicating is a non-HA replicator of a fresh database on prefix, its
// first sync shipped.
func replicating(t *testing.T, fx *leasetest.LockFixture, prefix string) (*lease.Replicator, string) {
	t.Helper()
	h, err := lease.Acquire(ctx, fx.Bucket, prefix, "")
	if err != nil {
		t.Fatal(err)
	}
	dbPath := tempDB(t)
	r, err := h.Replicate(ctx, dbPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Abandon(ctx) })
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	return r, dbPath
}

// M1 review Astra P2-1: a non-HA teardown is terminal. Once a Close or an
// Abandon has torn the replicator down, a later Close or CloseProven
// answers ErrSpent before any sync: it makes no request to the bucket and
// reopens nothing (litestream's DB.init would reopen a closed database,
// which no later Close would close).
func TestTeardownIsTerminal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first func(*lease.Replicator) error
		again func(*lease.Replicator) error
	}{
		{"close then close", func(r *lease.Replicator) error { return r.Close(ctx) }, func(r *lease.Replicator) error { return r.Close(ctx) }},
		{"close then close proven", func(r *lease.Replicator) error { return r.Close(ctx) }, func(r *lease.Replicator) error { return r.CloseProven(ctx) }},
		{"abandon then close", func(r *lease.Replicator) error { r.Abandon(ctx); return nil }, func(r *lease.Replicator) error { return r.Close(ctx) }},
		{"abandon then close proven", func(r *lease.Replicator) error { r.Abandon(ctx); return nil }, func(r *lease.Replicator) error { return r.CloseProven(ctx) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := leasetest.NewLockFixture(t)
			r, dbPath := replicating(t, fx, "instances/terminal.example.com")
			if err := tc.first(r); err != nil {
				t.Fatalf("first teardown: %v", err)
			}
			tornDownFiles(t, dbPath)
			before := len(fx.Requests())
			err := tc.again(r)
			reqs, open := fx.Requests()[before:], openDBFiles(t, dbPath)
			if !errors.Is(err, lease.ErrSpent) || len(reqs) != 0 || open != 0 {
				t.Fatalf("a call after the teardown = %v, made requests %v, left %d descriptors on the database open; want ErrSpent, none and none", err, reqs, open)
			}
		})
	}
}

// cancelAfterHeader cancels its upload's context once litestream has
// read the snapshot's LTX header from it (ltx.PeekHeader): a store's
// Close cancelling its snapshot monitor at that point.
type cancelAfterHeader struct {
	r      io.Reader
	n      int
	cancel context.CancelFunc
}

func (c *cancelAfterHeader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if c.n += n; c.n >= ltx.HeaderSize {
		c.cancel()
	}
	return n, err
}

// snapshotGuard bounds the waits of TestTeardownReleasesACancelledSnapshot,
// as descriptorGuard bounds the descriptor checks: only a real bug (no
// snapshot, an encoder that never writes, a pipe nobody closes) meets it.
const snapshotGuard = 30 * time.Second

// cancelledUpload is what cancelledSnapshot saw of one snapshot upload.
type cancelledUpload struct {
	pipe *io.PipeReader // the snapshot's own reader, litestream's pipe
	err  error          // the upload's answer
	// blocked is nil once the encoder was seen offering a body write to
	// the pipe after the upload returned: blocked on a pipe that nothing
	// will read again.
	blocked error
}

// cancelledSnapshot is the real S3 replica client, except that each
// snapshot upload is cancelled once its header has been read. The first
// snapshot's upload is reported on done.
type cancelledSnapshot struct {
	litestream.ReplicaClient
	done chan cancelledUpload
}

func (c cancelledSnapshot) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level != litestream.SnapshotLevel {
		return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
	}
	up := cancelledUpload{}
	up.pipe, _ = r.(*io.PipeReader)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	info, err := c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, &cancelAfterHeader{r: r, cancel: cancel})
	up.err = err
	up.blocked = errors.New("the snapshot's reader is not litestream's pipe")
	if up.pipe != nil {
		up.blocked = offering(up.pipe)
	}
	select {
	case c.done <- up:
	default:
	}
	return info, err
}

// offering waits, up to snapshotGuard, for the writer of pipe to offer a
// write, and consumes none of it: a zero-length Read returns once a
// writer is waiting in Write, which then goes on waiting. nil means the
// writer is blocked in a write; an error that the pipe was closed first.
func offering(pipe *io.PipeReader) error {
	got := make(chan error, 1)
	go func() {
		_, err := pipe.Read(nil)
		got <- err
	}()
	select {
	case err := <-got:
		if err != nil {
			return fmt.Errorf("the pipe closed before its encoder blocked: %w", err)
		}
		return nil
	case <-time.After(snapshotGuard):
		return fmt.Errorf("the encoder offered no write in %s", snapshotGuard)
	}
}

// readerClosed waits, up to snapshotGuard, until pipe's reader end has
// been closed (io.ErrClosedPipe), without draining it. Its writer is
// blocked offering a write (offering), so each zero-length Read returns
// at once until then.
func readerClosed(pipe *io.PipeReader) error {
	for guard := time.Now().Add(snapshotGuard); ; runtime.Gosched() {
		_, err := pipe.Read(nil)
		switch {
		case errors.Is(err, io.ErrClosedPipe):
			return nil
		case err != nil:
			return fmt.Errorf("the pipe's writer ended it first: %w", err)
		case time.Now().After(guard):
			return fmt.Errorf("nothing closed the snapshot's pipe in %s", snapshotGuard)
		}
	}
}

// #811 on a non-HA replicator: the store's snapshot monitor runs a pass at
// Open, and a teardown that cancels it after litestream has peeked the LTX
// header makes the S3 uploader return before it reads the body. litestream
// never closes that pipe, so its encoder would hold the WAL open for the
// life of the process. The test cancels the upload the same way with no
// teardown, sees the encoder blocked on the pipe once the upload has
// returned, and requires the store's replica client (pipeClosingClient) to
// close the pipe before anything is torn down; then the teardown leaves
// nothing open.
func TestTeardownReleasesACancelledSnapshot(t *testing.T) {
	fx := leasetest.NewLockFixture(t)
	const prefix = "instances/cancelled.example.com"
	h, err := lease.Acquire(ctx, fx.Bucket, prefix, "")
	if err != nil {
		t.Fatal(err)
	}
	s3, err := lease.NewReplicaClientForTest(fx.Bucket, prefix, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	snap := cancelledSnapshot{ReplicaClient: s3, done: make(chan cancelledUpload, 1)}
	lease.SetReplicaClientForTest(h, snap)
	dbPath := tempDB(t)
	r, err := h.Replicate(ctx, dbPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Abandon(ctx) })
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	var up cancelledUpload
	select {
	case up = <-snap.done:
	case <-time.After(snapshotGuard):
		t.Fatal("the store's snapshot monitor made no snapshot")
	}
	if !errors.Is(up.err, context.Canceled) || up.blocked != nil {
		t.Fatalf("the snapshot upload = %v, its encoder: %v; want it cancelled, the encoder blocked on its pipe", up.err, up.blocked)
	}
	// Before any teardown: the store's replica client, not a closed
	// database or a cancelled store, is what releases the encoder.
	if err := readerClosed(up.pipe); err != nil {
		t.Fatal(err)
	}
	r.Abandon(ctx)
	tornDownFiles(t, dbPath)
}
