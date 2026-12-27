package lease_test

import (
	"context"
	"database/sql"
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

	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

// heldL0 is a local replica whose level 0 uploads wait, from TXID hold on,
// until release. Everything else, snapshots too, is stored at once.
type heldL0 struct {
	litestream.ReplicaClient
	hold      atomic.Uint64 // level 0 files from this TXID on wait (0: none)
	refuse    atomic.Uint64 // level 0 files from this TXID on fail (0: none)
	refused   atomic.Int64  // how many did
	onRefuse  func(n int64) // runs after each, nil for nothing
	hang      atomic.Uint64 // level 0 files from this TXID on wait until unhang (0: none)
	hung      atomic.Int64  // how many did
	unhang    chan struct{}
	snapDelay time.Duration // what a snapshot takes
	release   chan struct{}
	snapOnce  sync.Once
	snapshots chan struct{} // closed when a snapshot is stored under hold
	heldOnce  sync.Once
	held      chan struct{} // closed when the first upload waits
}

func newHeldL0(t *testing.T) *heldL0 {
	return &heldL0{ReplicaClient: lsfile.NewReplicaClient(t.TempDir()), release: make(chan struct{}), snapshots: make(chan struct{}), held: make(chan struct{}), unhang: make(chan struct{})}
}

func (c *heldL0) WriteLTXFile(ctx context.Context, level int, min, max ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if from := c.refuse.Load(); level == 0 && from > 0 && uint64(min) >= from {
		n := c.refused.Add(1)
		if c.onRefuse != nil {
			c.onRefuse(n)
		}
		return nil, errReplicaDown
	}
	if level == litestream.SnapshotLevel && c.snapDelay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(c.snapDelay):
		}
	}
	if from := c.hold.Load(); level == 0 && from > 0 && uint64(min) >= from {
		c.heldOnce.Do(func() { close(c.held) })
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.release:
		}
	}
	if from := c.hang.Load(); level == 0 && from > 0 && uint64(min) >= from {
		c.hung.Add(1)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.unhang:
		}
	}
	info, err := c.ReplicaClient.WriteLTXFile(ctx, level, min, max, r)
	if level == litestream.SnapshotLevel && err == nil && c.hold.Load() > 0 {
		c.snapOnce.Do(func() { close(c.snapshots) })
	}
	return info, err
}

// unproven replicates a database to c, stops, and drops the local
// litestream state: the next start cannot prove it continues the replica,
// takes the replica's newest file for its position and writes a snapshot.
func unproven(t *testing.T, fx *leasetest.LockFixture, c *heldL0) string {
	t.Helper()
	g := fencedReplicator(t, haHeld(t, fx, "instances/first"), c)
	addRows(t, g.path, 3)
	g.syncAndWait(t)
	if err := g.r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(filepath.Dir(g.path), ".activator-"+filepath.Base(g.path)+"-litestream")); err != nil {
		t.Fatal(err)
	}
	c.hold.Store(1)
	return g.path
}

// The write fence starts only once a start's own full image is in the
// store. The start that writes a snapshot also leaves the image as a level
// 0 file, and a fence armed while that is still uploading would stop an
// instance that has written nothing.
func TestWriteFenceStartsAfterTheFirstUpload(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	c := newHeldL0(t)
	path := unproven(t, fx, c)
	g := startWaitsForUpload(t, c, haHeld(t, fx, "instances/second"), path, c.snapshots)
	g.steps(t, 0, 60, nil) // nothing is owed: 60 s pass without a trip
}

// A start that continues the replica can owe an upload as large as the
// database too: what the process wrote before replication began, a
// migration, or a full image if the WAL restarted under the start's pin.
func TestWriteFenceStartsAfterAContinuousStartsUpload(t *testing.T) {
	fx, c, path := continuing(t)
	c.hold.Store(1)
	g := startWaitsForUpload(t, c, haHeld(t, fx, "instances/second"), path, c.held)
	g.syncAndWait(t) // litestream's own write after 8 MB, which the monitor takes
	g.steps(t, 0, 60, nil)
}

// A store that refuses that upload for a moment does not fail the start.
func TestFirstUploadIsRetried(t *testing.T) {
	fx, c, path := continuing(t)
	c.refuse.Store(1)
	c.onRefuse = func(n int64) {
		if n == 3 {
			c.refuse.Store(0)
		}
	}
	g := fencedReplicatorAt(t, haHeld(t, fx, "instances/second"), c, path)
	if n := c.refused.Load(); n != 3 || c.refuse.Load() != 0 {
		t.Errorf("the start returned after %d refused uploads, want 3 and then a stored one", n)
	}
	g.syncAndWait(t)
	g.steps(t, 0, 60, nil)
}

// The retries last the whole time they are given, to a try at its end.
func TestFirstUploadIsRetriedToTheEnd(t *testing.T) {
	fx, c, path := continuing(t)
	lease.SetFirstSyncTimeoutForTest(t, 3*time.Second) // tries at 0, 0.1, 0.3, 0.7, 1.5 and 3 s
	c.refuse.Store(1)
	c.onRefuse = func(n int64) {
		if n == 1 {
			time.AfterFunc(2200*time.Millisecond, func() { c.refuse.Store(0) })
		}
	}
	g := fencedReplicatorAt(t, haHeld(t, fx, "instances/second"), c, path)
	if c.refused.Load() == 0 {
		t.Error("no upload was refused")
	}
	g.syncAndWait(t)
}

// continuing replicates a database to its replica and stops cleanly. The
// next start is continuous, and its process writes 8 MB just before
// replication begins.
func continuing(t *testing.T) (*leasetest.LockFixture, *heldL0, string) {
	t.Helper()
	haBox(t)
	lease.SetContinuityDirForTest(t.TempDir())
	t.Cleanup(func() { lease.SetContinuityDirForTest("") })
	fx := leasetest.NewLockFixture(t)
	c := newHeldL0(t)
	first := fencedReplicator(t, haHeld(t, fx, "instances/first"), c)
	addRows(t, first.path, 3)
	first.syncAndWait(t)
	if err := first.r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	app, err := sql.Open("sqlite", first.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	app.SetMaxOpenConns(1)
	lease.SetContinuityDecidedForTest(t, func() {
		for _, q := range []string{`CREATE TABLE big (b BLOB)`, `INSERT INTO big VALUES (randomblob(8000000))`, `INSERT INTO t (body) VALUES ('after')`} {
			if _, err := app.Exec(q); err != nil {
				t.Error(err)
			}
		}
	})
	return fx, c, first.path
}

// startWaitsForUpload starts a fenced replicator whose level 0 uploads c
// holds, and fails if it returns before they are released, which is half a
// second after ready.
func startWaitsForUpload(t *testing.T, c *heldL0, h *lease.Held, path string, ready <-chan struct{}) *fenceRig {
	t.Helper()
	var once sync.Once
	release := func() { once.Do(func() { close(c.release) }) }
	t.Cleanup(release)
	early := make(chan bool, 1)
	returned := make(chan struct{})
	go func() {
		select {
		case <-ready:
		case <-returned:
			early <- true
			return
		}
		select {
		case <-returned:
			early <- true
		case <-time.After(500 * time.Millisecond):
			early <- false
		}
		release()
	}()
	g := fencedReplicatorAt(t, h, c, path)
	close(returned)
	if <-early {
		t.Error("the start returned with its own upload still running")
	}
	return g
}

// The image has a full image's time, and a start whose image does not
// make it fails instead of serving.
func TestFirstUploadThatHangsFailsTheStart(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	c := newHeldL0(t)
	path := unproven(t, fx, c)
	h := haHeld(t, fx, "instances/second")
	lease.SetReplicaClientForTest(h, c)
	h.SetMonitorInterval(time.Hour)
	lease.SetImageBudgetForTest(t, 300*time.Millisecond)
	t.Cleanup(func() { _ = h.Release(ctx) }) // a failed start leaves the lease held
	type result struct {
		r   *lease.Replicator
		err error
	}
	done := make(chan result, 1)
	go func() {
		r, err := h.Replicate(ctx, path, 0)
		done <- result{r, err}
	}()
	var got result
	select {
	case got = <-done:
		close(c.release)
	case <-time.After(20 * time.Second):
		close(c.release)
		t.Fatal("the start was still waiting after 20 s, on a 300 ms budget")
	}
	if got.err == nil {
		_ = got.r.Close(ctx)
		t.Fatal("the start served with its full image still uploading")
	}
	if !strings.Contains(got.err.Error(), "first upload") {
		t.Fatalf("the start failed with %v, want the upload named", got.err)
	}
}

// The snapshot and the level 0 image are two uploads of the database's
// size, and each has a full image's time to itself.
func TestFirstUploadHasABudgetOfItsOwn(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	c := newHeldL0(t)
	path := unproven(t, fx, c)
	const budget = 2 * time.Second
	c.snapDelay = budget * 3 / 4
	lease.SetImageBudgetForTest(t, budget)
	go func() {
		<-c.snapshots
		<-time.After(budget * 3 / 4) // what the image's upload takes
		close(c.release)
	}()
	g := fencedReplicatorAt(t, haHeld(t, fx, "instances/second"), c, path)
	g.steps(t, 0, 60, nil)
}

// The start waits for its image, not for what was written after it: a
// later file the store refuses, or that hangs, does not fail a start whose
// image is in.
func TestFirstUploadIgnoresLaterFiles(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		laterFile(t, func(c *heldL0, from uint64) { c.refuse.Store(from) }, func(c *heldL0) int64 { return c.refused.Load() })
	})
	t.Run("hangs", func(t *testing.T) {
		laterFile(t, func(c *heldL0, from uint64) { c.hang.Store(from) }, func(c *heldL0) int64 { return c.hung.Load() })
	})
}

// laterFile holds the start's image until a later file has been captured
// too, so whoever uploads goes from one to the other. stop sets what the
// later one meets, and met counts it.
func laterFile(t *testing.T, stop func(c *heldL0, from uint64), met func(c *heldL0) int64) {
	t.Helper()
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	c := newHeldL0(t)
	path := unproven(t, fx, c)
	lease.SetImageBudgetForTest(t, 5*time.Second)
	h := haHeld(t, fx, "instances/second")
	lease.SetReplicaClientForTest(h, c)
	h.SetMonitorInterval(20 * time.Millisecond)
	var once sync.Once
	letGo := func() { once.Do(func() { close(c.release) }) }
	t.Cleanup(letGo)
	lease.SetBeforeImageSyncForTest(t, func() {
		defer time.AfterFunc(200*time.Millisecond, letGo)
		// The process writes and the monitor captures it before the
		// image is stored. The image is let go once the start waits.
		newest := localL0(t, path)
		stop(c, newest+1)
		addRows(t, path, 1)
		tick, deadline := time.NewTicker(10*time.Millisecond), time.After(5*time.Second)
		defer tick.Stop()
		for localL0(t, path) == newest {
			select {
			case <-tick.C:
			case <-deadline:
				t.Error("the later write was not captured")
				return
			}
		}
	})
	r, err := h.Replicate(ctx, path, 0)
	for deadline := time.After(5 * time.Second); met(c) == 0; {
		select {
		case <-time.After(10 * time.Millisecond):
			continue
		case <-deadline:
			t.Error("no upload of the later file was tried")
		}
		break
	}
	c.refuse.Store(0)
	close(c.unhang)
	if err != nil {
		_ = h.Release(ctx)
		t.Fatalf("the start failed on a file after its image: %v", err)
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

// localL0 is the newest TXID among path's local level 0 files.
func localL0(t *testing.T, path string) uint64 {
	t.Helper()
	files, err := os.ReadDir(filepath.Join(filepath.Dir(path), ".activator-"+filepath.Base(path)+"-litestream", "ltx", "0"))
	if err != nil {
		t.Fatal(err)
	}
	var newest uint64
	for _, f := range files {
		if _, hi, err := ltx.ParseFilename(f.Name()); err == nil {
			newest = max(newest, uint64(hi))
		}
	}
	return newest
}

// Without a fence nothing is waited for: such a start serves once its
// snapshot is stored, as before.
func TestFirstUploadIsNotWaitedForWithoutAFence(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	c := newHeldL0(t)
	path := unproven(t, fx, c)
	h := haHeld(t, fx, "instances/second")
	lease.SetReplicaClientForTest(h, c)
	h.SetMonitorInterval(time.Hour)
	lease.SetImageBudgetForTest(t, 5*time.Second)
	r, err := h.Replicate(ctx, path, time.Hour)
	close(c.release)
	if err != nil {
		t.Fatal(err)
	}
	if r.FenceArmed() {
		t.Error("a fence on a start with a sync interval")
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
