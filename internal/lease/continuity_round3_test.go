package lease

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

// Round 3 of #1290 (the review of f1fe437e).

// H1: an unpinned Replicate racing a live process. The record is intact
// and the process is open; it migrates right after the continuity
// decision. Replicate must pin before it decides, and hold the pin
// through its first sync.
func TestUnpinnedReplicateRacingAProcessRestoresWhole(t *testing.T) {
	g := newGapRig(t)
	g.wake("first wake")
	app := openWakeApp(t, g.path)
	prev := continuityDecided
	t.Cleanup(func() { continuityDecided = prev })
	once := false
	continuityDecided = func() {
		if !once {
			once = true
			g.migrateOn(app, bigMigration)
		}
	}
	if err := g.replicateAndStop(g.held(nil), app, "second wake"); err != nil {
		t.Fatal(err)
	}
	g.restoresWhole("second wake")
}

// slowSnapshots is a store that takes delay before each full-image write:
// level 9, and level 0 from TXID 2 on (since #1786 a gap's repair is the
// full image at L0). delayed counts them.
type slowSnapshots struct {
	litestream.ReplicaClient
	delay   time.Duration
	delayed atomic.Int32
}

func (c *slowSnapshots) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level == litestream.SnapshotLevel || level == 0 && lo > 1 {
		c.delayed.Add(1)
		select {
		case <-time.After(c.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
}

// H2: a full image's time is scaled to the database's size, so a large
// database under a slow store still wakes: a fixed bound shorter than the
// store's time would fail every retry the same way.
func TestFullImageBudgetScalesWithDatabaseSize(t *testing.T) {
	prevBase, prevRate := gapSnapshotTimeout, gapSnapshotMinRate
	gapSnapshotTimeout, gapSnapshotMinRate = 50*time.Millisecond, 1<<20
	t.Cleanup(func() { gapSnapshotTimeout, gapSnapshotMinRate = prevBase, prevRate })
	g := newGapRig(t)
	g.wake("first wake")
	app := g.migrate(bigMigration)
	if fi, err := os.Stat(g.path); err != nil || fi.Size() < 4<<20 {
		t.Fatalf("the database is not large enough to need its size's time: %v %v", fi, err)
	}
	slow := &slowSnapshots{ReplicaClient: serialFile(g.replica), delay: 500 * time.Millisecond}
	if err := g.replicateAndStop(g.held(slow), app, "slow store wake"); err != nil {
		t.Fatal(err)
	}
	if slow.delayed.Load() == 0 {
		t.Fatal("no full-image write met the slow store")
	}
	g.restoresWhole("slow store wake")
}

// M1: the record is written through a fresh temporary file and never
// through a link, and a record that is a link is not trusted.
func TestCleanRecordIgnoresPlantedSymlinks(t *testing.T) {
	g := newGapRig(t)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	app := openWakeApp(t, g.path)
	r, err := g.held(nil).Replicate(ctx, g.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Planted while replication runs: the old in-tree temporary name.
	meta := metaPathOf(g.path)
	if err := os.Symlink(outside, filepath.Join(meta, "carlos-clean.json.tmp")); err != nil {
		t.Fatal(err)
	}
	wakeExec(t, app, `INSERT INTO t (body) VALUES ('linked')`)
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	app.Close()
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(outside); string(b) != "untouched" {
		t.Fatalf("the record was written through a planted link: %q", b)
	}
	_, rec, ok := recordPath(g.path)
	if !ok {
		t.Fatal("no record path")
	}
	copyOf := filepath.Join(t.TempDir(), "copy.json")
	raw, err := os.ReadFile(rec)
	if err != nil {
		t.Fatalf("no clean record after a clean close: %v", err)
	}
	if err := os.WriteFile(copyOf, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(copyOf, rec); err != nil {
		t.Fatal(err)
	}
	p, err := ProtectStart(g.path)
	if err != nil {
		t.Fatal(err)
	}
	defer ReleaseStart(g.path)
	if p.Continuous() {
		t.Fatal("a record that is a link was trusted")
	}
}

// M2: the app can write everything beside its database. A record it
// rewrites there from the files' current state is not trusted.
func TestForgedCleanRecordIsNotTrusted(t *testing.T) {
	g := newGapRig(t)
	g.wake("first wake")
	app := openWakeApp(t, g.path)
	defer app.Close() // still running: its WAL stays, so the database can be pinned
	wakeExec(t, app, `INSERT INTO t (body) VALUES ('outside the replica')`)
	forgeRecordBesideDB(t, g.path)
	p, err := ProtectStart(g.path)
	if err != nil {
		t.Fatal(err)
	}
	defer ReleaseStart(g.path)
	if p.Continuous() {
		t.Fatal("a record the app wrote beside its database was trusted")
	}
}

// forgeRecordBesideDB writes, in the litestream meta directory, the record
// the files make now, in the shape an in-tree record had.
func forgeRecordBesideDB(t *testing.T, dbPath string) {
	t.Helper()
	fi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	walSize, walMod := int64(-1), int64(0)
	if wi, err := os.Stat(dbPath + "-wal"); err == nil {
		walSize, walMod = wi.Size(), wi.ModTime().UnixNano()
	}
	meta := metaPathOf(dbPath)
	ents, err := os.ReadDir(filepath.Join(meta, "ltx", "0"))
	if err != nil {
		t.Fatal(err)
	}
	var txid uint64
	for _, e := range ents {
		if _, hi, err := ltx.ParseFilename(e.Name()); err == nil && uint64(hi) > txid {
			txid = uint64(hi)
		}
	}
	raw, _ := json.Marshal(map[string]any{"v": 1, "txid": txid, "db_size": fi.Size(), "db_mtime_ns": fi.ModTime().UnixNano(), "wal_size": walSize, "wal_mtime_ns": walMod})
	if err := os.WriteFile(filepath.Join(meta, "carlos-clean.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// refusingUploads refuses every upload.
type refusingUploads struct{ litestream.ReplicaClient }

func (refusingUploads) WriteLTXFile(context.Context, int, ltx.TXID, ltx.TXID, io.Reader) (*ltx.FileInfo, error) {
	return nil, errors.New("upload refused")
}

// M3: a full image must be uploaded before Replicate returns: on a first
// start, and after a gap that removed the WAL (litestream's own first file
// is then the full image).
func TestFullImageUploadIsConfirmedBeforeServing(t *testing.T) {
	prevBase, prevRate := gapSnapshotTimeout, gapSnapshotMinRate
	gapSnapshotTimeout, gapSnapshotMinRate = time.Second, 1<<40
	t.Cleanup(func() { gapSnapshotTimeout, gapSnapshotMinRate = prevBase, prevRate })
	t.Run("first start", func(t *testing.T) {
		g := newGapRig(t)
		app := openWakeApp(t, g.path)
		bad := refusingUploads{serialFile(g.replica)}
		if err := g.replicateAndStop(g.held(bad), app, "unuploaded"); err == nil {
			t.Fatal("Replicate returned before its first image was uploaded")
		}
	})
	t.Run("gap with the WAL removed", func(t *testing.T) {
		g := newGapRig(t)
		g.wake("first wake")
		app := openWakeApp(t, g.path)
		wakeExec(t, app, `INSERT INTO t (body) VALUES ('outside the replica')`)
		app.Close() // the last connection: SQLite checkpoints and removes the WAL
		if _, err := os.Stat(g.path + "-wal"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the WAL is still there: %v", err)
		}
		app = openWakeApp(t, g.path)
		bad := refusingUploads{serialFile(g.replica)}
		if err := g.replicateAndStop(g.held(bad), app, "unuploaded"); err == nil {
			t.Fatal("Replicate returned before the full image was uploaded")
		}
	})
}

// flakyListing fails the first n replica listings.
type flakyListing struct {
	litestream.ReplicaClient
	n atomic.Int32
}

func (c *flakyListing) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	if c.n.Add(-1) >= 0 {
		return nil, errors.New("listing failed once")
	}
	return c.ReplicaClient.LTXFiles(ctx, level, seek, useMetadata)
}

// A pinned, continuous start retries a replica read that fails, within
// firstSyncTimeout, instead of failing the wake on the first error.
func TestPinnedReplicateRetriesATransientReplicaRead(t *testing.T) {
	prev := firstSyncRetryBase
	firstSyncRetryBase = 10 * time.Millisecond
	t.Cleanup(func() { firstSyncRetryBase = prev })
	g := newGapRig(t)
	g.wake("first wake")
	p, err := ProtectStart(g.path)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Continuous() {
		t.Fatal("not continuous after a clean close")
	}
	app := openWakeApp(t, g.path)
	flaky := &flakyListing{ReplicaClient: serialFile(g.replica)}
	flaky.n.Store(2)
	if err := g.replicateAndStop(g.held(flaky), app, "retried"); err != nil {
		t.Fatalf("a pinned start failed on a transient listing error: %v", err)
	}
}
