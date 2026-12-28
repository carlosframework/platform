package lease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// A start that can't prove its copy, and the last one before a planned stop,
// store a snapshot of their own. They read it as they always have: the pages'
// places in the WAL first, the pages as fast as the upload takes them. So
// nothing of ours may let the WAL begin again meanwhile. A daily snapshot
// would, and it is due as soon as the store opens.

// nextBox stops g and opens its backup as the next box does, with commits that
// the backup hasn't got.
func (g *gapDB) nextBox() *gapDB {
	g.Helper()
	if err := g.db.Close(context.Background()); err != nil {
		g.Fatal(err)
	}
	p := filepath.Join(g.TempDir(), "app.db")
	if ok, err := restoreFrom(context.Background(), lsfile.NewReplicaClient(g.replica), p, 0); err != nil || !ok {
		g.Fatal(ok, err)
	}
	s := &gapDB{T: g.T, path: p, replica: g.replica}
	s.app = s.connect("busy_timeout(5000)")
	s.touch(2)
	s.open()
	s.db.ForceFullSync()
	gapDBs.Store(s.path, s)
	g.Cleanup(func() { gapDBs.Delete(s.path) })
	for i := 1; i < 30; i++ {
		s.touch(i)
	}
	return s
}

// slowSnapshot stores the first snapshot it gets with a pause after the first
// byte, and keeps a copy of it that nothing replaces.
type slowSnapshot struct {
	litestream.ReplicaClient
	copyTo    string
	meanwhile func()
	once      sync.Once
}

func (c *slowSnapshot) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (info *ltx.FileInfo, err error) {
	first := false
	if level == litestream.SnapshotLevel {
		c.once.Do(func() { first = true })
	}
	if !first {
		return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
	}
	p := filepath.Join(c.copyTo, "ltx", "9", ltx.FormatFilename(lo, hi))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	f, err := os.Create(p)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	paused := io.MultiReader(io.LimitReader(r, 1), &onRead{c.meanwhile}, r)
	return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, io.TeeReader(paused, f))
}

// wantCopy restores the kept copy by itself, and wants the rows that s's uploads
// give without any snapshot, up to the same number. sync uploads them.
func (c *slowSnapshot) wantCopy(s *gapDB, sync func(context.Context) error) {
	s.Helper()
	dir := s.TempDir()
	own, uploads := filepath.Join(dir, "own.db"), filepath.Join(dir, "uploads.db")
	if ok, err := restoreFrom(context.Background(), lsfile.NewReplicaClient(c.copyTo), own, 0); err != nil || !ok {
		s.Errorf("the snapshot does not restore: %v, %v", ok, err)
		return
	} else if err := CheckDB(own); err != nil {
		s.Errorf("the snapshot is of no one moment: %v", err)
		return
	}
	files, err := filepath.Glob(filepath.Join(c.copyTo, "ltx", "9", "*.ltx"))
	if err != nil || len(files) != 1 {
		s.Fatalf("%d kept copies, %v", len(files), err)
	}
	_, txid, err := ltx.ParseFilename(filepath.Base(files[0]))
	if err != nil {
		s.Fatal(err)
	}
	if err := sync(context.Background()); err != nil {
		s.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(dir, "ltx", "0"), os.DirFS(filepath.Join(s.replica, "ltx", "0"))); err != nil {
		s.Fatal(err)
	}
	if ok, err := restoreFrom(context.Background(), lsfile.NewReplicaClient(dir), uploads, txid); err != nil || !ok {
		s.Fatalf("the uploads to %s: %v, %v", txid, ok, err)
	}
	if got, want := s.sum(own), s.sum(uploads); got != want {
		s.Errorf("the snapshot is not what was uploaded to %s:\n got %s\nwant %s", txid, got, want)
	}
}

func TestAStartsAndAStopsSnapshotAreWholeBesideOurOwnWork(t *testing.T) {
	t.Parallel()
	for _, stop := range []bool{false, true} {
		for _, beside := range []string{"nothing", "a daily snapshot", "a checkpoint", "a daily snapshot and a checkpoint"} {
			for _, commits := range []int{0, 1, 30} {
				for _, open := range []bool{false, true} { // the app holds a write open until the pause
					if stop && (commits > 0 || open) {
						continue // its app is gone
					}
					what := "start"
					if stop {
						what = "stop"
					}
					t.Run(fmt.Sprintf("%s beside %s/%d commits/open write=%v", what, beside, commits, open), func(t *testing.T) {
						t.Parallel()
						besideOurOwnWork(t, stop, beside, commits, open)
					})
				}
			}
		}
	}
}

func besideOurOwnWork(t *testing.T, stop bool, beside string, commits int, open bool) {
	t.Helper()
	g := newGapDB(t, "")
	g.touch(1)
	g.sync()
	s := g.nextBox()
	daily := beside == "a daily snapshot" || beside == "a daily snapshot and a checkpoint"
	checkpoint := beside == "a checkpoint" || beside == "a daily snapshot and a checkpoint"
	if checkpoint {
		s.db.MinCheckpointPageN = 5
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	release := func() {}
	if stop {
		if err := startProtected(ctx, s.db, newestLocalL0(s.db), false, false); err != nil {
			t.Fatal(err)
		}
		for i := 1; i < 30; i++ {
			s.touch(i)
		}
		s.sync()
	} else {
		release = s.db.HoldSnapshots() // as Replicate does
	}
	var tx *sql.Tx
	if open {
		var err error
		if tx, err = s.connect("busy_timeout(5000)").BeginTx(ctx, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE t SET n = n + 1 WHERE id = 5`); err != nil {
			t.Fatal(err)
		}
	}
	dailyDone := make(chan error, 1)
	c := &slowSnapshot{ReplicaClient: s.db.Replica.Client, copyTo: t.TempDir()}
	c.meanwhile = func() {
		if daily {
			go func() { _, err := s.db.Snapshot(ctx); dailyDone <- err }()
			<-time.After(300 * time.Millisecond)
		}
		if checkpoint {
			// The app may hold the write lock, and then so may this wait for it.
			_, _ = s.app.ExecContext(ctx, `UPDATE t SET n = n + 1 WHERE id = 3`)
			for range 3 {
				_ = s.db.Sync(ctx)
			}
		}
		if tx != nil {
			if err := tx.Commit(); err != nil {
				t.Error(err)
			}
		}
		for i := range commits {
			s.touch(40 + i)
		}
	}
	s.db.Replica.Client = c
	var err error
	if stop {
		_, _, err = writeSnapshot(ctx, s.db)
	} else {
		err = startProtected(ctx, s.db, newestLocalL0(s.db), false, false)
	}
	release()
	if err != nil {
		t.Fatal(err)
	}
	c.wantCopy(s, s.db.SyncAndWait)
	s.sync()
	s.wantWhole()
	if daily {
		if err := <-dailyDone; err != nil {
			t.Errorf("the daily snapshot: %v", err)
		}
		s.sync()
		s.wantWhole()
	}
}

// The reader itself, with everything that can have come just before it.
func TestTheOldReadersSnapshotIsOfOneMoment(t *testing.T) {
	t.Parallel()
	for _, before := range []string{"nothing", "a daily one during it", "a daily one", "a daily one that owes its row", "our checkpoint during it",
		"the app's checkpoint", "the app's truncate", "the app's checkpoint after the sync"} {
		for _, commits := range []int{0, 1, 20} {
			t.Run(fmt.Sprintf("%s/%d commits", before, commits), func(t *testing.T) {
				t.Parallel()
				oldReader(t, before, commits)
			})
		}
	}
}

func oldReader(t *testing.T, before string, commits int) {
	t.Helper()
	g := newGapDB(t, "")
	g.touch(1)
	g.sync()
	s := g.nextBox()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	snapshot := func() {
		if _, err := s.db.Snapshot(ctx); err != nil {
			t.Error(err)
		}
	}
	switch before {
	case "the app's checkpoint":
		s.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
	case "the app's truncate":
		s.exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	if err := firstSync(ctx, s.db, false); err != nil {
		t.Fatal(err)
	}
	owed := false
	switch before {
	case "the app's checkpoint after the sync":
		s.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
	case "a daily one":
		snapshot()
	case "a daily one that owes its row":
		owed = true
		hold := s.connect("busy_timeout(5000)")
		took := make(chan error, 1)
		s.hook = func(step string) error {
			if step != "snapshot begun" {
				return nil
			}
			s.hook = nil
			go func() {
				tx, err := hold.BeginTx(ctx, nil)
				if err == nil {
					_, err = tx.ExecContext(ctx, `UPDATE t SET n = n WHERE id = 50`)
				}
				took <- err
				<-time.After(2500 * time.Millisecond)
				if err == nil {
					_ = tx.Rollback()
				}
			}()
			return <-took
		}
		snapshot()
	}
	pos, r, err := s.db.SnapshotReader(ctx)
	if owed && err != nil {
		// The app still keeps the row out. No start gets here: the daily one is
		// held back from before the store opens.
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	c := &slowSnapshot{ReplicaClient: s.db.Replica.Client, copyTo: t.TempDir()}
	during := make(chan struct{})
	c.meanwhile = func() {
		if before == "a daily one during it" {
			go func() { snapshot(); close(during) }()
			<-time.After(1500 * time.Millisecond)
		}
		if before == "our checkpoint during it" {
			// It waits for the reader, so it can't be waited for here.
			go func() { _ = s.db.Checkpoint(ctx, litestream.CheckpointModePassive) }()
			<-time.After(300 * time.Millisecond)
		}
		for i := range commits {
			s.touch(40 + i)
		}
	}
	_, err = c.WriteLTXFile(ctx, litestream.SnapshotLevel, 1, pos.TXID, r)
	if before == "the app's checkpoint" && commits > 0 {
		// The app had put its whole log into the database file, so our read
		// lock is on that alone, and its commits start the log again under the
		// reader. What was read can be of no one moment: it must not be kept.
		if !errors.Is(err, litestream.ErrWALChanged) {
			t.Fatalf("a snapshot whose log began again: %v", err)
		}
		if have, err := s.db.Replica.MaxLTXFileInfo(ctx, litestream.SnapshotLevel); err != nil || have.MaxTXID >= pos.TXID {
			t.Fatalf("it is in the replica: 1-%s, %v", have.MaxTXID, err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	c.wantCopy(s, s.db.SyncAndWait)
	if before == "a daily one during it" {
		<-during
	}
}

// The app puts its whole log into the database file just before a start's first
// sync, and its commits start the log again while the start's snapshot is read
// (#2144). The start drops that one and stores another, which is whole; and an
// upload that fails for any other reason still fails the start.
func TestAStartReadsItsSnapshotAgainWhenTheLogBeginsAgain(t *testing.T) {
	t.Parallel()
	for _, commits := range []int{1, 20} {
		for _, fenced := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d commits/fenced=%v", commits, fenced), func(t *testing.T) {
				t.Parallel()
				g := newGapDB(t, "")
				g.touch(1)
				g.sync()
				s := g.nextBox()
				ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
				defer cancel()
				release := s.db.HoldSnapshots() // as Replicate does
				defer release()
				s.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
				tries := &everySnapshot{ReplicaClient: s.db.Replica.Client, dir: t.TempDir(), meanwhile: func(int) {
					for i := range commits {
						s.touch(40 + i)
					}
				}}
				s.db.Replica.Client = tries
				if err := startProtected(ctx, s.db, newestLocalL0(s.db), false, fenced); err != nil {
					t.Fatal(err)
				}
				if at := s.db.Replica.Pos(); fenced && at.TXID < tries.last {
					t.Fatalf("a fenced start did not wait for its upload to %s: %s", tries.last, at.TXID)
				}
				if tries.n != 2 {
					t.Fatalf("%d snapshots read, want the one that was dropped and one more", tries.n)
				}
				release()
				kept := &slowSnapshot{copyTo: filepath.Join(tries.dir, "2")}
				kept.wantCopy(s, s.db.SyncAndWait)
				s.sync()
				s.wantWhole()
			})
		}
	}
}

// What the app does between the copy of its log and the reading of the pages
// isn't in the snapshot: it is of its own position, and no later one. Nor is it
// where a checkpoint of ours left no read lock, and the app's own could put
// anything in the database file; or where the log that began again is shorter
// than the last one.
func TestASnapshotReadersPositionIsWhatItHolds(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"as it is", "no read lock", "a log that is cut"} {
		for _, commits := range []int{1, 20} {
			t.Run(fmt.Sprintf("%s/%d commits", state, commits), func(t *testing.T) {
				t.Parallel()
				g := newGapDB(t, "")
				g.touch(1)
				g.sync()
				s := g.nextBox()
				ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
				defer cancel()
				if state == "a log that is cut" {
					s.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
				}
				if err := firstSync(ctx, s.db, false); err != nil {
					t.Fatal(err)
				}
				if state == "no read lock" {
					lost := errors.New("no read lock")
					s.hook = func(step string) error {
						if step == "pinned" {
							return lost
						}
						return nil
					}
					if err := s.db.Checkpoint(ctx, litestream.CheckpointModePassive); !errors.Is(err, lost) {
						t.Fatalf("checkpoint = %v", err)
					}
					s.touch(41) // so that the next lock is on a frame
				}
				write := func(checkpoint bool) {
					if state == "a log that is cut" {
						s.exec(`PRAGMA journal_size_limit = 0`)
					}
					for i := range commits {
						s.touch(40 + i)
					}
					s.exec(`DELETE FROM t WHERE id = 7`)
					if checkpoint {
						s.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
					}
				}
				begun := false
				s.hook = func(step string) error {
					if step == "reader begun" {
						begun = true
						if state != "a log that is cut" {
							write(true)
						}
					}
					return nil
				}
				pos, r, err := s.db.SnapshotReader(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if !begun {
					t.Fatal("the reader has no such step")
				}
				size := func() int64 {
					fi, err := os.Stat(s.path + "-wal")
					if err != nil {
						t.Fatal(err)
					}
					return fi.Size()
				}
				before := size()
				c := &slowSnapshot{ReplicaClient: s.db.Replica.Client, copyTo: t.TempDir(), meanwhile: func() { write(state != "a log that is cut") }}
				_, err = c.WriteLTXFile(ctx, litestream.SnapshotLevel, 1, pos.TXID, r)
				if state == "a log that is cut" {
					if after := size(); commits == 1 && after >= before {
						t.Fatalf("case not reached: the log had %d bytes and has %d", before, after)
					}
					if !errors.Is(err, litestream.ErrWALChanged) {
						t.Fatalf("a snapshot whose log began again: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				s.hook = nil
				c.wantCopy(s, s.db.SyncAndWait)
			})
		}
	}
}

// A second snapshot that fails for another reason fails the start, whatever
// older one the replica holds.
func TestAStartsSecondSnapshotMustBeStored(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"upload", "read"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			g := newGapDB(t, "")
			g.touch(1)
			g.sync()
			if _, err := g.db.Snapshot(t.Context()); err != nil {
				t.Fatal(err)
			}
			s := g.nextBox()
			defer s.db.HoldSnapshots()()
			s.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
			out := errors.New("the second one fails")
			readers := 0
			s.hook = func(step string) error {
				if step == "reader begun" {
					if readers++; readers == 2 && kind == "read" {
						return out
					}
				}
				return nil
			}
			s.db.Replica.Client = &everySnapshot{ReplicaClient: s.db.Replica.Client, dir: t.TempDir(), meanwhile: func(int) { s.touch(40) },
				refuse: func(n int) error {
					if n == 2 && kind == "upload" {
						return out
					}
					return nil
				}}
			if err := startProtected(t.Context(), s.db, newestLocalL0(s.db), false, true); !errors.Is(err, out) {
				t.Fatalf("start = %v, want the failure", err)
			}
		})
	}
}

// restartsUnder is a start whose app put its whole log into the database file
// before it, and begins the log again with write under the first snapshot.
func restartsUnder(t *testing.T, write func(s *gapDB)) (*gapDB, *everySnapshot) {
	t.Helper()
	g := newGapDB(t, "")
	g.exec(`CREATE TABLE big (id INTEGER PRIMARY KEY, b BLOB)`)
	g.exec(`WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 400) INSERT INTO big SELECT i, randomblob(3000) FROM c`)
	g.sync()
	s := g.nextBox()
	t.Cleanup(s.db.HoldSnapshots())
	s.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
	c := &everySnapshot{ReplicaClient: s.db.Replica.Client, dir: t.TempDir(), meanwhile: func(n int) {
		if n == 1 {
			write(s)
		}
	}}
	s.db.Replica.Client = c
	return s, c
}

// An app's write that is cancelled begins the log again too, and nothing in it
// is ever copied: the start's snapshot is of the position before it.
func TestACancelledWriteUnderAStartsSnapshot(t *testing.T) {
	t.Parallel()
	s, c := restartsUnder(t, func(s *gapDB) {
		tx, err := s.connect("cache_size(10) cache_spill(1)").BeginTx(t.Context(), nil)
		if err == nil {
			_, err = tx.ExecContext(t.Context(), `UPDATE big SET b = randomblob(3000)`)
			err = errors.Join(err, tx.Rollback())
		}
		if err != nil {
			t.Error(err)
		}
	})
	if err := startProtected(t.Context(), s.db, newestLocalL0(s.db), false, true); err != nil {
		t.Fatal(err)
	}
	if c.n != 2 {
		t.Fatalf("case not reached: %d snapshots", c.n)
	}
	kept := &slowSnapshot{copyTo: filepath.Join(c.dir, "2")}
	kept.wantCopy(s, s.db.SyncAndWait)
	s.wantWhole()
}

// uploadGate holds each upload to level 0 past the TXID after.
type uploadGate struct {
	litestream.ReplicaClient
	after   ltx.TXID
	reached chan struct{} // closed at the first one held
	once    sync.Once
	open    chan struct{}
}

func (c *uploadGate) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level == 0 && hi > c.after {
		c.once.Do(func() { close(c.reached) })
		select {
		case <-c.open:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
}

// A fenced start waits for the upload to the position of the snapshot it kept,
// not of the one that was dropped.
func TestAFencedStartWaitsForItsLastSnapshotsUpload(t *testing.T) {
	t.Parallel()
	gate := &uploadGate{reached: make(chan struct{}), open: make(chan struct{})}
	s, c := restartsUnder(t, func(s *gapDB) {
		pos, err := s.db.Pos()
		if err != nil {
			t.Error(err)
		}
		s.sync() // all there is before the log begins again
		gate.after = pos.TXID
		s.touch(40)
	})
	gate.ReplicaClient, c.ReplicaClient = c.ReplicaClient, gate
	gate.after = 1 << 40
	done := make(chan error, 1)
	go func() { done <- startProtected(t.Context(), s.db, newestLocalL0(s.db), false, true) }()
	select {
	case <-gate.reached:
	case err := <-done:
		t.Fatalf("the start did not wait for its own upload: %v", err)
	}
	select {
	case err := <-done:
		t.Fatalf("the start went on without its upload: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(gate.open)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if at := s.db.Replica.Pos(); at.TXID < c.last || c.last <= gate.after {
		t.Fatalf("uploaded to %s, the snapshot is of %s, the dropped one of %s", at.TXID, c.last, gate.after)
	}
}

// The log begins again, and shorter, while the reader's own copy of it is at
// work: that is a snapshot to read again, not a failure.
func TestALogCutUnderTheReadersCopyIsReadAgain(t *testing.T) {
	t.Parallel()
	s, c := restartsUnder(t, func(*gapDB) {})
	s.exec(`PRAGMA journal_size_limit = 0`)
	if err := firstSync(t.Context(), s.db, false); err != nil {
		t.Fatal(err)
	}
	cut := false
	s.hook = func(step string) error {
		if step == "wal size read" && !cut {
			cut = true
			s.touch(40)
		}
		return nil
	}
	if _, _, err := writeSnapshot(t.Context(), s.db); !cut || !errors.Is(err, litestream.ErrWALChanged) || !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("cut %v: %v", cut, err)
	}
	if _, _, err := writeSnapshot(t.Context(), s.db); err != nil || c.n != 1 {
		t.Fatalf("read again: %v, %d stored", err, c.n)
	}
	s.sync()
	s.wantWhole()
}

// hungListing is a store that never answers a listing of one level.
type hungListing struct {
	litestream.ReplicaClient
	level int
	began chan struct{}
}

func (c *hungListing) LTXFiles(ctx context.Context, level int, seek ltx.TXID, meta bool) (ltx.FileIterator, error) {
	if level == c.level {
		close(c.began)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.ReplicaClient.LTXFiles(ctx, level, seek, meta)
}

// A listing of the store that hangs, as a compaction's can, holds up no copy of
// the log, and so no start.
func TestAListingThatHangsHoldsUpNoCopy(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	g.touch(1)
	g.sync()
	c := &hungListing{ReplicaClient: g.db.Replica.Client, level: 3, began: make(chan struct{})}
	g.db.Replica.Client = c
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	listed := make(chan error, 1)
	go func() { _, err := g.db.MaxLTXFileInfo(ctx, 3); listed <- err }()
	<-c.began
	g.touch(2)
	copied := make(chan error, 1)
	go func() { copied <- g.db.Sync(t.Context()) }()
	select {
	case err := <-copied:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the copy waits for the listing")
	}
	stop()
	if err := <-listed; !errors.Is(err, context.Canceled) {
		t.Fatalf("the listing: %v", err)
	}
}

// A copy of the log ends with its context.
func TestACopyOfTheLogEndsWithItsContext(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	g.touch(1)
	g.sync()
	g.touch(2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g.hook = func(step string) error {
		if step == "mapped" {
			cancel()
		}
		return nil
	}
	if err := g.db.Sync(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("sync = %v", err)
	}
	g.hook = nil
	g.sync()
	g.wantWhole()
}

// everySnapshot pauses each snapshot after its first byte, and keeps a copy of
// the nth under dir/n.
type everySnapshot struct {
	litestream.ReplicaClient
	dir       string
	n         int
	meanwhile func(n int)
	refuse    func(n int) error // nil: none is refused
	last      ltx.TXID          // the newest one's
}

func (c *everySnapshot) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level != litestream.SnapshotLevel {
		return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
	}
	c.n++
	c.last = hi
	n := c.n
	if c.refuse != nil {
		if err := c.refuse(n); err != nil {
			return nil, err
		}
	}
	one := &slowSnapshot{ReplicaClient: c.ReplicaClient, copyTo: filepath.Join(c.dir, fmt.Sprint(n)), meanwhile: func() { c.meanwhile(n) }}
	return one.WriteLTXFile(ctx, level, lo, hi, r)
}

// hungSnapshot is a store that never takes a snapshot.
type hungSnapshot struct {
	litestream.ReplicaClient
	free atomic.Bool
}

func (c *hungSnapshot) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level != litestream.SnapshotLevel || c.free.Load() {
		return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// What a start holds back is let go with it, also where its upload hangs and it
// fails. The WAL can be cut again then, and the daily snapshot is stored.
func TestAStartsHoldEndsWithIt(t *testing.T) {
	old := gapSnapshotTimeout
	gapSnapshotTimeout = 2 * time.Second
	t.Cleanup(func() { gapSnapshotTimeout = old })
	g := newGapDB(t, "")
	g.touch(1)
	g.sync()
	s := g.nextBox()
	c := &hungSnapshot{ReplicaClient: s.db.Replica.Client}
	s.db.Replica.Client = c
	release := s.db.HoldSnapshots()
	if err := startProtected(t.Context(), s.db, newestLocalL0(s.db), false, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("start = %v, want it to end with its budget", err)
	}
	release()
	c.free.Store(true)
	for i := range 20 {
		s.touch(i)
	}
	if err := s.db.Checkpoint(t.Context(), litestream.CheckpointModeTruncate); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Snapshot(t.Context()); err != nil {
		t.Error(err)
	}
	s.sync()
	s.wantWhole()
}

// An app that keeps one write open does not hold up the start.
func TestAnOpenWriteDoesNotHoldUpAStart(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	g.touch(1)
	g.sync()
	s := g.nextBox()
	tx, err := s.connect("busy_timeout(5000)").BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(t.Context(), `UPDATE t SET n = n + 1 WHERE id = 5`); err != nil {
		t.Fatal(err)
	}
	release := s.db.HoldSnapshots()
	ctx, stop := context.WithCancel(t.Context())
	var daily sync.WaitGroup
	daily.Go(func() {
		for ctx.Err() == nil { // due the whole time
			_, _ = s.db.Snapshot(ctx)
			<-time.After(time.Millisecond)
		}
	})
	if err := startProtected(t.Context(), s.db, newestLocalL0(s.db), false, false); err != nil {
		t.Error(err)
	}
	stop()
	release()
	daily.Wait()
}

// The same through the call that every start makes: the store it opens has a
// daily snapshot due at once. Which of the two gets the database first after the
// first sync is chance, so it is tried five times: without the hold, most starts
// fail alone.
func TestTheDailySnapshotWaitsForAStart(t *testing.T) {
	for i := range 5 {
		t.Run(fmt.Sprint(i+1), theDailySnapshotWaits)
	}
}

func theDailySnapshotWaits(t *testing.T) {
	g := newGapDB(t, "")
	g.touch(1)
	g.sync()
	s := g.nextBox()
	if err := s.db.Close(t.Context()); err != nil { // Replicate opens its own
		t.Fatal(err)
	}
	c := &slowSnapshot{ReplicaClient: lsfile.NewReplicaClient(s.replica), copyTo: t.TempDir()}
	var began, starting atomic.Bool
	starting.Store(true)
	first := make(chan struct{})
	var synced sync.Once
	s.hook = func(step string) error {
		if step == "mapped" { // the start's first sync: the daily one queues behind it
			synced.Do(func() { <-time.After(300 * time.Millisecond) })
		}
		if step == "snapshot backfilled" && !began.Swap(true) {
			if starting.Load() {
				t.Error("a daily snapshot began while the start stored its own")
			}
			close(first)
		}
		return nil
	}
	c.meanwhile = func() {
		<-time.After(1200 * time.Millisecond) // the daily one asks each second
		for i := range 30 {
			s.touch(40 + i)
		}
	}
	useContinuityDir(t)
	h := (&gapRig{t: t, backend: &lockStore{}, path: s.path, replica: s.replica}).held(c)
	r, err := h.Replicate(t.Context(), s.path, 0)
	starting.Store(false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	c.wantCopy(s, r.SyncAndWait)
	select {
	case <-first:
	case <-time.After(10 * time.Second):
		t.Error("no daily snapshot after the start")
	}
	if err := r.SyncAndWait(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.wantWhole()
}

// The daily snapshot waits as long as a start holds it back: only a busy
// database uses up its tries. A start whose first upload is slow would
// otherwise put the snapshot off by an hour, and an instance that sleeps
// before then every day would never get one (#2144). The hold here outlasts
// the tries many times over.
func TestAStartsHoldUsesUpNoTriesOfTheDailySnapshot(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	g.touch(1)
	g.sync()
	g.db.BusyTimeout = time.Millisecond // between two tries
	release := g.db.HoldSnapshots()
	defer release()
	time.AfterFunc(time.Second, release)
	info, err := g.db.Snapshot(t.Context())
	if err != nil {
		t.Fatalf("the daily snapshot gave up on a start's hold: %v", err)
	}
	if info.MinTXID != 1 {
		t.Fatalf("snapshot %d-%d, want one from 1", info.MinTXID, info.MaxTXID)
	}
}

// A hold that never ends does not outlive the snapshot's own context.
func TestAHeldDailySnapshotEndsWithItsContext(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	g.touch(1)
	g.sync()
	g.db.BusyTimeout = time.Millisecond
	defer g.db.HoldSnapshots()()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := g.db.Snapshot(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held snapshot = %v, want its context's end", err)
	}
}
