package lease_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

// Astra round 1, High 4 (HA): an HA lease's Replicate across a gap (the
// process migrated before replication began) snapshots like any other, so
// the newest restore is whole (discussion #1290).
func TestHAReplicateAcrossGapRestoresWhole(t *testing.T) {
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

func openApp(t *testing.T, path string) *sql.DB {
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

func execOn(t *testing.T, d *sql.DB, q string) {
	t.Helper()
	if _, err := d.Exec(q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// serialClient is a replica client whose writes go one at a time.
type serialClient struct {
	litestream.ReplicaClient
	mu sync.Mutex
}

func (c *serialClient) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
}
