package lease_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

// An HA lease on the root layout numbers its uploads as any other, so a
// snapshot ahead of L0 hid them too. (A storage generation starts from a
// plan that leaves such a snapshot out: TestPlanStartSkipsSnapshotAboveL0.)
func TestHAStartBehindItsNewestSnapshotKeepsWhatItBacksUp(t *testing.T) {
	haBox(t)
	defer lease.SetStoreMonitorsOffForTest()()
	fx := leasetest.NewLockFixture(t)
	replica := t.TempDir()
	client := &serialClient{ReplicaClient: lsfile.NewReplicaClient(replica)}
	restore := func() string {
		t.Helper()
		opt := litestream.NewRestoreOptions()
		opt.OutputPath = filepath.Join(t.TempDir(), "restored.db")
		if err := litestream.NewReplicaWithClient(nil, lsfile.NewReplicaClient(replica)).Restore(ctx, opt); err != nil {
			t.Fatalf("restore: %v", err)
		}
		return opt.OutputPath
	}

	// A first wake, and then its snapshot as a lost box left it: forty
	// transactions on, their L0 files never uploaded.
	path := tempDB(t)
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
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	app.Close()
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(filepath.Join(replica, "ltx", "0", ltx.FormatFilename(1, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(replica, "ltx", "9"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(replica, "ltx", "9", ltx.FormatFilename(1, 40)), lease.ReheadedImageForTest(t, image, 40), 0o644); err != nil {
		t.Fatal(err)
	}

	// The next box, on an HA lease.
	path = restore()
	ha, err := lease.AcquireHATTL(ctx, fx.Bucket, "instances/ha", "", hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1"}, hafresh.Proofs{LocalEligible: func() bool { return true }}, lease.LeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	lease.SetReplicaClientForTest(ha, client)
	app = openApp(t, path)
	hr, err := ha.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	execOn(t, app, `INSERT INTO t (body) VALUES ('after the loss')`)
	if err := hr.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	app.Close()
	if err := hr.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true}); err != nil {
		t.Fatal(err)
	}

	d := openApp(t, restore())
	defer d.Close()
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM t WHERE body = 'after the loss'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("restored copy holds %d of the write after the loss (%v), want 1", n, err)
	}
}
