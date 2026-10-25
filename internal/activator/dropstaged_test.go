package activator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
)

// countingDeleteStore wraps fakeMirrorStore to watch dropStagedReplica's
// deletes: how many run at once, which keys were asked for, how often and
// with which ctx, how many have returned, and which keys fail.
//
// The barrier: with release set, every delete announces itself on started
// and then blocks until release is closed. A test can so hold a full batch
// in flight and see that the drop has not returned, with no sleep.
// respectCtx makes a delete whose ctx has ended refuse (and delete nothing),
// the way an SDK call does.
type countingDeleteStore struct {
	*fakeMirrorStore
	fail       map[string]bool
	release    chan struct{}
	started    chan string
	respectCtx bool

	cmu      sync.Mutex
	inFlight int
	maxSeen  int
	finished int
	calls    map[string]int
	ctxs     map[string][]context.Context
}

func newCountingDeleteStore() *countingDeleteStore {
	return &countingDeleteStore{
		fakeMirrorStore: newFakeMirrorStore(),
		fail:            map[string]bool{},
		calls:           map[string]int{},
		ctxs:            map[string][]context.Context{},
	}
}

// withBarrier arms the barrier for a drop of n keys.
func (s *countingDeleteStore) withBarrier(n int) *countingDeleteStore {
	s.release = make(chan struct{})
	s.started = make(chan string, n)
	return s
}

func (s *countingDeleteStore) Delete(ctx context.Context, bucket, key string) error {
	s.cmu.Lock()
	s.inFlight++
	if s.inFlight > s.maxSeen {
		s.maxSeen = s.inFlight
	}
	s.calls[key]++
	s.ctxs[key] = append(s.ctxs[key], ctx)
	s.cmu.Unlock()
	defer func() {
		s.cmu.Lock()
		s.inFlight--
		s.finished++
		s.cmu.Unlock()
	}()
	if s.release != nil {
		s.started <- key
		<-s.release
	}
	if s.respectCtx && ctx.Err() != nil {
		return ctx.Err()
	}
	if s.fail[key] {
		return errors.New("injected delete failure")
	}
	return s.fakeMirrorStore.Delete(ctx, bucket, key)
}

// workersStore is a countingDeleteStore that answers lease.MirrorConcurrency.
type workersStore struct {
	*countingDeleteStore
	workers int
}

func (s *workersStore) MirrorWorkers() int { return s.workers }

// stageKeys puts n staged objects for host and returns them in the shape
// promoteStagedReplica hands to dropStagedReplica.
func stageKeys(b *ExecBackend, s *countingDeleteStore, host string, n int) map[string]lease.MirrorObject {
	staged := map[string]lease.MirrorObject{}
	for i := 0; i < n; i++ {
		k := fmt.Sprintf("%sgenerations/0000/%08d.ltx", MovesPrefix(host), i)
		s.put(b.Cfg.Bucket, k, fmt.Sprintf("e%d", i))
		staged[k] = lease.MirrorObject{ETag: fmt.Sprintf("e%d", i)}
	}
	return staged
}

// dropInBackground runs the drop and closes the returned channel when it
// returns.
func dropInBackground(b *ExecBackend, ctx context.Context, staged map[string]lease.MirrorObject) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.dropStagedReplica(ctx, staged)
	}()
	return done
}

// awaitStarted waits for n deletes to be held at the barrier.
func awaitStarted(t *testing.T, s *countingDeleteStore, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-s.started:
		case <-time.After(10 * time.Second):
			t.Fatalf("only %d of %d deletes reached the barrier", i, n)
		}
	}
}

// assertNotReturned fails if the drop returned while deletes are held.
func assertNotReturned(t *testing.T, done chan struct{}) {
	t.Helper()
	select {
	case <-done:
		t.Fatal("the drop returned while deletes were still in flight")
	default:
	}
}

func awaitDone(t *testing.T, done chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the drop did not return once the deletes were released")
	}
}

// assertEachOnceWith checks every staged key was attempted exactly once,
// with ctx, and that no attempt was still running when the drop returned.
func assertEachOnceWith(t *testing.T, s *countingDeleteStore, staged map[string]lease.MirrorObject, ctx context.Context) {
	t.Helper()
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if s.inFlight != 0 || s.finished != len(staged) {
		t.Fatalf("at return: %d in flight, %d of %d attempts finished", s.inFlight, s.finished, len(staged))
	}
	if len(s.calls) != len(staged) {
		t.Fatalf("attempted %d distinct keys, want %d", len(s.calls), len(staged))
	}
	for k := range staged {
		if s.calls[k] != 1 {
			t.Fatalf("key %s attempted %d times, want 1", k, s.calls[k])
		}
		if got := s.ctxs[k]; len(got) != 1 || got[0] != ctx {
			t.Fatalf("key %s was not deleted with the caller's ctx", k)
		}
	}
}

// T1 (docs/superpowers/notes/offline-move-pause-trim.md, T1a): the drop
// deletes exactly the staged keys, each once, a full batch at a time, and
// does not return while any delete is still in flight (the wake spawns
// only after it).
func TestDropStagedReplicaDeletesEveryStagedKeyInParallel(t *testing.T) {
	b := testExecBackend(t)
	const n = 300
	s := newCountingDeleteStore().withBarrier(n)
	b.Mirror = s
	host := "moved.example.com"
	staged := stageKeys(b, s, host, n)
	own := b.Cfg.hibernatePrefix(host) + "/generations/0000/00000000.ltx"
	s.put(b.Cfg.Bucket, own, "own")
	ctx := context.Background()

	done := dropInBackground(b, ctx, staged)
	awaitStarted(t, s, lease.DefaultMirrorWorkers) // a full batch held at once
	assertNotReturned(t, done)
	close(s.release)
	awaitDone(t, done)

	assertEachOnceWith(t, s, staged, ctx)
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if s.maxSeen > lease.DefaultMirrorWorkers {
		t.Fatalf("max in flight %d exceeds the bound %d", s.maxSeen, lease.DefaultMirrorWorkers)
	}
	for k := range staged {
		if _, ok := s.buckets[b.Cfg.Bucket][k]; ok {
			t.Fatalf("staged key %s survived the drop", k)
		}
	}
	if _, ok := s.buckets[b.Cfg.Bucket][own]; !ok {
		t.Fatal("the drop deleted a key it was not handed")
	}
}

// The bound itself: the mirror round's rule, never more workers than keys.
func TestDropWorkers(t *testing.T) {
	plain := newCountingDeleteStore()
	for _, c := range []struct {
		m    lease.MirrorStore
		n    int
		want int
	}{
		{plain, 300, lease.DefaultMirrorWorkers},
		{plain, 3, 3},
		{plain, 0, 0},
		{&workersStore{plain, 1}, 300, 1},
		{&workersStore{plain, 3}, 300, 3},
		{&workersStore{plain, 0}, 300, 1},
		{&workersStore{plain, -2}, 300, 1},
	} {
		if got := dropWorkers(c.m, c.n); got != c.want {
			t.Errorf("dropWorkers(%T, %d) = %d, want %d", c.m, c.n, got, c.want)
		}
	}
}

// A store that sets its own concurrency gets it, as a mirror round does:
// one is strictly serial, as every drop was before T1.
func TestDropStagedReplicaHonoursTheStoresConcurrency(t *testing.T) {
	for _, workers := range []int{1, 3} {
		b := testExecBackend(t)
		const n = 40
		s := &workersStore{countingDeleteStore: newCountingDeleteStore().withBarrier(n), workers: workers}
		b.Mirror = s
		staged := stageKeys(b, s.countingDeleteStore, "moved.example.com", n)
		ctx := context.Background()

		done := dropInBackground(b, ctx, staged)
		awaitStarted(t, s.countingDeleteStore, workers)
		assertNotReturned(t, done)
		close(s.release)
		awaitDone(t, done)

		assertEachOnceWith(t, s.countingDeleteStore, staged, ctx)
		if s.maxSeen > workers {
			t.Fatalf("workers=%d: max in flight %d", workers, s.maxSeen)
		}
	}
}

// The drop stays best-effort, exactly as the serial loop was: a failed
// delete neither stops nor cancels the others, is tried once, and leaves
// only its own key behind.
func TestDropStagedReplicaFailureIsBestEffort(t *testing.T) {
	b := testExecBackend(t)
	s := newCountingDeleteStore()
	b.Mirror = s
	staged := stageKeys(b, s, "moved.example.com", 100)
	var bad string
	for k := range staged {
		bad = k
		break
	}
	s.fail[bad] = true
	ctx := context.Background()

	b.dropStagedReplica(ctx, staged)

	assertEachOnceWith(t, s, staged, ctx)
	s.cmu.Lock()
	defer s.cmu.Unlock()
	for k := range staged {
		_, left := s.buckets[b.Cfg.Bucket][k]
		if k == bad && !left {
			t.Fatal("the failing key was removed")
		}
		if k != bad && left {
			t.Fatalf("key %s was not deleted after another key's delete failed", k)
		}
	}
}

// An already-ended ctx is handed to every delete, as the serial loop did:
// each key is attempted once with it, and the drop still returns.
func TestDropStagedReplicaWithAnEndedContext(t *testing.T) {
	b := testExecBackend(t)
	s := newCountingDeleteStore()
	s.respectCtx = true
	b.Mirror = s
	staged := stageKeys(b, s, "moved.example.com", 50)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	b.dropStagedReplica(ctx, staged)

	assertEachOnceWith(t, s, staged, ctx)
	s.cmu.Lock()
	defer s.cmu.Unlock()
	for k := range staged {
		if _, ok := s.buckets[b.Cfg.Bucket][k]; !ok {
			t.Fatalf("key %s deleted through an ended ctx", k)
		}
	}
}

// A ctx that ends while deletes are in flight: the drop does not return
// until the held deletes have, and every remaining key is still attempted
// once with the caller's ctx, as the serial loop would have.
func TestDropStagedReplicaCancelledDuringTheDeletes(t *testing.T) {
	b := testExecBackend(t)
	const n = 60
	s := newCountingDeleteStore().withBarrier(n)
	s.respectCtx = true
	b.Mirror = s
	staged := stageKeys(b, s, "moved.example.com", n)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := dropInBackground(b, ctx, staged)
	awaitStarted(t, s, lease.DefaultMirrorWorkers)
	cancel()
	assertNotReturned(t, done)
	close(s.release)
	awaitDone(t, done)

	assertEachOnceWith(t, s, staged, ctx)
}
