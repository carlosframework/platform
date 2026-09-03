package objstore

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// queueFixture is a provisioned, scanning-enabled store with an armed engine
// and n objects the scanner knows about.
func queueFixture(t *testing.T, n int) (release.Store, *MemScanner, *QueueIndex, string) {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	p := NewMemProvisioner("eu-west-1")
	rec := rotateFixture(t, s, pub, p)
	enableScanning(t, s, "bab", "titogo")

	sc := NewMemScanner()
	bucket := rec.Provisioned.Bucket
	for i := 0; i < n; i++ {
		sc.PutObject(bucket, objectName(i), "etag-"+objectName(i), time.Now().UTC(), 10)
	}
	return s, sc, NewQueueIndex(), bucket
}

func enqueueN(t *testing.T, s release.Store, idx *QueueIndex, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := Enqueue(context.Background(), s, idx, "bab", "titogo", &QueueItem{
			Key: objectName(i), By: "app",
		}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

// Ids sort by time, so a prefix listing IS the queue in order.
func TestQueueIDSortsByTime(t *testing.T) {
	base := time.Date(2026, 9, 2, 8, 0, 0, 0, time.UTC)
	var prev string
	for i := 0; i < 200; i++ {
		id := NewQueueID(base.Add(time.Duration(i) * time.Millisecond))
		if id <= prev {
			t.Fatalf("id %q does not sort after %q", id, prev)
		}
		prev = id
	}
	// Two in the same millisecond must not collide.
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id := NewQueueID(base)
		if seen[id] {
			t.Fatal("two ids in the same millisecond collided")
		}
		seen[id] = true
	}
}

// The object first, the index second. A crash between the two strands one item
// until the boot rebuild; the other order would mark an app whose item was
// never written, and a 202 sent in between would stop the client retrying.
// It is the ORDER that is under test, so the assertions have to be able to see
// it. Asserting only on the end state passes just as happily with the two
// swapped, which is the mutation that matters.
func TestEnqueueWritesObjectBeforeBump(t *testing.T) {
	ctx := context.Background()
	s, _, idx, _ := queueFixture(t, 1)

	// (a) At the instant the object is being written, the app is not yet
	// marked. Bump-first fails here.
	var markedDuringWrite int
	watching := &queueStore{Store: s, onPut: func(string) { markedDuringWrite = idx.Len() }}
	id, err := Enqueue(ctx, watching, idx, "bab", "titogo", &QueueItem{
		Key: "uploads/a", By: "app",
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if markedDuringWrite != 0 {
		t.Fatal("the index was bumped before the item object was written")
	}
	if _, _, err := s.Get(ctx, QueueKey("bab", "titogo", id)); err != nil {
		t.Fatalf("item object was not written: %v", err)
	}
	if idx.Len() != 1 {
		t.Fatal("the app was not marked")
	}

	// (b) And a write that FAILS leaves the app unmarked, so nothing ever
	// points at an item that does not exist.
	fresh := NewQueueIndex()
	failing := &queueStore{Store: s, putErr: errors.New("the bucket said no")}
	if _, err := Enqueue(ctx, failing, fresh, "bab", "titogo", &QueueItem{
		Key: "uploads/b", By: "app",
	}, time.Now()); err == nil {
		t.Fatal("a failed write reported success")
	}
	if fresh.Len() != 0 {
		t.Fatal("the app was marked for an item that was never written")
	}
}

// THE test this design needed. The drain caps work per tick, so on a flooded
// app it deliberately leaves items behind with no enqueue to bump anything —
// and an earlier draft released the entry whenever the generation was
// unchanged, deleting the pointer to exactly those items. They would then sit
// until the next console boot, and the callback and long-poll wake would be
// lost for the app the cap exists for.
func TestIndexEntrySurvivesPartialDrain(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 5)
	enqueueN(t, s, idx, 5)

	done, listedEmpty, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 2, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 2 {
		t.Fatalf("drained %d, want the cap of 2", len(done))
	}
	if listedEmpty {
		t.Fatal("a capped listing reported itself empty")
	}
	if idx.Len() != 1 {
		t.Fatal("the entry pointing at the remaining items was released")
	}

	// Successive calls finish the job.
	for i := 0; i < 5 && idx.Len() > 0; i++ {
		if _, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 2, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if idx.Len() != 0 {
		t.Fatal("successive drains never emptied the queue")
	}
	left, err := s.List(ctx, QueuePrefix("bab", "titogo"))
	if err != nil || len(left) != 0 {
		t.Fatalf("items left behind: %v, %v", left, err)
	}
}

// An enqueue landing mid-drain must not have its entry released underneath it.
//
// Driven through DRAINAPP, not through Observe and Release by hand: what the
// generation counter protects is an ORDERING inside DrainApp — Observe before
// the listing — and a test that calls the three methods itself proves the
// methods work while leaving the ordering free to be wrong. Moving Observe
// below the listing passes such a test and fails this one.
func TestIndexEntrySurvivesEnqueueDuringDrain(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 2)
	enqueueN(t, s, idx, 1)

	// Drain the one item. The entry stays, because a consumed page may have
	// more behind it.
	if _, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now()); err != nil {
		t.Fatal(err)
	}
	if idx.Len() != 1 {
		t.Fatal("a consumed page released the entry before an empty listing confirmed it")
	}

	// Now the queue really is empty — except that an enqueue lands after the
	// listing has been taken and before the release decision.
	racing := &queueStore{Store: s}
	racing.afterList = func() {
		if _, err := Enqueue(ctx, s, idx, "bab", "titogo", &QueueItem{
			Key: objectName(1), By: "app",
		}, time.Now()); err != nil {
			t.Error(err)
		}
	}
	if _, listedEmpty, err := DrainApp(ctx, racing, sc, idx, "bab", "titogo", 10, time.Now()); err != nil || !listedEmpty {
		t.Fatalf("drain = %v, %v", listedEmpty, err)
	}
	if idx.Len() != 1 {
		t.Fatal("the entry for an item enqueued during the drain was released — nothing points at it until boot")
	}
	left, err := s.List(ctx, QueuePrefix("bab", "titogo"))
	if err != nil || len(left) != 1 {
		t.Fatalf("the late item = %v, %v", left, err)
	}
}

// Release needs BOTH conditions. Generation alone is the bug above.
func TestIndexReleasedOnlyOnEmptyListing(t *testing.T) {
	ref := AppRef{Account: "bab", App: "titogo"}
	idx := NewQueueIndex()
	idx.Bump(ref)
	observed := idx.Observe(ref)

	if idx.Release(ref, observed, false) {
		t.Fatal("released on a non-empty listing")
	}
	if !idx.Release(ref, observed, true) {
		t.Fatal("did not release on an empty listing with an unchanged generation")
	}
}

// The consent chain, re-checked at the drain because the record can change
// between enqueue and drain and THIS is where bytes are read.
func TestDrainAppRefusesAndDeletesWhenNotPermitted(t *testing.T) {
	ctx := context.Background()

	for name, break_ := range map[string]func(t *testing.T, s release.Store){
		"no attestation": func(t *testing.T, s release.Store) {
			rec, etag, _ := Get(ctx, s, "bab", "titogo")
			rec.Scanning.Requested = nil
			if _, err := Put(ctx, s, "bab", "titogo", rec, etag); err != nil {
				t.Fatal(err)
			}
		},
		"attested encrypted": func(t *testing.T, s release.Store) {
			rec, etag, _ := Get(ctx, s, "bab", "titogo")
			rec.Scanning.Requested.Encrypted = true
			if _, err := Put(ctx, s, "bab", "titogo", rec, etag); err != nil {
				t.Fatal(err)
			}
		},
		"engine not enabled for the store": func(t *testing.T, s release.Store) {
			rec, etag, _ := Get(ctx, s, "bab", "titogo")
			rec.Scanning.Enabled = nil
			if _, err := Put(ctx, s, "bab", "titogo", rec, etag); err != nil {
				t.Fatal(err)
			}
		},
		"app in the trash": func(t *testing.T, s release.Store) {
			if err := release.TrashApp(ctx, s, "bab", "titogo", "op@example.com", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, sc, idx, _ := queueFixture(t, 2)
			enqueueN(t, s, idx, 2)
			break_(t, s)

			_, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
			if !errors.Is(err, ErrQueueNotPermitted) {
				t.Fatalf("err = %v, want ErrQueueNotPermitted", err)
			}
			// The items are DELETED, not kept: none of these can change back
			// in a way that makes them useful, and leaving them would block
			// the app's name for thirty days in the trash case.
			left, lerr := s.List(ctx, QueuePrefix("bab", "titogo"))
			if lerr != nil || len(left) != 0 {
				t.Fatalf("items survived a permanent refusal: %v, %v", left, lerr)
			}
		})
	}
}

// Disabled deployment-wide is REVERSIBLE, so the items are kept. The refusals
// above are not, so they are deleted. Getting these two the same way round
// would either strand a tenant's queue or lose it.
func TestDrainAppKeepsItemsWhenDeploymentDisabled(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 2)
	enqueueN(t, s, idx, 2)

	av, etag, err := release.GetAntivirus(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	av.Enabled = false
	if _, err := release.PutAntivirus(ctx, s, av, etag); err != nil {
		t.Fatal(err)
	}

	if _, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now()); !errors.Is(err, ErrScanningDisabled) {
		t.Fatalf("err = %v, want ErrScanningDisabled", err)
	}
	left, err := s.List(ctx, QueuePrefix("bab", "titogo"))
	if err != nil || len(left) != 2 {
		t.Fatalf("a reversible refusal dropped the queue: %v, %v", left, err)
	}
	if idx.Len() != 1 {
		t.Fatal("the index entry was released on a reversible refusal")
	}
}

// The drain re-issues failed and denied itself. Without this, an object the
// sweep last tagged failed would be answered from that tag forever and never
// rescanned on request — on-demand strictly less able than the hourly pass it
// exists to improve on.
func TestDrainAppReIssuesFailedAndDenied(t *testing.T) {
	ctx := context.Background()
	for _, stuck := range []Verdict{VerdictFailed, VerdictDenied} {
		t.Run(string(stuck), func(t *testing.T) {
			s, sc, idx, bucket := queueFixture(t, 1)
			key := objectName(0)
			// A stale verdict already on the object, at its current version.
			_, obj, err := sc.Status(ctx, bucket, key)
			if err != nil {
				t.Fatal(err)
			}
			sc.Put(bucket, key, obj.Version(), stuck)
			enqueueN(t, s, idx, 1)

			done, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if len(done) != 1 {
				t.Fatalf("drained %d items", len(done))
			}
			if !done[0].Scanned {
				t.Fatalf("a %q verdict was answered from the tag rather than rescanned", stuck)
			}
			if done[0].Verdict != VerdictClean {
				t.Fatalf("verdict = %q, want the rescan's answer", done[0].Verdict)
			}
		})
	}
}

// A verdict already recorded at the current version costs a tag read and no
// fetch. That is the amplification guard: re-requesting a judged key must not
// re-stream its bytes.
func TestDrainAppReusesAJudgedVerdict(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, bucket := queueFixture(t, 1)
	key := objectName(0)
	_, obj, err := sc.Status(ctx, bucket, key)
	if err != nil {
		t.Fatal(err)
	}
	sc.Put(bucket, key, obj.Version(), VerdictClean)
	enqueueN(t, s, idx, 1)

	done, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 1 || done[0].Scanned {
		t.Fatalf("a judged key was rescanned: %+v", done)
	}
	if done[0].Verdict != VerdictClean {
		t.Fatalf("verdict = %q", done[0].Verdict)
	}
}

// A verdict the object cannot carry goes to a result object instead, and the
// outcome says so — an infected object with Recorded false is NOT covered by
// the enforcement deny, because the deny matches a tag that is not there.
func TestDrainAppWritesResultWhenUnrecorded(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, bucket := queueFixture(t, 1)
	key := objectName(0)
	sc.Unrecordable(key)
	enqueueN(t, s, idx, 1)

	done, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 1 || done[0].Recorded {
		t.Fatalf("outcome = %+v, want recorded false", done)
	}
	_, obj, err := sc.Status(ctx, bucket, key)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ReadScanResult(ctx, s, "bab", "titogo", key, obj.Version())
	if err != nil || res == nil {
		t.Fatalf("no result object for an unrecorded verdict: %+v, %v", res, err)
	}
	if res.Verdict != string(VerdictClean) {
		t.Fatalf("result verdict = %q", res.Verdict)
	}
}

// And when a later scan DOES persist a verdict, the fallback goes — it must
// not outlive the real answer.
func TestDrainAppDeletesResultWhenLaterRecorded(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, bucket := queueFixture(t, 1)
	key := objectName(0)

	sc.Unrecordable(key)
	enqueueN(t, s, idx, 1)
	if _, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(ctx, ScanResultKey("bab", "titogo", key)); err != nil {
		t.Fatalf("setup: no result object: %v", err)
	}

	// The tag limit clears, and the object is re-requested.
	sc2 := NewMemScanner()
	_, obj, _ := sc.Status(ctx, bucket, key)
	sc2.PutObject(bucket, key, obj.ETag, obj.Modified, obj.Size)
	if _, err := Enqueue(ctx, s, idx, "bab", "titogo", &QueueItem{
		Key: key, By: "app",
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := DrainApp(ctx, s, sc2, idx, "bab", "titogo", 10, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(ctx, ScanResultKey("bab", "titogo", key)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the fallback outlived the real verdict: %v", err)
	}
}

// Expired items are dropped rather than scanned: after a sweep cycle the
// ordinary pass has had its chance, and a stale on-demand answer is worth less
// than none.
func TestDrainAppDropsExpiredItems(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 1)
	if _, err := Enqueue(ctx, s, idx, "bab", "titogo", &QueueItem{
		Key: objectName(0), By: "app",
	}, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}

	done, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 0 {
		t.Fatalf("an expired item was scanned: %+v", done)
	}
	left, err := s.List(ctx, QueuePrefix("bab", "titogo"))
	if err != nil || len(left) != 0 {
		t.Fatalf("expired item not collected: %v, %v", left, err)
	}
}

// The same key twice in one tick is scanned once. This is what stops one app's
// flood being amplified into repeated fetches of the same bytes.
//
// BUT DEDUPING THE WORK IS NOT DEDUPING THE PROMISES. Every enqueue was
// answered 202, and every one that named a callback path is owed a delivery.
// An earlier draft deleted the duplicate items along with their paths, so two
// requests for one key with different callbacks got one callback and the other
// app endpoint waited forever — a silent loss the drain's own test blessed by
// asserting only that one outcome came back.
func TestDrainAppDedupesWorkNotCallbacks(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 1)
	for _, path := range []string{"/hooks/a", "/hooks/b", "/hooks/a", ""} {
		if _, err := Enqueue(ctx, s, idx, "bab", "titogo", &QueueItem{
			Key: objectName(0), By: "app", CallbackPath: path,
		}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	done, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 1 {
		t.Fatalf("drained %d outcomes for one key — the object was read more than once", len(done))
	}
	if sc.Scans(objectName(0)) != 1 {
		t.Fatalf("the engine read the object %d times for four requests", sc.Scans(objectName(0)))
	}
	// Both distinct paths survive; the repeat does not become a second
	// delivery, and the request with no path adds nothing.
	got := done[0].CallbackPaths
	if len(got) != 2 || !containsString(got, "/hooks/a") || !containsString(got, "/hooks/b") {
		t.Fatalf("callback paths = %v, want both distinct paths and no duplicate", got)
	}
	left, err := s.List(ctx, QueuePrefix("bab", "titogo"))
	if err != nil || len(left) != 0 {
		t.Fatalf("duplicate items left behind: %v, %v", left, err)
	}
}

// An object deleted between enqueue and drain is dropped, not an error.
func TestDrainAppDropsGoneObjects(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 0) // the scanner knows about no objects
	if _, err := Enqueue(ctx, s, idx, "bab", "titogo", &QueueItem{
		Key: "uploads/vanished", By: "app",
	}, time.Now()); err != nil {
		t.Fatal(err)
	}

	done, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
	if err != nil {
		t.Fatalf("a vanished object failed the drain: %v", err)
	}
	if len(done) != 0 {
		t.Fatalf("outcomes for an object that is not there: %+v", done)
	}
	left, _ := s.List(ctx, QueuePrefix("bab", "titogo"))
	if len(left) != 0 {
		t.Fatal("the item for a vanished object was kept")
	}
}

// An engine that goes away keeps the items AND the entry: it is a fact about
// the engine, not about these objects, and the next tick should retry.
func TestDrainAppKeepsItemsOnEngineFailure(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 1)
	enqueueN(t, s, idx, 1)
	sc.Fail("Scan", errors.New("dial unix /run/clamav/clamd.ctl: connection refused"))

	if _, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now()); err == nil {
		t.Fatal("an unreachable engine reported a successful drain")
	}
	left, err := s.List(ctx, QueuePrefix("bab", "titogo"))
	if err != nil || len(left) != 1 {
		t.Fatalf("an engine failure dropped the item: %v, %v", left, err)
	}
	if idx.Len() != 1 {
		t.Fatal("an engine failure released the index entry")
	}
}

// ---- the store wrapper the ordering and error tests need -------------------

// queueStore wraps a store so one operation can be failed, watched or raced.
//
// The optional listings are forwarded BY HAND. An embedded interface promotes
// only release.Store's own methods, so a wrapper that did not forward would
// quietly take the drain off PageLister and the collector off ModLister — and
// every test using it would then exercise the fallback path instead of the one
// it names.
type queueStore struct {
	release.Store
	putErr        error            // every Put fails with this
	onPut         func(key string) // runs BEFORE the write lands
	failGetPrefix string           // reads of keys under this prefix fail
	failGetKey    string           // reads of exactly this key fail
	afterList     func()           // runs after the listing, before the caller sees it
}

func (q *queueStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if q.onPut != nil {
		q.onPut(key)
	}
	if q.putErr != nil {
		return "", q.putErr
	}
	return q.Store.Put(ctx, key, body, etag)
}

func (q *queueStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == q.failGetKey || (q.failGetPrefix != "" && strings.HasPrefix(key, q.failGetPrefix)) {
		return nil, "", errors.New("objstore test: the bucket had a bad moment")
	}
	return q.Store.Get(ctx, key)
}

func (q *queueStore) ListPage(ctx context.Context, prefix, startAfter string, limit int) ([]string, error) {
	keys, err := q.Store.(release.PageLister).ListPage(ctx, prefix, startAfter, limit)
	if q.afterList != nil {
		f := q.afterList
		q.afterList = nil // once
		f()
	}
	return keys, err
}

func (q *queueStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	return q.Store.(release.ModLister).ListMod(ctx, prefix)
}

// Enqueue owns the timestamp, so a door cannot forget to stamp it. A zero At
// would mint an id sorting at year one and an item the very next drain
// discards as expired — a 202 that meant nothing.
func TestEnqueueStampsItsOwnTimestamp(t *testing.T) {
	ctx := context.Background()
	s, _, idx, _ := queueFixture(t, 1)
	now := time.Date(2026, 9, 2, 9, 0, 0, 0, time.UTC)

	item := &QueueItem{Key: "uploads/a", By: "app"} // no At
	id, err := Enqueue(ctx, s, idx, "bab", "titogo", item, now)
	if err != nil {
		t.Fatal(err)
	}
	if !item.At.Equal(now) {
		t.Fatalf("At = %v, want the clock the caller passed", item.At)
	}
	if want := NewQueueID(now); id[:12] != want[:12] {
		t.Fatalf("id %q does not carry the enqueue time (want the prefix of %q)", id, want)
	}
	stored, err := readQueueItem(ctx, s, QueueKey("bab", "titogo", id))
	if err != nil || stored.At.IsZero() {
		t.Fatalf("stored item = %+v, %v", stored, err)
	}
}

// A HeadObject the console may not make is not a recorded verdict.
//
// Saying recorded here would put "denied" in a callback beside a claim that
// the object carries it, when no tag was ever read or written — and the
// enforcement deny matches on a tag that is not there, so the app would be
// told a durable answer exists that no door can produce.
func TestDrainAppDeniedHeadIsNotRecorded(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, bucket := queueFixture(t, 1)
	sc.DenyHead(bucket, objectName(0))
	enqueueN(t, s, idx, 1)

	done, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 1 {
		t.Fatalf("drained %d outcomes", len(done))
	}
	if done[0].Verdict != VerdictDenied {
		t.Fatalf("verdict = %q, want denied", done[0].Verdict)
	}
	if done[0].Recorded {
		t.Fatal("a denied HeadObject was reported as a recorded verdict")
	}
	if done[0].Scanned {
		t.Fatal("the engine was asked to read an object with no version")
	}
}

// §7.5: deletion is driven by ABSENCE, never by error. A bucket that fails one
// GET must not cost a tenant an accepted request.
func TestDrainAppKeepsItemOnTransientReadError(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 1)
	enqueueN(t, s, idx, 1)

	flaky := &queueStore{Store: s, failGetPrefix: QueuePrefix("bab", "titogo")}
	done, listedEmpty, err := DrainApp(ctx, flaky, sc, idx, "bab", "titogo", 10, time.Now())
	if err != nil {
		t.Fatalf("one unreadable item failed the whole drain: %v", err)
	}
	if len(done) != 0 {
		t.Fatalf("outcomes for an item that was never read: %+v", done)
	}
	if listedEmpty {
		t.Fatal("a page with an item in it reported itself empty")
	}
	left, err := s.List(ctx, QueuePrefix("bab", "titogo"))
	if err != nil || len(left) != 1 {
		t.Fatalf("a transient read error discarded the request: %v, %v", left, err)
	}
	if idx.Len() != 1 {
		t.Fatal("the entry pointing at the kept item was released")
	}

	// And it drains on the next tick, once the bucket is well again.
	done, _, err = DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
	if err != nil || len(done) != 1 {
		t.Fatalf("retry = %+v, %v", done, err)
	}
}

// The record itself failing to read is reversible too, and it is the SIBLING
// of the check above: queuePermitted honours "absence, not error" for the
// record, and an earlier draft honoured it there and nowhere else.
func TestDrainAppKeepsItemsOnRecordReadError(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 1)
	enqueueN(t, s, idx, 1)

	broken := &queueStore{Store: s, failGetKey: Key("bab", "titogo")}
	if _, _, err := DrainApp(ctx, broken, sc, idx, "bab", "titogo", 10, time.Now()); err == nil {
		t.Fatal("an unreadable record reported a successful drain")
	}
	left, err := s.List(ctx, QueuePrefix("bab", "titogo"))
	if err != nil || len(left) != 1 {
		t.Fatalf("an unreadable record discarded the queue: %v, %v", left, err)
	}
	if idx.Len() != 1 {
		t.Fatal("an unreadable record released the index entry")
	}
}

// Engine drift keeps the items too: the record naming a different engine is a
// thing an operator reverses, not a fact about these objects.
func TestDrainAppKeepsItemsOnEngineDrift(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 1)
	enqueueN(t, s, idx, 1)
	rec, etag, _ := Get(ctx, s, "bab", "titogo")
	rec.Scanning.Enabled.Engine = "someone-elses-scanner"
	if _, err := Put(ctx, s, "bab", "titogo", rec, etag); err != nil {
		t.Fatal(err)
	}

	_, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
	if !errors.Is(err, ErrEngineDrift) {
		t.Fatalf("err = %v, want ErrEngineDrift", err)
	}
	left, lerr := s.List(ctx, QueuePrefix("bab", "titogo"))
	if lerr != nil || len(left) != 1 {
		t.Fatalf("drift discarded the queue: %v, %v", left, lerr)
	}
	if idx.Len() != 1 {
		t.Fatal("drift released the index entry")
	}
}

// An engine that will not say what it is keeps them as well — the same
// reasoning as an engine that will not scan.
func TestDrainAppKeepsItemsOnProvenanceFailure(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 1)
	enqueueN(t, s, idx, 1)
	sc.Fail("Provenance", errors.New("dial: connection refused"))

	_, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
	if !errors.Is(err, ErrEngineUnreachable) {
		t.Fatalf("err = %v, want ErrEngineUnreachable", err)
	}
	left, lerr := s.List(ctx, QueuePrefix("bab", "titogo"))
	if lerr != nil || len(left) != 1 {
		t.Fatalf("an unreachable engine discarded the queue: %v, %v", left, lerr)
	}
}

// The one read failure that IS permanent: bytes no build will ever parse.
// Leaving it would hold the app's index entry open forever.
func TestDrainAppDeletesUnreadableItem(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 1)
	enqueueN(t, s, idx, 1)
	if _, err := s.Put(ctx, QueueKey("bab", "titogo", "0000000000000000000000000v"),
		[]byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}

	done, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 1 {
		t.Fatalf("the readable item did not drain alongside the broken one: %+v", done)
	}
	left, err := s.List(ctx, QueuePrefix("bab", "titogo"))
	if err != nil || len(left) != 0 {
		t.Fatalf("the unparseable item was kept: %v, %v", left, err)
	}
}

// A result object is a verdict a door may answer from. When the app may no
// longer be scanned at all, that verdict must go with the queue items — and it
// is the worse orphan of the two: an item is drained next tick, a result is
// found by nothing, blocks the app-name claim gate, and resurrects the app.
func TestDrainAppDeletesResultsWhenNotPermitted(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 1)
	enqueueN(t, s, idx, 1)
	if err := WriteScanResult(ctx, s, "bab", "titogo", &ScanResult{
		Key: objectName(0), Verdict: "clean", Version: "v1", At: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	rec, etag, _ := Get(ctx, s, "bab", "titogo")
	rec.Scanning.Enabled = nil
	if _, err := Put(ctx, s, "bab", "titogo", rec, etag); err != nil {
		t.Fatal(err)
	}

	if _, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now()); !errors.Is(err, ErrQueueNotPermitted) {
		t.Fatalf("drain = %v, want ErrQueueNotPermitted", err)
	}
	left, err := s.List(ctx, ScanResultsPrefix("bab", "titogo"))
	if err != nil || len(left) != 0 {
		t.Fatalf("a result outlived the consent that allowed it: %v, %v", left, err)
	}
}

// A store that was never granted has no bucket to scan. The check has to be
// the FIRST one, because everything after it dereferences Provisioned.
func TestDrainAppRefusesWhenNotGranted(t *testing.T) {
	ctx := context.Background()

	for name, break_ := range map[string]func(t *testing.T, s release.Store){
		"record absent": func(t *testing.T, s release.Store) {
			if err := s.Delete(ctx, Key("bab", "titogo")); err != nil {
				t.Fatal(err)
			}
		},
		"declared but never granted": func(t *testing.T, s release.Store) {
			rec, etag, _ := Get(ctx, s, "bab", "titogo")
			rec.Provisioned = nil
			if _, err := Put(ctx, s, "bab", "titogo", rec, etag); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, sc, idx, _ := queueFixture(t, 1)
			enqueueN(t, s, idx, 1)
			break_(t, s)

			_, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
			if !errors.Is(err, ErrQueueNotPermitted) {
				t.Fatalf("err = %v, want ErrQueueNotPermitted", err)
			}
			left, lerr := s.List(ctx, QueuePrefix("bab", "titogo"))
			if lerr != nil || len(left) != 0 {
				t.Fatalf("items survived a permanent refusal: %v, %v", left, lerr)
			}
		})
	}
}

// A drain with no engine refuses in words rather than panicking on a nil
// interface, the way RunSweep does. The goroutine gates on this too, but a
// package that dereferences whatever it is handed is one call site away from
// taking the console down.
func TestDrainAppRefusesWithoutAnEngine(t *testing.T) {
	ctx := context.Background()
	s, _, idx, _ := queueFixture(t, 1)
	enqueueN(t, s, idx, 1)

	_, _, err := DrainApp(ctx, s, nil, idx, "bab", "titogo", 10, time.Now())
	if !errors.Is(err, ErrNoEngine) {
		t.Fatalf("err = %v, want ErrNoEngine", err)
	}
	left, lerr := s.List(ctx, QueuePrefix("bab", "titogo"))
	if lerr != nil || len(left) != 1 {
		t.Fatalf("a missing engine discarded the queue: %v, %v", left, lerr)
	}
}

// The purge race, at the drain. The re-read before writing a result is the
// only thing between an unrecordable verdict and an orphan under a purged
// prefix — and that orphan does not merely leak: the claim gate refuses the
// app's name for good, and materialize counts any key under the prefix and
// fails toward keeping the row, so the deleted app comes BACK on the next boot.
func TestResultObjectNotWrittenUnderPurgedPrefix(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 1)
	sc.Unrecordable(objectName(0)) // the ten-tag cap, in production
	enqueueN(t, s, idx, 1)

	// The teardown lands between the drain's own consent check (the first read
	// of store.json) and drainOne's re-read before writing (the second). The
	// re-read is the guard; without it the create-only write SUCCEEDS under a
	// prefix nothing will ever list again.
	staged := &recordRaceStore{Store: s, key: Key("bab", "titogo"), before: 2, race: func() {
		// What PurgeApp leaves behind: the prefix, emptied. Done directly
		// because PurgeApp itself refuses over a provisioned record, and the
		// teardown that clears it is not what this test is about.
		keys, err := s.List(ctx, release.AppPrefix("bab", "titogo"))
		if err != nil {
			t.Error(err)
			return
		}
		for _, k := range keys {
			if err := s.Delete(ctx, k); err != nil {
				t.Error(err)
			}
		}
	}}

	if _, _, err := DrainApp(ctx, staged, sc, idx, "bab", "titogo", 10, time.Now()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	left, err := s.List(ctx, release.AppPrefix("bab", "titogo"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("the purged app's prefix still holds %v — its name can never be claimed again", left)
	}
}

// recordRaceStore runs race() just before the Nth read of one key, so a test
// can put a competing writer at a chosen point in a walk. Same shape as
// walk_test.go's raceOnReadStore, which fires on the first read only.
type recordRaceStore struct {
	release.Store
	key    string
	before int // fire immediately before this read, 1-based
	race   func()
	seen   int
}

func (r *recordRaceStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == r.key {
		r.seen++
		if r.seen == r.before {
			r.race()
		}
	}
	return r.Store.Get(ctx, key)
}

func (r *recordRaceStore) ListPage(ctx context.Context, prefix, startAfter string, limit int) ([]string, error) {
	return r.Store.(release.PageLister).ListPage(ctx, prefix, startAfter, limit)
}
