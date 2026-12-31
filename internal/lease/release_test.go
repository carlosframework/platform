package lease_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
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
	h, err := lease.AcquireHATTL(ctx, fx.Bucket, prefix, "", hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1"}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}, ttl)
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
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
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

// A renewal that fails while the close writes to its own disk makes the
// release unclean, however far the uploads got: the next box waits a lease
// term. A box that keeps no open save marks removes none, and so has nothing
// to look out for after the record.
func TestFinishNoticesALeaseLostWhileItRecordsTheClose(t *testing.T) {
	for _, c := range []struct {
		write string
		marks bool
		fails bool
	}{{"record", false, true}, {"record", true, true}, {"mark", true, true}, {"mark", false, false}} {
		t.Run(fmt.Sprintf("%s/marks %v", c.write, c.marks), func(t *testing.T) {
			haBox(t)
			if c.marks {
				t.Cleanup(lease.SetOpenSaveDirForTest(filepath.Join(t.TempDir(), "marks")))
			}
			fx := leasetest.NewLockFixture(t)
			h := haHeld(t, fx, "instances/h")
			lease.SetReplicaClientForTest(h, lsfile.NewReplicaClient(t.TempDir()))
			path := tempDB(t)
			r, err := h.Replicate(ctx, path, 0)
			if err != nil {
				t.Fatal(err)
			}
			addRows(t, path, 3)
			lost := errors.New("renewal: AccessDenied")
			t.Cleanup(lease.SetCloseWriteHookForTest(func(w string) {
				if w == c.write {
					lease.LoseLeaseForTest(r, lost)
				}
			}))
			if _, err := r.Finish(ctx); errors.Is(err, lost) != c.fails || !c.fails && err != nil {
				t.Fatalf("Finish = %v, want the lost lease %v", err, c.fails)
			}
		})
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
		_, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }})
		return err
	})
}

// rowsIn counts t's rows in the database at path.
func rowsIn(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM t`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Fleet record labels R2: a fleet stop's final checkpoint must succeed
// before its lease is released. CloseProven's forced sync is load-bearing:
// while replica writes fail it answers ErrCheckpointUnproven and keeps the
// lease held and renewing, replication still running, so a later
// CloseProven over a healed bucket ships the last write and only then
// releases.
func TestCloseProvenKeepsTheLeaseWhenTheFinalSyncFails(t *testing.T) {
	fx := leasetest.NewLockFixture(t)
	prefix := "instances/proven.example.com"
	h, err := lease.Acquire(ctx, fx.Bucket, prefix, "")
	if err != nil {
		t.Fatal(err)
	}
	dbPath := tempDB(t)
	r, err := h.Replicate(ctx, dbPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			r.Abandon(ctx)
		}
	})
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatalf("first sync: %v", err)
	}

	heal := fx.FailReplicaPuts(prefix)
	addRows(t, dbPath, 5) // the last write, not yet in the bucket
	err = r.CloseProven(ctx)
	if !errors.Is(err, lease.ErrCheckpointUnproven) {
		t.Fatalf("CloseProven over failing replica writes = %v, want ErrCheckpointUnproven", err)
	}
	if fx.LockBody(prefix) == nil {
		t.Fatal("an unproven checkpoint released the lease: lock.json is gone")
	}
	if err := r.Err(); err != nil {
		t.Fatalf("an unproven checkpoint gave up the lease: %v", err)
	}

	heal()
	if err := r.CloseProven(ctx); err != nil {
		t.Fatalf("CloseProven once healed: %v", err)
	}
	closed = true
	if body := fx.LockBody(prefix); body != nil {
		t.Fatalf("a proven checkpoint kept the lease: lock.json is %s", body)
	}
	restored := filepath.Join(t.TempDir(), "restored.db")
	if ok, err := lease.Restore(ctx, restored, fx.Bucket, prefix, ""); err != nil || !ok {
		t.Fatalf("restore: %v (restored %v)", err, ok)
	}
	if n := rowsIn(t, restored); n != 15 {
		t.Fatalf("restored %d rows, want 15: the last write did not reach the bucket", n)
	}
}

// R2 review fix: a failed renewal latches the lease lost without meaning
// another box holds the lock, and a bucket fault that fails the final sync
// fails renewals too. CloseProven over a failed sync and a lease whose
// renewal has failed must not release: lock.json is still ours and
// unexpired. It abandons (no DELETE, renewal stopped, replicator ended) and
// answers ErrCheckpointAbandoned naming the prefix, so the stop can finish
// unclean rather than wait forever.
func TestCloseProvenAbandonsWhenTheLeaseIsLost(t *testing.T) {
	fx := leasetest.NewLockFixture(t)
	prefix := "instances/lost.example.com"
	h, err := lease.Acquire(ctx, fx.Bucket, prefix, "")
	if err != nil {
		t.Fatal(err)
	}
	dbPath := tempDB(t)
	r, err := h.Replicate(ctx, dbPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			r.Abandon(ctx)
		}
	})
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	t.Cleanup(fx.FailReplicaPuts(prefix))
	addRows(t, dbPath, 5) // the last write, which the final sync cannot ship
	// The lock's own writes fail too from here, as the bucket fault that
	// fails the sync fails a renewal; the loss is latched at once.
	fx.FailNextMatching("PUT", 403, func(k string, _ []byte) bool { return k == prefix+"/lock.json" })
	fx.FailNextMatching("DELETE", 403, func(k string, _ []byte) bool { return k == prefix+"/lock.json" })
	lease.LoseLeaseForTest(r, errors.New("renewal: AccessDenied"))
	lock := fx.LockBody(prefix)
	before := len(fx.Requests())

	err = r.CloseProven(ctx)
	closed = true
	if !errors.Is(err, lease.ErrCheckpointAbandoned) || errors.Is(err, lease.ErrCheckpointUnproven) {
		t.Fatalf("CloseProven over a failed sync and a lost lease = %v, want ErrCheckpointAbandoned only", err)
	}
	if !strings.Contains(err.Error(), prefix) {
		t.Fatalf("the answer %q does not name %s", err, prefix)
	}
	if got := fx.LockBody(prefix); !bytes.Equal(got, lock) {
		t.Fatalf("lock.json changed: %s, want it left as it was (%s) to run to its TTL", got, lock)
	}
	for _, req := range fx.Requests()[before:] {
		if strings.Contains(req, "lock.json") {
			t.Fatalf("CloseProven touched the lock (%s): an abandoned lease is never released", req)
		}
	}
	select {
	case <-r.Done():
	default:
		t.Fatal("the replicator was not torn down")
	}
}

// M1 review Astra P1-2: a fleet binary that never creates its database
// has nothing to checkpoint, and its stop must still finish. With no
// local database file and nothing at all in the prefix (no LTX file at
// any level: nothing was ever shipped there, so nothing was restored
// from it either), CloseProven's failed sync is a proven-empty checkpoint
// and it releases as Close does.
func TestCloseProvenReleasesANeverCreatedDatabase(t *testing.T) {
	fx := leasetest.NewLockFixture(t)
	prefix := "instances/empty.example.com"
	h, err := lease.Acquire(ctx, fx.Bucket, prefix, "")
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "app.db") // never created
	r, err := h.Replicate(ctx, dbPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CloseProven(ctx); err != nil {
		t.Fatalf("CloseProven over a database that was never created = %v, want the lease released", err)
	}
	if body := fx.LockBody(prefix); body != nil {
		t.Fatalf("the lease is still held: %s", body)
	}
}

// The same for an HA replicator: its release is finished, so the next wake
// takes the lock at once. A database that went missing with rows in the
// replica is not that case, and its release stays unfinished.
func TestFinishWithADatabaseNeverCreated(t *testing.T) {
	haBox(t)
	for _, stored := range []bool{false, true} {
		t.Run(fmt.Sprintf("rows stored %v", stored), func(t *testing.T) {
			fx := leasetest.NewLockFixture(t)
			prefix := "instances/empty.example.com"
			if stored {
				h := haHeld(t, fx, prefix)
				r, err := h.Replicate(ctx, tempDB(t), 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.Finish(ctx); err != nil {
					t.Fatal(err)
				}
				if err := r.ReleaseMarker(ctx, hafresh.Marker{Clean: true, Finalized: true}); err != nil {
					t.Fatal(err)
				}
			}
			r, err := haHeld(t, fx, prefix).Replicate(ctx, filepath.Join(t.TempDir(), "app.db"), 0) // never created
			if err != nil {
				t.Fatal(err)
			}
			txid, err := r.Finish(ctx)
			if (err == nil) == stored || txid != 0 {
				t.Fatalf("Finish = %d, %v", txid, err)
			}
			if err := r.ReleaseMarker(ctx, hafresh.Marker{Clean: true, Finalized: true}); err != nil {
				t.Fatal(err)
			}
			v, err := hafresh.DecodeLock(fx.LockBody(prefix), `"etag"`)
			if err != nil || v.Lock.Release == nil || v.Lock.Release.Finalized == stored {
				t.Fatalf("lock %+v, %v", v, err)
			}
		})
	}
}

// The proven-empty answer needs both halves. A database that exists but
// cannot sync stays unproven over an empty bucket; a missing database
// stays unproven over a prefix that holds a backup.
func TestCloseProvenEmptyNeedsBothHalves(t *testing.T) {
	// The cleanup's abandonment tries its failing final sync once.
	t.Cleanup(lease.SetShutdownSyncTimeoutForTest(0))
	t.Run("database exists, bucket refuses its writes", func(t *testing.T) {
		fx := leasetest.NewLockFixture(t)
		prefix := "instances/unsynced.example.com"
		h, err := lease.Acquire(ctx, fx.Bucket, prefix, "")
		if err != nil {
			t.Fatal(err)
		}
		path := tempDB(t)
		// The bucket takes the start's first image (replicate before
		// start, #1290), then refuses: the write after it cannot sync.
		r, err := h.Replicate(ctx, path, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Abandon(ctx) })
		t.Cleanup(fx.FailReplicaPuts(prefix))
		addRows(t, path, 3)
		if err := r.CloseProven(ctx); !errors.Is(err, lease.ErrCheckpointUnproven) {
			t.Fatalf("CloseProven over an existing database that cannot sync = %v, want ErrCheckpointUnproven", err)
		}
		if fx.LockBody(prefix) == nil {
			t.Fatal("the lease was released over an unproven checkpoint")
		}
	})
	t.Run("database exists, bucket refuses the first image", func(t *testing.T) {
		fx := leasetest.NewLockFixture(t)
		prefix := "instances/unstarted.example.com"
		t.Cleanup(fx.FailReplicaPuts(prefix))
		h, err := lease.Acquire(ctx, fx.Bucket, prefix, "")
		if err != nil {
			t.Fatal(err)
		}
		// Replicate before start (#1290): a first image the bucket cannot
		// receive fails the start itself, so this never reaches a close.
		lease.SetImageBudgetForTest(t, time.Second)
		if r, err := h.Replicate(ctx, tempDB(t), 0); err == nil {
			r.Abandon(ctx)
			t.Fatal("Replicate started over an existing database the bucket cannot receive")
		}
		if fx.LockBody(prefix) == nil {
			t.Fatal("the lease was released over an unproven start")
		}
	})
	t.Run("database missing, bucket holds a backup", func(t *testing.T) {
		fx := leasetest.NewLockFixture(t)
		prefix := "instances/backedup.example.com"
		h, err := lease.Acquire(ctx, fx.Bucket, prefix, "")
		if err != nil {
			t.Fatal(err)
		}
		dbPath := tempDB(t)
		r, err := h.Replicate(ctx, dbPath, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Abandon(ctx) })
		if err := r.SyncAndWait(ctx); err != nil {
			t.Fatalf("first sync: %v", err)
		}
		t.Cleanup(fx.FailReplicaPuts(prefix))
		addRows(t, dbPath, 1) // a write the bucket cannot take
		for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.CloseProven(ctx); !errors.Is(err, lease.ErrCheckpointUnproven) {
			t.Fatalf("CloseProven over a missing database with a backup = %v, want ErrCheckpointUnproven", err)
		}
		if fx.LockBody(prefix) == nil {
			t.Fatal("the lease was released over an unproven checkpoint")
		}
	})
}
