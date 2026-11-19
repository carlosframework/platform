package lease_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

// The witness of the wake-race review's P1 (it was
// TestWitnessLateWriteFromAnEarlierHolderKeepsTheSuccessorsHistory on
// branch witness-stale-holder-late-write, 8e8a00a0, legacy leases), for
// region HA with storage generations (spec 2026-11-12 §12, first item).
//
// Holder A replicates rows up to TXID P into its own generation, then
// commits one more transaction ("a-only") whose L0 upload [P+1..P+1]
// reaches the server but gets no answer: a partition, a timeout, a box
// that dies. A's release goes through anyway (lock.json is not
// partitioned), unclean. Successor B takes the lock, starts its own
// generation as a copy of A's at P (A's upload is not applied yet),
// restores from it and switches head.json to it. Its first sync writes its
// own L0 [P+1..P+1], then its row ("b-only") at P+2. Only then does the
// server apply A's held requests.
//
// On the shared root prefix (8e8a00a0) A's object replaced B's, because
// the S3 write carries no ownership condition. With generations A's late
// write lands under A's own generation, which nobody reads as current:
// nothing B wrote is replaced, and the restore through head.json holds
// B's row and not A's.
func TestWitnessLateWriteFromAnEarlierHolderKeepsTheSuccessorsHistory(t *testing.T) {
	const ttl = 3 * time.Second
	haBox(t)
	box := boxClockAhead(t)
	fx := newGenFixture(t)
	bucket, prefix, region := fx.bucket, fx.loc, fx.region

	// The partition: while it is on, every replica write that reaches the
	// server (lock.json aside, so A's release goes through) is read in
	// full, as S3 would have received it, and held unapplied until heal.
	// applied counts a held request down only once the server has
	// answered it, with the status it answered.
	var (
		partitioned atomic.Bool
		healed      = make(chan struct{})
		applied     sync.WaitGroup
		mu          sync.Mutex
		heldKeys    []string
		heldStatus  []int
	)
	fx.setHook(func(r *http.Request, keys []string) func(int) {
		if !partitioned.Load() || r.Method == http.MethodGet || r.Method == http.MethodHead || isControlKey(keys) {
			return nil
		}
		applied.Add(1)
		mu.Lock()
		heldKeys = append(heldKeys, keys...)
		mu.Unlock()
		<-healed
		return func(status int) {
			mu.Lock()
			heldStatus = append(heldStatus, status)
			mu.Unlock()
			applied.Done()
		}
	})
	heal := sync.OnceFunc(func() { close(healed) })
	t.Cleanup(heal)
	ctx := context.Background()

	// A: a first wake into its own empty generation; rows 0-9 replicated,
	// P confirmed.
	fx.setPhase("a")
	aPath := filepath.Join(t.TempDir(), "w.example.com.db")
	witnessExec(t, aPath, `PRAGMA journal_mode=WAL`, `CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`)
	for i := range 10 {
		witnessExec(t, aPath, fmt.Sprintf(`INSERT INTO t (body) VALUES ('row-%d')`, i))
	}
	aHeld := fx.acquire(t, ttl)
	aTake, err := aHeld.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{First: true, Self: selfA, Lifetime: "L1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := aTake.Switch(ctx); err != nil {
		t.Fatal(err)
	}
	aGen := replicagen.Name(aHeld.LockGeneration())
	a, err := aHeld.Replicate(ctx, aPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}

	// A's next transaction reaches the server unanswered; its release's
	// final sync times out, and the marker goes through.
	partitioned.Store(true)
	witnessExec(t, aPath, `INSERT INTO t (body) VALUES ('a-only')`)
	closeCtx, cancel := context.WithTimeout(ctx, time.Second)
	_ = a.Close(closeCtx)
	cancel()
	mu.Lock()
	aHeldKeys := append([]string(nil), heldKeys...)
	mu.Unlock()
	if len(aHeldKeys) == 0 {
		t.Fatal("fixture: no write of A's reached the server")
	}
	partitioned.Store(false) // B's writes go through

	// B: takes the lock once A's unclean marker opens (the acquire table
	// is unchanged until slice 4), starts its generation, restores from
	// it, switches head.json and writes its own row.
	body, _ := fx.m.Current(bucket, prefix+"/lock.json")
	v, err := hafresh.DecodeLock(body, "")
	if err != nil || v.Lock.Release == nil {
		t.Fatalf("A's marker: %+v %v", v.Lock.Release, err)
	}
	box.set(time.Until(v.Lock.Release.At.Add(ttl)) + 200*time.Millisecond) // the box's clock, past the opening
	boxB()
	fx.setPhase("b")
	bPath := filepath.Join(t.TempDir(), "w.example.com.db")
	bHeld := fx.acquire(t, ttl)
	bTake, err := bHeld.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L2"})
	if err != nil {
		t.Fatalf("B's take: %v", err)
	}
	if ok, err := lease.RestoreTake(ctx, bPath, bTake); err != nil || !ok {
		t.Fatalf("B restore: %v %v", ok, err)
	}
	if n := witnessCount(t, bPath, `body = 'a-only'`); n != 0 {
		t.Fatalf("fixture: B restored A's unanswered write (%d)", n)
	}
	if err := bTake.Switch(ctx); err != nil {
		t.Fatalf("B's switch: %v", err)
	}
	b, err := bHeld.Replicate(ctx, bPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	// Let B's store's Open pass (awaitOpenPasses) finish before B's row,
	// so the row lives only in B's L0, as a successor's first writes do
	// until its next compaction.
	awaitOpenPasses()
	witnessExec(t, bPath, `INSERT INTO t (body) VALUES ('b-only')`)
	if err := b.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// Everything B wrote, as it stands before the heal.
	bBodies := map[string][]byte{}
	for _, k := range fx.keys("b", true) {
		if isControlKey([]string{k}) {
			continue
		}
		body, _ := fx.m.Current(bucket, k)
		bBodies[k] = body
	}
	if len(bBodies) == 0 {
		t.Fatal("fixture: B wrote no replica object")
	}

	// The partition heals: the server applies what A sent.
	heal()
	applied.Wait()
	mu.Lock()
	statuses := append([]int(nil), heldStatus...)
	mu.Unlock()
	if len(statuses) == 0 {
		t.Fatal("fixture: no held request of A's was applied")
	}
	for i, st := range statuses {
		if st < 200 || st > 299 {
			t.Fatalf("fixture: held request %d of A's answered %d, want 2xx (the late write must land)", i, st)
		}
	}
	t.Logf("A's held writes, applied after B's history (statuses %v): %v", statuses, aHeldKeys)

	// The invariant at the object level, whatever a restore happens to
	// read: no object of B's history is replaced by A's late writes.
	for k, before := range bBodies {
		if after, _ := fx.m.Current(bucket, k); !bytes.Equal(after, before) {
			t.Errorf("the earlier holder's late write replaced the successor's %s", k)
		}
	}
	// Every replica key A sent, the late ones included, is under A's
	// generation.
	for _, k := range fx.keys("a", false) {
		if isControlKey([]string{k}) {
			continue
		}
		if !strings.HasPrefix(k, replicagen.Prefix(prefix, aGen)) {
			t.Errorf("A sent %s, outside its generation %s", k, aGen)
		}
	}

	res, err := lease.ResolveReplica(ctx, bucket, prefix, region)
	if err != nil {
		t.Fatalf("resolve after the late writes: %v", err)
	}
	if want := replicagen.Name(bHeld.LockGeneration()); res.Generation != want {
		t.Errorf("head.json names %s after the late writes, want B's %s", res.Generation, want)
	}
	cPath := filepath.Join(t.TempDir(), "w.example.com.db")
	if ok, err := lease.Restore(ctx, cPath, bucket, prefix, region); err != nil || !ok {
		t.Fatalf("restore after the late writes: %v %v (the successor's history is unreadable)", ok, err)
	}
	if got, want := witnessCount(t, cPath, `body = 'b-only'`), 1; got != want {
		t.Errorf("the restore lost the successor's row: b-only %d, want %d", got, want)
	}
	if got := witnessCount(t, cPath, `body = 'a-only'`); got != 0 {
		t.Errorf("the restore holds the earlier holder's unanswered row: a-only %d, want 0", got)
	}
	if got, want := witnessCount(t, cPath, `body LIKE 'row-%'`), 10; got != want {
		t.Errorf("the restore holds %d of the shared rows, want %d", got, want)
	}
}
