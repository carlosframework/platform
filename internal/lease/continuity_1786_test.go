package lease

import (
	"context"
	"database/sql"
	"errors"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
)

// #1786 round 1 (Astra, Fable): an unproven start's full image reaches the
// replica without waiting for the replica monitor's next tick, which on a
// batched (5m) or daily plan is minutes or a day away. The start syncs the
// replica itself.
func TestUnprovenStartUploadsWithoutTheMonitorsTick(t *testing.T) {
	g := newGapRig(t)
	g.wake("first wake")
	app := g.migrate(bigMigration)
	SetImageBudgetForTest(t, 20*time.Second)
	ctx := context.Background()
	h := g.held(nil)
	start := time.Now()
	r, err := h.Replicate(ctx, g.path, 5*time.Minute)
	if err != nil {
		app.Close()
		t.Fatalf("Replicate with a 5-minute sync interval: %v (after %s)", err, time.Since(start))
	}
	wakeExec(t, app, `INSERT INTO t (body) VALUES ('batched wake')`)
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	app.Close()
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	g.restoresWhole("batched wake")
}

// #1786 round 1 (Astra P1): a WAL restart between a full image's two
// reads of the WAL would leave other pages at the offsets the first read
// recorded. The image is not kept: the salts it read under must still be
// the WAL's, or the sync fails before the rename and the start refuses.
// The next start images again and restores whole.
func TestFullImageNotKeptAcrossAWALRestart(t *testing.T) {
	g := newGapRig(t)
	g.wake("first wake")
	app := g.migrate(bigMigration)
	// Frames in the WAL the image must read: a write after the migration.
	wakeExec(t, app, `INSERT INTO t (body) VALUES ('in the wal')`)
	var wal string
	var saved []byte
	litestream.FullImageReadHook = func(walPath string) {
		wal = walPath
		f, err := os.OpenFile(wal, os.O_RDWR, 0)
		if err != nil {
			ents, _ := os.ReadDir(filepath.Dir(walPath))
			var names []string
			for _, e := range ents {
				names = append(names, e.Name())
			}
			t.Errorf("%v (dir: %v)", err, names)
			return
		}
		defer f.Close()
		saved = make([]byte, 8)
		if _, err := f.ReadAt(saved, 16); err != nil {
			t.Error(err)
			return
		}
		// A restart writes new salts into the header.
		bumped := []byte{saved[0] ^ 0xff, saved[1], saved[2], saved[3], saved[4] ^ 0xff, saved[5], saved[6], saved[7]}
		if _, err := f.WriteAt(bumped, 16); err != nil {
			t.Error(err)
		}
	}
	defer func() { litestream.FullImageReadHook = nil }()
	ctx := context.Background()
	h := g.held(nil)
	_, err := h.Replicate(ctx, g.path, 0)
	litestream.FullImageReadHook = nil
	if saved == nil {
		t.Fatal("the full image never ran")
	}
	// Put the WAL's own salts back before anything else touches it: the
	// restart was simulated.
	f, ferr := os.OpenFile(wal, os.O_RDWR, 0)
	if ferr != nil {
		t.Fatal(ferr)
	}
	_, ferr = f.WriteAt(saved, 16)
	f.Close()
	if ferr != nil {
		t.Fatal(ferr)
	}
	if err == nil {
		t.Fatal("a full image read across a WAL restart was kept")
	}
	_ = h.Release(ctx)
	if ents, _ := os.ReadDir(filepath.Join(g.replica, "ltx", "0")); len(ents) == 0 {
		t.Fatal("no L0 history left")
	}
	if err := g.replicateAndStop(g.held(nil), app, "retried wake"); err != nil {
		t.Fatal(err)
	}
	g.restoresWhole("retried wake")
}

// #1786 round 2 (Astra P1, Fable P2): the start's wait for the image's
// upload ends at its budget even when the replica monitor holds the
// upload and the store stalls: Replica.Sync waits for the monitor's upload
// without regard to the start's context. The monitor takes the upload
// first (beforeImageSync waits for it); the store's writes end only when
// their own context does, as a real store's do.
func TestImageUploadWaitEndsAtItsBudgetWhenTheMonitorUploads(t *testing.T) {
	SetImageBudgetForTest(t, 2*time.Second)
	g := newGapRig(t)
	g.wake("first wake")
	app := g.migrate(bigMigration)
	defer app.Close()
	stuck := &stuckUpload{ReplicaClient: serialFile(g.replica), monitor: make(chan struct{})}
	beforeImageSync = func() {
		select {
		case <-stuck.monitor:
		case <-time.After(30 * time.Second):
			t.Error("the monitor never took the upload")
		}
	}
	defer func() { beforeImageSync = nil }()
	h := g.held(stuck)
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := h.Replicate(context.Background(), g.path, time.Second)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Replicate served with its image's upload stalled")
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("Replicate still waiting %s after a 2 s budget", time.Since(start))
	}
	_ = h.Release(context.Background())
}

// #1786 round 1 (Fable): the one-shot Checkpoint across a gap also forces
// a full image, so a later wake's L1 compaction over it restores whole.
func TestCheckpointAcrossAGapThenL1RestoresWhole(t *testing.T) {
	g := newGapRig(t)
	g.wake("first wake")
	app := g.migrate(bigMigration)
	app.Close()
	hc := g.held(nil)
	if _, err := hc.Checkpoint(context.Background(), g.path); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if err := hc.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	app = openWakeApp(t, g.path)
	r, err := g.held(nil).Replicate(ctx, g.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	wakeExec(t, app, `INSERT INTO t (body) VALUES ('after the checkpoint')`)
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := CompactForTest(r, 1); err != nil {
		t.Fatalf("L1: %v", err)
	}
	app.Close()
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	g.restoresWhole("after the checkpoint")
}

// stuckUpload stalls every image upload (L0 from TXID 2) until its own
// context ends, as a store that stopped answering does. A write whose
// context has no deadline is the monitor's (the store's own context): its
// first one closes monitor.
type stuckUpload struct {
	litestream.ReplicaClient
	monitor chan struct{}
	once    sync.Once
}

func (c *stuckUpload) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level == 0 && lo > 1 {
		if _, ok := ctx.Deadline(); !ok {
			c.once.Do(func() { close(c.monitor) })
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
}

// #1786 option A, #1787: the file was replaced across the gap by one with
// another page size. The start goes on (its image is the new file), and a
// restore over the replica never returns wrong data: when the store's own
// snapshot of the new file came first, the restore is the new file whole;
// over the mixed files alone it refuses with the operator's guidance.
func TestPageSizeSwapAcrossAGapRefusesTheRestore(t *testing.T) {
	g := newGapRig(t)
	g.wake("first wake")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(g.path + suffix)
	}
	d, err := sql.Open("sqlite", g.path)
	if err != nil {
		t.Fatal(err)
	}
	d.SetMaxOpenConns(1)
	for _, q := range []string{`PRAGMA page_size=8192`, `CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`, `PRAGMA journal_mode=WAL`, `INSERT INTO t (body) VALUES ('replaced')`} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	d.Close()
	app := openWakeApp(t, g.path)
	if err := g.replicateAndStop(g.held(nil), app, "after the swap"); err != nil {
		t.Fatalf("the start after the swap: %v", err)
	}
	restore := func() (string, bool, error) {
		out := filepath.Join(t.TempDir(), "restored.db")
		ok, err := restoreFrom(context.Background(), lsfile.NewReplicaClient(g.replica), out, 0)
		return out, ok, err
	}
	refused := func(ok bool, err error) bool {
		return !ok && errors.Is(err, ltx.ErrMismatchedPageSizes) && strings.Contains(err.Error(), pageSizeSwapGuidance)
	}
	// The store may have snapshotted the new file at open (timing).
	out, ok, err := restore()
	if ok && err == nil {
		assertNewFileWhole(t, out)
	} else if !refused(ok, err) {
		t.Fatalf("restore over the replica: ok %v, %v; want the new file whole or the page-size refusal", ok, err)
	}
	// Over the mixed files alone, the refusal.
	if err := os.RemoveAll(filepath.Join(g.replica, "ltx", "9")); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := restore(); !refused(ok, err) {
		t.Fatalf("restore over a mixed replica: ok %v, %v; want the page-size refusal with its guidance", ok, err)
	}
}

// assertNewFileWhole checks a restored copy is the swapped-in file: its
// page size, both of its rows, a clean integrity check.
func assertNewFileWhole(t *testing.T, out string) {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+out+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var check string
	var size, n int
	if err := d.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("restored copy: integrity_check %q, %v", check, err)
	}
	if err := d.QueryRow(`PRAGMA page_size`).Scan(&size); err != nil || size != 8192 {
		t.Fatalf("restored copy: page size %d, %v; want 8192", size, err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM t WHERE body IN ('replaced', 'after the swap')`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("restored copy holds %d of the new file's rows, %v; want 2", n, err)
	}
}
