package lease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
	_ "modernc.org/sqlite"
)

// TestCheckDB pins the three verdicts a restored file can earn. Ported from
// ops.TestCheckRestoredDBRejectsEmptySchema, which now runs against this
// implementation through the delegating wrapper.
func TestCheckDB(t *testing.T) {
	dir := t.TempDir()

	good := filepath.Join(dir, "good.db")
	db, err := sql.Open("sqlite", good)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY); INSERT INTO t VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := CheckDB(good); err != nil {
		t.Fatalf("CheckDB(good) = %v, want nil", err)
	}

	// A schema-less database restores "successfully" but would be useless in a
	// disaster — the check must refuse it.
	empty := filepath.Join(dir, "empty.db")
	db, err = sql.Open("sqlite", empty)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version=1"); err != nil { // force file creation
		t.Fatal(err)
	}
	db.Close()
	if err := CheckDB(empty); err == nil {
		t.Fatal("CheckDB accepted a database with no tables")
	}

	// Garbage bytes must fail loudly, not pass as an open-able file.
	junk := filepath.Join(dir, "junk.db")
	if err := os.WriteFile(junk, []byte("this is not a sqlite database at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckDB(junk); err == nil {
		t.Fatal("CheckDB accepted a non-SQLite file")
	}

	// A file that is not there at all is a failure, never a silent pass.
	if err := CheckDB(filepath.Join(dir, "absent.db")); err == nil {
		t.Fatal("CheckDB accepted a missing file")
	}
}

// TestCheckDBDetectsPageCorruption is the case the whole verification pass
// exists for: a file that opens fine and has a schema, but whose pages are
// damaged. integrity_check is the only thing that catches it.
func TestCheckDBDetectsPageCorruption(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "corrupt.db")

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// No WAL: the damage below must land in the main database file, not in a
	// sidecar the reopen would replay over.
	if _, err := db.Exec("PRAGMA journal_mode=DELETE"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2000; i++ {
		if _, err := db.Exec("INSERT INTO t (body) VALUES (?)", "row padding to force several pages"); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	if fi, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if fi.Size() < 3*4096 {
		t.Fatalf("test fixture is only %d bytes — too few pages to corrupt one meaningfully", fi.Size())
	}

	if err := CheckDB(path); err != nil {
		t.Fatalf("CheckDB on the intact file = %v, want nil", err)
	}

	// Scribble over page 2's header — its page type and cell-pointer array —
	// leaving the file length and page 1 (the schema) intact so the open still
	// succeeds and only integrity_check can tell.
	f, err := os.OpenFile(path, os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	junk := make([]byte, 512)
	for i := range junk {
		junk[i] = 0xA5
	}
	if _, err := f.WriteAt(junk, 4096); err != nil {
		t.Fatal(err)
	}
	f.Close()

	if err := CheckDB(path); err == nil {
		t.Fatal("CheckDB passed a file with a scribbled-over page")
	}
}

// The restored file is WAL-journaled — that is what instances write and what
// litestream restores — so the check must pass one. This is the shape both
// callers actually hand it, and the box-wide drill has been opening exactly
// this way in production daily.
//
// It also pins what the "mode=ro" in the DSN does NOT buy: the driver still
// attaches WAL sidecars. That is harmless at both call sites and neither may
// come to depend on the opposite — the wake path calls this holding the
// lease, on a file it has just restored with the sidecars already cleared
// (nothing else has the database open), and VerifyReplica works on a
// throwaway copy it deletes, sidecars included.
func TestCheckDBAcceptsWALDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wal.db")
	seedDB(t, path) // WAL mode, 50 rows — the lease package's own fixture

	// litestream restores a checkpointed file with no live -wal beside it;
	// mimic that so this tests the shape the wake path actually sees.
	for _, p := range []string{path + "-wal", path + "-shm"} {
		_ = os.Remove(p)
	}
	if err := CheckDB(path); err != nil {
		t.Fatalf("CheckDB on a WAL-mode restore = %v, want nil", err)
	}
}

// VerifyReplica must leave nothing behind — including the WAL sidecars the
// check attaches. A drill that littered the box with restored copies of every
// tenant database would be a disk-usage bug and a data-exposure one.
func TestVerifyReplicaCleansUpEvenOnFailure(t *testing.T) {
	dir := t.TempDir()

	// A restore that "succeeds" into a corrupt file: the check fails, and the
	// wreckage must still be swept.
	prev := restoreForVerify
	restoreForVerify = func(_ context.Context, out, _, _, _ string, _ ltx.TXID) (bool, error) {
		if err := os.WriteFile(out, []byte("not a database"), 0o600); err != nil {
			return false, err
		}
		return true, nil
	}
	t.Cleanup(func() { restoreForVerify = prev })

	if _, err := VerifyReplica(context.Background(), "bucket", "hib/x.example.com", "", dir); err == nil {
		t.Fatal("VerifyReplica accepted a corrupt restore")
	}
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		names := []string{}
		for _, e := range left {
			names = append(names, e.Name())
		}
		t.Fatalf("VerifyReplica left %v behind", names)
	}
}

// A prefix that has never been replicated to is ErrNoReplica — "nothing to
// restore yet", which callers must not report as a failure.
func TestVerifyReplicaReportsNoReplica(t *testing.T) {
	prev := restoreForVerify
	restoreForVerify = func(context.Context, string, string, string, string, ltx.TXID) (bool, error) {
		return false, nil
	}
	t.Cleanup(func() { restoreForVerify = prev })

	_, err := VerifyReplica(context.Background(), "bucket", "hib/new.example.com", "", t.TempDir())
	if !errors.Is(err, ErrNoReplica) {
		t.Fatalf("VerifyReplica on a never-replicated prefix = %v, want ErrNoReplica", err)
	}
}

// VerifyReplica hands back the restored copy's change counter, which is what
// lets the hibernation drill ask the second question — is this replica still
// TRACKING its source? — after the throwaway copy has been swept.
func TestVerifyReplicaReturnsTheRestoredChangeCounter(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(t.TempDir(), "source.db")
	seedDB(t, src)
	want, err := ChangeCounter(src)
	if err != nil {
		t.Fatal(err)
	}

	prev := restoreForVerify
	restoreForVerify = func(_ context.Context, out, _, _, _ string, _ ltx.TXID) (bool, error) {
		body, err := os.ReadFile(src)
		if err != nil {
			return false, err
		}
		return true, os.WriteFile(out, body, 0o600)
	}
	t.Cleanup(func() { restoreForVerify = prev })

	got, err := VerifyReplica(context.Background(), "bucket", "hib/x.example.com", "", dir)
	if err != nil {
		t.Fatalf("VerifyReplica: %v", err)
	}
	if got != want {
		t.Fatalf("restored change counter = %d, want %d", got, want)
	}
}

// A stop reaches the integrity scan: CheckDBContext returns the context's
// error instead of reading the whole file first.
func TestCheckDBContextHonoursCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.db")
	seedDB(t, path)
	if err := CheckDBContext(context.Background(), path); err != nil {
		t.Fatalf("live context: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := CheckDBContext(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled context = %v, want context.Canceled", err)
	}
}

// The counter and journal mode are evidence only under SQLite's whole
// 16-byte signature, "SQLite format 3\x00": with its NUL damaged, SQLite
// refuses the file, and so does ReadHeader (and ChangeCounter through it).
func TestReadHeaderNeedsTheWholeSignature(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	seedDB(t, path)
	h, err := ReadHeader(path)
	if err != nil {
		t.Fatalf("ReadHeader(clean) = %v", err)
	}
	if h.Mode != [2]byte{2, 2} {
		t.Fatalf("seedDB is in WAL mode, ReadHeader says %v", h.Mode)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{1}, 15); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadHeader(path); err == nil {
		t.Fatal("ReadHeader accepted a file whose signature lacks its NUL")
	}
	if _, err := ChangeCounter(path); err == nil {
		t.Fatal("ChangeCounter accepted a file whose signature lacks its NUL")
	}
}

// replicatedBatches replicates seedDB's rows and then two more batches of
// writes to a litestream file replica, syncing after each, and returns the
// replica directory and the TXID each batch ended at. Every batch also sets
// user_version to its number, so the fixture can prove a restore to batch
// two and one to batch three are different copies.
func replicatedBatches(t *testing.T) (string, [3]ltx.TXID) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.db")
	seedDB(t, path)
	replica := t.TempDir()
	db := litestream.NewDB(path)
	db.MonitorInterval = 0
	db.Replica = litestream.NewReplicaWithClient(db, lsfile.NewReplicaClient(replica))
	db.Replica.MonitorEnabled = false
	if err := db.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })

	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writer.Close() })

	var txids [3]ltx.TXID
	for batch := range txids {
		if batch > 0 {
			for i := 0; i < 20; i++ {
				if _, err := writer.Exec(`INSERT INTO t (body) VALUES (?)`, fmt.Sprintf("batch-%d-row-%d", batch, i)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if _, err := writer.Exec(fmt.Sprintf("PRAGMA user_version=%d", batch+1)); err != nil {
			t.Fatal(err)
		}
		if err := db.SyncAndWait(context.Background()); err != nil {
			t.Fatal(err)
		}
		txids[batch] = db.Replica.Pos().TXID
	}
	if !(txids[0] < txids[1] && txids[1] < txids[2]) {
		t.Fatalf("batches did not end at increasing transactions: %v", txids)
	}
	return replica, txids
}

// useFileReplica points VerifyReplica's replica client at a litestream file
// replica: everything after the client (the pinned restore, the check, the
// counter, the sweep) is the production path.
func useFileReplica(t *testing.T, client litestream.ReplicaClient) {
	t.Helper()
	prev := verifyReplicaClient
	verifyReplicaClient = func(context.Context, string, string, string) (litestream.ReplicaClient, error) {
		return client, nil
	}
	t.Cleanup(func() { verifyReplicaClient = prev })
}

// restoredHeader restores replica straight through litestream, to txid, and
// returns the copy's change counter and user_version: the expected answer,
// computed without the code under test.
func restoredHeader(t *testing.T, replica string, txid ltx.TXID) (counter uint32, userVersion int) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "expected.db")
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = out
	opt.TXID = txid
	if err := litestream.NewReplicaWithClient(nil, lsfile.NewReplicaClient(replica)).Restore(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	counter, err := ChangeCounter(out)
	if err != nil {
		t.Fatal(err)
	}
	d, err := sql.Open("sqlite", "file:"+out+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.QueryRow("PRAGMA user_version").Scan(&userVersion); err != nil {
		t.Fatal(err)
	}
	return counter, userVersion
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		names := []string{}
		for _, e := range left {
			names = append(names, e.Name())
		}
		t.Fatalf("left %v behind in %s", names, dir)
	}
}

// The nightly drill plans a restore and must test exactly the transaction
// it planned: the position its verdict records. A restore of "the latest"
// would test whatever was replicated after the plan.
func TestVerifyReplicaAtStopsAtTheTarget(t *testing.T) {
	replica, txids := replicatedBatches(t)
	want, version := restoredHeader(t, replica, txids[1])
	latest, latestVersion := restoredHeader(t, replica, txids[2])
	if version != 2 || latestVersion != 3 {
		t.Fatalf("fixture: user_version at batch two %d, at batch three %d; want 2 and 3", version, latestVersion)
	}

	// SQLite does not advance the file change counter on a WAL-mode commit,
	// so the counters of batch two and batch three may well be equal (they
	// are, with this fixture): the counter alone cannot show which copy was
	// tested. The client records the newest transaction of any file the
	// restore opened, which can.
	client := &openedMaxClient{ReplicaClient: lsfile.NewReplicaClient(replica)}
	useFileReplica(t, client)
	dir := t.TempDir()

	got, err := VerifyReplicaAt(context.Background(), "bucket", "hib/x.example.com", "", dir, uint64(txids[1]))
	if err != nil {
		t.Fatalf("VerifyReplicaAt: %v", err)
	}
	if got != want {
		t.Fatalf("pinned restore counter = %d, want %d (batch two)", got, want)
	}
	if got := client.newest(); got != txids[1] {
		t.Fatalf("pinned restore read through transaction %s, want %s", got, txids[1])
	}
	assertEmptyDir(t, dir)

	// Zero is the latest, which is what VerifyReplica has always restored.
	client.reset()
	got, err = VerifyReplica(context.Background(), "bucket", "hib/x.example.com", "", dir)
	if err != nil {
		t.Fatalf("VerifyReplica: %v", err)
	}
	if got != latest {
		t.Fatalf("latest restore counter = %d, want %d (batch three)", got, latest)
	}
	if got := client.newest(); got != txids[2] {
		t.Fatalf("latest restore read through transaction %s, want %s", got, txids[2])
	}
	assertEmptyDir(t, dir)
}

// openedMaxClient remembers the highest MaxTXID of any LTX file a restore
// opens.
type openedMaxClient struct {
	litestream.ReplicaClient
	mu  sync.Mutex
	max ltx.TXID
}

func (c *openedMaxClient) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	c.mu.Lock()
	if maxTXID > c.max {
		c.max = maxTXID
	}
	c.mu.Unlock()
	return c.ReplicaClient.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
}

func (c *openedMaxClient) newest() ltx.TXID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.max
}

func (c *openedMaxClient) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.max = 0
}

// cancelOnReadClient cancels the run the moment the restore reads replica
// bytes, and from then on fails reads with the context's error, as an S3
// download does when its request context ends.
type cancelOnReadClient struct {
	litestream.ReplicaClient
	ctx    context.Context
	cancel context.CancelFunc
}

func (c *cancelOnReadClient) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	rc, err := c.ReplicaClient.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
	if err != nil {
		return nil, err
	}
	return &cancelOnRead{ReadCloser: rc, c: c}, nil
}

type cancelOnRead struct {
	io.ReadCloser
	c *cancelOnReadClient
}

func (r *cancelOnRead) Read(p []byte) (int, error) {
	r.c.cancel()
	if err := r.c.ctx.Err(); err != nil {
		return 0, err
	}
	return r.ReadCloser.Read(p)
}

// The drill's time budget is the run context's deadline: once it ends,
// VerifyReplicaAt stops, says so with the context's error (the drill
// abandons the host rather than recording a failure), and leaves nothing in
// dir.
func TestVerifyReplicaAtHonoursCancel(t *testing.T) {
	replica, txids := replicatedBatches(t)

	t.Run("during the restore", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		useFileReplica(t, &cancelOnReadClient{ReplicaClient: lsfile.NewReplicaClient(replica), ctx: ctx, cancel: cancel})
		dir := t.TempDir()
		if _, err := VerifyReplicaAt(ctx, "bucket", "hib/x.example.com", "", dir, uint64(txids[1])); !errors.Is(err, context.Canceled) {
			t.Fatalf("VerifyReplicaAt cancelled mid-restore = %v, want context.Canceled", err)
		}
		assertEmptyDir(t, dir)
	})

	// A file replica ignores the context, so the restore completes; the
	// integrity check is what must then see the cancellation (CheckDBContext,
	// never CheckDB's context.Background()).
	t.Run("before the check", func(t *testing.T) {
		useFileReplica(t, lsfile.NewReplicaClient(replica))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		dir := t.TempDir()
		if _, err := VerifyReplicaAt(ctx, "bucket", "hib/x.example.com", "", dir, uint64(txids[1])); !errors.Is(err, context.Canceled) {
			t.Fatalf("VerifyReplicaAt with a cancelled context = %v, want context.Canceled", err)
		}
		assertEmptyDir(t, dir)
	})
}

// A pinned target the replica cannot reach is litestream's
// ErrTxNotAvailable, which the drill replans on, and never ErrNoReplica,
// which it would read as nothing replicated yet; nothing is left in dir
// (Task 3's deferred case).
func TestVerifyReplicaAtUnavailableTarget(t *testing.T) {
	replica, txids := replicatedBatches(t)
	useFileReplica(t, lsfile.NewReplicaClient(replica))
	dir := t.TempDir()
	_, err := VerifyReplicaAt(context.Background(), "bucket", "hib/x.example.com", "", dir, uint64(txids[2])+100)
	if !errors.Is(err, litestream.ErrTxNotAvailable) || errors.Is(err, ErrNoReplica) || errors.Is(err, ErrCheckFailed) {
		t.Fatalf("VerifyReplicaAt past the replica's end = %v, want ErrTxNotAvailable alone", err)
	}
	assertEmptyDir(t, dir)
}

// vanishingClient deletes an LTX file from the file replica the moment the
// restore opens it, after the listing named it: what compaction does to a
// planned object between the plan and the download.
type vanishingClient struct {
	litestream.ReplicaClient
	dir string
}

func (c *vanishingClient) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	path := filepath.Join(c.dir, "ltx", fmt.Sprint(level), ltx.FormatFilename(minTXID, maxTXID))
	if err := os.Remove(path); err != nil {
		return nil, fmt.Errorf("fixture: %w", err)
	}
	return c.ReplicaClient.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
}

// A planned object that disappears before the download reads it reaches
// the caller as os.ErrNotExist through litestream's real downloader, so the
// drill can replan instead of calling it damage; it is not a check failure,
// and nothing is left in dir (Astra P2-3).
func TestVerifyReplicaAtMissingObject(t *testing.T) {
	replica, txids := replicatedBatches(t)
	useFileReplica(t, &vanishingClient{ReplicaClient: lsfile.NewReplicaClient(replica), dir: replica})
	dir := t.TempDir()
	_, err := VerifyReplicaAt(context.Background(), "bucket", "hib/x.example.com", "", dir, uint64(txids[1]))
	if !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrCheckFailed) || errors.Is(err, ErrNoReplica) {
		t.Fatalf("VerifyReplicaAt with a vanished object = %v, want os.ErrNotExist", err)
	}
	if strings.Contains(err.Error(), "fixture:") {
		t.Fatalf("the fixture could not remove the object: %v", err)
	}
	assertEmptyDir(t, dir)
}

// brokenClient fails every open of an LTX file with err, as a storage
// connection that has gone does.
type brokenClient struct {
	litestream.ReplicaClient
	err error
}

func (c *brokenClient) OpenLTXFile(context.Context, int, ltx.TXID, ltx.TXID, int64, int64) (io.ReadCloser, error) {
	return nil, c.err
}

// litestream turns a storage failure while reading the inputs' headers into
// "decode header: EOF" (ltx's Compactor drops the input's error); the
// verify restore puts the storage's own error back in the chain, so the
// drill can tell it from a damaged replica.
func TestVerifyReplicaAtKeepsTheStorageError(t *testing.T) {
	replica, txids := replicatedBatches(t)
	reset := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	useFileReplica(t, &brokenClient{ReplicaClient: lsfile.NewReplicaClient(replica), err: reset})
	dir := t.TempDir()
	_, err := VerifyReplicaAt(context.Background(), "bucket", "hib/x.example.com", "", dir, uint64(txids[1]))
	var op *net.OpError
	if !errors.As(err, &op) || errors.Is(err, ErrCheckFailed) {
		t.Fatalf("VerifyReplicaAt over a broken connection = %v, want the connection's error in the chain", err)
	}
	assertEmptyDir(t, dir)
}

// A restore that completes into a copy that fails CheckDB is marked
// ErrCheckFailed, its message unchanged; a restore that fails before the
// check is not. Only the first is evidence of damage.
func TestVerifyReplicaAtMarksCheckFailures(t *testing.T) {
	prev := restoreForVerify
	t.Cleanup(func() { restoreForVerify = prev })

	restoreForVerify = func(_ context.Context, out, _, _, _ string, _ ltx.TXID) (bool, error) {
		return true, os.WriteFile(out, []byte("not a database"), 0o600)
	}
	_, err := VerifyReplicaAt(context.Background(), "bucket", "hib/x.example.com", "", t.TempDir(), 7)
	if !errors.Is(err, ErrCheckFailed) || strings.Contains(err.Error(), ErrCheckFailed.Error()) {
		t.Fatalf("a restored copy that fails its check = %v, want ErrCheckFailed with the check's own message", err)
	}

	restoreForVerify = func(context.Context, string, string, string, string, ltx.TXID) (bool, error) {
		return false, errors.New("decode database: invalid LTX file")
	}
	if _, err := VerifyReplicaAt(context.Background(), "bucket", "hib/x.example.com", "", t.TempDir(), 7); err == nil || errors.Is(err, ErrCheckFailed) {
		t.Fatalf("a failed restore = %v, want an error that is not ErrCheckFailed", err)
	}
}

// corruptDB writes a small DELETE-journal database with page 3 scribbled
// over: it opens, has its schema, and only integrity_check finds the damage
// (a result that is not "ok", not a query error).
func corruptDB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"PRAGMA journal_mode=DELETE", "CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 100; i++ {
		if _, err := db.Exec("INSERT INTO t (body) VALUES (?)", "row padding to force several pages"); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	junk := make([]byte, 512)
	for i := range junk {
		junk[i] = 0xA5
	}
	if _, err := f.WriteAt(junk, 2*4096+100); err != nil {
		t.Fatal(err)
	}
}

// Only a check that proves damage is ErrCheckFailed: integrity_check
// answering something other than "ok", SQLite's own corrupt or not-a-
// database verdict, or a database with no tables. A check that could not
// open or read the copy (an I/O or open failure) keeps its own error and is
// not marked: it says nothing about the replica (re-review item 4).
func TestVerifyReplicaAtMarksOnlyDamage(t *testing.T) {
	prev := restoreForVerify
	t.Cleanup(func() { restoreForVerify = prev })
	for name, c := range map[string]struct {
		restore func(out string) error
		damage  bool
	}{
		"integrity_check not ok": {func(out string) error { corruptDB(t, out); return nil }, true},
		"not a database": {func(out string) error {
			return os.WriteFile(out, []byte("not a database at all, just text padding padding padding"), 0o600)
		}, true},
		"no tables": {func(out string) error {
			db, err := sql.Open("sqlite", out)
			if err != nil {
				return err
			}
			defer db.Close()
			_, err = db.Exec("PRAGMA user_version=1")
			return err
		}, true},
		// The restored path is a directory: SQLite cannot open it.
		"cannot open": {func(out string) error { return os.Mkdir(out, 0o700) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			restoreForVerify = func(_ context.Context, out, _, _, _ string, _ ltx.TXID) (bool, error) {
				return true, c.restore(out)
			}
			dir := t.TempDir()
			_, err := VerifyReplicaAt(context.Background(), "bucket", "hib/x.example.com", "", dir, 7)
			if err == nil || errors.Is(err, ErrCheckFailed) != c.damage {
				t.Fatalf("VerifyReplicaAt = %v; marked damage %v, want %v", err, errors.Is(err, ErrCheckFailed), c.damage)
			}
			if strings.Contains(err.Error(), ErrCheckFailed.Error()) {
				t.Fatalf("the mark changed the check's message: %v", err)
			}
			assertEmptyDir(t, dir)
		})
	}
}

// VerifyClientAt is VerifyReplicaAt over a replica client the caller
// built: the same pinned restore, check, counter and sweep.
func TestVerifyClientAt(t *testing.T) {
	replica, txids := replicatedBatches(t)
	want, _ := restoredHeader(t, replica, txids[1])
	dir := t.TempDir()
	got, err := VerifyClientAt(context.Background(), lsfile.NewReplicaClient(replica), "hib/x.example.com", dir, uint64(txids[1]))
	if err != nil || got != want {
		t.Fatalf("VerifyClientAt = %d, %v; want %d", got, err, want)
	}
	assertEmptyDir(t, dir)
}

// writeTrap is a full replica client that fails the test on any write: what
// a reader handed to VerifyReaderAt may really be underneath.
type writeTrap struct {
	*lsfile.ReplicaClient
	t *testing.T
}

func (w writeTrap) WriteLTXFile(context.Context, int, ltx.TXID, ltx.TXID, io.Reader) (*ltx.FileInfo, error) {
	w.t.Error("a verify restore wrote an LTX file")
	return nil, errors.New("trap")
}

func (w writeTrap) DeleteLTXFiles(context.Context, []*ltx.FileInfo) error {
	w.t.Error("a verify restore deleted LTX files")
	return errors.New("trap")
}

func (w writeTrap) DeleteAll(context.Context) error {
	w.t.Error("a verify restore deleted the replica")
	return errors.New("trap")
}

// listOpen is only the read half of a replica client.
type listOpen struct{ rd ReplicaReader }

func (l listOpen) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	return l.rd.LTXFiles(ctx, level, seek, useMetadata)
}

func (l listOpen) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	return l.rd.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
}

// VerifyReaderAt is VerifyClientAt over a reader that can only list and
// open (member backups 2a, R2): the same pinned restore, check, counter and
// sweep, and a client handed to litestream whose writes have no body but
// ErrReadOnly, whatever the reader is underneath.
func TestVerifyReaderAt(t *testing.T) {
	replica, txids := replicatedBatches(t)
	want, _ := restoredHeader(t, replica, txids[1])
	trap := writeTrap{ReplicaClient: lsfile.NewReplicaClient(replica), t: t}
	dir := t.TempDir()
	got, err := VerifyReaderAt(context.Background(), listOpen{rd: trap}, "hib/x.example.com", dir, uint64(txids[1]))
	if err != nil || got != want {
		t.Fatalf("VerifyReaderAt = %d, %v; want %d", got, err, want)
	}
	assertEmptyDir(t, dir)

	// The client litestream is given refuses every write, even over a
	// reader whose dynamic type could write, and is never a v0.3 client.
	c := readOnlyClient{rd: trap}
	if _, err := c.WriteLTXFile(context.Background(), 0, 1, 1, strings.NewReader("x")); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("WriteLTXFile = %v, want ErrReadOnly", err)
	}
	if err := c.DeleteLTXFiles(context.Background(), nil); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("DeleteLTXFiles = %v, want ErrReadOnly", err)
	}
	if err := c.DeleteAll(context.Background()); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("DeleteAll = %v, want ErrReadOnly", err)
	}
	if _, ok := any(c).(litestream.ReplicaClientV3); ok {
		t.Fatal("the read-only client is a v0.3 client; Restore would take the v0.3 path")
	}
}

// A planned object gone before the download reads it still reaches the
// caller as os.ErrNotExist through the read-only client, so the drill
// replans.
func TestVerifyReaderAtMissingObject(t *testing.T) {
	replica, txids := replicatedBatches(t)
	dir := t.TempDir()
	rd := &vanishingClient{ReplicaClient: lsfile.NewReplicaClient(replica), dir: replica}
	_, err := VerifyReaderAt(context.Background(), rd, "hib/x.example.com", dir, uint64(txids[1]))
	if !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrCheckFailed) || errors.Is(err, ErrNoReplica) {
		t.Fatalf("VerifyReaderAt with a vanished object = %v, want os.ErrNotExist", err)
	}
	assertEmptyDir(t, dir)
}

func TestReadHeaderRequiresCompleteSQLitePages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "header.db")
	seedDB(t, path)
	clean, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, damage := range map[string]func([]byte) []byte{
		"only counter":          func(b []byte) []byte { return b[:28] },
		"only header":           func(b []byte) []byte { return b[:100] },
		"partial last page":     func(b []byte) []byte { return b[:len(b)-1] },
		"page size":             func(b []byte) []byte { b[16], b[17] = 3, 0; return b },
		"payload fractions":     func(b []byte) []byte { b[21] = 0; return b },
		"invalid schema format": func(b []byte) []byte { b[47] = 5; return b },
		"invalid encoding":      func(b []byte) []byte { b[59] = 4; return b },
		"reserved bytes":        func(b []byte) []byte { b[72] = 1; return b },
		"declared pages missing": func(b []byte) []byte {
			copy(b[92:96], b[24:28])
			b[28] = 0x7f
			return b
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, damage(append([]byte(nil), clean...)), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadHeader(path); err == nil {
				t.Fatal("malformed file accepted as counter evidence")
			}
		})
	}
}
