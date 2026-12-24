package lease

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// v3Client is a replica holding v0.3 files only: one generation, the
// snapshots and WAL segments given, their bodies already decompressed (as
// litestream's own clients hand them over).
type v3Client struct {
	listingClient
	snaps []litestream.SnapshotInfoV3
	wal   []litestream.WALSegmentInfoV3
	body  map[string][]byte // "snap/<index>" or "wal/<index>/<offset>"
}

const v3Gen = "0123456789abcdef"

func (c *v3Client) GenerationsV3(context.Context) ([]string, error) { return []string{v3Gen}, nil }
func (c *v3Client) SnapshotsV3(context.Context, string) ([]litestream.SnapshotInfoV3, error) {
	return c.snaps, nil
}
func (c *v3Client) WALSegmentsV3(context.Context, string) ([]litestream.WALSegmentInfoV3, error) {
	return c.wal, nil
}
func (c *v3Client) OpenSnapshotV3(_ context.Context, _ string, index int) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(c.body["snap/"+itoa(index)])), nil
}
func (c *v3Client) OpenWALSegmentV3(_ context.Context, _ string, index int, offset int64) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(c.body["wal/"+itoa(index)+"/"+itoa(int(offset))])), nil
}

func itoa(i int) string { return string(rune('0' + i)) }

// sqliteBytes is a rollback-journal database's bytes, with a table when
// table is set and none otherwise.
func sqliteBytes(t *testing.T, table bool) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snap.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	q := "PRAGMA user_version=1"
	if table {
		q = "CREATE TABLE t (id INTEGER PRIMARY KEY)"
	}
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
	db.Close()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func v3Replica(t *testing.T, table bool, walIndexes ...int) *v3Client {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	snap := sqliteBytes(t, table)
	c := &v3Client{
		snaps: []litestream.SnapshotInfoV3{{Generation: v3Gen, Index: 1, Size: int64(len(snap)), CreatedAt: at}},
		body:  map[string][]byte{"snap/1": snap},
	}
	for _, i := range walIndexes {
		c.wal = append(c.wal, litestream.WALSegmentInfoV3{Generation: v3Gen, Index: i, Size: 32, CreatedAt: at.Add(time.Minute)})
		c.body["wal/"+itoa(i)+"/0"] = make([]byte, 32)
	}
	return c
}

// shortLTXReplica is a file replica whose one file, TXID 1 to 7, is n
// bytes of zeros: listed long enough for Restorable's floor (round 4,
// P1-1, 116 bytes), and nothing the decoder accepts.
func shortLTXReplica(t *testing.T, n int) litestream.ReplicaClient {
	dir := t.TempDir()
	p := filepath.Join(dir, "ltx", "0", ltx.FormatFilename(1, 7))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, n), 0o600); err != nil {
		t.Fatal(err)
	}
	return lsfile.NewReplicaClient(dir)
}

// A trial restore proves a copy before anything is destroyed for it
// (#2053, review round 5). It refuses, as ErrNoRestorableBackup, only what
// the copy's own bytes or chain decide: a file that does not decode (the
// 116-byte file Restorable's floor lets through), a v0.3 chain missing a
// WAL index (round 4, P1-2), a database that fails its check. Storage and
// transport failures, this box's own filesystem, a cancelled context and
// a copy with nothing in it are ordinary errors: they retry and never
// page. Every path leaves the directory empty.
func TestProveRestoreRefusesOnlyWhatTheCopyDecides(t *testing.T) {
	replica, _ := replicatedBatches(t)
	// Opaque on purpose: no errno or path inside, so only the recorder
	// can tell it is the storage's.
	slow := errors.New("s3: get object: 503 SlowDown")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		name    string
		ctx     context.Context
		client  litestream.ReplicaClient
		want    error // nil: no error at all
		verdict bool  // an ErrNoRestorableBackup
	}{
		{name: "a whole LTX copy", client: lsfile.NewReplicaClient(replica)},
		{name: "a whole v0.3 copy", client: v3Replica(t, true)},
		{name: "a 116-byte first file", client: shortLTXReplica(t, int(minLTXFileSize)), want: ErrTrialRestoreFailed, verdict: true},
		{name: "a v0.3 chain missing a WAL index", client: v3Replica(t, true, 3), want: ErrTrialRestoreFailed, verdict: true},
		{name: "a database with no tables", client: v3Replica(t, false), want: ErrRestoredCopyDamaged, verdict: true},
		{name: "a gap in the chain", client: &listingClient{infos: []ltx.FileInfo{l0Info(1, 4), l0Info(7, 8)}}, want: ErrChainGap, verdict: true},
		{name: "storage failing every open", client: &brokenClient{ReplicaClient: lsfile.NewReplicaClient(replica), err: slow}, want: slow},
		{name: "storage failing a listing", client: &listingClient{infos: []ltx.FileInfo{l0Info(1, 4)}, listErr: slow, failList: 1}, want: slow},
		{name: "a cancelled context", ctx: cancelled, client: lsfile.NewReplicaClient(replica), want: context.Canceled},
		{name: "nothing to restore", client: lsfile.NewReplicaClient(t.TempDir()), want: ErrNoReplica},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := c.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			dir := t.TempDir()
			err := proveFrom(ctx, c.client, filepath.Join(dir, "proof.db"))
			switch {
			case c.want == nil && err != nil:
				t.Fatalf("proveFrom = %v, want the copy proven", err)
			case c.want != nil && !errors.Is(err, c.want):
				t.Fatalf("proveFrom = %v, want %v", err, c.want)
			case errors.Is(err, ErrNoRestorableBackup) != c.verdict:
				t.Fatalf("proveFrom = %v: an unusable-backup verdict %v, want %v", err, errors.Is(err, ErrNoRestorableBackup), c.verdict)
			}
			assertEmptyDir(t, dir)
		})
	}
}

// This box's own disk is never the copy's fault: a trial restore that
// cannot write its file (a full disk, here a directory it may not write)
// fails the wake for a retry, and pages nobody.
func TestProveRestoreOnAFullDiskIsNotAVerdict(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory this user cannot write")
	}
	replica, _ := replicatedBatches(t)
	dir := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	err := proveFrom(context.Background(), lsfile.NewReplicaClient(replica), filepath.Join(dir, "proof.db"))
	if err == nil || errors.Is(err, ErrNoRestorableBackup) {
		t.Fatalf("a trial restore that cannot write = %v, want an ordinary error", err)
	}
	full := &fs.PathError{Op: "write", Path: "proof.db.tmp", Err: syscall.ENOSPC}
	if got := classifyTrialRestore(context.Background(), errors.Join(errors.New("decode database: write page 7"), full), nil); errors.Is(got, ErrNoRestorableBackup) {
		t.Fatalf("a full disk = %v, want an ordinary error", got)
	}
}

// A pinned trial restore keeps what it proved, at the transaction it was
// asked for and no later.
func TestProveRestoreAtKeepsTheTransactionItWasAskedFor(t *testing.T) {
	replica, txids := replicatedBatches(t)
	prev := proveReplicaClient
	t.Cleanup(func() { proveReplicaClient = prev })
	proveReplicaClient = func(context.Context, string, string, string) (litestream.ReplicaClient, error) {
		return lsfile.NewReplicaClient(replica), nil
	}
	ctx, dir := context.Background(), t.TempDir()
	out := filepath.Join(dir, "kept.db")
	for range 2 { // the second finds the first's file
		if err := ProveRestoreAt(ctx, "b", "loc", "r", out, uint64(txids[1])); err != nil {
			t.Fatal(err)
		}
	}
	want, _ := restoredHeader(t, replica, txids[1])
	if got, err := ChangeCounter(out); err != nil || got != want {
		t.Fatalf("the kept copy is at change %d (%v), want %d", got, err, want)
	}
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	if err := ProveRestoreAt(ctx, "b", "loc", "r", out, uint64(txids[2])+1); !errors.Is(err, ErrNoRestorableBackup) {
		t.Fatalf("a transaction the copy does not reach = %v", err)
	}
	if err := ProveRestoreAt(ctx, "b", "loc", "r", out, 0); err == nil || errors.Is(err, ErrNoRestorableBackup) {
		t.Fatalf("no transaction = %v", err)
	}
	assertEmptyDir(t, dir)
}
