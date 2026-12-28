package lease_test

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

var errReplicaDown = errors.New("test: the replica is down")

// failingReplica is a local replica whose every call errors while down.
type failingReplica struct {
	litestream.ReplicaClient
	down atomic.Bool
}

func newFailingReplica(t *testing.T) *failingReplica {
	return &failingReplica{ReplicaClient: lsfile.NewReplicaClient(t.TempDir())}
}

func (c *failingReplica) Init(ctx context.Context) error {
	if c.down.Load() {
		return errReplicaDown
	}
	return c.ReplicaClient.Init(ctx)
}

func (c *failingReplica) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	if c.down.Load() {
		return nil, errReplicaDown
	}
	return c.ReplicaClient.LTXFiles(ctx, level, seek, useMetadata)
}

func (c *failingReplica) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	if c.down.Load() {
		return nil, errReplicaDown
	}
	return c.ReplicaClient.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
}

func (c *failingReplica) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if c.down.Load() {
		return nil, errReplicaDown
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}

func (c *failingReplica) DeleteLTXFiles(ctx context.Context, a []*ltx.FileInfo) error {
	if c.down.Load() {
		return errReplicaDown
	}
	return c.ReplicaClient.DeleteLTXFiles(ctx, a)
}

func (c *failingReplica) DeleteAll(ctx context.Context) error {
	if c.down.Load() {
		return errReplicaDown
	}
	return c.ReplicaClient.DeleteAll(ctx)
}

// hangingReplica is failingReplica whose untagged WriteLTXFile (one not
// inside the finalization) signals entered and blocks until its context
// ends. It records every replica write that reaches it, and counts the
// finalization's calls.
type hangingReplica struct {
	failingReplica
	// open passes writes straight through while set: Replicate's first
	// image must upload before it returns (replicate before start,
	// #1290), so a rig opens the replica for the start and closes it after.
	open      atomic.Bool
	entered   chan struct{}
	enterOnce sync.Once
	cancelled atomic.Int32 // hung writes whose context ended
	tagged    atomic.Int32 // calls inside the finalization that reached the client
	mu        sync.Mutex
	events    []string
}

func newHangingReplica(t *testing.T) *hangingReplica {
	return &hangingReplica{failingReplica: *newFailingReplica(t), entered: make(chan struct{})}
}

// started is fencedReplicator over c, with c open for the start only.
func (c *hangingReplica) started(t *testing.T, h *lease.Held) *fenceRig {
	t.Helper()
	c.open.Store(true)
	g := fencedReplicator(t, h, c)
	c.open.Store(false)
	return g
}

func (c *hangingReplica) rec(e string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}

func (c *hangingReplica) log() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.events)
}

func (c *hangingReplica) count(ctx context.Context) {
	if lease.FinalizingForTest(ctx) {
		c.tagged.Add(1)
	}
}

func (c *hangingReplica) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	c.count(ctx)
	return c.failingReplica.LTXFiles(ctx, level, seek, useMetadata)
}

func (c *hangingReplica) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	c.count(ctx)
	return c.failingReplica.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
}

func (c *hangingReplica) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if c.open.Load() {
		return c.failingReplica.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
	}
	c.count(ctx)
	c.rec("replica write")
	if !lease.FinalizingForTest(ctx) {
		c.enterOnce.Do(func() { close(c.entered) })
		<-ctx.Done()
		c.cancelled.Add(1)
		return nil, ctx.Err()
	}
	return c.failingReplica.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}

// fenceRig is an armed HA stream replicator whose fence the test ticks.
type fenceRig struct {
	r       *lease.Replicator
	path    string
	ticks   chan time.Time
	sampled chan bool
	t0      time.Time
	tripped bool
}

// fencedReplicator replicates a fresh database under h (haHeld, or
// haHeldTTL) through client, with the fence's ticks in the test's hands
// and the WAL captured only when the test asks (CaptureForTest).
func fencedReplicator(t *testing.T, h *lease.Held, client litestream.ReplicaClient) *fenceRig {
	t.Helper()
	return fencedReplicatorAt(t, h, client, tempDB(t))
}

func fencedReplicatorAt(t *testing.T, h *lease.Held, client litestream.ReplicaClient, path string) *fenceRig {
	t.Helper()
	lease.SetReplicaClientForTest(h, client)
	h.SetMonitorInterval(time.Hour)
	g := &fenceRig{path: path, ticks: make(chan time.Time), sampled: make(chan bool), t0: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)}
	t.Cleanup(lease.SetFenceTicksForTest(g.ticks, g.sampled))
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	g.r = r
	// Nothing uploads here unless a test asks. A daily snapshot writes a row
	// of ours, which would wait while the test's clock runs ahead.
	lease.HoldSnapshotsForTest(r)
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = r.Close(c)
	})
	if !r.FenceArmed() {
		t.Fatal("the fence is not armed on an HA stream replicator")
	}
	return g
}

// step ticks the fence at t0+k s and returns whether that sample tripped.
func (g *fenceRig) step(t *testing.T, k int) bool {
	t.Helper()
	if g.tripped {
		t.Fatalf("step %d after the trip", k)
	}
	select {
	case g.ticks <- g.t0.Add(time.Duration(k) * time.Second):
	case <-time.After(5 * time.Second):
		t.Fatalf("tick %d not taken", k)
	}
	select {
	case trip := <-g.sampled:
		g.tripped = trip
		return trip
	case <-time.After(5 * time.Second):
		t.Fatalf("tick %d not answered", k)
	}
	return false
}

// steps runs from..to and fails on any trip.
func (g *fenceRig) steps(t *testing.T, from, to int, each func(k int)) {
	t.Helper()
	for k := from; k <= to; k++ {
		if each != nil {
			each(k)
		}
		if g.step(t, k) {
			t.Fatalf("tripped at step %d", k)
		}
	}
}

func (g *fenceRig) capture(t *testing.T) {
	t.Helper()
	if err := lease.CaptureForTest(g.r); err != nil {
		t.Fatalf("capture: %v", err)
	}
}

func (g *fenceRig) syncAndWait(t *testing.T) {
	t.Helper()
	if err := g.r.SyncAndWait(ctx); err != nil {
		t.Fatalf("SyncAndWait: %v", err)
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func waitClosed(t *testing.T, ch <-chan struct{}, d time.Duration, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatalf("%s: not within %s", what, d)
	}
}

func TestWriteFenceArmedOnlyForHAStream(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	for i, c := range []struct {
		ha       bool
		interval time.Duration
		want     bool
	}{
		{true, 0, true},
		{true, 5 * time.Minute, false},
		{true, 24 * time.Hour, false},
		{false, 0, false},
	} {
		prefix := fmt.Sprintf("instances/armed-%d", i)
		var h *lease.Held
		if c.ha {
			h = haHeld(t, fx, prefix)
		} else {
			var err error
			if h, err = lease.AcquireTTL(ctx, fx.Bucket, prefix, "", lease.LeaseTTL); err != nil {
				t.Fatal(err)
			}
		}
		lease.SetReplicaClientForTest(h, lsfile.NewReplicaClient(t.TempDir()))
		r, err := h.Replicate(ctx, tempDB(t), c.interval)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.FenceArmed(); got != c.want {
			t.Fatalf("HA %v interval %s: armed %v, want %v", c.ha, c.interval, got, c.want)
		}
		if isClosed(r.Done()) {
			t.Fatal("Done closed before the replicator ended")
		}
		if err := r.Close(ctx); err != nil {
			t.Fatal(err)
		}
		waitClosed(t, r.Done(), time.Second, "Done after Close")
		if isClosed(r.Fenced()) {
			t.Fatal("Fenced closed without an event")
		}
	}
}

func TestWriteFenceTripsWithFailingUploads(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	c := newFailingReplica(t)
	g := fencedReplicator(t, haHeld(t, fx, "instances/f"), c)
	t.Cleanup(func() { c.down.Store(false) }) // before the rig's Close
	g.syncAndWait(t)                          // litestream holds the database from here (its WAL persists)
	c.down.Store(true)
	if g.step(t, 0) {
		t.Fatal("tripped at step 0")
	}
	for k := 1; k <= 32; k++ {
		addRows(t, g.path, 1)
		g.capture(t)
		trip := g.step(t, k)
		if k <= 31 && trip {
			t.Fatalf("tripped at step %d, want first at 32", k)
		}
		if k == 32 && !trip {
			t.Fatal("no trip at step 32")
		}
	}
	if !isClosed(g.r.Fenced()) {
		t.Fatal("Fenced not closed at the trip")
	}
	check := func() {
		t.Helper()
		err := g.r.Err()
		if !errors.Is(err, lease.ErrReplicaStale) || errors.Is(err, lease.ErrLost) {
			t.Fatalf("Err = %v, want ErrReplicaStale and not ErrLost", err)
		}
	}
	check()
	time.Sleep(2 * time.Second)
	check()
}

// Plan P1-2: the event does not depend on the renewer. A renewal failed
// first; the fence still fires, keeps that first error, and cancels the
// hung upload by itself. A release after it is unclean or owed.
func TestWriteFenceFiresAfterAnEarlierLoss(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	c := newHangingReplica(t)
	h := haHeldTTL(t, fx, "instances/f", 3*time.Second)
	g := c.started(t, h)
	addRows(t, g.path, 3)
	g.capture(t)
	waitClosed(t, c.entered, 10*time.Second, "the replica upload")
	fx.FailNth(http.MethodPut, 1, http.StatusForbidden) // the next lock PUT is the renewal
	waitClosed(t, g.r.Lost(), 10*time.Second, "the renewal's loss")
	first := g.r.Err()
	if first == nil || errors.Is(first, lease.ErrReplicaStale) {
		t.Fatalf("Err after the renewal failed = %v", first)
	}

	tripped := -1
	for k := 0; k <= 40 && tripped < 0; k++ {
		if g.step(t, k) {
			tripped = k
		}
	}
	if tripped < 0 {
		t.Fatal("no trip by step 40")
	}
	if !isClosed(g.r.Fenced()) {
		t.Fatal("Fenced not closed after an earlier loss")
	}
	if err := g.r.Err(); !errors.Is(err, first) || errors.Is(err, lease.ErrReplicaStale) {
		t.Fatalf("Err = %v, want the first error kept (%v)", err, first)
	}
	// The event alone cancels the hung upload: no release is running.
	deadline := time.Now().Add(5 * time.Second)
	for c.cancelled.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if c.cancelled.Load() == 0 {
		t.Fatal("the event did not cancel the hung upload")
	}

	rc, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	err := g.r.ReleaseMarker(rc, hafresh.Marker{V: 1, Clean: true})
	if d := time.Since(start); d > 6*time.Second {
		t.Fatalf("the release took %s on a 5 s budget", d)
	}
	var oe *lease.ObligationError
	if err != nil && !errors.As(err, &oe) {
		t.Fatalf("release: %v", err)
	}
	if err == nil {
		if v := lockView(t, fx, "instances/f"); v.Lock.Release == nil || v.Lock.Release.Clean {
			t.Fatalf("marker %+v, want unclean", v.Lock.Release)
		}
	}
}

func TestWriteFenceIdleNeverTrips(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	g := fencedReplicator(t, haHeld(t, fx, "instances/f"), lsfile.NewReplicaClient(t.TempDir()))
	g.syncAndWait(t)
	g.steps(t, 0, 119, nil)
}

func TestWriteFenceNoDatabaseNeverTrips(t *testing.T) {
	t.Run("no database file", func(t *testing.T) {
		haBox(t)
		fx := leasetest.NewLockFixture(t)
		path := filepath.Join(t.TempDir(), "app.db")
		g := fencedReplicatorAt(t, haHeld(t, fx, "instances/f"), lsfile.NewReplicaClient(t.TempDir()), path)
		g.steps(t, 0, 59, nil)
		if _, err := os.Stat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a WAL appeared: %v", err)
		}
	})
	t.Run("frameless WAL", func(t *testing.T) {
		haBox(t)
		fx := leasetest.NewLockFixture(t)
		path := tempDB(t)
		db := holdOpen(t, path)
		if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(path + "-wal")
		if err != nil || fi.Size() > 32 {
			t.Fatalf("WAL not frameless: %v %v", fi, err)
		}
		g := fencedReplicatorAt(t, haHeld(t, fx, "instances/f"), lsfile.NewReplicaClient(t.TempDir()), path)
		// Replicate's first sync (replicate before start, #1290) writes
		// litestream's own first frame and captures it; the rig's
		// one-hour monitor would ship it much later, so ship it here.
		g.syncAndWait(t)
		g.steps(t, 0, 59, nil)
	})
}

// holdOpen keeps a connection to path open for the test, so the -wal
// file outlives other connections' closes.
func holdOpen(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	return db
}

// Plan P1-1: frames in the WAL before the first sample, never captured.
func TestWriteFenceUncapturedAtFirstLook(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	c := newFailingReplica(t)
	path := tempDB(t)
	holdOpen(t, path)
	// The replica goes down once Replicate has started: its first sync
	// (replicate before start, #1290) needs it, and a start that cannot
	// reach it does not serve.
	g := fencedReplicatorAt(t, haHeld(t, fx, "instances/f"), c, path)
	c.down.Store(true)
	t.Cleanup(func() { c.down.Store(false) }) // before the rig's Close
	addRows(t, path, 3)
	if fi, err := os.Stat(path + "-wal"); err != nil || fi.Size() <= 32 {
		t.Fatalf("no frames in the WAL: %v %v", fi, err)
	}
	for k := 0; k <= 31; k++ {
		trip := g.step(t, k)
		if k <= 30 && trip {
			t.Fatalf("tripped at step %d, want first at 31", k)
		}
		if k == 31 && !trip {
			t.Fatal("no trip at step 31")
		}
	}
}

// walSalts is the WAL header's salts and the file's size.
func walSalts(t *testing.T, path string) (salt1, salt2 uint32, size int64) {
	t.Helper()
	b, err := os.ReadFile(path + "-wal")
	if err != nil || len(b) < 32 {
		t.Fatalf("read WAL: %d bytes, %v", len(b), err)
	}
	return binary.BigEndian.Uint32(b[16:20]), binary.BigEndian.Uint32(b[20:24]), int64(len(b))
}

// Review focus 2: a WAL restarted after a checkpoint (new salts, the file
// not shrunk), one write, then idle, store healthy: never fenced.
func TestWriteFenceCheckpointRestartThenIdle(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	g := fencedReplicator(t, haHeld(t, fx, "instances/f"), lsfile.NewReplicaClient(t.TempDir()))
	g.syncAndWait(t)
	addRows(t, g.path, 50)
	g.syncAndWait(t)
	s1, s2, size := walSalts(t, g.path)
	if err := lease.CheckpointForTest(g.r, litestream.CheckpointModeRestart); err != nil {
		t.Fatal(err)
	}
	if g.step(t, 0) {
		t.Fatal("tripped at step 0")
	}
	// One step interval: a write, its capture and its upload.
	addRows(t, g.path, 1)
	g.capture(t)
	g.syncAndWait(t)
	n1, n2, nsize := walSalts(t, g.path)
	if n1 == s1 && n2 == s2 {
		t.Fatal("case not reached: the WAL did not restart (salts unchanged)")
	}
	if nsize < size {
		t.Fatalf("case not reached: the WAL shrank from %d to %d bytes", size, nsize)
	}
	g.steps(t, 1, 60, nil)
}

// Review focus 3: an outage shorter than 30 s, with writes.
func TestWriteFenceShortOutageNoTrip(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	c := newFailingReplica(t)
	g := fencedReplicator(t, haHeld(t, fx, "instances/f"), c)
	g.syncAndWait(t)
	if g.step(t, 0) {
		t.Fatal("tripped at step 0")
	}
	g.steps(t, 1, 80, func(k int) {
		c.down.Store(k <= 20)
		addRows(t, g.path, 1)
		g.capture(t)
		if k >= 21 {
			g.syncAndWait(t)
		}
	})
}

// G6-1.3, G6-2.3, Astra branch R1 P2: a clean release started behind a
// hung monitor upload finishes within its own deadline with no event:
// the finalization takes the replica (the gate cancels the hung upload),
// makes its own sync, which fails while the store is down, and is
// unclean; its marker is owed when the PUT fails. Fence time stays at
// step 0, nowhere near the 30 s limit.
func TestWriteFenceReleaseKeepsItsDeadlineBehindAHungUpload(t *testing.T) {
	dir := haBox(t)
	now := time.Now()
	t.Cleanup(lease.SetOwedClockForTest(func() time.Time { return now }))
	fx := leasetest.NewLockFixture(t)
	c := newHangingReplica(t)
	g := c.started(t, haHeld(t, fx, "instances/f"))
	addRows(t, g.path, 5)
	g.capture(t)
	waitClosed(t, c.entered, 10*time.Second, "the replica upload")
	if g.step(t, 0) {
		t.Fatal("tripped at step 0")
	}
	fx.FailNextMatching(http.MethodPut, http.StatusServiceUnavailable, isMarkerBody)
	c.down.Store(true)
	lockPUTs := func() int {
		n := 0
		for _, r := range fx.Requests() {
			if r == "PUT instances/f/lock.json" {
				n++
			}
		}
		return n
	}
	putsBefore := lockPUTs()
	// Every marker submission (the release's and each retry's) goes in
	// the same log as the replica writes: none may follow the first.
	t.Cleanup(lease.SetMarkerPutHookForTest(func() { c.rec("marker attempt") }))
	noWriteAfterTheMarker := func(when string) {
		t.Helper()
		ev := c.log()
		i := slices.Index(ev, "marker attempt")
		if i < 0 {
			t.Fatalf("%s: no marker attempt recorded: %v", when, ev)
		}
		if slices.Contains(ev[i+1:], "replica write") {
			t.Fatalf("%s: a replica write after the first marker attempt: %v", when, ev)
		}
	}

	const budget = 3 * time.Second
	rc, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	released := make(chan error, 1)
	start := time.Now()
	go func() { released <- g.r.ReleaseMarker(rc, hafresh.Marker{V: 1, Clean: true}) }()
	var err error
	select {
	case err = <-released:
	case <-time.After(budget + time.Second):
		t.Fatalf("the release did not return within its %s deadline (+1 s)", budget)
	}
	t.Logf("release returned after %s", time.Since(start).Round(time.Millisecond))
	if isClosed(g.r.Fenced()) {
		t.Fatal("the fence fired: the release must not need it")
	}
	if c.cancelled.Load() == 0 {
		t.Fatal("the hung upload was not cancelled by the finalization")
	}
	var oe *lease.ObligationError
	if !errors.As(err, &oe) {
		t.Fatalf("release = %v, want an ObligationError", err)
	}
	if n := len(lease.PendingObligations()); n != 1 || len(dirFiles(t, dir)) != 1 {
		t.Fatalf("%d pending obligations, want 1", n)
	}
	if !isClosed(g.r.Done()) {
		t.Fatal("Done not closed at the end of the finalization")
	}
	if c.tagged.Load() == 0 {
		t.Fatal("the finalization's own sync never reached the replica client")
	}
	time.Sleep(500 * time.Millisecond)
	noWriteAfterTheMarker("after the release")
	finalTXID, _ := g.r.Finish(ctx) // the finalization's cached answer

	c.down.Store(false)
	if lockPUTs() == putsBefore {
		// The marker PUT never left (the release's budget was spent
		// inside the finalization), so the 503 is still armed: the
		// first retry meets it.
		now = now.Add(time.Minute)
		if err := lease.RetryPending(ctx); !errors.As(err, &oe) {
			t.Fatalf("first retry = %v, want the armed 503", err)
		}
	}
	now = now.Add(10 * time.Minute)
	if err := lease.RetryPending(ctx); err != nil {
		t.Fatalf("RetryPending: %v", err)
	}
	time.Sleep(500 * time.Millisecond)
	noWriteAfterTheMarker("after the retries")
	if n := len(slices.DeleteFunc(c.log(), func(e string) bool { return e != "marker attempt" })); n < 2 {
		t.Fatalf("%d marker attempts recorded, want the release's and its retries'", n)
	}
	v := lockView(t, fx, "instances/f")
	if v.Lock.Release == nil || v.Lock.Release.Clean || v.Lock.Release.TXID != finalTXID {
		t.Fatalf("marker %+v, want unclean at the finalization's TXID %d", v.Lock.Release, finalTXID)
	}
}

// slowReplica delays each upload outside the finalization by delay
// (until its context ends), then makes it: a slow store, not a dead one.
type slowReplica struct {
	litestream.ReplicaClient
	delay   time.Duration
	entered chan struct{}
	once    sync.Once
}

func (c *slowReplica) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if !lease.FinalizingForTest(ctx) {
		c.once.Do(func() { close(c.entered) })
		select {
		case <-time.After(c.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}

// Astra branch R1 P2, the clean side: the finalization takes the replica
// from a monitor upload in flight (slow, not dead) and stores it with its
// own sync. The release stays clean and finalized, at the local TXID, and
// does not wait for the slow upload.
func TestWriteFenceCleanReleaseStaysCleanAndFast(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	c := &slowReplica{ReplicaClient: lsfile.NewReplicaClient(t.TempDir()), delay: 3 * time.Second, entered: make(chan struct{})}
	g := fencedReplicator(t, haHeld(t, fx, "instances/f"), c)
	addRows(t, g.path, 5)
	g.capture(t) // the monitor starts its (slow) upload
	waitClosed(t, c.entered, 10*time.Second, "the monitor's upload")
	start := time.Now()
	if err := g.r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true, Finalized: true}); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	t.Logf("clean release with a 3 s upload in flight: %s", took.Round(time.Millisecond))
	if took > time.Second {
		t.Fatalf("the clean release took %s: it waited for the monitor's upload", took)
	}
	txid, err := g.r.Finish(ctx)
	if err != nil || txid == 0 {
		t.Fatalf("finalization (%d, %v)", txid, err)
	}
	v := lockView(t, fx, "instances/f")
	if m := v.Lock.Release; m == nil || !m.Clean || !m.Finalized || m.TXID != txid {
		t.Fatalf("marker %+v, want clean and finalized at %d", m, txid)
	}
	if isClosed(g.r.Fenced()) {
		t.Fatal("the fence fired")
	}
}

// fenceAtTheLine brings a failing-replica rig to the step before its trip
// (step 31 trips): a write captured at step 1 that the store never got.
func fenceAtTheLine(t *testing.T, fx *leasetest.LockFixture) (*fenceRig, *failingReplica) {
	t.Helper()
	c := newFailingReplica(t)
	g := fencedReplicator(t, haHeld(t, fx, "instances/f"), c)
	t.Cleanup(func() { c.down.Store(false) })
	g.syncAndWait(t)
	c.down.Store(true)
	g.steps(t, 0, 0, nil)
	addRows(t, g.path, 1)
	g.capture(t)
	g.steps(t, 1, 31, nil)
	return g, c
}

// stepTrip sends tick 32 (the trip) without waiting for its answer.
func (g *fenceRig) stepTrip(t *testing.T) {
	t.Helper()
	select {
	case g.ticks <- g.t0.Add(32 * time.Second):
	case <-time.After(5 * time.Second):
		t.Fatal("tick 32 not taken")
	}
}

func (g *fenceRig) answer(t *testing.T) bool {
	t.Helper()
	select {
	case v := <-g.sampled:
		g.tripped = v
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("the trip was not answered")
	}
	return false
}

// Astra branch R1 P1, the fence first: a trip that has marked itself,
// even before it has closed anything or latched the renewer, poisons the
// finalization's decision, so a release on a store that is back is
// unclean and not finalized.
func TestWriteFenceFirstPoisonsTheFinalization(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	marked, resume := make(chan struct{}), make(chan struct{})
	t.Cleanup(lease.SetFenceTripHooksForTest(func() {}, func() { close(marked); <-resume }))
	g, c := fenceAtTheLine(t, fx)
	g.stepTrip(t)
	waitClosed(t, marked, 5*time.Second, "the trip's mark")
	c.down.Store(false) // the store is back; the final sync succeeds
	if err := g.r.Err(); err != nil {
		t.Fatalf("the renewer latched before the trip acted: %v", err)
	}
	if err := g.r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true, Finalized: true}); err != nil {
		t.Fatal(err)
	}
	close(resume)
	if !g.answer(t) {
		t.Fatal("tick 32 did not trip")
	}
	v := lockView(t, fx, "instances/f")
	if m := v.Lock.Release; m == nil || m.Clean || m.Finalized {
		t.Fatalf("marker %+v, want unclean and not finalized", m)
	}
	if _, err := g.r.Finish(ctx); !errors.Is(err, lease.ErrReplicaStale) {
		t.Fatalf("finalization = %v, want it poisoned with ErrReplicaStale", err)
	}
	waitClosed(t, g.r.Fenced(), time.Second, "Fenced after the trip resumed")
}

// Astra branch R1 P1, the finalization first: a trip that passed its
// Done check but reaches the ordering after the finalization decided does
// nothing: no event, no latch, and the marker stands as the finalization
// decided.
func TestWriteFenceAfterTheFinalizationIsANoOp(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	entered, resume := make(chan struct{}), make(chan struct{})
	var markedRan atomic.Bool
	t.Cleanup(lease.SetFenceTripHooksForTest(func() { close(entered); <-resume }, func() { markedRan.Store(true) }))
	g, c := fenceAtTheLine(t, fx)
	g.stepTrip(t)
	waitClosed(t, entered, 5*time.Second, "the trip's entry")
	c.down.Store(false)
	txid, err := g.r.Finish(ctx) // decides, clean
	if err != nil {
		t.Fatalf("finalization: %v", err)
	}
	close(resume)
	g.answer(t) // the trip has run
	if markedRan.Load() || isClosed(g.r.Fenced()) {
		t.Fatal("a trip after the finalization's decision fired")
	}
	if err := g.r.Err(); errors.Is(err, lease.ErrReplicaStale) {
		t.Fatalf("Err = %v after a no-op trip", err)
	}
	if err := g.r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true, Finalized: true}); err != nil {
		t.Fatal(err)
	}
	v := lockView(t, fx, "instances/f")
	if m := v.Lock.Release; m == nil || !m.Clean || !m.Finalized || m.TXID != txid {
		t.Fatalf("marker %+v, want clean and finalized at %d", m, txid)
	}
}

// Fable branch R1 P2-1, with litestream's real monitor (1 s capture, its
// own backoff) and the real 1 s fence ticker: a 20 s outage of
// fast-failing requests, with a write at its start, must not fence (the
// fence's own sync gets the write stored once the store is back, where
// litestream's backoff alone would wait until about 31-36 s); a 40 s one
// fences on time. Both run at once, about 40 s.
func TestWriteFenceRealMonitorShortOutage(t *testing.T) {
	if testing.Short() {
		t.Skip("about 40 s of real time")
	}
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	rig := func(prefix string) (*lease.Replicator, string, *failingReplica) {
		c := newFailingReplica(t)
		h := haHeld(t, fx, prefix)
		lease.SetReplicaClientForTest(h, c)
		h.SetMonitorInterval(time.Second) // the HA stream class's capture
		path := tempDB(t)
		r, err := h.Replicate(ctx, path, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cc, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = r.Close(cc)
		})
		t.Cleanup(func() { c.down.Store(false) })
		if err := r.SyncAndWait(ctx); err != nil {
			t.Fatal(err)
		}
		return r, path, c
	}
	short, shortPath, shortC := rig("instances/short")
	long, longPath, longC := rig("instances/long")
	shortC.down.Store(true)
	longC.down.Store(true)
	start := time.Now()
	addRows(t, shortPath, 1)
	addRows(t, longPath, 1)

	shortUp := time.AfterFunc(20*time.Second, func() { shortC.down.Store(false) })
	defer shortUp.Stop()
	select {
	case <-long.Fenced():
		at := time.Since(start)
		t.Logf("the 40 s outage fenced at %s", at.Round(100*time.Millisecond))
		if at < 30*time.Second || at > 35*time.Second {
			t.Fatalf("the 40 s outage fenced at %s, want 30-35 s after the write", at)
		}
	case <-short.Fenced():
		t.Fatalf("the 20 s outage fenced at %s", time.Since(start).Round(100*time.Millisecond))
	case <-time.After(40 * time.Second):
		t.Fatal("the 40 s outage did not fence")
	}
	// The short one is well past its own trip time by now.
	select {
	case <-short.Fenced():
		t.Fatal("the 20 s outage fenced")
	case <-time.After(2 * time.Second):
	}
	if err := short.Err(); err != nil {
		t.Fatalf("the 20 s outage's replicator: %v", err)
	}
}

// Fable branch R1 P2-3: a transaction that spills frames into the WAL
// and runs longer than 30 s on a healthy store is not fenced: its frames
// past the captured end commit nothing yet. Once it commits and is
// stored, still nothing trips.
func TestWriteFenceLongSpillNeverTrips(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	g := fencedReplicator(t, haHeld(t, fx, "instances/f"), lsfile.NewReplicaClient(t.TempDir()))
	g.syncAndWait(t)
	_, _, before := walSalts(t, g.path)
	db := holdOpen(t, g.path)
	if _, err := db.Exec(`PRAGMA cache_size=8`); err != nil { // a tiny page cache: the transaction spills
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	blob := strings.Repeat("x", 8000)
	for i := 0; i < 200; i++ {
		if _, err := tx.Exec(`INSERT INTO t (body) VALUES (?)`, blob); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, during := walSalts(t, g.path); during <= before+64*1024 {
		t.Fatalf("case not reached: the WAL grew from %d to only %d bytes inside the transaction", before, during)
	}
	g.steps(t, 0, 60, nil) // the transaction is open throughout
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	g.capture(t)
	g.syncAndWait(t)
	g.steps(t, 61, 100, nil)
}

func TestWriteFenceEndsWithTheReplicator(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	g := fencedReplicator(t, haHeld(t, fx, "instances/f"), lsfile.NewReplicaClient(t.TempDir()))
	if g.step(t, 0) {
		t.Fatal("tripped at step 0")
	}
	if err := g.r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if !isClosed(g.r.Done()) {
		t.Fatal("Done not closed after Close")
	}
	select {
	case g.ticks <- g.t0.Add(time.Second):
		t.Fatal("the fence still takes ticks after Close")
	case <-time.After(500 * time.Millisecond):
	}
	if isClosed(g.r.Fenced()) {
		t.Fatal("Fenced closed by Close")
	}
}
