package lease_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	locktest "github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/replicagen"
)

// boxB makes this process box b, the successor in these tests.
func boxB() {
	lease.SetSelf(hafresh.Self{Ref: "b", IID: "i-b", Account: "111122223333", Region: "eu-west-1"})
}

func acquireAsB(fx *locktest.LockFixture, prefix string, ttl time.Duration) (*lease.Held, error) {
	return lease.AcquireHATTL(ctx, fx.Bucket, prefix, "", hafresh.Marker{V: 1, Lifetime: "L1"}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}, ttl)
}

// The containment (2026-11-12) leaves the fast handovers alone: a clean
// marker (held requests' drain depends on it) and a release that never
// replicated are taken at once, under an hour-long lease. The clean
// marker written is exactly the one the caller passed (with the
// finalization's TXID): pool withdrawal compares it with the local release
// record built from the same marker.
func TestCleanAndNeverReplicatedMarkersAreTakenAtOnce(t *testing.T) {
	const ttl = time.Hour
	for name, release := range map[string]func(t *testing.T, fx *locktest.LockFixture, prefix string){
		"clean": func(t *testing.T, fx *locktest.LockFixture, prefix string) {
			r := haReplicatorTTL(t, fx, prefix, ttl)
			txid, err := r.Finish(ctx)
			if err != nil {
				t.Fatal(err)
			}
			m := hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", TXID: txid, FilesGen: "1:aa", At: time.Now().UTC().Truncate(time.Second), Clean: true}
			if err := r.ReleaseMarker(ctx, m); err != nil {
				t.Fatal(err)
			}
			if got := lockView(t, fx, prefix).Lock.Release; got == nil || *got != m {
				t.Fatalf("the clean marker written %+v, not the one passed %+v", got, m)
			}
		},
		"never replicated": func(t *testing.T, fx *locktest.LockFixture, prefix string) {
			if err := haHeldTTL(t, fx, prefix, ttl).Release(ctx); err != nil {
				t.Fatal(err)
			}
		},
		"never replicated, through the marker": func(t *testing.T, fx *locktest.LockFixture, prefix string) {
			if err := haHeldTTL(t, fx, prefix, ttl).ReleaseMarker(ctx, hafresh.Marker{V: 1}); err != nil {
				t.Fatal(err)
			}
		},
		"unclean, finalized (files only)": func(t *testing.T, fx *locktest.LockFixture, prefix string) {
			r := haReplicatorTTL(t, fx, prefix, ttl)
			if _, err := r.Finish(ctx); err != nil {
				t.Fatal(err)
			}
			if err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Finalized: true}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			haBox(t)
			fx := locktest.NewLockFixture(t)
			release(t, fx, "instances/h")
			m := lockView(t, fx, "instances/h").Lock.Release
			if m == nil || !(m.Clean || m.Settled || m.Finalized) || m.At.IsZero() {
				t.Fatalf("marker %+v: want clean or settled, with its time", m)
			}
			boxB()
			h, err := acquireAsB(fx, "instances/h", ttl)
			if err != nil {
				t.Fatalf("successor: %v", err)
			}
			if err := h.Release(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Every unclean release of a handle that built a store is held a lease
// term from its At, whether or not its final sync succeeded: the store's
// close cancels monitor requests without proof S3 did not get them (Astra
// containment R1 P1). That includes a files-only unclean release, a Close
// after a good finalization, an abandoned replicator, and a checkpoint's
// handle.
func TestReplicatedUncleanMarkersAreNotSettled(t *testing.T) {
	const ttl = time.Hour
	for name, release := range map[string]func(t *testing.T, fx *locktest.LockFixture, prefix string){
		"unclean over a good final sync": func(t *testing.T, fx *locktest.LockFixture, prefix string) {
			r := haReplicatorTTL(t, fx, prefix, ttl)
			if _, err := r.Finish(ctx); err != nil {
				t.Fatal(err)
			}
			if err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Settled: true}); err != nil {
				t.Fatal(err)
			}
		},
		"closed after a good finalization": func(t *testing.T, fx *locktest.LockFixture, prefix string) {
			if err := haReplicatorTTL(t, fx, prefix, ttl).Close(ctx); err != nil {
				t.Fatal(err)
			}
		},
		"abandoned, claiming clean and finalized": func(t *testing.T, fx *locktest.LockFixture, prefix string) {
			r := haReplicatorTTL(t, fx, prefix, ttl)
			r.Abandon(ctx)
			if err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true, Finalized: true}); err != nil {
				t.Fatal(err)
			}
		},
		"checkpointed handle, claiming finalized": func(t *testing.T, fx *locktest.LockFixture, prefix string) {
			h := haHeldTTL(t, fx, prefix, ttl)
			lease.SetReplicaClientForTest(h, lsfile.NewReplicaClient(t.TempDir()))
			if _, err := h.Checkpoint(ctx, tempDB(t)); err != nil {
				t.Fatal(err)
			}
			if err := h.ReleaseMarker(ctx, hafresh.Marker{V: 1, Finalized: true}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			haBox(t)
			fx := locktest.NewLockFixture(t)
			release(t, fx, "instances/h")
			v := lockView(t, fx, "instances/h")
			m := v.Lock.Release
			if m == nil || m.Clean || m.Settled || m.Finalized || m.At.IsZero() {
				t.Fatalf("marker %+v: want unclean, not settled, not finalized, with its time", m)
			}
			boxB()
			_, err := acquireAsB(fx, "instances/h", ttl)
			var he *lease.HeldError
			if !errors.As(err, &he) || he.Owner != v.Lock.Owner || !he.ExpiresAt.Equal(m.At.Add(ttl)) {
				t.Fatalf("successor: %v (want held until %v)", err, m.At.Add(ttl))
			}
		})
	}
}

// An unsettled marker (a replicator whose finalization failed) holds every
// box, its own included, until its At plus the lease term: a held answer
// naming the marker and the time it opens, nothing written. Then it is
// taken.
func TestUnsettledMarkerIsHeldForALeaseTerm(t *testing.T) {
	const ttl = 2 * time.Second
	haBox(t)
	fx := locktest.NewLockFixture(t)
	r := haReplicatorTTL(t, fx, "instances/h", ttl)
	r.Abandon(ctx) // no final sync: the finalization fails
	if err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, Clean: true}); err != nil {
		t.Fatal(err)
	}
	v := lockView(t, fx, "instances/h")
	m := v.Lock.Release
	if m == nil || m.Clean || m.Settled || m.At.IsZero() {
		t.Fatalf("marker %+v: want unclean and unsettled", m)
	}
	opens := m.At.Add(ttl)
	for _, who := range []string{"same box", "another box"} {
		if who == "another box" {
			boxB()
		}
		before := len(writes(fx))
		_, err := lease.AcquireHATTL(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1, Lifetime: "L1"}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}, ttl)
		var he *lease.HeldError
		if !errors.As(err, &he) || he.Owner != v.Lock.Owner || !he.ExpiresAt.Equal(opens) {
			t.Fatalf("%s before the term: %v (want held by %q until %v)", who, err, v.Lock.Owner, opens)
		}
		if n := len(writes(fx)); n != before {
			t.Fatalf("%s: a held answer wrote: %v", who, writes(fx)[before:])
		}
	}
	time.Sleep(time.Until(opens) + 100*time.Millisecond)
	h, err := acquireAsB(fx, "instances/h", ttl)
	if err != nil {
		t.Fatalf("after the term: %v", err)
	}
	if err := h.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

// The witness of the wake-race review's P1, for region HA (it was
// TestWitnessLateWriteFromAnEarlierHolderKeepsTheSuccessorsHistory on
// branch witness-stale-holder-late-write, legacy leases). Holder A's final
// sync times out with its L0 upload [P+1..P+1] at the server, unanswered;
// its release writes the marker anyway, unclean. Before the containment B
// took that marker at once, restored to P, wrote its own [P+1..P+1] (the
// same key) and A's late request then replaced it.
//
// Now the marker is unsettled: B is held until A's At plus the lease
// term, the margin N-HA9 gives a dead owner's writes. A's request lands
// inside it (the partition heals), B restores it, and B's history
// continues after it: nothing of B's is replaced. A write later than a
// whole lease term is the residual risk storage generations close.
//
// The lock here is an ordinary one (no generations), so B waits even with
// the switch's `fast` set: the slice-4 rows are for generations locks
// only (TestUnsettledGenMarkerTakenAtOnce).
func TestUnsettledMarkerKeepsALateWriteOutOfTheSuccessorsHistory(t *testing.T) {
	const (
		bucket = "data"
		prefix = "instances/w.example.com"
		region = "test-region"
		ttl    = 3 * time.Second
	)
	haBox(t)
	store := leasetest.NewVersionedBucket()
	store.AddBucket(bucket)
	inner, _ := leasetest.NewS3Server(store)
	var (
		partitioned atomic.Bool
		healed      = make(chan struct{})
		held        sync.WaitGroup
		mu          sync.Mutex
		heldKeys    []string
		bPhase      atomic.Bool
		bKeys       = map[string]bool{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/"+bucket+"/")
		if r.Method == http.MethodPut && partitioned.Load() && !strings.HasSuffix(key, "lock.json") {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return
			}
			held.Add(1)
			defer held.Done()
			mu.Lock()
			heldKeys = append(heldKeys, key)
			mu.Unlock()
			<-healed
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		if r.Method == http.MethodPut && bPhase.Load() && !strings.HasSuffix(key, "lock.json") {
			mu.Lock()
			bKeys[key] = true
			mu.Unlock()
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	heal := sync.OnceFunc(func() { close(healed) })
	t.Cleanup(heal)
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	eligible := hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }, GenerationsFast: true}
	acquire := func() (*lease.Held, error) {
		return lease.AcquireHATTL(ctx, bucket, prefix, region, hafresh.Marker{V: 1, Lifetime: "L1"}, eligible, ttl)
	}

	// A: rows 0-9 replicated, P confirmed.
	aPath := filepath.Join(t.TempDir(), "w.example.com.db")
	witnessExec(t, aPath, `PRAGMA journal_mode=WAL`, `CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`)
	for i := range 10 {
		witnessExec(t, aPath, fmt.Sprintf(`INSERT INTO t (body) VALUES ('row-%d')`, i))
	}
	aHeld, err := acquire()
	if err != nil {
		t.Fatal(err)
	}
	a, err := aHeld.Replicate(ctx, aPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}

	// A's next transaction reaches the server unanswered; its release's
	// final sync times out, and the marker goes through (lock.json is not
	// partitioned).
	partitioned.Store(true)
	witnessExec(t, aPath, `INSERT INTO t (body) VALUES ('a-only')`)
	closeCtx, cancel := context.WithTimeout(ctx, time.Second)
	_ = a.Close(closeCtx)
	cancel()
	mu.Lock()
	aKeys := append([]string(nil), heldKeys...)
	mu.Unlock()
	if len(aKeys) == 0 {
		t.Fatal("fixture: no write of A's reached the server")
	}
	body, _ := store.Current(bucket, prefix+"/lock.json")
	v, err := hafresh.DecodeLock(body, "")
	if err != nil || v.Lock.Release == nil || v.Lock.Release.Clean || v.Lock.Release.Settled {
		t.Fatalf("A's marker: %+v %v (want unclean, unsettled)", v.Lock.Release, err)
	}
	opens := v.Lock.Release.At.Add(ttl)
	partitioned.Store(false)

	// B, at once: held until the marker opens, nothing written.
	boxB()
	_, err = acquire()
	var he *lease.HeldError
	if !errors.As(err, &he) || !he.ExpiresAt.Equal(opens) {
		t.Fatalf("B before the term: %v (want held until %v)", err, opens)
	}

	// Inside the term, the server applies what A sent.
	heal()
	held.Wait()
	time.Sleep(time.Until(opens) + 200*time.Millisecond)

	bPhase.Store(true)
	bPath := filepath.Join(t.TempDir(), "w.example.com.db")
	bHeld, err := acquire()
	if err != nil {
		t.Fatalf("B after the term: %v", err)
	}
	if ok, err := lease.Restore(ctx, bPath, bucket, prefix, region); err != nil || !ok {
		t.Fatalf("B restore: %v %v", ok, err)
	}
	// A's write reached S3 before B's restore: B continues after it.
	if n := witnessCount(t, bPath, `body = 'a-only'`); n != 1 {
		t.Fatalf("B's restore holds a-only %d times, want 1 (A's write landed inside the term)", n)
	}
	b, err := bHeld.Replicate(ctx, bPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	witnessExec(t, bPath, `INSERT INTO t (body) VALUES ('b-only')`)
	if err := b.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// The invariant at the object level: B never wrote a key A had sent,
	// so no TXID range has two histories.
	mu.Lock()
	for _, k := range aKeys {
		if bKeys[k] {
			t.Errorf("the successor rewrote %s, a key the earlier holder sent", k)
		}
	}
	mu.Unlock()
	cPath := filepath.Join(t.TempDir(), "w.example.com.db")
	if ok, err := lease.Restore(ctx, cPath, bucket, prefix, region); err != nil || !ok {
		t.Fatalf("restore after B: %v %v", ok, err)
	}
	for where, want := range map[string]int{`body = 'b-only'`: 1, `body = 'a-only'`: 1, `body LIKE 'row-%'`: 10} {
		if got := witnessCount(t, cPath, where); got != want {
			t.Errorf("restore after B: %s %d, want %d", where, got, want)
		}
	}
}

// The same late write over a generations lock, with the switch's `fast`
// (spec 2026-11-12 §5.3, §12 first item): no wait. A's final sync times
// out with its upload at the server, unanswered, and its unclean marker
// goes through. Without `fast` B is held until the marker opens, as
// today. With it B takes at once, into a new generation copied from A's
// at P; A's held upload lands afterwards, in A's generation. B's restore,
// a resolution inside B's tenure, B's compaction and a restore through
// head.json never see "a-only".
func TestUnsettledGenMarkerTakenAtOnce(t *testing.T) {
	const ttl = time.Hour // the wait without fast would outlast the test
	haBox(t)
	fx := newGenFixture(t)
	lw := newLateWrites(t, fx)
	a, aPath, aGen := genHolderA(t, fx, ttl)

	// A's next transaction reaches the server unanswered; its release's
	// final sync times out, and the marker goes through (lock.json is not
	// partitioned).
	lw.partition(replicagen.Prefix(fx.loc, aGen))
	witnessExec(t, aPath, `INSERT INTO t (body) VALUES ('a-only')`)
	closeCtx, cancel := context.WithTimeout(ctx, time.Second)
	_ = a.Close(closeCtx)
	cancel()
	if len(lw.heldKeys()) == 0 {
		t.Fatal("fixture: no write of A's reached the server")
	}
	v := fx.lockView(t)
	m := v.Lock.Release
	if m == nil || !m.Gen || m.Clean || m.Settled || m.Finalized || m.At.IsZero() {
		t.Fatalf("A's marker %+v: want a generations marker, unclean and unsettled, with its time", m)
	}

	boxB()
	fx.setPhase("b-held")
	eligible := func() bool { return true }
	requireHeldNothingWritten(t, fx, lw, ttl, hafresh.Proofs{GenerationsEligible: true, LocalEligible: eligible}, m.At.Add(ttl), "B without fast")

	bHeld, err := acquireB(fx, ttl, hafresh.Proofs{GenerationsEligible: true, LocalEligible: eligible, GenerationsFast: true})
	if err != nil {
		t.Fatalf("B with fast: %v", err)
	}
	if !time.Now().Before(m.At.Add(ttl)) {
		t.Fatal("fixture: A's marker opened before B's take")
	}
	successorOverLateWrite(t, fx, lw, bHeld, aGen, func() {})
}

func witnessExec(t *testing.T, path string, qs ...string) {
	t.Helper()
	// The monitor's snapshot at a start has the write lock for a moment.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range qs {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func witnessCount(t *testing.T, path, where string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM t WHERE ` + where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
