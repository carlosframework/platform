package objstore

import (
	"context"
	"errors"
	"os"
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
			Key: objectName(i), At: time.Now().UTC(), By: "app",
		}); err != nil {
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
func TestEnqueueWritesObjectBeforeBump(t *testing.T) {
	ctx := context.Background()
	s, _, idx, _ := queueFixture(t, 1)

	id, err := Enqueue(ctx, s, idx, "bab", "titogo", &QueueItem{
		Key: "uploads/a", At: time.Now().UTC(), By: "app",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(ctx, QueueKey("bab", "titogo", id)); err != nil {
		t.Fatalf("item object was not written: %v", err)
	}
	if idx.Len() != 1 {
		t.Fatal("the app was not marked")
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
func TestIndexEntrySurvivesEnqueueDuringDrain(t *testing.T) {
	ref := AppRef{Account: "bab", App: "titogo"}
	idx := NewQueueIndex()
	idx.Bump(ref)

	observed := idx.Observe(ref)
	idx.Bump(ref) // an enqueue lands while the drain works

	if idx.Release(ref, observed, true) {
		t.Fatal("released an entry an enqueue had bumped")
	}
	if idx.Len() != 1 {
		t.Fatal("the entry is gone")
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
		Key: key, At: time.Now().UTC(), By: "app",
	}); err != nil {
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
		Key: objectName(0), At: time.Now().Add(-48 * time.Hour).UTC(), By: "app",
	}); err != nil {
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
func TestDrainAppDedupesByKey(t *testing.T) {
	ctx := context.Background()
	s, sc, idx, _ := queueFixture(t, 1)
	for i := 0; i < 3; i++ {
		if _, err := Enqueue(ctx, s, idx, "bab", "titogo", &QueueItem{
			Key: objectName(0), At: time.Now().UTC(), By: "app",
		}); err != nil {
			t.Fatal(err)
		}
	}

	done, _, err := DrainApp(ctx, s, sc, idx, "bab", "titogo", 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 1 {
		t.Fatalf("drained %d outcomes for one key", len(done))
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
		Key: "uploads/vanished", At: time.Now().UTC(), By: "app",
	}); err != nil {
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
