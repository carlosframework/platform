package lease_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

// The drain's release leaves a restore of one file (region HA §25.4 step
// 3.3, §25.10): after the final sync and before the marker it writes a
// snapshot at the final position, so the successor restores the snapshot
// and no L0 tail. An idle sleep's release writes none.

// countingReplica is a replica client that counts the LTX files opened
// (a restore's reads, one GET each on S3) and records the levels written,
// and can refuse snapshot writes.
// drainSnapshotOnly marks the context of the drain release's own snapshot,
// so a refusing fake can refuse that snapshot and no other.
type drainSnapshotOnly struct{}

type countingReplica struct {
	litestream.ReplicaClient
	mu           sync.Mutex
	opens        int
	writes       []int
	snapshotTXID ltx.TXID
	failSnapshot bool
	// refuseEarly refuses a snapshot without reading any of it, as an
	// upload that fails before it consumes the body.
	refuseEarly bool
}

func (c *countingReplica) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	c.mu.Lock()
	c.opens++
	c.mu.Unlock()
	return c.ReplicaClient.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
}

func (c *countingReplica) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	c.mu.Lock()
	c.writes = append(c.writes, level)
	fail := c.failSnapshot && level == litestream.SnapshotLevel
	// Only the drain's own snapshot is refused: the test marks its context
	// (drainSnapshotOnly). The store monitor's snapshots run on the store's
	// context and are never refused, so litestream's DB.Snapshot, which
	// leaves its reader and the WAL open when an upload fails (#810, #811),
	// never runs into this fake's refusal.
	early := c.refuseEarly && level == litestream.SnapshotLevel && ctx.Value(drainSnapshotOnly{}) != nil
	if level == litestream.SnapshotLevel {
		c.snapshotTXID = maxTXID
	}
	c.mu.Unlock()
	if early {
		return nil, errors.New("the store refused the snapshot at once")
	}
	if fail {
		io.Copy(io.Discard, r)
		return nil, errors.New("the store refused the snapshot")
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}

func (c *countingReplica) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.writes)
}

func (c *countingReplica) snapshotsSince(n int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := 0
	for _, l := range c.writes[n:] {
		if l == litestream.SnapshotLevel {
			k++
		}
	}
	return k
}

func (c *countingReplica) openCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opens
}

// manyL0 replicates a fresh database to dir through rc and makes n small
// transactions, each synced on its own: n L0 files, as a busy host's
// replica has between compactions.
func manyL0(t *testing.T, fx *leasetest.LockFixture, prefix string, rc litestream.ReplicaClient, n int) (*lease.Replicator, string) {
	t.Helper()
	h := haHeld(t, fx, prefix)
	lease.SetReplicaClientForTest(h, rc)
	path := tempDB(t)
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		addRows(t, path, 1)
		if err := r.SyncAndWait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return r, path
}

// restoreCounting restores dir's replica into a new file, counting the
// LTX files it reads.
func restoreCounting(t *testing.T, dir string) (string, int) {
	t.Helper()
	c := &countingReplica{ReplicaClient: lsfile.NewReplicaClient(dir)}
	out := filepath.Join(t.TempDir(), "restored.db")
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = out
	if err := litestream.NewReplicaWithClient(nil, c).Restore(ctx, opt); err != nil {
		t.Fatal(err)
	}
	return out, c.openCount()
}

func dbRows(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	var all sql.NullString
	if err := db.QueryRow(`SELECT count(*), group_concat(id || ':' || body, ',') FROM (SELECT * FROM t ORDER BY id)`).Scan(&n, &all); err != nil {
		t.Fatal(err)
	}
	return all.String
}

func TestDrainReleaseSnapshotRestoresFromOneFile(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	dir := t.TempDir()
	rc := &countingReplica{ReplicaClient: lsfile.NewReplicaClient(dir)}
	r, path := manyL0(t, fx, "instances/h", rc, 200)
	before := rc.mark()
	txid, snapErr, err := r.FinishSnapshot(ctx)
	if err != nil || snapErr != nil || txid == 0 {
		t.Fatalf("FinishSnapshot: txid %d, snapshot %v, %v", txid, snapErr, err)
	}
	if err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true}); err != nil {
		t.Fatal(err)
	}
	if m := lockView(t, fx, "instances/h").Lock.Release; m == nil || !m.Clean || m.TXID != txid {
		t.Fatalf("marker %+v, want clean at %d", m, txid)
	}
	out, reads := restoreCounting(t, dir)
	if reads > 2 {
		t.Fatalf("the successor's restore read %d files, want the snapshot alone", reads)
	}
	if got, want := dbRows(t, out), dbRows(t, path); got != want {
		t.Fatalf("restored %q, want %q", got, want)
	}
	if k := rc.snapshotsSince(before); k != 1 {
		t.Fatalf("%d snapshots written by the drain's release, want 1", k)
	}
	if uint64(rc.snapshotTXID) != txid {
		t.Fatalf("snapshot at txid %d, final txid %d", rc.snapshotTXID, txid)
	}
}

// An idle sleep's release (Finish) writes no snapshot.
func TestSleepReleaseWritesNoSnapshot(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	rc := &countingReplica{ReplicaClient: lsfile.NewReplicaClient(t.TempDir())}
	r, _ := manyL0(t, fx, "instances/h", rc, 5)
	before := rc.mark()
	if _, err := r.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true}); err != nil {
		t.Fatal(err)
	}
	if k := rc.snapshotsSince(before); k != 0 {
		t.Fatalf("a sleep's release wrote %d snapshots", k)
	}
}

// A snapshot that fails changes nothing else: the release is clean as
// before, and the restore replays the L0 files.
func TestDrainReleaseSnapshotFailureStaysClean(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	dir := t.TempDir()
	rc := &countingReplica{ReplicaClient: lsfile.NewReplicaClient(dir)}
	r, path := manyL0(t, fx, "instances/h", rc, 20)
	rc.mu.Lock()
	rc.failSnapshot = true
	rc.mu.Unlock()
	txid, snapErr, err := r.FinishSnapshot(ctx)
	if err != nil || snapErr == nil || txid == 0 {
		t.Fatalf("FinishSnapshot: txid %d, snapshot %v, %v; want the snapshot's failure alone", txid, snapErr, err)
	}
	if err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true}); err != nil {
		t.Fatal(err)
	}
	if m := lockView(t, fx, "instances/h").Lock.Release; m == nil || !m.Clean || m.TXID != txid {
		t.Fatalf("marker %+v, want clean at %d", m, txid)
	}
	out, _ := restoreCounting(t, dir)
	if got, want := dbRows(t, out), dbRows(t, path); got != want {
		t.Fatalf("restored %q, want %q", got, want)
	}
}

// F1.3 (Astra r1): a snapshot refused before any of it is read still
// releases the snapshot encoder and its WAL descriptor; the release is
// clean and the restore correct, as for any failed snapshot.
func TestDrainReleaseSnapshotEarlyRefusalReleasesTheWAL(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc/self/fd")
	}
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	dir := t.TempDir()
	rc := &countingReplica{ReplicaClient: lsfile.NewReplicaClient(dir), refuseEarly: true}
	r, path := manyL0(t, fx, "instances/h", rc, 5)
	// The refusal applies to the drain's own snapshot only (#810): its
	// context carries drainSnapshotOnly, the store monitor's does not.
	txid, snapErr, err := r.FinishSnapshot(context.WithValue(ctx, drainSnapshotOnly{}, true))
	if err != nil || snapErr == nil {
		t.Fatalf("FinishSnapshot: txid %d, snapshot %v, %v; want the snapshot's failure alone", txid, snapErr, err)
	}
	if err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true}); err != nil {
		t.Fatal(err)
	}
	if m := lockView(t, fx, "instances/h").Lock.Release; m == nil || !m.Clean || m.TXID != txid {
		t.Fatalf("marker %+v, want clean at %d", m, txid)
	}
	wal := path + "-wal"
	openWAL := func() bool {
		ents, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if target, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name())); err == nil && target == wal {
				return true
			}
		}
		return false
	}
	for deadline := time.Now().Add(2 * time.Second); openWAL(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s is still open after the release: the snapshot encoder was not released", wal)
		}
	}
	out, _ := restoreCounting(t, dir)
	if got, want := dbRows(t, out), dbRows(t, path); got != want {
		t.Fatalf("restored %q, want %q", got, want)
	}
}
