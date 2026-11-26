package lease

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	_ "modernc.org/sqlite"
)

// TestCheckpointInsideSyncAndWaitKeepsTheWALPinned is the case #1443's
// first fix left open, closed by the pinned litestream fork
// (third_party/litestream, acquireReadLock). litestream's checkpoint
// releases its read lock and re-takes it with BeginTx on the context of
// the Sync that ran it. When that is one of our short-context SyncAndWait
// calls on a running instance (Replicator.SyncAndWait, the rootfs and seed
// paths), the lock was rolled back as the call's context ended, and an app
// crossing SQLite's 1000-page autocheckpoint could then restart the WAL
// over frames litestream had not read.
func TestCheckpointInsideSyncAndWaitKeepsTheWALPinned(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	app, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	app.SetMaxOpenConns(1)
	if _, err := app.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, v BLOB)`); err != nil {
		t.Fatal(err)
	}
	replica := filepath.Join(dir, "replica")
	db := litestream.NewDB(path)
	db.MonitorInterval = 0
	db.CheckpointInterval = 0
	db.Replica = litestream.NewReplicaWithClient(db, lsfile.NewReplicaClient(replica))
	db.Replica.MonitorEnabled = false
	if err := db.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	// The start's lock is taken under a context that never ends, as
	// firstSync does since 62d4828c: only the checkpoint below can lose it.
	if err := db.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	ins := insertRows(t, app)

	// Past litestream's own 1000-page threshold, a SyncAndWait under a
	// short context runs its checkpoint, which re-takes the read lock.
	for walFrames(t, path) < 1100 {
		ins(50)
	}
	sctx, cancel := context.WithCancel(ctx)
	before := walSalt(t, path)
	if err := db.SyncAndWait(sctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	if walSalt(t, path) == before {
		t.Fatal("the SyncAndWait ran no checkpoint: the WAL did not restart")
	}

	sync := func() {
		t.Helper()
		if err := db.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		if err := db.Replica.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	for walFrames(t, path) < 960 {
		ins(20)
	}
	sync()
	ins(80) // crosses 1000 frames: the app's autocheckpoint runs
	ins(1)  // restarts the WAL if nothing pins it
	sync()

	var live int
	if err := app.QueryRow(`SELECT count(*) FROM t`).Scan(&live); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "restored.db")
	ok, err := restoreFrom(ctx, lsfile.NewReplicaClient(replica), out, 0)
	if err != nil || !ok {
		t.Fatalf("restore the replica: restored=%v err=%v", ok, err)
	}
	if err := CheckDB(out); err != nil {
		t.Fatalf("the replica of a healthy database fails its check: %v", err)
	}
	if got := countRowsAt(t, out); got != live {
		t.Fatalf("the replica restores %d rows; the live database has %d", got, live)
	}
}

// TestRestoreSurfacesTheReplicaError is the pinned ltx fork's fix
// (third_party/ltx, Compactor.Compact): an input whose header cannot be
// read fails the restore with that input's error. ltx 0.5.1 dropped it, so
// an unpinned restore, which has no readRecorder, reported only "decode
// header: EOF", the words a truncated file gives.
func TestRestoreSurfacesTheReplicaError(t *testing.T) {
	replica, _ := replicatedBatches(t)
	reset := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	client := &brokenClient{ReplicaClient: lsfile.NewReplicaClient(replica), err: reset}
	_, err := restoreFrom(context.Background(), client, filepath.Join(t.TempDir(), "out.db"), 0)
	var op *net.OpError
	if !errors.As(err, &op) {
		t.Fatalf("restore over a broken connection = %v, want the connection's error in the chain", err)
	}
}

// insertRows returns an insert of n incompressible rows, about a page
// each, in one transaction.
func insertRows(t *testing.T, app *sql.DB) func(n int) {
	id := 1
	return func(n int) {
		t.Helper()
		tx, err := app.Begin()
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < n; i++ {
			v := make([]byte, 3000)
			for j := range v {
				v[j] = byte(id*31 + j*7 + j/13)
			}
			if _, err := tx.Exec(`INSERT INTO t (id, v) VALUES (?, ?)`, id, v); err != nil {
				t.Fatal(err)
			}
			id++
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
}

func walSalt(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path + "-wal")
	if err != nil || len(b) < 32 {
		t.Fatalf("read the WAL header: %v", err)
	}
	return string(b[16:24])
}

func countRowsAt(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM t`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
