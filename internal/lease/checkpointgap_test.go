package lease

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// The checkpoint gap (#2140). litestream copies the WAL, lets go of its read
// lock, checkpoints, and takes the lock again. A commit that landed in
// between was backfilled with the rest, the WAL restarted over it, and the
// pinned 0.5.14 took that for a clean restart: the commit's pages were in the
// database and in no LTX file, until something rewrote them or the next daily
// snapshot. A random-update stress lost 4 of 24,960 commits that way.
//
// Here the app commits, checkpoints and cuts the WAL at every step of
// litestream's own checkpoint, and the replica must restore to the live rows.

// gapDBs are the open ones by path, for litestream's process-wide hooks.
var gapDBs sync.Map

func init() {
	litestream.StepHook = func(path, step string) error {
		if g, ok := gapDBs.Load(path); ok && g.(*gapDB).hook != nil {
			return g.(*gapDB).hook(step)
		}
		return nil
	}
}

// gapDB is an app's database with a litestream on it, synced once.
type gapDB struct {
	*testing.T
	path, replica string
	app           *sql.DB
	db            *litestream.DB
	hook          func(step string) error
	monitor       time.Duration // open runs litestream's monitor this often, never if 0
}

func newGapDB(t *testing.T, pragmas string) *gapDB {
	t.Helper()
	dir := t.TempDir()
	g := &gapDB{T: t, path: filepath.Join(dir, "app.db"), replica: filepath.Join(dir, "replica")}
	g.app = g.connect("busy_timeout(5000)" + pragmas)
	g.exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, n INTEGER, v BLOB)`)
	g.exec(`WITH RECURSIVE c(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM c WHERE i < 99) INSERT INTO t SELECT i, 0, randomblob(3000) FROM c`)
	g.open()
	g.sync()
	gapDBs.Store(g.path, g)
	t.Cleanup(func() { gapDBs.Delete(g.path) })
	return g
}

func (g *gapDB) open() {
	g.Helper()
	g.db = litestream.NewDB(g.path)
	g.db.MonitorInterval, g.db.CheckpointInterval, g.db.MinCheckpointPageN = g.monitor, 0, 1<<20
	g.db.Replica = litestream.NewReplicaWithClient(g.db, lsfile.NewReplicaClient(g.replica))
	g.db.Replica.MonitorEnabled = false
	if err := g.db.Open(); err != nil {
		g.Fatal(err)
	}
	db := g.db
	g.Cleanup(func() { _ = db.Close(context.Background()) })
}

// wantLocked tries to commit on other, which does not wait.
func (g *gapDB) wantLocked(other *sql.DB) {
	g.Helper()
	if _, err := other.Exec(`UPDATE t SET n = 99 WHERE id = 5`); err == nil {
		g.Error("a commit landed while the WAL was not pinned")
	} else if !strings.Contains(err.Error(), "SQLITE_BUSY") {
		g.Errorf("a commit = %v, want SQLITE_BUSY", err)
	}
}

// images counts the full images after the first sync's.
func (g *gapDB) images() (n int) {
	g.Helper()
	files, err := filepath.Glob(filepath.Join(g.replica, "ltx", "0", "*.ltx"))
	if err != nil || len(files) == 0 {
		g.Fatalf("%d L0 files, %v", len(files), err)
	}
	for _, name := range files[1:] {
		f, err := os.Open(name)
		if err != nil {
			g.Fatal(err)
		}
		pages, commit, err := ltxPages(f)
		f.Close()
		if err != nil {
			g.Fatal(err)
		}
		if pages == commit {
			n++
		}
	}
	return n
}

func (g *gapDB) connect(pragmas string) *sql.DB {
	g.Helper()
	dsn := "file:" + g.path + "?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)&_pragma=synchronous(OFF)"
	for _, p := range strings.Fields(pragmas) {
		dsn += "&_pragma=" + p
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		g.Fatal(err)
	}
	g.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	return db
}

func (g *gapDB) exec(q string, args ...any) {
	g.Helper()
	if _, err := g.app.Exec(q, args...); err != nil {
		g.Fatalf("%s: %v", q, err)
	}
}

// touch commits a change to one row, which rewrites that row's page alone.
func (g *gapDB) touch(id int) {
	g.Helper()
	g.exec(`UPDATE t SET n = n + 1 WHERE id = ?`, id)
}

func (g *gapDB) sync() {
	g.Helper()
	if err := g.db.SyncAndWait(context.Background()); err != nil {
		g.Fatal(err)
	}
}

func (g *gapDB) sum(path string) string {
	g.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		g.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, n, v FROM t ORDER BY id`)
	if err != nil {
		g.Fatal(err)
	}
	defer rows.Close()
	h := sha256.New()
	var counts []string
	for rows.Next() {
		var id, n int
		var v []byte
		if err := rows.Scan(&id, &n, &v); err != nil {
			g.Fatal(err)
		}
		h.Write(v)
		if n != 0 {
			counts = append(counts, fmt.Sprintf("%d:%d", id, n))
		}
	}
	if err := rows.Err(); err != nil {
		g.Fatal(err)
	}
	return fmt.Sprintf("%s %x", strings.Join(counts, " "), h.Sum(nil)[:6])
}

// wantWhole restores the replica and compares it with the live database.
func (g *gapDB) wantWhole() {
	g.Helper()
	out := filepath.Join(g.TempDir(), "restored.db")
	if ok, err := restoreFrom(context.Background(), lsfile.NewReplicaClient(g.replica), out, 0); err != nil || !ok {
		g.Fatalf("restore: %v, %v", ok, err)
	}
	if err := CheckDB(out); err != nil {
		g.Fatal(err)
	}
	if got, want := g.sum(out), g.sum(g.path); got != want {
		g.Errorf("the copy differs from the database:\n got %s\nwant %s", got, want)
	}
}

// The steps of a checkpoint a commit can land after. Nothing can commit
// after the fifth, "released".
var gapSteps = []string{"copied", "renewed", "backfilled", "unlocked"}

var gapModes = []string{litestream.CheckpointModePassive, litestream.CheckpointModeRestart, litestream.CheckpointModeTruncate}

func TestCommitDuringACheckpointIsCopied(t *testing.T) {
	apps := map[string]func(g *gapDB){
		"commits": func(g *gapDB) { g.touch(50); g.touch(60) },
		// Two restarts, if anything lets them: the second would overwrite
		// what the first one left to see.
		"commits and checkpoints": func(g *gapDB) {
			for id := 50; id < 54; id++ {
				g.touch(id)
				g.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
			}
		},
		"commits and truncates": func(g *gapDB) {
			g.touch(50)
			g.exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
			g.touch(51)
		},
	}
	for _, mode := range gapModes {
		for _, step := range gapSteps {
			for name, app := range apps {
				for _, limit := range []string{"", " journal_size_limit(0)"} {
					if limit != "" && name != "commits" {
						continue
					}
					t.Run(mode+"/"+step+"/"+name+limit, func(t *testing.T) {
						t.Parallel()
						g := newGapDB(t, limit)
						g.exec(`PRAGMA busy_timeout = 50`)
						for id := range 20 {
							g.touch(id)
						}
						ran := false
						g.hook = func(s string) error {
							if s == step {
								ran = true
								app(g)
							}
							return nil
						}
						salt := walSalt(t, g.path)
						if err := g.db.Checkpoint(context.Background(), mode); err != nil {
							t.Fatal(err)
						}
						g.hook = nil
						if !ran {
							t.Fatalf("the checkpoint has no step %q", step)
						}
						if walSalt(t, g.path) == salt {
							t.Fatal("the checkpoint did not restart the WAL: the test proves nothing")
						}
						g.touch(90)
						g.sync()
						g.wantWhole()
						// A full image uploads the whole database, and a
						// checkpoint comes every 1,000 pages.
						if n := g.images(); n != 0 {
							t.Errorf("%d full images, want none", n)
						}
					})
				}
			}
		}
	}
}

// Between the last copy and the new read lock nothing can commit.
func TestNothingCommitsWhileACheckpointIsUnpinned(t *testing.T) {
	for _, mode := range gapModes {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			g := newGapDB(t, "")
			g.touch(1)
			other := g.connect("busy_timeout(0)")
			ran := false
			g.hook = func(s string) error {
				if s != "released" {
					return nil
				}
				ran = true
				g.wantLocked(other)
				return nil
			}
			if err := g.db.Checkpoint(context.Background(), mode); err != nil {
				t.Fatal(err)
			}
			if !ran {
				t.Fatal("the checkpoint never let its read lock go: the test proves nothing")
			}
			g.sync()
			g.wantWhole()
		})
	}
}

// A checkpoint cut off at any step still leaves the WAL pinned, whatever the
// app does to it before the next sync.
func TestCheckpointCutOffLosesNothing(t *testing.T) {
	for _, mode := range gapModes {
		for _, step := range append([]string{"released"}, gapSteps...) {
			t.Run(mode+"/"+step, func(t *testing.T) {
				t.Parallel()
				g := newGapDB(t, "")
				g.exec(`PRAGMA busy_timeout = 50`)
				for id := range 20 {
					g.touch(id)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				other := g.connect("busy_timeout(0)")
				g.hook = func(s string) error {
					if s != step {
						return nil
					}
					cancel()
					if s != "released" {
						g.touch(40)
						return nil
					}
					<-time.After(50 * time.Millisecond) // for anything that ends with ctx
					g.wantLocked(other)
					return nil
				}
				if err := g.db.Checkpoint(ctx, mode); err == nil {
					t.Fatal("the checkpoint was not cut off")
				}
				g.hook = nil
				for id := 50; id < 80; id++ {
					g.touch(id)
					g.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
				}
				g.sync()
				g.wantWhole()
				if n := g.images(); n != 0 {
					t.Errorf("%d full images, want none", n)
				}
			})
		}
	}
}

// What the app does while no litestream runs is in no LTX file, and a WAL
// restarted over it shows nothing of it: the next litestream takes a full
// image, even with nobody to tell it to.
func TestReopenAfterUnseenRestartsLosesNothing(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	for id := range 20 {
		g.touch(id)
	}
	g.sync()
	if err := g.db.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	for id := 50; id < 53; id++ {
		g.touch(id)
		g.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
	}
	g.open()
	g.sync()
	g.wantWhole()
	if n := g.images(); n != 1 {
		t.Errorf("%d full images, want 1", n)
	}
}

// Another reader stops a checkpoint from finishing, and the modes that wait
// for readers give up in the end.
func TestCheckpointBehindAReader(t *testing.T) {
	for _, mode := range gapModes {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			g := newGapDB(t, "")
			g.touch(1)
			reader, err := g.connect("busy_timeout(0)").Begin()
			if err != nil {
				t.Fatal(err)
			}
			var n int
			if err := reader.QueryRow(`SELECT sum(n) FROM t`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			g.touch(2)
			g.hook = func(s string) error {
				if slices.Contains(gapSteps, s) {
					g.touch(3)
				}
				return nil
			}
			if err := g.db.Checkpoint(context.Background(), mode); err != nil {
				t.Fatal(err)
			}
			g.touch(4)
			g.sync()
			g.wantWhole()
			_ = reader.Rollback()
			for id := 10; id < 20; id++ {
				if err := g.db.Checkpoint(context.Background(), mode); err != nil {
					t.Fatal(err)
				}
				g.touch(id)
			}
			g.sync()
			g.wantWhole()
			if n := g.images(); n != 0 {
				t.Errorf("%d full images, want none", n)
			}
		})
	}
}

// An app that writes and checkpoints on its own while litestream syncs and
// checkpoints: whatever the timing, the replica is whole.
func TestCheckpointsRacingAnApp(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	g.db.MinCheckpointPageN = 20
	stop, done := make(chan struct{}), make(chan error, 1)
	writer := g.connect("busy_timeout(5000)")
	go func() {
		rnd := rand.New(rand.NewSource(1))
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if _, err := writer.Exec(`UPDATE t SET n = n + 1 WHERE id = ?`, rnd.Intn(100)); err != nil {
				done <- err
				return
			}
			if rnd.Intn(10) == 0 {
				if _, err := writer.Exec(`PRAGMA wal_checkpoint(PASSIVE)`); err != nil {
					done <- err
					return
				}
			}
		}
	}()
	tried, checkpoints := 0, 0
	g.hook = func(s string) error {
		switch s {
		case "copied":
			tried++
		case "released":
			checkpoints++
		}
		return nil
	}
	for end := time.Now().Add(30 * time.Second); checkpoints < 20 && time.Now().Before(end); {
		if err := g.db.Sync(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	g.sync()
	g.wantWhole()
	if checkpoints < 20 {
		t.Errorf("%d checkpoints of %d tried", checkpoints, tried)
	}
	t.Logf("%d checkpoints of %d tried", checkpoints, tried)
	if n := g.images(); n != 0 {
		t.Errorf("%d full images, want none", n)
	}
}

// The read lock cannot be taken again after a checkpoint, and the app does
// what it likes until the next sync takes it.
func TestReadLockLostAfterACheckpointLosesNothing(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	for id := range 20 {
		g.touch(id)
	}
	lost := errors.New("no read lock")
	g.hook = func(s string) error {
		if s == "pinned" {
			return lost
		}
		return nil
	}
	if err := g.db.Checkpoint(context.Background(), litestream.CheckpointModePassive); !errors.Is(err, lost) {
		t.Fatalf("checkpoint = %v", err)
	}
	g.hook = nil
	for id := 50; id < 53; id++ {
		g.touch(id)
		g.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
	}
	g.sync()
	g.wantWhole()
	if n := g.images(); n != 1 {
		t.Errorf("%d full images, want 1", n)
	}
}

// The WAL restarts while a sync reads it. Nothing proves that the last one
// was all copied, and verify had seen that one: what the sync read must not
// be kept, and the next one takes a full image. At "opened" it has found the
// last copied frame and finds nothing after it, which is no reason to say that
// all is copied. (Astra round 2, P1-1, and round 3.)
func TestRestartWhileASyncReads(t *testing.T) {
	for _, step := range []string{"verified", "opened", "mapped"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			g := newGapDB(t, "")
			for id := range 20 {
				g.touch(id)
			}
			g.sync()
			if err := g.db.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			g.touch(99) // in the WAL that is about to go, and copied by nobody
			g.exec(`PRAGMA wal_checkpoint(PASSIVE)`)
			g.open()
			old := walFrames(t, g.path)
			ran := false
			g.hook = func(s string) error {
				if s == step && !ran {
					ran = true
					g.touch(0)
					for n := 0; walFrames(t, g.path) <= old; n++ { // over every frame of the last WAL
						g.touch(n % 40)
					}
				}
				return nil
			}
			if err := g.db.Sync(context.Background()); err == nil {
				t.Error("a sync kept what it read across a restart")
			}
			if !ran {
				t.Fatalf("a sync has no step %q", step)
			}
			g.sync()
			g.wantWhole()
			if n := g.images(); n != 1 {
				t.Errorf("%d full images, want 1", n)
			}
		})
	}
}

// A large transaction spills into the WAL and rolls back. Its frames look
// like the ones before them and were never committed.
func TestRolledBackSpillIsNoCommit(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, " cache_size(5)")
	g.touch(1)
	before := walFrames(t, g.path)
	tx, err := g.app.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE t SET n = -1, v = randomblob(3000)`); err != nil {
		t.Fatal(err)
	}
	if n := walFrames(t, g.path); n < before+50 {
		t.Fatalf("the transaction did not spill: %d frames, then %d", before, n)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range gapModes {
		if err := g.db.Checkpoint(context.Background(), mode); err != nil {
			t.Fatal(err)
		}
		g.touch(2)
	}
	g.sync()
	g.wantWhole()
	if n := g.images(); n != 0 {
		t.Errorf("%d full images, want none", n)
	}
}

// brokenReads fails the reads past an offset, as a disk does.
type brokenReads struct {
	b     []byte
	after int64
}

func (r brokenReads) ReadAt(p []byte, off int64) (int, error) {
	if off >= r.after {
		return 0, syscall.EIO
	}
	return bytes.NewReader(r.b).ReadAt(p, off)
}

// The first open fails, on something that passes. The next sync starts over.
func TestOpenIsTriedAgain(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	aside := g.path + ".aside"
	if err := g.db.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	g.app.Close()
	for _, s := range []string{"", "-wal", "-shm"} {
		if err := os.Rename(g.path+s, aside+s); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(g.path, 0o700); err != nil {
		t.Fatal(err)
	}
	g.open()
	if err := g.db.Sync(context.Background()); err == nil {
		t.Fatal("a sync of a directory passed")
	}
	if err := os.Remove(g.path); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"", "-wal", "-shm"} {
		if err := os.Rename(aside+s, g.path+s); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	g.app = g.connect("busy_timeout(5000)")
	g.touch(7)
	g.sync()
	g.wantWhole()
}

// A WAL that cannot be read is not a WAL that ends. (Astra round 2, P1-2.)
func TestFailedWALReadIsNotItsEnd(t *testing.T) {
	t.Parallel()
	g := newGapDB(t, "")
	g.touch(1)
	g.touch(2)
	wal, err := os.ReadFile(g.path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	rd, err := litestream.NewWALReader(brokenReads{wal, 32 + 24 + 4096}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := rd.PageMap(context.Background()); !errors.Is(err, syscall.EIO) {
		t.Errorf("page map = %v, want the read's error", err)
	}
	if rd, err = litestream.NewWALReader(bytes.NewReader(wal[:len(wal)-10]), slog.Default()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := rd.PageMap(context.Background()); err != nil {
		t.Errorf("a WAL cut inside its last frame = %v, want its end", err)
	}
}

// imageCounter counts the full images that reach a replica's level 0.
type imageCounter struct {
	litestream.ReplicaClient
	images, files atomic.Int32
}

func (c *imageCounter) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if level == 0 {
		c.files.Add(1)
		if pages, commit, err := ltxPages(bytes.NewReader(b)); err != nil {
			return nil, err
		} else if pages == commit {
			c.images.Add(1)
		}
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, bytes.NewReader(b))
}

// An app that sleeps and wakes copies only what is new, however many
// checkpoints ran while it was up. A full image each time would upload the
// whole database at every wake.
// (Astra round 2, P2-1.)
func TestWakeAfterCheckpointsStaysIncremental(t *testing.T) {
	ctx := context.Background()
	for _, checkpoints := range []int{0, 1, 3} {
		t.Run(fmt.Sprint(checkpoints), func(t *testing.T) {
			g := newGapRig(t)
			c := &imageCounter{ReplicaClient: serialFile(g.replica)}
			app := openWakeApp(t, g.path)
			wakeExec(t, app, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 100) INSERT INTO t (body) SELECT hex(randomblob(1500)) FROM n`)
			if err := g.replicateAndStop(g.held(c), app, "first wake"); err != nil {
				t.Fatal(err)
			}
			for wake := range 3 {
				c.images.Store(0)
				c.files.Store(0)
				p, err := ProtectStart(g.path)
				if err != nil {
					t.Fatal(err)
				}
				if !p.Continuous() {
					t.Fatalf("wake %d: the last close left nothing to continue", wake)
				}
				app := openWakeApp(t, g.path)
				wakeExec(t, app, `INSERT INTO t (body) VALUES ('before the replicator')`)
				h := g.held(c)
				r, err := h.Replicate(ctx, g.path, 0)
				if err != nil {
					t.Fatal(err)
				}
				for range checkpoints {
					wakeExec(t, app, `INSERT INTO t (body) VALUES ('awake')`)
					if err := r.db.Checkpoint(ctx, litestream.CheckpointModePassive); err != nil {
						t.Fatal(err)
					}
				}
				app.Close()
				if err := r.Close(ctx); err != nil {
					t.Fatal(err)
				}
				if c.files.Load() == 0 {
					t.Fatalf("wake %d uploaded nothing", wake)
				}
				if n := c.images.Load(); n != 0 {
					t.Errorf("wake %d: %d full images, want none", wake, n)
				}
			}
		})
	}
}

// ltxPages is how many pages an LTX file holds, and how many its database.
func ltxPages(r io.Reader) (pages, commit int, err error) {
	dec := ltx.NewDecoder(r)
	if err := dec.DecodeHeader(); err != nil {
		return 0, 0, err
	}
	for buf := make([]byte, dec.Header().PageSize); ; pages++ {
		var hdr ltx.PageHeader
		if err := dec.DecodePage(&hdr, buf); errors.Is(err, io.EOF) {
			return pages, int(dec.Header().Commit), nil
		} else if err != nil {
			return 0, 0, err
		}
	}
}
