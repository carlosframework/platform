package lease_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
	_ "modernc.org/sqlite"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

// haHeld is an HA lease on prefix, taken on a first wake by box a. The
// test has run haBox.
func haHeld(t *testing.T, fx *leasetest.LockFixture, prefix string) *lease.Held {
	t.Helper()
	return haHeldTTL(t, fx, prefix, lease.LeaseTTL)
}

func haHeldTTL(t *testing.T, fx *leasetest.LockFixture, prefix string, ttl time.Duration) *lease.Held {
	t.Helper()
	h, err := lease.AcquireHATTL(ctx, fx.Bucket, prefix, "", hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1"}, hafresh.Proofs{LocalEligible: func() bool { return true }}, ttl)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// tempDB is a WAL-mode SQLite database with a few rows.
func tempDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{`PRAGMA journal_mode=WAL`, `CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		if _, err := db.Exec(`INSERT INTO t (body) VALUES (?)`, fmt.Sprintf("row-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// haReplicatorTTL is haHeld replicating a fresh database to a local
// replica directory, so the fixture sees only the lock's requests.
func haReplicatorTTL(t *testing.T, fx *leasetest.LockFixture, prefix string, ttl time.Duration) *lease.Replicator {
	t.Helper()
	h := haHeldTTL(t, fx, prefix, ttl)
	lease.SetReplicaClientForTest(h, lsfile.NewReplicaClient(t.TempDir()))
	r, err := h.Replicate(ctx, tempDB(t), 0)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func haReplicator(t *testing.T, fx *leasetest.LockFixture, prefix string) *lease.Replicator {
	t.Helper()
	return haReplicatorTTL(t, fx, prefix, lease.LeaseTTL)
}

func isMarkerBody(_ string, b []byte) bool { return bytes.Contains(b, []byte("carlos_release")) }

func lockView(t *testing.T, fx *leasetest.LockFixture, prefix string) hafresh.View {
	t.Helper()
	v, err := hafresh.DecodeLock(fx.LockBody(prefix), "")
	if err != nil {
		t.Fatalf("%s: %v", prefix, err)
	}
	return v
}

// r2.1: Release before replication, and Close after it, leave unclean
// markers; nothing deletes an HA lock.
func TestHAReleaseAndCloseNeverDelete(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	if err := haHeld(t, fx, "instances/a").Release(ctx); err != nil {
		t.Fatal(err)
	}
	if err := haReplicator(t, fx, "instances/b").Close(ctx); err != nil { // cleanup after replication started
		t.Fatal(err)
	}
	for _, p := range []string{"instances/a", "instances/b"} {
		v := lockView(t, fx, p)
		if v.Absent || v.Lock.Release == nil || v.Lock.Release.Clean || v.Lock.Release.Box != "a" || v.Lock.Release.Lifetime != "L1" {
			t.Fatalf("%s: %+v", p, v)
		}
	}
	if m := lockView(t, fx, "instances/b").Lock.Release; m.TXID == 0 {
		t.Fatalf("Close's marker carries no TXID: %+v", m)
	}
	if slices.ContainsFunc(fx.Requests(), func(s string) bool { return strings.HasPrefix(s, "DELETE") }) {
		t.Fatal("HA lock deleted")
	}
}

func TestCleanReleaseMarker(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	r := haReplicator(t, fx, "instances/h")
	txid, err := r.Finish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.HA() || txid == 0 {
		t.Fatalf("HA %v txid %d", r.HA(), txid)
	}
	gen := lockView(t, fx, "instances/h").Lock.Generation
	if err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Box: "a", IID: "i-a", TXID: txid, FilesGen: "3:ab", Clean: true}); err != nil {
		t.Fatal(err)
	}
	if v := lockView(t, fx, "instances/h"); !v.Lock.Release.Clean || v.Lock.Release.TXID != txid || v.Lock.Release.FilesGen != "3:ab" || v.Lock.Generation != gen {
		t.Fatalf("%+v", v)
	}
	// A clean marker needs the final sync: a replicator whose Finish
	// never ran (or failed) cannot write one.
	r2 := haReplicator(t, fx, "instances/h2")
	r2.Abandon(ctx) // the store is gone: the final sync cannot succeed
	if err := r2.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true}); err != nil {
		t.Fatal(err)
	}
	if v := lockView(t, fx, "instances/h2"); v.Lock.Release == nil || v.Lock.Release.Clean {
		t.Fatalf("clean without a final sync: %+v", v)
	}
}

func TestFailedMarkerIsAnObligationExpiryNeverDischarges(t *testing.T) {
	dir := haBox(t)
	fx := leasetest.NewLockFixture(t)
	r := haReplicatorTTL(t, fx, "instances/h", 2*time.Second)
	if _, err := r.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	// Not FailNext: a renewal could use that up. The SDK retries 5xx by
	// itself, so the fault is one it does not retry.
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, isMarkerBody)
	err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true})
	var oe *lease.ObligationError
	if !errors.As(err, &oe) || oe.Obligation.ETag == "" {
		t.Fatal(err)
	}
	if len(dirFiles(t, dir)) != 1 || len(lease.PendingObligations()) != 1 {
		t.Fatal("not persisted before the error returned")
	}
	time.Sleep(3 * time.Second) // the lease it releases has expired
	if err := lease.RetryObligation(ctx, oe.Obligation); err != nil {
		t.Fatalf("retry after expiry: %v", err)
	}
	if v := lockView(t, fx, "instances/h"); v.Lock.Release == nil || !v.Lock.Release.Clean {
		t.Fatalf("%+v", v)
	}
}

// r3.3: every failed HA release is persisted inside lease, from
// Held.Release and from Replicator.Close alike.
func TestEveryFailedHAReleaseIsPersisted(t *testing.T) {
	dir := haBox(t)
	fx := leasetest.NewLockFixture(t)
	h := haHeld(t, fx, "instances/a")
	r := haReplicator(t, fx, "instances/b")
	for _, rel := range []func() error{func() error { return h.Release(ctx) }, func() error { return r.Close(ctx) }} {
		fx.FailNextMatching(http.MethodPut, http.StatusForbidden, isMarkerBody)
		var oe *lease.ObligationError
		if err := rel(); !errors.As(err, &oe) {
			t.Fatalf("want an ObligationError: %v", err)
		}
	}
	got := lease.PendingObligations()
	if len(got) != 2 || got[0].Key != "instances/a/lock.json" || got[1].Key != "instances/b/lock.json" || len(dirFiles(t, dir)) != 2 {
		t.Fatalf("pending %+v, files %v", got, dirFiles(t, dir))
	}
}

// A release whose lock another box has taken since (412) is settled: no
// obligation, and the other box's lock stands.
func TestHAReleaseOverATakenLockOwesNothing(t *testing.T) {
	dir := haBox(t)
	fx := leasetest.NewLockFixture(t)
	h := haHeld(t, fx, "instances/h")
	theirs := leaseBody(hafresh.OwnerFor(hafresh.Self{Ref: "c", IID: "i-c"}, 1, true), time.Now().Add(time.Hour))
	fx.PutLock("instances/h", theirs)
	if err := h.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(fx.LockBody("instances/h"), theirs) || len(lease.PendingObligations()) != 0 || len(dirFiles(t, dir)) != 0 {
		t.Fatal("a released lease that was no longer ours left an obligation or a write")
	}
}

// G8: RetryPending retries a pending obligation a minute after it failed,
// then doubling, to at most ten minutes; one PUT per retry.
func TestRetryPendingBackoff(t *testing.T) {
	dir := haBox(t)
	t0 := time.Now()
	now := t0
	t.Cleanup(lease.SetOwedClockForTest(func() time.Time { return now }))
	fx := leasetest.NewLockFixture(t)
	h := haHeld(t, fx, "instances/h")
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, isMarkerBody)
	if err := h.Release(ctx); err == nil {
		t.Fatal("release did not fail")
	}
	puts := func(at time.Duration, fail bool) int {
		t.Helper()
		now = t0.Add(at)
		if fail {
			fx.FailNextMatching(http.MethodPut, http.StatusForbidden, isMarkerBody)
		}
		before := len(fx.Requests())
		err := lease.RetryPending(ctx)
		n := len(fx.Requests()) - before
		var oe *lease.ObligationError
		if n == 1 && fail != errors.As(err, &oe) {
			t.Fatalf("at %s: %v", at, err)
		}
		return n
	}
	for _, c := range []struct {
		at   time.Duration
		fail bool
		want int
	}{
		{0, false, 0},
		{59 * time.Second, false, 0},
		{time.Minute, true, 1}, // next in 2 min
		{2*time.Minute + 59*time.Second, false, 0},
		{3 * time.Minute, true, 1}, // next in 4 min
		{6*time.Minute + 59*time.Second, false, 0},
		{7 * time.Minute, true, 1}, // next in 8 min
		{14*time.Minute + 59*time.Second, false, 0},
		{15 * time.Minute, true, 1}, // next in 10 min, the cap
		{24*time.Minute + 59*time.Second, false, 0},
		{25 * time.Minute, true, 1}, // still 10 min
		{34*time.Minute + 59*time.Second, false, 0},
		{35 * time.Minute, false, 1}, // lands
		{60 * time.Minute, false, 0}, // nothing left
	} {
		if got := puts(c.at, c.fail); got != c.want {
			t.Fatalf("at %s: %d PUTs, want %d", c.at, got, c.want)
		}
	}
	if len(lease.PendingObligations()) != 0 || len(dirFiles(t, dir)) != 0 {
		t.Fatal("the landed obligation is still pending")
	}
	if v := lockView(t, fx, "instances/h"); v.Lock.Release == nil || v.Lock.Release.Clean {
		t.Fatalf("%+v", v)
	}
}

// G8/G11: the HA stream class captures the WAL every second. The interval
// reaches the store Replicate builds, not just the handle.
func TestStreamCaptureOneSecond(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	h := haHeld(t, fx, "instances/h")
	lease.SetReplicaClientForTest(h, lsfile.NewReplicaClient(t.TempDir()))
	h.SetMonitorInterval(time.Second)
	r, err := h.Replicate(ctx, tempDB(t), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close(ctx)
	if got := lease.MonitorIntervalForTest(r); got != time.Second {
		t.Fatalf("interval %s not applied", got)
	}
	r2 := haReplicator(t, fx, "instances/h2") // no SetMonitorInterval: today's 10 s
	defer r2.Close(ctx)
	if got := lease.MonitorIntervalForTest(r2); got != 10*time.Second {
		t.Fatalf("default interval %s", got)
	}
}

// recordingReplica logs each replica write as it starts and as it ends.
type recordingReplica struct {
	litestream.ReplicaClient
	rec func(string)
}

func (c *recordingReplica) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	c.rec("replica write")
	defer c.rec("replica write done")
	return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}

func addRows(t *testing.T, path string, n int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 0; i < n; i++ {
		if _, err := db.Exec(`INSERT INTO t (body) VALUES ('late')`); err != nil {
			t.Fatal(err)
		}
	}
}

// Review fix 1 (I1): Finish, Close and ReleaseMarker share one serialized
// finalization. A Close racing a Finish paused before its final sync
// waits for it, so no replica write starts or ends after the marker, and
// nothing syncs once the finalization has run.
func TestNoReplicaWriteAfterTheMarker(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	var mu sync.Mutex
	var events []string
	rec := func(e string) { mu.Lock(); events = append(events, e); mu.Unlock() }
	marker := func() bool {
		v, err := hafresh.DecodeLock(fx.LockBody("instances/h"), "")
		return err == nil && v.Lock.Release != nil
	}
	var once sync.Once
	fx.AfterWrite(func(m, _ string) {
		if m == http.MethodPut && marker() {
			once.Do(func() { rec("marker") })
		}
	})
	h := haHeld(t, fx, "instances/h")
	lease.SetReplicaClientForTest(h, &recordingReplica{ReplicaClient: lsfile.NewReplicaClient(t.TempDir()), rec: rec})
	path := tempDB(t)
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	addRows(t, path, 20) // the final sync has something to ship

	entered, resume := make(chan struct{}), make(chan struct{})
	t.Cleanup(lease.SetFinalSyncHookForTest(func() { close(entered); <-resume }))
	finished := make(chan error, 1)
	go func() { _, err := r.Finish(ctx); finished <- err }()
	<-entered // Finish holds the finalization, before its sync
	closed := make(chan error, 1)
	go func() { closed <- r.Close(ctx) }()
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if marker() {
			close(resume)
			t.Fatal("the marker was written while the final sync was still to come")
		}
	}
	close(resume)
	if err := <-finished; err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if err := <-closed; err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := r.SyncAndWait(ctx); !errors.Is(err, lease.ErrSpent) {
		t.Fatalf("SyncAndWait after the finalization: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	i := slices.Index(events, "marker")
	if i < 0 || i != len(events)-1 || !slices.Contains(events, "replica write") {
		t.Fatalf("events %v: want replica writes, then the marker last", events)
	}
	if v := lockView(t, fx, "instances/h"); v.Lock.Release.Clean || v.Lock.Release.TXID == 0 {
		t.Fatalf("%+v", v.Lock.Release)
	}
}

// Review fix 2: a marker PUT is one request per attempt. The SDK would
// retry a 503 by itself; the obligation queue owns the retries instead,
// through the release, RetryPending and AcquireHA's settle alike.
func TestMarkerPutIsOneRequestPerAttempt(t *testing.T) {
	dir := haBox(t)
	t0 := time.Now()
	now := t0
	t.Cleanup(lease.SetOwedClockForTest(func() time.Time { return now }))
	fx := leasetest.NewLockFixture(t)
	h := haHeld(t, fx, "instances/h")
	attempt := func(what string, f func() error) {
		t.Helper()
		fx.FailNextMatching(http.MethodPut, http.StatusServiceUnavailable, isMarkerBody)
		before := len(fx.Requests())
		err := f()
		var oe *lease.ObligationError
		if !errors.As(err, &oe) {
			t.Fatalf("%s: want an ObligationError, got %v", what, err)
		}
		if r := fx.Requests()[before:]; !slices.Equal(r, []string{"PUT instances/h/lock.json"}) {
			t.Fatalf("%s: requests %v, want one PUT", what, r)
		}
		if len(lease.PendingObligations()) != 1 || len(dirFiles(t, dir)) != 1 {
			t.Fatalf("%s: the obligation was not kept", what)
		}
	}
	attempt("release", func() error { return h.Release(ctx) })
	now = t0.Add(time.Minute)
	attempt("RetryPending", func() error { return lease.RetryPending(ctx) })
	attempt("AcquireHA's settle", func() error {
		_, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, hafresh.Proofs{LocalEligible: func() bool { return true }})
		return err
	})
}
