//go:build linux

package activator

// D7 (Plan 3 Task 7, Astra R1 finding 8), production-wired: the real
// ExecBackend's PlaceRootfsDB and Restore (with its lease.CheckDB), and
// real Litestream over local file storage for the replica: the lease's
// replication is a litestream.DB on a file replica client, and
// restoreReplica is litestream's own restore from that client.

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// TestPlaceRootfsDBWritesAnEmptySQLiteDatabase: the file is at the row's
// nested database path, 0600, an SQLite database in WAL mode with no
// tables (so lease.CheckDB alone would refuse it: its replica passes only
// once Litestream has added its own tables, TestRootfsAppWithoutSQLite
// Restarts); a symlink, file or
// directory already at the name is left exactly as it was, nothing is
// written through it, and the temp name is gone on every path.
func TestPlaceRootfsDBWritesAnEmptySQLiteDatabase(t *testing.T) {
	t.Parallel()
	eb, _ := newRootfsBackend(t)
	rt := rootfsRoute(eb)
	dbPath := provision.NestedDBPath(eb.DataDir, rt.Host)
	if rt.DBPath != dbPath {
		t.Fatalf("the rootfs row's database is %q, want the nested %q", rt.DBPath, dbPath)
	}
	if err := eb.PlaceRootfsDB(context.Background(), rt); err != nil {
		t.Fatalf("PlaceRootfsDB: %v", err)
	}
	fi, err := os.Lstat(dbPath)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("placed %v, %v: want a regular 0600 file", fi, err)
	}
	if err := lease.CheckDB(dbPath); err == nil {
		t.Fatal("lease.CheckDB accepted a bare placeholder with no tables")
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	var tables int
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if mode != "wal" || tables != 0 {
		t.Fatalf("journal mode %q, %d schema entries; want wal and none", mode, tables)
	}
	assertNoTemp(t, filepath.Dir(dbPath))

	for name, plant := range map[string]func(t *testing.T, path, outside string){
		"symlink": func(t *testing.T, path, outside string) {
			if err := os.Symlink(outside, path); err != nil {
				t.Fatal(err)
			}
		},
		"file": func(t *testing.T, path, _ string) {
			if err := os.WriteFile(path, []byte("the tenant's own"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"directory": func(t *testing.T, path, _ string) {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			eb, _ := newRootfsBackend(t)
			rt := rootfsRoute(eb)
			dir := filepath.Dir(rt.DBPath)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(outside, []byte("not the instance's"), 0o600); err != nil {
				t.Fatal(err)
			}
			plant(t, rt.DBPath, outside)
			before, _ := os.Lstat(rt.DBPath)
			err := eb.PlaceRootfsDB(context.Background(), rt)
			if !errors.Is(err, errRootfsDBTaken) {
				t.Fatalf("PlaceRootfsDB over a planted %s = %v, want errRootfsDBTaken", name, err)
			}
			after, aerr := os.Lstat(rt.DBPath)
			if aerr != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
				t.Fatalf("the planted %s changed: %v %v", name, after, aerr)
			}
			if got, _ := os.ReadFile(outside); string(got) != "not the instance's" {
				t.Fatalf("written through the planted %s: %q", name, got)
			}
			if name == "file" {
				if got, _ := os.ReadFile(rt.DBPath); string(got) != "the tenant's own" {
					t.Fatalf("the planted file was overwritten: %q", got)
				}
			}
			assertNoTemp(t, dir)
		})
	}
}

func assertNoTemp(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(dir, rootfsDBTemp)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the temp name is still there: %v", err)
	}
}

// bucketRig is the replica side: real Litestream over a file replica
// client in dir, standing in for the instance's replica prefix.
type bucketRig struct {
	dir      string
	mu       sync.Mutex
	restores int
	syncs    int
}

func (r *bucketRig) client() litestream.ReplicaClient {
	return lsfile.NewReplicaClient(filepath.Join(r.dir, "replica"))
}

// restore is lease.Restore's body over the file client: litestream's own
// restore, and "no replica" (fresh) when it has nothing to restore.
func (r *bucketRig) restore(ctx context.Context, dbPath string) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return false, err
	}
	rep := litestream.NewReplicaWithClient(nil, r.client())
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = dbPath
	if err := rep.Restore(ctx, opt); err != nil {
		if errors.Is(err, litestream.ErrTxNotAvailable) || errors.Is(err, litestream.ErrNoSnapshots) {
			return false, nil
		}
		return false, err
	}
	r.mu.Lock()
	r.restores++
	r.mu.Unlock()
	return true, nil
}

// bucketRep is the running replication: a litestream.DB on the local
// database with its own metadata directory (lease.newStore's naming), no
// background monitor; SyncAndWait is the first upload, Close the sleep's
// final sync.
type bucketRep struct {
	rig *bucketRig
	db  *litestream.DB
}

func (r *bucketRep) Err() error { return nil }
func (r *bucketRep) SyncAndWait(ctx context.Context) error {
	r.rig.mu.Lock()
	r.rig.syncs++
	r.rig.mu.Unlock()
	return r.db.SyncAndWait(ctx)
}
func (r *bucketRep) Close(ctx context.Context) error {
	if err := r.db.SyncAndWait(ctx); err != nil {
		return err
	}
	return r.db.Close(ctx)
}

type bucketLease struct{ rig *bucketRig }

func (l bucketLease) Replicate(_ context.Context, dbPath string, _ time.Duration) (Rep, error) {
	db := litestream.NewDB(dbPath)
	db.SetMetaPath(filepath.Join(filepath.Dir(dbPath), ".activator-"+filepath.Base(dbPath)+"-litestream"))
	db.MonitorInterval = time.Hour
	db.Replica = litestream.NewReplicaWithClient(db, l.rig.client())
	db.Replica.SyncInterval = time.Hour
	if err := db.Open(); err != nil {
		return nil, err
	}
	return &bucketRep{rig: l.rig, db: db}, nil
}
func (bucketLease) Release(context.Context) error { return nil }

// bucketBackend is the real ExecBackend with the lease over the rig, and
// PlaceRootfsDB counted on its way to the real one.
type bucketBackend struct {
	*ExecBackend
	rig    *bucketRig
	mu     sync.Mutex
	placed int
}

func (b *bucketBackend) Acquire(context.Context, registry.Route) (Lease, error) {
	return bucketLease{rig: b.rig}, nil
}

func (b *bucketBackend) PlaceRootfsDB(ctx context.Context, rt registry.Route) error {
	b.mu.Lock()
	b.placed++
	b.mu.Unlock()
	return b.ExecBackend.PlaceRootfsDB(ctx, rt)
}

func (b *bucketBackend) placements() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.placed
}

// bucketService is a Service over the staged rootfs rig, with its replica
// on real Litestream and restoreReplica restoring from it.
func bucketService(t *testing.T) (*Service, *bucketBackend, *stagedRootfsCtl, registry.Route) {
	t.Helper()
	dir := t.TempDir()
	return bucketServiceOn(t, &bucketRig{dir: dir}, release.NewDirStore(filepath.Join(dir, "bucket")))
}

// bucketServiceOn is bucketService over a given replica rig and hibernate
// bucket (FilesStore, where the first-boot marker lives), so two boxes,
// each with its own registry, data directory and agent, can share one
// region's bucket.
func bucketServiceOn(t *testing.T, rig *bucketRig, bucket release.Store) (*Service, *bucketBackend, *stagedRootfsCtl, registry.Route) {
	t.Helper()
	eb, ctl, rt := newStagedRootfsRig(t)
	eb.FilesStore = bucket
	ctl.setServe(serveVersions(t, eb, rt, 0, "v1")) // serves, never opens CARLOS_DB
	old := restoreReplica
	restoreReplica = func(ctx context.Context, dbPath, _, _, _ string) (bool, error) { return rig.restore(ctx, dbPath) }
	t.Cleanup(func() { restoreReplica = old })
	bb := &bucketBackend{ExecBackend: eb, rig: rig}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	a := New(Config{Bucket: "test-bucket", Idle: time.Hour}, bb, reg)
	a.gens = true
	armRootfsForTest(a)
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	return a, bb, ctl, rt
}

// sleepEntry stops host's awake entry and waits for it to go.
func sleepEntry(t *testing.T, a *Service, host string) {
	t.Helper()
	a.mu.Lock()
	e := a.entries[host]
	if e == nil || e.state != actAwake {
		a.mu.Unlock()
		t.Fatalf("no awake entry to stop: %+v", e)
	}
	a.beginStopLocked(e, StopIdle)
	a.mu.Unlock()
	waitFor(t, "the instance to sleep", func() bool { return a.entryCount() == 0 })
}

// removeLocal is a lost disk: the database, its WAL and SHM, and
// litestream's metadata.
func removeLocal(t *testing.T, dbPath string) {
	t.Helper()
	for _, s := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(dbPath + s); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Join(filepath.Dir(dbPath), ".activator-"+filepath.Base(dbPath)+"-litestream")); err != nil {
		t.Fatal(err)
	}
}

func hasTable(t *testing.T, dbPath, name string) bool {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// Review Focus 8: an app that never opens CARLOS_DB restarts, through
// real Litestream. Its first wake places the placeholder and serves, and
// the replica holds it after the first sync (Litestream added its own
// tables, so the replica is a database lease.CheckDB accepts). Once it
// has served (GoodVersion set): (a) a wake on the same box uses the warm
// file, with no refusal and no new placeholder; (b) with the local
// database gone (a new box, a lost disk), Restore restores it from the
// replica, lease.CheckDB passes, and the wake serves; (c) with the
// replica gone too, the wake refuses with errRootfsReplicaMissing, starts
// nothing and places nothing.
func TestRootfsAppWithoutSQLiteRestarts(t *testing.T) {
	a, bb, ctl, rt := bucketService(t)
	rig := bb.rig
	wake := func() error {
		done, err := a.beginRequest(context.Background(), rt)
		if err == nil {
			done()
		}
		return err
	}

	// The first boot.
	if err := wake(); err != nil {
		t.Fatalf("first wake: %v; calls:\n%s", err, ctl.joined())
	}
	if bb.placements() != 1 || rig.syncs != 1 {
		t.Fatalf("placements %d, first uploads %d; want 1, 1", bb.placements(), rig.syncs)
	}
	sleepEntry(t, a, rt.Host)
	// What the replica holds, restored aside: the placeholder plus
	// Litestream's own tables, which lease.CheckDB accepts.
	aside := filepath.Join(t.TempDir(), "aside.db")
	if ok, err := rig.restore(context.Background(), aside); !ok || err != nil {
		t.Fatalf("the replica holds nothing after the first sync: %v %v", ok, err)
	}
	if err := lease.CheckDB(aside); err != nil || !hasTable(t, aside, "_litestream_seq") {
		t.Fatalf("the replicated placeholder: CheckDB %v, _litestream_seq %v", err, hasTable(t, aside, "_litestream_seq"))
	}
	rig.restores = 0
	rt.GoodVersion = "v1" // it has served

	t.Run("a: warm on the same box", func(t *testing.T) {
		if err := wake(); err != nil {
			t.Fatalf("wake: %v", err)
		}
		if bb.placements() != 1 || rig.restores != 0 {
			t.Fatalf("placements %d, restores %d; want no new placeholder and no restore", bb.placements(), rig.restores)
		}
		sleepEntry(t, a, rt.Host)
	})
	t.Run("b: the local database is gone", func(t *testing.T) {
		removeLocal(t, rt.DBPath)
		if err := wake(); err != nil {
			t.Fatalf("wake from the replica: %v", err)
		}
		if rig.restores != 1 || bb.placements() != 1 {
			t.Fatalf("restores %d, placements %d; want the replica restored and no new placeholder", rig.restores, bb.placements())
		}
		sleepEntry(t, a, rt.Host)
	})
	t.Run("c: the replica is gone too", func(t *testing.T) {
		removeLocal(t, rt.DBPath)
		if err := os.RemoveAll(filepath.Join(rig.dir, "replica")); err != nil {
			t.Fatal(err)
		}
		starts := len(ctl.started())
		err := wake()
		if !errors.Is(err, errRootfsReplicaMissing) {
			t.Fatalf("wake = %v, want errRootfsReplicaMissing", err)
		}
		if len(ctl.started()) != starts || bb.placements() != 1 {
			t.Fatalf("starts %d -> %d, placements %d: a served row booted or got a placeholder", starts, len(ctl.started()), bb.placements())
		}
		if _, err := os.Stat(rt.DBPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a database was written: %v", err)
		}
	})
}

// A restore that reports success but leaves something that is not a
// database with a schema never serves a served rootfs row: a zero-length
// file, a damaged file, and a bare placeholder that never replicated
// Litestream's tables are each refused by lease.CheckDB, quarantined, and
// the wake starts nothing (never the fresh && GoodVersion path bypassed).
func TestRestoredRootfsReplicaMustPassCheckDB(t *testing.T) {
	for name, write := range map[string]func(t *testing.T, path string){
		"zero-length": func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"damaged": func(t *testing.T, path string) {
			raw, err := emptySQLiteDB()
			if err != nil {
				t.Fatal(err)
			}
			raw = append([]byte(nil), raw...)
			for i := 100; i < len(raw); i += 7 {
				raw[i] ^= 0xa5
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"bare placeholder": func(t *testing.T, path string) {
			raw, err := emptySQLiteDB()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, bb, ctl, rt := bucketService(t)
			restoreReplica = func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
				if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
					return false, err
				}
				write(t, dbPath)
				return true, nil
			}
			rt.GoodVersion = "v1"
			_, err := a.beginRequest(context.Background(), rt)
			if err == nil || !strings.Contains(err.Error(), "corrupt") {
				t.Fatalf("wake = %v, want the restored replica refused as corrupt", err)
			}
			if len(ctl.started()) != 0 || bb.placements() != 0 {
				t.Fatalf("starts %d, placements %d: a served row booted on a bad restore", len(ctl.started()), bb.placements())
			}
			if _, err := os.Stat(rt.DBPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the bad restore is still the live database: %v", err)
			}
		})
	}
}
