package lease_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Slice 4 of storage generations (spec 2026-11-12 §5.3, §12 first two
// items), behind the switch's `fast` (hafresh.Proofs.GenerationsFast): a
// generations lock is taken without the waits that kept an earlier
// holder's late write out of the successor's history, because that write
// now lands in the earlier holder's own generation.

// lateWrites is a genFixture's partition of one holder: while it is on,
// every write under that holder's generation prefix that reaches the
// server is read in full, as S3 would have received it, and held
// unapplied until heal. lock.json and head.json are never under it, and
// neither is anything the successor writes, so the partition can stay on
// until the late write lands.
type lateWrites struct {
	partitioned atomic.Bool
	prefix      atomic.Pointer[string]
	healed      chan struct{}
	heal        func()
	held        chan struct{} // closed when the first write is held
	holdOnce    sync.Once
	applied     sync.WaitGroup
	mu          sync.Mutex
	keys        []string
	status      []int
}

func newLateWrites(t *testing.T, fx *genFixture) *lateWrites {
	lw := &lateWrites{healed: make(chan struct{}), held: make(chan struct{})}
	lw.heal = sync.OnceFunc(func() {
		lw.mu.Lock()
		defer lw.mu.Unlock()
		close(lw.healed)
	})
	t.Cleanup(lw.heal)
	fx.setHook(func(r *http.Request, keys []string) func(int) {
		if !lw.partitioned.Load() || r.Method == http.MethodGet || r.Method == http.MethodHead || isControlKey(keys) || !lw.under(keys) {
			return nil
		}
		lw.mu.Lock()
		if isClosed(lw.healed) { // it was never held, and land may be waiting
			lw.mu.Unlock()
			return nil
		}
		lw.applied.Add(1)
		lw.keys = append(lw.keys, keys...)
		lw.mu.Unlock()
		lw.holdOnce.Do(func() { close(lw.held) })
		<-lw.healed
		return func(status int) {
			lw.mu.Lock()
			lw.status = append(lw.status, status)
			lw.mu.Unlock()
			lw.applied.Done()
		}
	})
	return lw
}

// partition holds every later write under prefix.
func (lw *lateWrites) partition(prefix string) {
	lw.prefix.Store(&prefix)
	lw.partitioned.Store(true)
}

func (lw *lateWrites) under(keys []string) bool {
	p := lw.prefix.Load()
	return p != nil && slices.ContainsFunc(keys, func(k string) bool { return strings.HasPrefix(k, *p) })
}

// awaitHeld waits until a write has reached the server and is held.
func (lw *lateWrites) awaitHeld(t *testing.T, what string) {
	t.Helper()
	select {
	case <-lw.held:
	case <-time.After(10 * time.Second):
		t.Fatal(what)
	}
}

func (lw *lateWrites) heldKeys() []string {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	return append([]string(nil), lw.keys...)
}

// land heals the partition and waits until the server has applied every
// held write; each must land (2xx), or the witness proves nothing.
func (lw *lateWrites) land(t *testing.T) {
	t.Helper()
	lw.heal()
	lw.applied.Wait()
	lw.mu.Lock()
	statuses := append([]int(nil), lw.status...)
	lw.mu.Unlock()
	if len(statuses) == 0 {
		t.Fatal("fixture: no held request of A's was applied")
	}
	for i, st := range statuses {
		if st < 200 || st > 299 {
			t.Fatalf("fixture: held request %d of A's answered %d, want 2xx (the late write must land)", i, st)
		}
	}
}

// genHolderA is box a's first wake into its own empty generation, rows
// 0-9 replicated (P confirmed). It returns the replicator, the database
// path and A's generation.
func genHolderA(t *testing.T, fx *genFixture, ttl time.Duration) (*lease.Replicator, string, string) {
	t.Helper()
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
	a, err := aHeld.Replicate(ctx, aPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	// A's first daily snapshot, and the row it commits, are in the bucket
	// before anything is held or compared: later they would land in the
	// middle of the test, as writes nobody expects (#2132).
	aGen := replicagen.Name(aHeld.LockGeneration())
	fx.awaitSnapshot(t, aGen)
	if err := a.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	return a, aPath, aGen
}

// awaitSnapshot waits until gen, a generation that started empty, holds
// its first daily snapshot.
func (fx *genFixture) awaitSnapshot(t *testing.T, gen string) {
	t.Helper()
	dir := fmt.Sprintf("%s%04x/", replicagen.Prefix(fx.loc, gen), litestream.SnapshotLevel)
	timeout := time.After(30 * time.Second)
	for {
		// Through the store, not the fake bucket: MinIO has none.
		vs, err := fx.vs.ListVersions(ctx, fx.bucket, dir)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(vs, func(v lease.ObjectVersion) bool { return v.IsLatest && !v.DeleteMarker }) {
			return
		}
		select {
		case <-timeout:
			t.Fatalf("no snapshot under %s", dir)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// acquireB is box b's HA acquire of the fixture's lock with p, whatever
// its answer.
func acquireB(fx *genFixture, ttl time.Duration, p hafresh.Proofs) (*lease.Held, error) {
	return lease.AcquireHAOptsForTest(ctx, fx.bucket, fx.loc, fx.region, hafresh.Marker{V: 1, Lifetime: "L1"}, p, ttl, genOn)
}

// requireHeldNothingWritten asserts that box b's acquire with p is held
// until want and mutated nothing. It runs in its own phase and counts
// every mutation request (PUT, COPY, DELETE, POST ?delete) the server got
// in it, leaving out A's uploads held at the partition (lw: A's monitor
// may still send one); and the bucket's versions under the host, the
// lock's current version included, are exactly the ones before.
func requireHeldNothingWritten(t *testing.T, fx *genFixture, lw *lateWrites, ttl time.Duration, p hafresh.Proofs, want time.Time, what string) {
	t.Helper()
	phase := "held: " + what
	fx.setPhase(phase)
	defer fx.setPhase("b")
	versions := func() []string {
		vs, err := fx.m.ListVersions(ctx, fx.bucket, fx.loc+"/")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, v := range vs {
			out = append(out, fmt.Sprintf("%s@%s latest=%t marker=%t", v.Key, v.VersionID, v.IsLatest, v.DeleteMarker))
		}
		slices.Sort(out)
		return out
	}
	lockVersion := func() string {
		for _, v := range versions() {
			if strings.HasPrefix(v, fx.loc+"/lock.json@") && strings.Contains(v, "latest=true") {
				return v
			}
		}
		t.Fatal("no current lock.json version")
		return ""
	}
	before, lockBefore := versions(), lockVersion()
	_, err := acquireB(fx, ttl, p)
	var he *lease.HeldError
	if !errors.As(err, &he) || !he.ExpiresAt.Equal(want) {
		t.Fatalf("%s: %v, want held until %v", what, err, want)
	}
	held := lw.heldKeys()
	fx.mu.Lock()
	var mutations []string
	for _, r := range fx.sent {
		if r.phase == phase && !slices.Contains(held, r.key) {
			mutations = append(mutations, r.method+" "+r.key)
		}
	}
	fx.mu.Unlock()
	if len(mutations) != 0 {
		t.Fatalf("%s: a held answer sent %v", what, mutations)
	}
	if after := lockVersion(); after != lockBefore {
		t.Fatalf("%s: lock.json's current version moved: %s, was %s", what, after, lockBefore)
	}
	if after := versions(); !slices.Equal(after, before) {
		t.Fatalf("%s: the bucket's versions changed:\nbefore %v\nafter  %v", what, before, after)
	}
}

// awaitOpenPasses lets the compaction and snapshot pass a replicating
// store starts at Open finish. Litestream runs it at Open and, while the
// database is not ready (its page size is unknown until the first sync),
// again a second later on its own fixed timer. The store signals neither
// pass, and what a pass writes depends on the files the generation
// already holds, so there is nothing to wait on but that timer: this is
// the generations tests' one sleep (raised in .amadan/code-health.tsv).
func awaitOpenPasses() { time.Sleep(1500 * time.Millisecond) }

// successorOverLateWrite is the successor's part of both witnesses. B
// (holding bHeld, taken while A's write is still held at the proxy)
// starts its generation, restores from it, switches head.json, replicates
// and writes "b-only". Then A's held write lands, afterLand stops what is
// left of A, and B's compaction runs after it. Neither B's restore, a point-in-time resolution inside B's
// tenure, B's compaction nor a restore through head.json sees "a-only";
// none of B's objects is replaced; every key A sent is under A's
// generation.
func successorOverLateWrite(t *testing.T, fx *genFixture, lw *lateWrites, bHeld *lease.Held, aGen string, afterLand func()) {
	t.Helper()
	bucket, prefix, region := fx.bucket, fx.loc, fx.region
	fx.setPhase("b")
	bGen := replicagen.Name(bHeld.LockGeneration())
	if bGen == aGen {
		t.Fatalf("B's generation %s is A's", bGen)
	}
	bPath := filepath.Join(t.TempDir(), "w.example.com.db")
	bTake, err := bHeld.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L2"})
	if err != nil {
		t.Fatalf("B's take: %v", err)
	}
	if bTake.Generation != bGen || bTake.Predecessor != aGen {
		t.Fatalf("B's take: generation %s from %s, want %s from %s", bTake.Generation, bTake.Predecessor, bGen, aGen)
	}
	if ok, err := lease.RestoreTake(ctx, bPath, bTake); err != nil || !ok {
		t.Fatalf("B restore: %v %v", ok, err)
	}
	if n := witnessCount(t, bPath, `body = 'a-only'`); n != 0 {
		t.Fatalf("B's restore holds A's unanswered write (%d)", n)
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
	// Let B's store's Open pass finish before B's row, so the row lives
	// only in B's L0 until the compaction below.
	awaitOpenPasses()
	witnessExec(t, bPath, `INSERT INTO t (body) VALUES ('b-only')`)
	if err := b.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	// Everything B wrote, as it stands before the late write lands. The
	// recorder files a request by the phase it arrived in, and A's monitor
	// can send another held upload after B's phase began: a key under A's
	// generation is A's held request, never B's.
	aPrefix := replicagen.Prefix(prefix, aGen)
	bBodies := map[string][]byte{}
	for _, k := range fx.keys("b", true) {
		switch {
		case isControlKey([]string{k}):
		case strings.HasPrefix(k, aPrefix):
			if !slices.Contains(lw.heldKeys(), k) {
				t.Errorf("B wrote %s, under A's generation", k)
			}
		default:
			body, _ := fx.m.Current(bucket, k)
			bBodies[k] = body
		}
	}
	if len(bBodies) == 0 {
		t.Fatal("fixture: B wrote no replica object")
	}

	// A's write lands, after B's take and B's own writes.
	fx.setPhase("late")
	lw.land(t)
	afterLand()
	t.Logf("A's held writes, applied after B's take: %v", lw.heldKeys())
	for _, k := range append(fx.keys("a", false), fx.keys("late", false)...) {
		if !isControlKey([]string{k}) && !strings.HasPrefix(k, aPrefix) {
			t.Errorf("A sent %s, outside its generation %s", k, aGen)
		}
	}
	for k, before := range bBodies {
		if after, _ := fx.m.Current(bucket, k); !bytes.Equal(after, before) {
			t.Errorf("A's late write replaced the successor's %s", k)
		}
	}

	// B's compaction, after the late write: it reads and writes B's
	// generation only.
	fx.setPhase("b-compact")
	if err := lease.CompactForTest(b, 1); err != nil {
		t.Fatalf("B's compaction: %v", err)
	}
	compacted := fx.keys("b-compact", true)
	if !slices.ContainsFunc(compacted, func(k string) bool { return strings.HasPrefix(k, replicagen.Prefix(prefix, bGen)+"0001/") }) {
		t.Fatalf("fixture: B's compaction wrote no L1 file: %v", compacted)
	}
	for _, k := range compacted {
		if !strings.HasPrefix(k, replicagen.Prefix(prefix, bGen)) {
			t.Errorf("B's compaction wrote %s, outside its generation %s", k, bGen)
		}
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// A point-in-time read inside B's tenure binds B's generation and
	// holds B's row, not A's.
	h, _, found, err := lease.ReadHead(ctx, fx.st, prefix)
	if err != nil || !found || h.Generation != bGen {
		t.Fatalf("head.json %+v found %v (%v), want %s", h, found, err, bGen)
	}
	inB := time.Now()
	if !inB.After(h.CreatedBy.At) {
		t.Fatalf("fixture: %s is not inside B's tenure (from %s)", inB, h.CreatedBy.At)
	}
	r, err := lease.ResolveReplicaAt(ctx, bucket, prefix, region, inB)
	if err != nil || r.Generation != bGen {
		t.Fatalf("at %s resolved %q, %v; want B's %s", inB, r.Generation, err, bGen)
	}
	if got := restoreAt(t, r, inB); slices.Contains(got, "a-only") || !slices.Contains(got, "b-only") {
		t.Errorf("a read inside B's tenure restored %v: want b-only and no a-only", got)
	}
	// A's write is readable, but only from A's own generation.
	if aRead, err := lease.BindReplica(ctx, bucket, prefix, region, aGen); err != nil {
		t.Fatal(err)
	} else if got := restoreAt(t, aRead, time.Time{}); !slices.Contains(got, "a-only") {
		t.Errorf("A's generation restored %v: the late write did not land there", got)
	}

	// The restore through head.json: B's history, B's compaction included.
	cPath := filepath.Join(t.TempDir(), "w.example.com.db")
	if ok, err := lease.Restore(ctx, cPath, bucket, prefix, region); err != nil || !ok {
		t.Fatalf("restore after the late write: %v %v", ok, err)
	}
	for where, want := range map[string]int{`body = 'b-only'`: 1, `body = 'a-only'`: 0, `body LIKE 'row-%'`: 10} {
		if got := witnessCount(t, cPath, where); got != want {
			t.Errorf("restore after the late write: %s %d, want %d", where, got, want)
		}
	}
}

// Crash takeover on the termination proof alone (§12, second item). A
// holds a generations lock with an hour left on it and dies with an
// upload in flight: the request reached the server and is held there
// unapplied (a partition, a slow proxy), and A does nothing more. Without `fast`, or with it but
// no confirmed termination, B is held until A's expiry and writes
// nothing. With `fast` and EC2 confirming A terminated, B takes at once,
// into its own generation; A's upload landing a minute later lands in
// A's generation and nowhere B reads.
func TestTerminatedHolderTakenOnProofAlone(t *testing.T) {
	const ttl = time.Hour // A's lock is unexpired for the whole test
	haBox(t)
	fx := newGenFixture(t)
	lw := newLateWrites(t, fx)
	a, aPath, aGen := genHolderA(t, fx, ttl)

	// A's next transaction's upload reaches the server unanswered, and A
	// dies: no release, no marker, the lock still A's. (An HA Abandon
	// stops the renewer first, and the writer then refuses to send; a
	// sync left in flight is the crash with a request outstanding.)
	lw.partition(replicagen.Prefix(fx.loc, aGen))
	witnessExec(t, aPath, `INSERT INTO t (body) VALUES ('a-only')`)
	synced := make(chan error, 1)
	go func() { synced <- a.SyncAndWait(ctx) }()
	lw.awaitHeld(t, "fixture: no write of A's reached the server")
	v := fx.lockView(t)
	if v.Lock.Release != nil || v.Lock.GenName != aGen || !v.Lock.ExpiresAt.After(time.Now().Add(ttl/2)) {
		t.Fatalf("A's lock %+v: want held, unexpired, generation %s", v.Lock, aGen)
	}

	boxB()
	fx.setPhase("b-held")
	var asked []string
	terminated := func(iid string) (bool, error) { asked = append(asked, iid); return iid == "i-a", nil }
	running := func(string) (bool, error) { return false, nil }
	eligible := func() bool { return true }
	requireHeldNothingWritten(t, fx, lw, ttl, hafresh.Proofs{GenerationsEligible: true, LocalEligible: eligible, OwnerTerminated: terminated}, v.Lock.ExpiresAt, "B without fast")
	if len(asked) != 0 {
		t.Fatalf("without fast the termination proof was asked about an unexpired lock: %v", asked)
	}
	requireHeldNothingWritten(t, fx, lw, ttl, hafresh.Proofs{GenerationsEligible: true, LocalEligible: eligible, OwnerTerminated: running, GenerationsFast: true}, v.Lock.ExpiresAt, "B with fast, A not terminated")
	requireHeldNothingWritten(t, fx, lw, ttl, hafresh.Proofs{GenerationsEligible: true, LocalEligible: eligible, GenerationsFast: true}, v.Lock.ExpiresAt, "B with fast, no proof wired")

	bHeld, err := acquireB(fx, ttl, hafresh.Proofs{GenerationsEligible: true, LocalEligible: eligible, OwnerTerminated: terminated, GenerationsFast: true})
	if err != nil {
		t.Fatalf("B with fast, A terminated: %v", err)
	}
	if strings.Join(asked, ",") != "i-a" {
		t.Fatalf("termination proof asked about %v, want [i-a]", asked)
	}
	if !time.Now().Before(v.Lock.ExpiresAt) {
		t.Fatal("fixture: A's lock expired before B's take")
	}
	successorOverLateWrite(t, fx, lw, bHeld, aGen, func() {
		// The upload landed; what is left of A goes, with no further sync.
		select {
		case <-synced:
		case <-time.After(30 * time.Second):
			t.Fatal("fixture: A's sync never returned after the heal")
		}
		done, cancel := context.WithCancel(ctx)
		cancel()
		a.Abandon(done)
	})
}
