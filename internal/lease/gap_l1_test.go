package lease_test

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

// #1786: the gap above, then an ordinary L1 compaction, as the hourly L1
// monitor (and its pass at store open) runs one. The L1 merged L0 files
// across the gap, whose L0 at the start was a partial delta (the gap's
// frames were checkpointed), and the restore took the start's snapshot,
// then that L1, and put back pages from before the gap: integrity_check
// "ok", the migrated table gone.
func TestHAReplicateAcrossGapThenL1RestoresWhole(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	replica := t.TempDir()
	path := tempDB(t)
	// One client for both wakes, its writes one at a time: the start's
	// snapshot and the store's own first snapshot can write the same file
	// together, which S3 takes whole and litestream's file client does not.
	client := &serialClient{ReplicaClient: lsfile.NewReplicaClient(replica)}

	// A first wake under an ordinary lease, closed cleanly.
	h, err := lease.Acquire(ctx, fx.Bucket, "instances/first", "")
	if err != nil {
		t.Fatal(err)
	}
	lease.SetReplicaClientForTest(h, client)
	app := openApp(t, path)
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	execOn(t, app, `INSERT INTO t (body) VALUES ('first wake')`)
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	app.Close()
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// The process migrates before replication starts.
	const rows = 20000
	app = openApp(t, path)
	execOn(t, app, `CREATE TABLE m (id INTEGER PRIMARY KEY, body TEXT)`)
	execOn(t, app, `CREATE INDEX m_body ON m(body)`)
	tx, err := app.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < rows; i++ {
		if _, err := tx.Exec(`INSERT INTO m (body) VALUES (?)`, strings.Repeat(fmt.Sprint(i), 40)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	execOn(t, app, `INSERT INTO t (body) VALUES ('after the migration')`)

	// The HA wake.
	ha, err := lease.AcquireHATTL(ctx, fx.Bucket, "instances/ha", "", hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1"}, hafresh.Proofs{LocalEligible: func() bool { return true }}, lease.LeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	lease.SetReplicaClientForTest(ha, client)
	hr, err := ha.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	execOn(t, app, `INSERT INTO t (body) VALUES ('ha wake')`)
	if err := hr.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lease.CompactForTest(hr, 1); err != nil {
		t.Fatalf("L1 compaction: %v", err)
	}
	app.Close()
	if err := hr.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true}); err != nil {
		t.Fatal(err)
	}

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
	if err := d.QueryRow(`SELECT count(*) FROM t WHERE body = 'ha wake'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("restored copy lacks the HA wake's write: %d, %v", n, err)
	}
}

// #1786 guard: after any start that cannot prove continuity, the first
// L0 file of the start is a full image of the database, so no compaction,
// at any level, can merge a partial delta with older L0 files. The gap,
// then L1 and L2 compactions over it, for both kinds of lease; each
// restores whole, and no L0 file at or after the start is a partial delta
// the compactions could have merged.
func TestUnprovenStartIsAFullImageSoNoCompactionSpansAGap(t *testing.T) {
	for _, ha := range []bool{false, true} {
		t.Run(fmt.Sprintf("ha=%v", ha), func(t *testing.T) {
			haBox(t)
			fx := leasetest.NewLockFixture(t)
			replica := t.TempDir()
			path := tempDB(t)
			client := &serialClient{ReplicaClient: lsfile.NewReplicaClient(replica)}
			h, err := lease.Acquire(ctx, fx.Bucket, "instances/first", "")
			if err != nil {
				t.Fatal(err)
			}
			lease.SetReplicaClientForTest(h, client)
			app := openApp(t, path)
			r, err := h.Replicate(ctx, path, 0)
			if err != nil {
				t.Fatal(err)
			}
			execOn(t, app, `INSERT INTO t (body) VALUES ('first wake')`)
			if err := r.SyncAndWait(ctx); err != nil {
				t.Fatal(err)
			}
			app.Close()
			if err := r.Close(ctx); err != nil {
				t.Fatal(err)
			}
			before := l0Files(t, replica)
			// The gap: a migration big enough to checkpoint the WAL while
			// nothing replicates.
			const rows = 20000
			app = openApp(t, path)
			execOn(t, app, `CREATE TABLE m (id INTEGER PRIMARY KEY, body TEXT)`)
			execOn(t, app, `CREATE INDEX m_body ON m(body)`)
			tx, err := app.Begin()
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < rows; i++ {
				if _, err := tx.Exec(`INSERT INTO m (body) VALUES (?)`, strings.Repeat(fmt.Sprint(i), 40)); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			var h2 *lease.Held
			if ha {
				h2, err = lease.AcquireHATTL(ctx, fx.Bucket, "instances/ha", "", hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1"}, hafresh.Proofs{LocalEligible: func() bool { return true }}, lease.LeaseTTL)
			} else {
				h2, err = lease.Acquire(ctx, fx.Bucket, "instances/second", "")
			}
			if err != nil {
				t.Fatal(err)
			}
			lease.SetReplicaClientForTest(h2, client)
			r2, err := h2.Replicate(ctx, path, 0)
			if err != nil {
				t.Fatal(err)
			}
			// The start's first L0 file is a full image.
			var start string
			for _, f := range l0Files(t, replica) {
				if !slices.Contains(before, f) {
					start = f
					break
				}
			}
			if start == "" || !lease.FullImageForTest(filepath.Join(replica, "ltx", "0", start)) {
				t.Fatalf("the unproven start's first L0 file %q is not a full image", start)
			}
			for i := 0; i < 3; i++ {
				execOn(t, app, `INSERT INTO t (body) VALUES ('after')`)
				if err := r2.SyncAndWait(ctx); err != nil {
					t.Fatal(err)
				}
			}
			for _, level := range []int{1, 2} {
				if err := lease.CompactForTest(r2, level); err != nil {
					t.Fatalf("L%d compaction: %v", level, err)
				}
			}
			// The compactions really include the start's image. Whether a file
			// also reaches below it depends on whether the store's own pass at
			// open compacted the earlier L0 first (it does on a busy CI worker);
			// either way the image is merged with the L0 after it.
			startTX, _, err := ltx.ParseFilename(start)
			if err != nil {
				t.Fatal(err)
			}
			spans := false
			for _, lvl := range []string{"1", "2"} {
				ents, _ := os.ReadDir(filepath.Join(replica, "ltx", lvl))
				for _, e := range ents {
					if lo, hi, err := ltx.ParseFilename(e.Name()); err == nil && lo <= startTX && startTX < hi {
						spans = true
					}
				}
			}
			if !spans {
				t.Fatalf("no L1 or L2 file includes the start at %s", startTX)
			}
			app.Close()
			if ha {
				if _, err := r2.Finish(ctx); err != nil {
					t.Fatal(err)
				}
				if err := r2.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true}); err != nil {
					t.Fatal(err)
				}
			} else if err := r2.Close(ctx); err != nil {
				t.Fatal(err)
			}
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
			var m int
			if err := d.QueryRow(`SELECT count(*) FROM m`).Scan(&m); err != nil || m != rows {
				t.Fatalf("restored %d of %d migrated rows (%v)", m, rows, err)
			}
		})
	}
}

// l0Files are the L0 file names in a file replica.
func l0Files(t *testing.T, replica string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(replica, "ltx", "0"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}
