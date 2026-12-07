package lease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// Replicate before start (docs/superpowers/specs/2026-11-19-replicate-
// before-start.md, discussion #1290). A wake used to start the process
// before Replicate. A large write in that gap (a schema migration on boot)
// trips SQLite's autocheckpoint, the next write restarts the WAL, and
// litestream v0.5.14 carries on incrementally from the new WAL: the
// replica lacks every migrated page and each restore after it is
// malformed.

// gapRig is one database replicated to one local replica directory across
// several wakes.
type gapRig struct {
	t       *testing.T
	backend *lockStore
	path    string
	replica string
	rows    int // rows the migration wrote
}

func newGapRig(t *testing.T) *gapRig {
	t.Helper()
	g := &gapRig{t: t, backend: &lockStore{}, path: filepath.Join(t.TempDir(), "app.db"), replica: t.TempDir()}
	seedDB(t, g.path)
	useContinuityDir(t)
	return g
}

// useContinuityDir gives the test an agent continuity directory of its
// own, as the agent sets one at startup.
func useContinuityDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := SetContinuityDir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setContinuityDirForTest("") })
	return dir
}

func (g *gapRig) held(client litestream.ReplicaClient) *Held {
	g.t.Helper()
	h := localHeld(g.t, g.backend, 10*time.Second)
	if client == nil {
		client = serialFile(g.replica)
	}
	h.replicaClient = client
	return h
}

// wake is a clean wake and hibernation in the order the activator keeps:
// the process runs, Replicate, a write, the process stops, then the
// replicator closes.
func (g *gapRig) wake(body string) {
	g.t.Helper()
	ctx := context.Background()
	app := openWakeApp(g.t, g.path)
	r, err := g.held(nil).Replicate(ctx, g.path, 0)
	if err != nil {
		g.t.Fatal(err)
	}
	wakeExec(g.t, app, `INSERT INTO t (body) VALUES ('`+body+`')`)
	if err := r.SyncAndWait(ctx); err != nil {
		g.t.Fatal(err)
	}
	app.Close()
	if err := r.Close(ctx); err != nil {
		g.t.Fatal(err)
	}
}

// migrate is a process that writes while nothing replicates: a migration
// large enough to trip the autocheckpoint, then a write that restarts the
// WAL. It returns the process, still running.
func (g *gapRig) migrate(rows int) *sql.DB {
	g.t.Helper()
	app := openWakeApp(g.t, g.path)
	g.migrateOn(app, rows)
	return app
}

// migrateOn is migrate in a process already running.
func (g *gapRig) migrateOn(app *sql.DB, rows int) {
	g.t.Helper()
	g.rows = rows
	wakeExec(g.t, app, `CREATE TABLE m (id INTEGER PRIMARY KEY, body TEXT)`)
	wakeExec(g.t, app, `CREATE INDEX m_body ON m(body)`)
	tx, err := app.Begin()
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i < rows; i++ {
		if _, err := tx.Exec(`INSERT INTO m (body) VALUES (?)`, strings.Repeat(fmt.Sprint(i), 40)); err != nil {
			g.t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		g.t.Fatal(err)
	}
	wakeExec(g.t, app, `INSERT INTO t (body) VALUES ('after the migration')`)
}

// replicateAndStop finishes a wake whose process is app: Replicate on h,
// a write, a sync, the process stops, the replicator closes.
func (g *gapRig) replicateAndStop(h *Held, app *sql.DB, body string) error {
	g.t.Helper()
	ctx := context.Background()
	r, err := h.Replicate(ctx, g.path, 0)
	if err != nil {
		// The failed wake's cleanup: the process stops, the lease goes back.
		app.Close()
		_ = h.Release(ctx)
		return err
	}
	wakeExec(g.t, app, `INSERT INTO t (body) VALUES ('`+body+`')`)
	if err := r.SyncAndWait(ctx); err != nil {
		g.t.Fatal(err)
	}
	app.Close()
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return r.Close(cctx)
}

// restoresWhole restores the newest copy and checks it holds the
// migration and the write after it.
func (g *gapRig) restoresWhole(last string) {
	g.t.Helper()
	assertRestoresWhole(g.t, g.replica, g.rows, last)
}

func assertRestoresWhole(t *testing.T, replica string, rows int, last string) {
	t.Helper()
	ctx := context.Background()
	out := filepath.Join(t.TempDir(), "restored.db")
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = out
	if err := litestream.NewReplicaWithClient(nil, lsfile.NewReplicaClient(replica)).Restore(ctx, opt); err != nil {
		t.Fatalf("restore: %v", err)
	}
	d, err := sql.Open("sqlite", "file:"+out+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var ok string
	if err := d.QueryRow(`PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
		t.Fatalf("restored copy: integrity_check %q, %v", ok, err)
	}
	var m, n int
	if err := d.QueryRow(`SELECT count(*) FROM m`).Scan(&m); err != nil || m != rows {
		t.Fatalf("restored copy holds %d migrated rows (%v), want %d", m, err, rows)
	}
	if err := d.QueryRow(`SELECT count(*) FROM t WHERE body = ?`, last).Scan(&n); err != nil || n != 1 {
		t.Fatalf("restored copy lacks %q: %d, %v", last, n, err)
	}
}

// serialWrites is a local replica whose writes go one at a time. A
// start's snapshot and the store's own first snapshot can write the same
// file at the same moment; S3 takes each PUT whole, but litestream's file
// client shares one temporary name, and two writers interleave in it.
type serialWrites struct {
	litestream.ReplicaClient
	mu sync.Mutex
}

func (c *serialWrites) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
}

// serialFile is a local replica in dir with serialWrites.
func serialFile(dir string) litestream.ReplicaClient {
	return &serialWrites{ReplicaClient: lsfile.NewReplicaClient(dir)}
}

// bigMigration trips SQLite's 1000-frame autocheckpoint.
const bigMigration = 20000

// The process ran before Replicate (the claim wake's order, or any start
// that took no pin): Replicate cannot prove continuity and snapshots.
func TestReplicateAfterUnreplicatedWALRestartRestoresWhole(t *testing.T) {
	for _, rows := range []int{50, bigMigration} {
		t.Run(fmt.Sprint(rows), func(t *testing.T) {
			g := newGapRig(t)
			g.wake("first wake")
			app := g.migrate(rows)
			if err := g.replicateAndStop(g.held(nil), app, "second wake"); err != nil {
				t.Fatal(err)
			}
			g.restoresWhole("second wake")
		})
	}
}

// failingSnapshots refuses level-9 writes while fail is set, and level-0
// writes too while failL0 is set: since #1786 a gap's repair is a full
// image at L0.
type failingSnapshots struct {
	litestream.ReplicaClient
	fail   atomic.Bool
	failL0 atomic.Bool
	hang   atomic.Bool
	tries  atomic.Int32
}

func (c *failingSnapshots) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level == 0 && c.failL0.Load() {
		c.tries.Add(1)
		return nil, errors.New("upload refused")
	}
	if level == 0 && c.hang.Load() {
		// Since #1786 the gap's repair is the full image at L0.
		c.tries.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if level == litestream.SnapshotLevel {
		c.tries.Add(1)
		if c.hang.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if c.fail.Load() {
			return nil, errors.New("snapshot refused")
		}
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
}

// Astra round 1, High 1: a repair that fails must be retried. Replicate
// refuses (the wake does not serve), and the next Replicate repairs
// again, however far the local state moved in between.
func TestGapRepairFailureIsRetried(t *testing.T) {
	g := newGapRig(t)
	g.wake("first wake")
	app := g.migrate(bigMigration)
	bad := &failingSnapshots{ReplicaClient: serialFile(g.replica)}
	bad.fail.Store(true)
	bad.failL0.Store(true)
	SetImageBudgetForTest(t, 2*time.Second)
	if err := g.replicateAndStop(g.held(bad), app, "refused wake"); err == nil {
		t.Fatal("Replicate served across a gap whose repair failed")
	}
	// The retry: a fresh process, a working replica.
	app = openWakeApp(t, g.path)
	if err := g.replicateAndStop(g.held(nil), app, "retried wake"); err != nil {
		t.Fatal(err)
	}
	g.restoresWhole("retried wake")
}

// Astra round 1, High 2: missing local metadata is not proof of
// continuity, even with a replica that already holds history.
func TestReplicateWithoutLocalMetadataRestoresWhole(t *testing.T) {
	g := newGapRig(t)
	g.wake("first wake")
	app := g.migrate(bigMigration)
	meta := filepath.Join(filepath.Dir(g.path), ".activator-"+filepath.Base(g.path)+"-litestream")
	if err := os.RemoveAll(meta); err != nil {
		t.Fatal(err)
	}
	if err := g.replicateAndStop(g.held(nil), app, "second wake"); err != nil {
		t.Fatal(err)
	}
	g.restoresWhole("second wake")
}

// Astra round 1, High 3: a repair whose upload times out fails Replicate
// within its bound instead of leaving the process running unprotected,
// and the next wake repairs.
func TestGapRepairTimeoutFailsReplicateAndIsRetried(t *testing.T) {
	prev, prevRate := gapSnapshotTimeout, gapSnapshotMinRate
	gapSnapshotTimeout, gapSnapshotMinRate = 300*time.Millisecond, 1<<40
	t.Cleanup(func() { gapSnapshotTimeout, gapSnapshotMinRate = prev, prevRate })
	g := newGapRig(t)
	g.wake("first wake")
	app := g.migrate(bigMigration)
	slow := &failingSnapshots{ReplicaClient: serialFile(g.replica)}
	slow.hang.Store(true)
	start := time.Now()
	err := g.replicateAndStop(g.held(slow), app, "timed out wake")
	if err == nil {
		t.Fatal("Replicate returned with its repair still hanging")
	}
	if slow.tries.Load() == 0 {
		t.Fatal("the repair's upload never reached the store")
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("Replicate took %s on a 300 ms repair budget", d)
	}
	gapSnapshotTimeout, gapSnapshotMinRate = prev, prevRate // the retry gets the real budget
	app = openWakeApp(t, g.path)
	if err := g.replicateAndStop(g.held(nil), app, "retried wake"); err != nil {
		t.Fatal(err)
	}
	g.restoresWhole("retried wake")
}

// Astra round 1, High 4 (moves): a checkpoint across the gap snapshots.
func TestCheckpointAcrossGapRestoresWhole(t *testing.T) {
	g := newGapRig(t)
	g.wake("first wake")
	app := g.migrate(bigMigration)
	defer app.Close()
	if _, err := g.held(nil).Checkpoint(context.Background(), g.path); err != nil {
		t.Fatal(err)
	}
	g.restoresWhole("after the migration")
}

// openWakeApp opens path the way an app does: its own WAL connection, with
// SQLite's default autocheckpoint.
func openWakeApp(t *testing.T, path string) *sql.DB {
	t.Helper()
	d, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	d.SetMaxOpenConns(1)
	if err := d.Ping(); err != nil {
		t.Fatal(err)
	}
	return d
}

func wakeExec(t *testing.T, d *sql.DB, q string) {
	t.Helper()
	if _, err := d.Exec(q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}
