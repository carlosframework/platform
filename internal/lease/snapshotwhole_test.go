package lease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// A snapshot notes where each page is in the WAL, and reads it from there only
// as fast as the upload takes it. litestream 0.5.14 let its own checkpoints
// restart the WAL meanwhile, so a page number could be given another page's
// bytes: a copy that failed its check or, where only the ends of long rows
// had changed, one that passed it with the wrong text in it. 0.5.15 holds the
// checkpoint lock until the last page is read, and so does our pinned copy.

// docDB is a database whose rows run over onto a page of their own. Each row
// carries its id at both ends, and touchDocs rewrites the second page only.
func docDB(t *testing.T) *gapDB {
	t.Helper()
	g := newGapDB(t, "")
	g.exec(`CREATE TABLE doc (id INTEGER PRIMARY KEY, body TEXT)`)
	g.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<600)
		INSERT INTO doc SELECT i, printf('%06d',i)||hex(zeroblob(2400))||printf('%06d:0',i) FROM n`)
	g.sync()
	if err := g.db.Checkpoint(t.Context(), litestream.CheckpointModePassive); err != nil {
		t.Fatal(err)
	}
	g.touchDocs("1", 1, 600)
	g.sync()
	return g
}

func (g *gapDB) touchDocs(end string, from, to int) {
	g.Helper()
	g.exec(`UPDATE doc SET body = substr(body, 1, length(body)-1) || ? WHERE id BETWEEN ? AND ?`, end, from, to)
}

// wantDocs restores the replica, to txid if it isn't 0, and wants every row
// whole and ending in end.
func (g *gapDB) wantDocs(txid ltx.TXID, end string) {
	g.Helper()
	out := filepath.Join(g.TempDir(), "restored.db")
	if ok, err := restoreFrom(context.Background(), lsfile.NewReplicaClient(g.replica), out, txid); err != nil || !ok {
		g.Fatalf("restore: %v, %v", ok, err)
	}
	if err := CheckDB(out); err != nil {
		g.Error(err)
	}
	db := openWakeApp(g.T, out)
	defer db.Close()
	var rows, others, old int
	if err := db.QueryRow(`SELECT count(*), sum(substr(body,1,6) <> substr(body,-8,6)), sum(substr(body,-1) <> ?) FROM doc`, end).Scan(&rows, &others, &old); err != nil {
		g.Fatal(err)
	}
	if rows != 600 || others != 0 || old != 0 {
		g.Errorf("%d rows, %d with another row's text, %d not ending in %q; want 600, none and none", rows, others, old, end)
	}
}

// restarts reports whether a checkpoint now restarts the WAL.
func (g *gapDB) restarts() bool {
	g.Helper()
	salt := walSalt(g.T, g.path)
	if err := g.db.Checkpoint(context.Background(), litestream.CheckpointModePassive); err != nil {
		g.Fatal(err)
	}
	return walSalt(g.T, g.path) != salt
}

// wantRestart waits for the encoder to let the checkpoint lock go.
func (g *gapDB) wantRestart(when string) {
	g.Helper()
	end := time.Now().Add(10 * time.Second)
	for range time.Tick(10 * time.Millisecond) {
		if g.restarts() {
			return
		} else if time.Now().After(end) {
			g.Fatalf("%s: no checkpoint restarts the WAL", when)
		}
	}
}

func TestSlowSnapshotIsWhole(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	g.db.Replica.Client = &midUpload{ReplicaClient: g.db.Replica.Client, meanwhile: func() {
		if g.restarts() {
			t.Error("a checkpoint restarted the WAL while the snapshot read it")
		}
		g.touchDocs("2", 1, 600)
		if err := g.db.Sync(context.Background()); err != nil {
			t.Error(err)
		}
	}}
	info, err := g.db.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	g.wantRestart("after the snapshot")
	g.sync()
	g.wantDocs(info.MaxTXID, "1")
	g.wantDocs(0, "2")
}

// midUpload calls meanwhile once a snapshot's upload has read its first bytes.
type midUpload struct {
	litestream.ReplicaClient
	meanwhile func()
	at        int64 // how far into the upload; 0 for its beginning
}

func (c *midUpload) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level == litestream.SnapshotLevel {
		r = io.MultiReader(io.LimitReader(r, max(c.at, 50)), &onRead{c.meanwhile}, r)
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}

type onRead struct{ do func() }

func (o *onRead) Read([]byte) (int, error) { o.do(); return 0, io.EOF }

// loseReadLock runs a checkpoint that can't take the read lock again.
func (g *gapDB) loseReadLock() {
	g.Helper()
	lost := errors.New("no read lock")
	g.hook = func(s string) error {
		if s == "pinned" {
			return lost
		}
		return nil
	}
	if err := g.db.Checkpoint(context.Background(), litestream.CheckpointModePassive); !errors.Is(err, lost) {
		g.Fatalf("checkpoint = %v", err)
	}
	g.hook = nil
}

// keepReading has another reader keep the WAL from being backfilled, so that a
// snapshot reads it.
func (g *gapDB) keepReading() {
	g.Helper()
	tx, err := g.connect("").Begin()
	if err != nil {
		g.Fatal(err)
	}
	g.Cleanup(func() { _ = tx.Rollback() })
	if err := tx.QueryRow(`SELECT count(*) FROM doc`).Scan(new(int)); err != nil {
		g.Fatal(err)
	}
}

// A snapshot is of one moment, the one its number names: what the app
// committed since the last sync is in it and has a number, and what it
// commits and backfills while the snapshot is read is not in it. Not even
// after a checkpoint that lost the read lock.
func TestSnapshotIsOfOneMoment(t *testing.T) {
	before := map[string]func(g *gapDB){
		"plain":          func(*gapDB) {},
		"lock lost":      (*gapDB).loseReadLock,
		"another reader": (*gapDB).keepReading,
	}
	for name, before := range before {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := docDB(t)
			before(g)
			g.touchDocs("2", 1, 600) // not synced
			ran := false
			other := g.connect("")
			g.hook = func(step string) error {
				switch step {
				case "snapshot copied":
					g.wantLocked(other)
				case "snapshot begun":
					g.touchDocs("3", 1, 300)
				}
				return nil
			}
			g.db.Replica.Client = &midUpload{ReplicaClient: g.db.Replica.Client, meanwhile: func() {
				ran = true
				g.touchDocs("3", 1, 600)
				g.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
			}}
			info, err := g.db.Snapshot(t.Context())
			if err != nil || !ran {
				t.Fatalf("snapshot: %v, app ran %v", err, ran)
			}
			g.wantDocs(info.MaxTXID, "2")
			g.sync()
			g.wantDocs(0, "3")
		})
	}
}

// At a wake the WAL may be all backfilled, and the first commit restarts it. That is when an instance that sleeps a lot takes its daily snapshot.
func TestSnapshotAtAWakeStandsTheFirstWrites(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	if err := g.db.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	g.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
	g.open()
	g.sync()
	salt := walSalt(t, g.path)
	g.db.Replica.Client = &midUpload{ReplicaClient: g.db.Replica.Client, meanwhile: func() {
		g.touchDocs("2", 1, 600)
		if walSalt(t, g.path) == salt {
			t.Error("the WAL was not restarted: the test proves nothing")
		}
	}}
	info, err := g.db.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	g.wantDocs(info.MaxTXID, "1")
	g.sync()
	g.wantDocs(0, "2")
}

// The locks rule out that the WAL restarts under a snapshot that reads it.
// Should it happen all the same, the snapshot must not become a backup.
func TestSnapshotFailsIfTheWALRestarted(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	g.keepReading()
	g.touchDocs("2", 1, 600)
	g.db.Replica.Client = &midUpload{ReplicaClient: g.db.Replica.Client, meanwhile: func() {
		f, err := os.OpenFile(g.path+"-wal", os.O_RDWR, 0)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		if _, err := f.WriteAt([]byte("restart!"), 16); err != nil { // the salts
			t.Error(err)
		}
	}}
	if _, err := g.db.Snapshot(t.Context()); err == nil || !strings.Contains(err.Error(), "wal restarted during snapshot") {
		t.Errorf("snapshot = %v, want it to say that the WAL restarted", err)
	}
	if files, _ := filepath.Glob(filepath.Join(g.replica, "ltx", "9", "*")); len(files) != 0 {
		t.Errorf("it was uploaded: %v", files)
	}
}

// Right after a start nothing has told litestream how far its position reaches
// in the WAL. A snapshot that needs the WAL has all of it even then.
func TestSnapshotAfterAStartReadsAllOfTheWAL(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	g.keepReading()
	g.touchDocs("2", 1, 600)
	g.sync()
	if err := g.db.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	g.open()
	g.sync()
	info, err := g.db.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	g.wantDocs(info.MaxTXID, "2")
}

// A WAL that can't be read as far as the snapshot reaches makes no backup.
func TestSnapshotFailsIfTheWALIsShort(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	g.keepReading()
	g.touchDocs("2", 1, 600)
	g.hook = func(step string) error {
		if step != "snapshot begun" {
			return nil
		}
		f, err := os.OpenFile(g.path+"-wal", os.O_RDWR, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteAt([]byte("damage"), litestream.WALHeaderSize+5*(litestream.WALFrameHeaderSize+4096)+100)
		return err
	}
	if _, err := g.db.Snapshot(t.Context()); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("snapshot = %v, want it to say that the WAL is short", err)
	}
}

// A frame that was damaged before the snapshot is the WAL's end to litestream,
// so the snapshot's position is the one before it. SQLite doesn't check a frame
// it wrote, and backfills it and all after it.
func TestSnapshotFailsIfTheWALWasNotCopiedWhole(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	f, err := os.OpenFile(g.path+"-wal", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := g.db.Checkpoint(t.Context(), litestream.CheckpointModePassive); err != nil {
		t.Fatal(err)
	}
	g.sync()
	pos, err := g.db.Pos()
	if err != nil {
		t.Fatal(err)
	}
	hdr, err := os.ReadFile(g.db.LTXPath(0, pos.TXID, pos.TXID))
	if err != nil {
		t.Fatal(err)
	}
	var last ltx.Header
	if err := last.UnmarshalBinary(hdr[:ltx.HeaderSize]); err != nil {
		t.Fatal(err)
	}
	g.touchDocs("2", 1, 600)
	// The checksum of the first frame that wasn't copied, and nothing else.
	if _, err := f.WriteAt([]byte("damaged!"), last.WALOffset+last.WALSize+16); err != nil {
		t.Fatal(err)
	}
	if info, err := g.db.Snapshot(t.Context()); err == nil {
		t.Errorf("a snapshot was made at %s", info.MaxTXID)
	} else if !strings.Contains(err.Error(), "is a frame damaged?") {
		t.Errorf("snapshot = %v, want it to say that the WAL was not copied whole", err)
	}
	if files, _ := filepath.Glob(filepath.Join(g.replica, "ltx", "9", "*.ltx")); len(files) != 0 {
		t.Errorf("%d snapshots, want none", len(files))
	}
	// The WAL has started again since, and the damaged one went with what was
	// never copied from it. Nothing else uses the database here, so a full
	// image follows.
	g.touch(1)
	g.sync()
	g.wantDocs(0, "2")
	g.wantWhole()
}

// A second snapshot moves the read lock under which the first one reads, so it
// waits for it.
func TestSnapshotsTakeTurns(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	second := make(chan error, 1)
	var uploads atomic.Int64
	g.db.Replica.Client = &midUpload{ReplicaClient: g.db.Replica.Client, meanwhile: func() {
		if uploads.Add(1) > 1 {
			return
		}
		g.touchDocs("2", 1, 600)
		go func() { _, err := g.db.Snapshot(t.Context()); second <- err }()
		<-time.After(500 * time.Millisecond)
		if uploads.Load() > 1 {
			t.Error("the second did not wait")
		}
	}}
	info, err := g.db.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	g.wantDocs(info.MaxTXID, "1")
	g.wantDocs(0, "2")
}

// A snapshot that comes after the database was closed must not open it again.
func TestNoSnapshotOfAClosedDatabase(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	if err := g.db.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := g.db.Snapshot(t.Context()); !errors.Is(err, litestream.ErrDBNotReady) {
		t.Errorf("snapshot = %v, want that it is not ready", err)
	}
	if _, _, err := g.db.SnapshotReader(t.Context()); !errors.Is(err, litestream.ErrDBNotReady) {
		t.Errorf("a start's or a stop's = %v, want that it is not ready", err)
	}
	if runtime.GOOS != "linux" {
		return // it reads /proc/self/fd
	}
	if n := openDescriptors(t, g.path+"-shm"); n != 1 { // the app's own
		t.Errorf("%d descriptors on the WAL index, want the app's", n)
	}
}

// A database file can be larger than the database in it, and a snapshot is as
// large as the database.
func TestSnapshotOfAFileWithRoomAtItsEnd(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	g.db.Replica.Client = &midUpload{ReplicaClient: g.db.Replica.Client, meanwhile: func() {}}
	g.hook = func(step string) error {
		if step != "snapshot copied" {
			return nil
		}
		fi, err := os.Stat(g.path)
		if err != nil {
			return err
		}
		return os.Truncate(g.path, fi.Size()+10*4096)
	}
	info, err := g.db.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "restored.db")
	if ok, err := restoreFrom(t.Context(), lsfile.NewReplicaClient(g.replica), out, info.MaxTXID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	var pages int64
	if err := g.app.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(out); err != nil || fi.Size() != pages*4096 {
		t.Errorf("restored %v bytes, %v; want %d", fi.Size(), err, pages*4096)
	}
}

// An app that holds the write lock for longer than litestream waits for it
// delays a snapshot, and does not fail it.
func TestSnapshotWaitsForALongWrite(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	tx, err := g.connect("").Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE t SET n = 1 WHERE id = 0`); err != nil {
		t.Fatal(err)
	}
	defer time.AfterFunc(1500*time.Millisecond, func() { _ = tx.Rollback() }).Stop()
	info, err := g.db.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	g.wantDocs(info.MaxTXID, "1")
}

// An upload that fails before it has read the snapshot must not keep every later
// checkpoint out.
func TestFailedSnapshotLetsCheckpointsGoOn(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	whole := g.db.Replica.Client
	refused := errors.New("refused")
	g.db.Replica.Client = &failSnapshots{ReplicaClient: whole, err: refused}
	if _, err := g.db.Snapshot(t.Context()); !errors.Is(err, refused) {
		t.Fatalf("snapshot = %v", err)
	}
	g.db.Replica.Client = whole
	g.wantRestart("after a failed upload")
}

// failSnapshots fails the first n snapshots, or all if n is 0, almost unread.
type failSnapshots struct {
	litestream.ReplicaClient
	err   error
	n     int32
	tried atomic.Int32
	done  chan struct{} // closed, where there is one, at the first that succeeds
}

func (c *failSnapshots) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level == litestream.SnapshotLevel {
		if tried := c.tried.Add(1); c.n == 0 || tried <= c.n {
			_, _ = io.ReadFull(r, make([]byte, 10)) // the rest is under way
			return nil, c.err
		} else if tried == c.n+1 && c.done != nil {
			defer close(c.done)
		}
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}

// hungSnapshots reads the first bytes and then waits, as an upload does whose
// connection hangs, until its context ends.
type hungSnapshots struct {
	litestream.ReplicaClient
	hung chan struct{}
}

func (c *hungSnapshots) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level != litestream.SnapshotLevel {
		return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
	}
	if _, err := io.ReadFull(r, make([]byte, 50)); err != nil {
		return nil, err
	}
	close(c.hung)
	<-ctx.Done()
	if _, err := io.Copy(io.Discard, r); err == nil {
		return nil, errors.New("a stopped snapshot ended as a whole one does")
	}
	return nil, ctx.Err()
}

// hang starts a snapshot whose upload hangs, and returns its result to come.
func (g *gapDB) hang() <-chan error {
	g.Helper()
	whole := g.db.Replica.Client
	c := &hungSnapshots{whole, make(chan struct{})}
	g.db.Replica.Client = c
	done := make(chan error, 1)
	go func() { _, err := g.db.Snapshot(g.Context()); done <- err }()
	select {
	case <-c.hung:
	case err := <-done:
		g.Fatalf("snapshot = %v before it hung", err)
	}
	g.db.Replica.Client = whole
	return done
}

func (g *gapDB) wantStopped(done <-chan error, why string) {
	g.Helper()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), why) || strings.Contains(err.Error(), "as a whole one does") {
			g.Errorf("snapshot = %v, want %q", err, why)
		}
	case <-time.After(20 * time.Second):
		g.Error("the snapshot still hangs")
	}
}

// A snapshot keeps checkpoints out, so one whose upload hangs must give way
// before the WAL fills the disk, and end, so that it is tried again.
func TestHungSnapshotGivesWayToALargeWAL(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	g.db.TruncatePageN = 2000
	done := g.hang()
	limit, most := int64(2000*4120), int64(0)
	for i := range 16 { // each logs over 600 pages of 4 KB
		g.touchDocs(string(rune('a'+i)), 1, 600)
		if err := g.db.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(g.path + "-wal")
		if err != nil {
			t.Fatal(err)
		}
		most = max(most, fi.Size())
	}
	g.wantStopped(done, "the wal grew too large")
	if most > 3*limit {
		t.Errorf("the WAL grew to %d bytes, want it under %d", most, 3*limit)
	}
	if err := g.db.Checkpoint(t.Context(), litestream.CheckpointModePassive); err != nil {
		t.Fatal(err)
	}
	g.sync()
	g.wantDocs(0, "p")
}

// After a snapshot that kept checkpoints out for long, the WAL file goes back
// to a normal size.
func TestLargeWALIsCutAfterASnapshot(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	done := g.hang()
	g.exec(`CREATE TABLE fill (b BLOB)`)
	g.exec(`INSERT INTO fill VALUES (zeroblob(70 << 20))`)
	g.exec(`DELETE FROM fill`)
	size := func() int64 {
		fi, err := os.Stat(g.path + "-wal")
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	if got := size(); got < 64<<20 {
		t.Fatalf("a WAL of %d bytes: the test proves nothing", got)
	}
	g.db.MinCheckpointPageN = 1000
	g.db.TruncatePageN = 10000
	g.sync()
	g.wantStopped(done, "the wal grew too large")
	g.db.TruncatePageN = 1 << 20
	for i := range 3 {
		g.touchDocs(string(rune('x'+i)), 1, 600)
		g.touchDocs(string(rune('p'+i)), 1, 600)
		g.sync()
	}
	if got := size(); got > 16<<20 {
		t.Errorf("the WAL file is still %d bytes", got)
	}
	g.wantDocs(0, "r")
}

// Closing the database ends a snapshot being read, whose encoder would read on
// in files that are closed.
func TestCloseEndsAHungSnapshot(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	done := g.hang()
	g.touchDocs("2", 1, 600)
	if err := g.db.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	g.wantStopped(done, "the database is closing")
	g.wantDocs(0, "2")
}

// Closing ends one that hasn't begun to read, too. The close waits for it.
func TestCloseEndsASnapshotThatBegins(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	closed := make(chan error, 1)
	var begun atomic.Bool
	g.hook = func(step string) error {
		switch step {
		case "snapshot copied":
			go func() { closed <- g.db.Close(context.Background()) }()
			<-time.After(300 * time.Millisecond)
		case "snapshot begun":
			begun.Store(true)
		}
		return nil
	}
	if _, err := g.db.Snapshot(t.Context()); err == nil || begun.Load() {
		t.Errorf("snapshot = %v, begun: %v", err, begun.Load())
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
}

// Close closes the files an encoder reads.
func TestCloseWaitsForAnEncoder(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	var ended atomic.Bool
	g.hook = func(step string) error {
		if step == "snapshot ended" {
			<-time.After(300 * time.Millisecond)
			ended.Store(true)
		}
		return nil
	}
	done := g.hang()
	if err := g.db.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !ended.Load() {
		t.Error("closed under a snapshot that is still read")
	}
	g.wantStopped(done, "the database is closing")
}

// The first write after a snapshot starts the WAL again, also after one that
// failed once it had backfilled the WAL. It is ours: the write fence takes an
// app's, before a copy of it, for a WAL that is lost.
func TestAFailedSnapshotStartsTheWALAgain(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	before, failed := walSalt(t, g.path), errors.New("failed late")
	g.hook = func(step string) error {
		if step == "snapshot begun" {
			return failed
		}
		return nil
	}
	if _, err := g.db.Snapshot(t.Context()); !errors.Is(err, failed) {
		t.Fatalf("snapshot = %v, want it to fail late", err)
	}
	after := walSalt(t, g.path)
	if after == before {
		t.Error("the WAL was not started again")
	}
	g.touch(1)
	if walSalt(t, g.path) != after {
		t.Error("the app's first write started the WAL again")
	}
}

// A snapshot that failed is tried again after an hour, not the next day, also
// where its error looks like a store that is closing.
func TestFailedSnapshotIsTriedAgain(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]error{
		"refused":  errors.New("refused"),
		"gave way": errors.Join(litestream.ErrSnapshotGaveWay, context.Canceled),
		"too slow": fmt.Errorf("upload: %w", context.DeadlineExceeded),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			failedSnapshotIsTriedAgain(t, refusal)
		})
	}
}

func failedSnapshotIsTriedAgain(t *testing.T, refusal error) {
	t.Helper()
	dir := t.TempDir()
	path, replica := filepath.Join(dir, "app.db"), filepath.Join(dir, "replica")
	seedDB(t, path)
	db := litestream.NewDB(path)
	client := &failSnapshots{ReplicaClient: lsfile.NewReplicaClient(replica), err: refusal, n: 2, done: make(chan struct{})}
	db.Replica = litestream.NewReplicaWithClient(db, client)
	store := litestream.NewStore([]*litestream.DB{db}, compactionLevels)
	quietStoreLogs(store, db)
	if store.SnapshotRetryInterval != time.Hour {
		t.Errorf("tried again after %v, want an hour", store.SnapshotRetryInterval)
	}
	store.SnapshotRetryInterval = 50 * time.Millisecond
	if err := store.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	select {
	case <-client.done:
	case <-time.After(20 * time.Second):
		t.Fatalf("no snapshot after %d tries", client.tried.Load())
	}
	if files, _ := filepath.Glob(filepath.Join(replica, "ltx", "9", "*.ltx")); len(files) != 1 {
		t.Errorf("%d snapshots, want one", len(files))
	}
}

// However long no snapshot succeeds, the newest one stays, and so does all
// that was written after it.
func TestTheNewestSnapshotIsKeptUntilTheNextOne(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	first, err := g.db.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	g.touchDocs("2", 1, 600)
	g.sync()
	if _, err := g.db.Compact(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	g.touchDocs("3", 1, 600)
	g.sync()
	// What the first snapshot holds is in no other file.
	for n := ltx.TXID(1); n <= first.MaxTXID; n++ {
		if err := os.Remove(filepath.Join(g.replica, "ltx", "0", ltx.FormatFilename(n, n))); err != nil {
			t.Fatal(err)
		}
	}
	month := time.Now().Add(-30 * 24 * time.Hour)
	files, err := filepath.Glob(filepath.Join(g.replica, "ltx", "*", "*.ltx"))
	if err != nil || len(files) < 3 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	for _, f := range files {
		if err := os.Chtimes(f, month, month); err != nil {
			t.Fatal(err)
		}
	}
	store := litestream.NewStore([]*litestream.DB{g.db}, compactionLevels)
	store.SnapshotRetention = SnapshotRetention
	for range 2 {
		if err := store.EnforceSnapshotRetention(t.Context(), g.db); err != nil {
			t.Fatal(err)
		}
	}
	g.wantDocs(first.MaxTXID, "1")
	g.wantDocs(0, "3")
}

// Nothing lets go of the read lock while a snapshot is read. If something did
// all the same, the pages may be other pages, and it is no backup.
func TestASnapshotWhoseReadLockMovedIsNotStored(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	g.db.Replica.Client = &midUpload{ReplicaClient: g.db.Replica.Client, meanwhile: func() {
		moved := reflect.ValueOf(g.db).Elem().FieldByName("snapshots").FieldByName("moved")
		(*atomic.Int64)(moved.Addr().UnsafePointer()).Add(1)
	}}
	if _, err := g.db.Snapshot(t.Context()); err == nil || !strings.Contains(err.Error(), "the read lock was let go") {
		t.Errorf("snapshot = %v, want it refused", err)
	}
	if files, _ := filepath.Glob(filepath.Join(g.replica, "ltx", "9", "*.ltx")); len(files) != 0 {
		t.Errorf("stored all the same: %v", files)
	}
}

// A row moves from a page that the snapshot hasn't read yet to one that it has,
// and a passive checkpoint copies both into the database file. No WAL has to
// begin again for that. The row is there once.
func TestARowThatMovesUnderASnapshotIsThereOnce(t *testing.T) {
	t.Parallel()
	for _, who := range []string{"litestream", "the app"} {
		t.Run(who+" checkpoints", func(t *testing.T) {
			t.Parallel()
			g := newGapDB(t, "")
			g.exec(`CREATE TABLE lo (id INTEGER PRIMARY KEY, v BLOB)`)
			g.exec(`CREATE TABLE fill (id INTEGER PRIMARY KEY, v BLOB)`)
			for range 60 {
				g.exec(`INSERT INTO fill (v) VALUES (randomblob(60000))`)
			}
			g.exec(`CREATE TABLE hi (id INTEGER PRIMARY KEY, v BLOB)`)
			g.exec(`INSERT INTO hi VALUES (7, 'the row')`)
			g.sync()
			// All of that in the database file, and none of it in the WAL.
			for range 3 {
				if err := g.db.Checkpoint(t.Context(), litestream.CheckpointModePassive); err != nil {
					t.Fatal(err)
				}
				g.touch(1)
				g.sync()
			}
			g.db.Replica.Client = &midUpload{ReplicaClient: g.db.Replica.Client, at: 2 << 20, meanwhile: func() {
				g.exec(`BEGIN; INSERT INTO lo SELECT * FROM hi; DELETE FROM hi; COMMIT`)
				if who == "the app" {
					g.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
				} else if err := errors.Join(g.db.Sync(t.Context()), g.db.Checkpoint(t.Context(), litestream.CheckpointModePassive)); err != nil {
					t.Error(err)
				}
			}}
			info, err := g.db.Snapshot(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			g.sync()
			for _, at := range []ltx.TXID{info.MaxTXID, 0} {
				p := filepath.Join(t.TempDir(), "r.db")
				if ok, err := restoreFrom(t.Context(), lsfile.NewReplicaClient(g.replica), p, at); err != nil || !ok {
					t.Fatal(ok, err)
				}
				db, err := sql.Open("sqlite", p)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				var n int
				if err := db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM lo) + (SELECT count(*) FROM hi)`).Scan(&n); err != nil || n != 1 {
					t.Errorf("restored to %v, the row is there %d times (%v)", at, n, err)
				}
			}
		})
	}
}
