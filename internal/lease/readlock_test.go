package lease

import (
	"context"
	"crypto/rand"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	_ "modernc.org/sqlite"
)

// TestFirstSyncKeepsTheWALPinned is discussion #1443. litestream takes
// the long-running read transaction that stops anyone else restarting the
// WAL in its first Sync, which is firstSync's, and database/sql rolls a
// transaction back when its context ends. Under firstSync's own context the
// WAL was unpinned from every replication start until litestream's next own
// checkpoint, and an app writing past SQLite's default 1000-page
// autocheckpoint in that window restarted the WAL over frames litestream
// had not read: the replica silently lost them (equipo-staging
// 2026-11-26 09:18:50Z, equipo 2026-11-19 14:10:41Z, both seconds after a
// wake).
//
// The app here is a plain SQLite connection with default settings: one
// sync just short of 1000 WAL frames, then a transaction that crosses the
// threshold (the app's own PASSIVE checkpoint) and a small one after it
// (the WAL restart, if nothing pins it). The replica must restore to the
// live rows.
func TestFirstSyncKeepsTheWALPinned(t *testing.T) {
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
	db.CheckpointInterval = 0 // only the app checkpoints in this test
	db.Replica = litestream.NewReplicaWithClient(db, lsfile.NewReplicaClient(replica))
	db.Replica.MonitorEnabled = false
	if err := db.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })

	// The production start: litestream's first Sync, and its read lock,
	// come from firstSync.
	if err := firstSync(ctx, db, true); err != nil {
		t.Fatal(err)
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
	id := 1
	insert := func(n int) {
		t.Helper()
		tx, err := app.Begin()
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < n; i++ {
			v := make([]byte, 3000) // incompressible, about a page a row
			rand.Read(v)
			if _, err := tx.Exec(`INSERT INTO t (id, v) VALUES (?, ?)`, id, v); err != nil {
				t.Fatal(err)
			}
			id++
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	for walFrames(t, path) < 960 {
		insert(20)
	}
	sync()
	insert(80) // crosses 1000 frames: the app's autocheckpoint runs
	insert(1)  // restarts the WAL if nothing pins it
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
	copyDB, err := sql.Open("sqlite", "file:"+out+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	var got int
	if err := copyDB.QueryRow(`SELECT count(*) FROM t`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != live {
		t.Fatalf("the replica restores %d rows; the live database has %d", got, live)
	}
}

// walFrames counts the frames of path's WAL that carry the WAL header's
// salt: the log's current length, which the file size is not once the WAL
// has restarted.
func walFrames(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path + "-wal")
	if err != nil || len(b) < 32 {
		return 0
	}
	const frame = 24 + 4096
	salt := string(b[16:24])
	n := 0
	for off := 32; off+frame <= len(b) && string(b[off+8:off+16]) == salt; off += frame {
		n++
	}
	return n
}
