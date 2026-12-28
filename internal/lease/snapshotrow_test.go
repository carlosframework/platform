package lease

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/superfly/ltx"
)

// ownRows counts the rows that litestream wrote for itself.
func (g *gapDB) ownRows() (n int) {
	g.Helper()
	if err := g.app.QueryRowContext(g.Context(), `SELECT coalesce(max(seq), 0) FROM _litestream_seq`).Scan(&n); err != nil {
		g.Fatal(err)
	}
	return n
}

// fences runs the write fence's queue over a minute in which the database stays
// as it is now, and says whether it would stop the instance.
func (g *gapDB) fences() bool {
	g.Helper()
	pos, err := g.db.Pos()
	if err != nil {
		g.Fatal(err)
	}
	fi, err := os.Stat(g.path + "-wal")
	if err != nil {
		g.Fatal(err)
	}
	var q fenceQueue
	l, w, now := uint64(pos.TXID), walState{exists: true, size: fi.Size(), mod: fi.ModTime()}, time.Now()
	for s := range 60 {
		if q.step(now.Add(time.Duration(s)*fenceTick), fenceSample{L: l, lOK: true, R: l, W: w}, func() (uint64, bool) {
			return readCoverage(g.path+"-wal", w, l, func() (*ltx.Header, error) {
				b, err := os.ReadFile(g.db.LTXPath(0, pos.TXID, pos.TXID))
				if err != nil {
					return nil, err
				}
				var h ltx.Header
				return &h, h.UnmarshalBinary(b[:ltx.HeaderSize])
			})
		}) {
			return true
		}
	}
	return false
}

// oweRow makes a snapshot whose own row can't be written: as it begins, the app
// opens a write that is large enough to spill into the WAL and keeps it open.
// end cancels that write. With no monitor, nothing tries the row again but the
// test.
func oweRow(t *testing.T, monitor time.Duration) (g *gapDB, end func()) {
	t.Helper()
	g = newGapDB(t, "")
	if monitor > 0 {
		if err := g.db.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		g.monitor = monitor
		g.open()
	}
	g.exec(`CREATE TABLE big (id INTEGER PRIMARY KEY, b BLOB)`)
	g.exec(`WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 400) INSERT INTO big SELECT i, randomblob(3000) FROM c`)
	g.sync()
	app := g.connect("cache_size(10) cache_spill(1)")
	if err := app.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	g.hook = func(step string) error {
		if step != "snapshot begun" || end != nil {
			return nil
		}
		tx, err := app.BeginTx(t.Context(), nil)
		if err != nil {
			return err
		}
		end = func() {
			if err := tx.Rollback(); err != nil {
				t.Error(err)
			}
		}
		_, err = tx.ExecContext(t.Context(), `UPDATE big SET b = randomblob(3000)`)
		return err
	}
	rows := g.ownRows()
	if _, err := g.db.Snapshot(t.Context()); err != nil || end == nil {
		t.Fatalf("snapshot: %v, the app wrote: %v", err, end != nil)
	}
	g.hook = nil
	if n := g.ownRows() - rows; n != 0 {
		t.Fatalf("case not reached: %d rows of its own were written", n)
	}
	return g, end
}

// Litestream's row after a snapshot starts the WAL again. An app's write that
// got in first and is cancelled leaves a WAL that nothing was copied from, and
// on an idle instance the write fence stopped it for that half a minute later.
// The row is tried again until it is written, and then no more.
func TestTheRowAfterASnapshotIsTriedAgain(t *testing.T) {
	t.Parallel()
	g, end := oweRow(t, 0)
	pos, err := g.db.Pos()
	if err != nil {
		t.Fatal(err)
	}
	rows := g.ownRows()
	g.db.WriteOwedRow(t.Context()) // the app still writes
	if n := g.ownRows() - rows; n != 0 {
		t.Fatalf("%d rows were written over the app's write", n)
	}
	end()
	if !g.fences() {
		t.Fatal("case not reached: the fence is content without the row")
	}
	for range 5 {
		g.db.WriteOwedRow(t.Context())
		g.sync()
	}
	after, err := g.db.Pos()
	if err != nil {
		t.Fatal(err)
	}
	if n := g.ownRows() - rows; n != 1 || after.TXID != pos.TXID+1 {
		t.Errorf("%d rows and %d uploads, want one of each", n, after.TXID-pos.TXID)
	}
	if g.fences() {
		t.Error("the fence would stop the instance")
	}
	g.wantWhole()
}

// Something that was copied meanwhile does as well, so nothing is owed then.
func TestTheRowAfterASnapshotIsNotOwedOnceTheAppHasWritten(t *testing.T) {
	t.Parallel()
	g, end := oweRow(t, 0)
	end()
	g.touch(3)
	g.sync()
	rows := g.ownRows()
	g.db.WriteOwedRow(t.Context())
	if n := g.ownRows() - rows; n != 0 || g.fences() {
		t.Errorf("%d rows, want none; the fence would stop it: %v", n, g.fences())
	}
	g.wantWhole()
}

// One that was written and could not be copied is there for the next sync. It is
// not written again each second for as long as the disk is full.
func TestTheRowAfterASnapshotIsWrittenOnceThoughItsCopyFails(t *testing.T) {
	t.Parallel()
	g, end := oweRow(t, 0)
	end()
	rows := g.ownRows()
	g.hook = func(step string) error {
		if step == "verified" {
			return errors.New("the disk is full")
		}
		return nil
	}
	for range 3 {
		g.db.WriteOwedRow(t.Context())
	}
	g.hook = nil
	if n := g.ownRows() - rows; n != 1 {
		t.Errorf("%d rows, want 1", n)
	}
	g.sync()
	if g.fences() {
		t.Error("the fence would stop the instance")
	}
	g.wantWhole()
}

// A row that is owed doesn't outlive the database it was owed in: a box that
// has let the instance go writes nothing.
func TestTheRowAfterASnapshotIsNotWrittenOnceClosed(t *testing.T) {
	t.Parallel()
	g, end := oweRow(t, 0)
	end()
	rows := g.ownRows()
	if err := g.db.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	g.db.WriteOwedRow(t.Context())
	if n := g.ownRows() - rows; n != 0 {
		t.Errorf("%d rows after it was closed", n)
	}
	g.open()
	g.sync()
	g.wantWhole()
}

// The monitor is what tries it again.
func TestTheMonitorTriesTheRowAgain(t *testing.T) {
	t.Parallel()
	g, end := oweRow(t, 20*time.Millisecond)
	pos, err := g.db.Pos()
	if err != nil {
		t.Fatal(err)
	}
	end()
	for until := time.Now().Add(10 * time.Second); ; {
		now, err := g.db.Pos()
		if err != nil {
			t.Fatal(err)
		}
		if now.TXID > pos.TXID {
			break
		}
		if time.Now().After(until) {
			t.Fatal("the row was never written")
		}
		<-time.After(10 * time.Millisecond)
	}
	if g.fences() {
		t.Error("the fence would stop the instance")
	}
}

// The fence still stops an instance whose WAL holds a frame that can't be read:
// the row must not hide that.
func TestTheRowAfterASnapshotHidesNoDamage(t *testing.T) {
	t.Parallel()
	g, end := oweRow(t, 0)
	end()
	// A reader keeps the WAL from starting again under the row.
	reader := g.connect("")
	tx, err := reader.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	g.touch(3)
	var n int
	if err := tx.QueryRowContext(t.Context(), `SELECT count(*) FROM t`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	g.touch(4)
	f, err := os.OpenFile(g.path+"-wal", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1)
	const at = walHeaderSize + 24 + 2000 // in the first commit's page
	_, rerr := f.ReadAt(b, at)
	b[0] ^= 0xff
	_, werr := f.WriteAt(b, at)
	if err := errors.Join(rerr, werr, f.Close()); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		g.db.WriteOwedRow(t.Context())
		if err := g.db.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if !g.fences() {
		t.Error("the fence takes the damaged log for a copied one")
	}
}

// An app that sets no busy timeout can be refused as a snapshot begins, with
// the plain error, and the same write goes through on a retry.
func TestAnAppWithNoBusyTimeoutCanWriteAgainAfterASnapshotBegan(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	app := g.connect("")
	write := func() error {
		_, err := app.ExecContext(t.Context(), `UPDATE t SET n = n + 1 WHERE id = 5`)
		return err
	}
	var during, after error
	g.hook = func(step string) error {
		switch step {
		case "snapshot copied":
			during = write()
		case "snapshot begun":
			after = write()
		}
		return nil
	}
	if _, err := g.db.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if during == nil || !strings.Contains(during.Error(), "database is locked") {
		t.Errorf("as it began: %v, want a refusal", during)
	}
	if after != nil {
		t.Errorf("the retry: %v", after)
	}
	g.hook = nil
	g.sync()
	g.wantWhole()
}

// Tries that never got the write lock have moved the read lock all the same, so
// a write of the app's that is cancelled can start the WAL again. The row is
// owed then too, or the write fence stops an idle instance.
func TestASnapshotThatNeverGotTheLockOwesItsRow(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	g.exec(`CREATE TABLE big (id INTEGER PRIMARY KEY, b BLOB)`)
	g.exec(`WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 400) INSERT INTO big SELECT i, randomblob(3000) FROM c`)
	g.sync()
	begin := func(d *sql.DB, q string) *sql.Tx {
		tx, err := d.BeginTx(context.Background(), nil)
		if err == nil {
			_, err = tx.ExecContext(context.Background(), q)
		}
		if err != nil {
			t.Error(err)
		}
		return tx
	}
	app := g.connect("busy_timeout(5000) cache_size(10) cache_spill(1)")
	first := begin(g.connect("busy_timeout(5000)"), `UPDATE t SET n = n + 1 WHERE id = 5`)
	var big *sql.Tx
	tries := 0
	g.hook = func(step string) error {
		if step == "snapshot backfilled" {
			if tries++; tries == 2 {
				if err := first.Rollback(); err != nil {
					t.Error(err)
				}
				big = begin(app, `UPDATE big SET b = randomblob(3000)`)
			}
		}
		return nil
	}
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	if _, err := g.db.Snapshot(ctx); err == nil || big == nil {
		t.Fatalf("case not reached: snapshot = %v after %d tries", err, tries)
	}
	g.hook = nil
	if err := big.Rollback(); err != nil {
		t.Fatal(err)
	}
	if !g.fences() {
		t.Fatal("case not reached: the fence is content without the row")
	}
	for range 2 {
		g.db.WriteOwedRow(t.Context())
		g.sync()
	}
	if g.fences() {
		t.Error("the fence would stop the instance")
	}
	g.wantWhole()
}

// A position that can't be read once doesn't settle the row.
func TestTheRowIsStillOwedWhereThePositionCannotBeRead(t *testing.T) {
	t.Parallel()
	g, end := oweRow(t, 0)
	end()
	pos, err := g.db.Pos()
	if err != nil {
		t.Fatal(err)
	}
	// Noting an old snapshot is what makes the position be read from its file.
	if err := g.db.SetResumePoint(1); err != nil {
		t.Fatal(err)
	}
	f := g.db.LTXPath(0, pos.TXID, pos.TXID)
	if err := os.Rename(f, f+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f, 0o700); err != nil { // named, and no file
		t.Fatal(err)
	}
	if _, err := g.db.Pos(); err == nil {
		t.Fatal("case not reached: the position can be read")
	}
	rows := g.ownRows()
	g.db.WriteOwedRow(t.Context())
	if err := errors.Join(os.Remove(f), os.Rename(f+".away", f)); err != nil {
		t.Fatal(err)
	}
	g.db.WriteOwedRow(t.Context())
	g.sync()
	if n := g.ownRows() - rows; n != 1 || g.fences() {
		t.Errorf("%d rows, want 1; the fence would stop it: %v", n, g.fences())
	}
	g.wantWhole()
}

// damageLastFrame changes a byte in the page of the WAL's last frame.
func (g *gapDB) damageLastFrame() {
	g.Helper()
	raw, err := os.ReadFile(g.path + "-wal")
	if err != nil {
		g.Fatal(err)
	}
	const frame = 24 + 4096
	end := walHeaderSize
	for end+frame <= len(raw) && string(raw[end+8:end+16]) == string(raw[16:24]) {
		end += frame
	}
	f, err := os.OpenFile(g.path+"-wal", os.O_WRONLY, 0)
	if err != nil {
		g.Fatal(err)
	}
	_, werr := f.WriteAt([]byte{raw[end-2000] ^ 0xff}, int64(end-2000))
	if err := errors.Join(werr, f.Close()); err != nil {
		g.Fatal(err)
	}
}

// The app's commit starts the WAL again before our row could, and it is damaged.
// No file has that WAL yet. A snapshot stops at it and stores nothing, and no
// full image follows: while a reader keeps that WAL in use, an image could hold
// half of a later transaction. The next snapshot of a new WAL is whole.
func TestAFirstCommitThatIsDamagedGetsNoFullImage(t *testing.T) {
	t.Parallel()
	for _, read := range []bool{false, true} {
		t.Run(map[bool]string{false: "no reader", true: "a reader open"}[read], func(t *testing.T) {
			t.Parallel()
			g, end := oweRow(t, 0)
			salt := walSalt(t, g.path)
			end()
			g.touch(11)
			if walSalt(t, g.path) == salt {
				t.Fatal("case not reached: the same WAL")
			}
			g.damageLastFrame()
			stop := func() error { return nil }
			if read {
				tx, err := g.connect("").Begin()
				if err != nil {
					t.Fatal(err)
				}
				if err := tx.QueryRow(`SELECT count(*) FROM t`).Scan(new(int)); err != nil {
					t.Fatal(err)
				}
				stop = tx.Rollback
			}
			g.touch(12)
			images := g.images()
			if _, err := g.db.Snapshot(t.Context()); err == nil || !strings.Contains(err.Error(), "not copied whole") {
				t.Errorf("a snapshot past a damaged frame: %v", err)
			}
			g.touch(13)
			for range 3 {
				g.db.WriteOwedRow(t.Context())
				if err := g.db.SyncAndWait(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if n := g.images() - images; n != 0 {
				t.Errorf("%d full images", n)
			}
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if read {
				// Nor does a planned stop's own, which takes no write lock: what
				// is in the database file is past its position.
				if _, _, err := writeSnapshot(t.Context(), g.db); err == nil {
					t.Error("a stop's snapshot holds what was not copied")
				}
			}
			_, err := g.db.Snapshot(t.Context())
			if read && err != nil { // it starts the WAL again, for the one after it
				_, err = g.db.Snapshot(t.Context())
			}
			if err != nil {
				t.Fatal(err)
			}
			g.wantWhole()
		})
	}
}
