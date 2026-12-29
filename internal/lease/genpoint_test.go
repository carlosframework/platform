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
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Task 14: the by-hand restore (carlos ops ha-generations point) through
// PointGeneration, the one function that writes head.json and lock.json
// for it, over the versioned S3 fake through the real clients.

// takeAndWrite is a second holder's whole wake: a take over the current
// lock (it copies the current generation), its restore and switch, rows
// more rows written and replicated, then a clean release. It returns the
// take's generation and the clean TXID.
func (fx *genFixture) takeAndWrite(t *testing.T, rows int) (string, uint64) {
	t.Helper()
	h := fx.acquire(t, time.Minute)
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L1"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "take.db")
	if ok, err := lease.RestoreTake(ctx, path, tk); err != nil || !ok {
		t.Fatalf("restore of %s: %v %v", tk.Generation, ok, err)
	}
	if err := tk.Switch(ctx); err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		witnessExec(t, path, fmt.Sprintf(`INSERT INTO t (body) VALUES ('more-%d')`, i))
	}
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	txid, err := r.Finish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", TXID: txid, FilesGen: "1:aa", At: time.Now().UTC().Truncate(time.Second), Clean: true}
	if err := r.ReleaseMarker(ctx, m); err != nil {
		t.Fatal(err)
	}
	return tk.Generation, txid
}

// truncate rewrites the released marker's clean TXID to txid: a replica
// whose newest L0 is below the TXID its marker records, which every take
// refuses (clean_marker_above_l0).
func (fx *genFixture) truncate(t *testing.T, txid uint64) {
	t.Helper()
	v := fx.lockView(t)
	m := *v.Lock.Release
	m.TXID = txid
	body, err := hafresh.MarkerBody(v.Lock.Generation, m)
	if err != nil {
		t.Fatal(err)
	}
	fx.m.Put(fx.bucket, fx.loc+"/lock.json", body)
}

// pointVerify is the operator's verify (VerifyGeneration), into a test
// directory.
func (fx *genFixture) pointVerify(t *testing.T) func(context.Context, string) (uint64, error) {
	dir := t.TempDir()
	return func(ctx context.Context, gen string) (uint64, error) {
		return lease.VerifyGeneration(ctx, fx.bucket, fx.loc, fx.region, gen, dir)
	}
}

func (fx *genFixture) point(t *testing.T, gen string, txid uint64, write bool) (lease.PointResult, error) {
	t.Helper()
	return lease.PointGeneration(ctx, lease.PointRequest{Bucket: fx.bucket, Loc: fx.loc, Region: fx.region,
		Generation: gen, TXID: txid, Write: write, Verify: fx.pointVerify(t)})
}

// refusedHost is a host refused at its wake: g-1 (the seed, rows 3) and
// g-2 (a take over it, 4 more rows), head.json naming g-2 with g-1 in its
// history, and a clean marker recording a TXID above g-2's newest L0. It
// returns both generations and their newest L0 TXIDs.
func refusedHost(t *testing.T, fx *genFixture) (g1 string, t1 uint64, g2 string, t2 uint64) {
	t.Helper()
	g1, t1 = fx.seed(t, time.Minute, 3)
	g2, t2 = fx.takeAndWrite(t, 4)
	if t2 <= t1 {
		t.Fatalf("fixture: g-2 ends at %d, g-1 at %d", t2, t1)
	}
	fx.truncate(t, t2+50)
	h := fx.acquire(t, time.Minute)
	_, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L1"})
	var sr *lease.StartRefusal
	if !errors.As(err, &sr) || sr.Reason != lease.RefuseCleanMarkerAboveL0 {
		t.Fatalf("fixture: the wake was not refused: %v", err)
	}
	if err := h.Release(ctx); err != nil {
		t.Fatal(err)
	}
	return g1, t1, g2, t2
}

// The end-to-end witness: a refused host, pointed at its earlier
// generation with --yes, takes again from a copy of it. head.json names the
// copy, in the generation after the lock's, with g-2 now in its history; the
// lock is one generation on, its bound lowered to g-1's newest L0 and
// nothing else in it changed; and the next take (through StartGeneration)
// starts from the copy at exactly that TXID and restores g-1's rows, none of
// g-2's.
func TestPointThenTakeSucceedsFromThePointedGeneration(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	g1, t1, g2, t2 := refusedHost(t, fx)
	before := fx.lockView(t)
	oldHead, _, _ := fx.head(t)

	fx.setPhase("point")
	res, err := fx.point(t, g1, t1, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HeadWritten || !res.LockWritten || res.End != t1 || res.OldReached != t2 || res.OldBound != t2+50 {
		t.Fatalf("point %+v", res)
	}
	var puts []string
	for _, k := range fx.keys("point", false) {
		puts = append(puts, strings.TrimPrefix(k, fx.loc+"/"))
	}
	next := replicagen.Name(before.Lock.Generation + 1)
	if n := len(puts); n < 3 || puts[0] != "lock.json" || puts[n-1] != "head.json" ||
		slices.ContainsFunc(puts[1:n-1], func(k string) bool { return !strings.HasPrefix(k, next+"/") }) {
		t.Fatalf("point wrote %v, want lock.json, files of %s, then head.json (and lock.json again)", puts, next)
	}
	head, _, _ := fx.head(t)
	if head.Generation != next || head.Predecessor != g1 || head.StartTXID != t1 || head.CreatedBy.Box != lease.PointCreator ||
		head.CreatedBy.LockGeneration != before.Lock.Generation+1 || head.CreatedBy.At.IsZero() {
		t.Fatalf("head after the point: %+v", head)
	}
	if len(head.History) == 0 || head.History[0].Generation != g2 || !head.History[0].CreatedAt.Equal(oldHead.CreatedBy.At) ||
		head.History[0].StartTXID != oldHead.StartTXID || !head.History[0].EndedAt.Equal(head.CreatedBy.At) {
		t.Fatalf("history after the point: %+v, want g-2's entry first", head.History)
	}
	// History stays ordered, newest first: no entry ends before it began,
	// nor after the entry before it in the list ended.
	for i, e := range head.History {
		if e.EndedAt.Before(e.CreatedAt) || (i > 0 && e.EndedAt.After(head.History[i-1].EndedAt)) {
			t.Fatalf("history out of order at %d: %+v", i, head.History)
		}
	}
	after := fx.lockView(t)
	// The refused take released settled, carrying its bound as min_txid:
	// the point lowers that, and nothing else.
	want := *before.Lock.Release
	want.MinTXID = t1
	if after.Lock.Release == nil || *after.Lock.Release != want || after.Lock.Owner != before.Lock.Owner ||
		after.Lock.Generation != before.Lock.Generation+1 || !after.Lock.ExpiresAt.Equal(before.Lock.ExpiresAt) || !after.Generations() {
		t.Fatalf("lock after the point: %+v, want %+v with TXID %d", after.Lock, before.Lock, t1)
	}
	if string(res.LockBody) != string(mustCurrent(t, fx, "lock.json")) || string(res.HeadBody) != string(mustCurrent(t, fx, "head.json")) {
		t.Fatal("the point's result does not carry the documents it wrote")
	}
	fx.setPhase("")

	h := fx.acquire(t, time.Minute)
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L1"})
	if err != nil {
		t.Fatalf("the take after the point: %v", err)
	}
	if tk.Predecessor != next || tk.StartTXID != t1 {
		t.Fatalf("take %+v, want from %s at %d", tk, next, t1)
	}
	path := filepath.Join(t.TempDir(), "after.db")
	if ok, err := lease.RestoreTake(ctx, path, tk); err != nil || !ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	if err := tk.Switch(ctx); err != nil {
		t.Fatal(err)
	}
	if n, more := witnessCount(t, path, "1=1"), witnessCount(t, path, "body LIKE 'more-%'"); n != 3 || more != 0 {
		t.Fatalf("restored %d rows (%d of g-2's), want g-1's 3", n, more)
	}
}

func mustCurrent(t *testing.T, fx *genFixture, name string) []byte {
	t.Helper()
	b, ok := fx.m.Current(fx.bucket, fx.loc+"/"+name)
	if !ok {
		t.Fatalf("no %s", name)
	}
	return b
}

// A point without Write reads, checks and verifies, returns the documents
// a write would put and the size of the copy, and sends no write at all.
func TestPointDryRunWritesNothing(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	g1, t1, _, _ := refusedHost(t, fx)
	before := fx.m.Snapshot()
	fx.setPhase("dry")
	res, err := fx.point(t, g1, t1, false)
	if err != nil {
		t.Fatal(err)
	}
	if w := fx.keys("dry", false); len(w) != 0 {
		t.Fatalf("a dry run wrote %v", w)
	}
	if fx.m.Snapshot() != before {
		t.Fatal("a dry run changed the bucket")
	}
	if res.FenceWritten || res.Copied || res.HeadWritten || res.LockWritten || len(res.FenceBody) == 0 || len(res.HeadBody) == 0 ||
		len(res.LockBody) == 0 || res.CopyFiles == 0 || res.CopyBytes == 0 {
		t.Fatalf("dry run %+v", res)
	}
}

// Pointing at the generation head.json already names copies it too: an
// upload its last holder sent may still land in it (#2192). head.json names
// the copy, with the previous head as a history entry; the marker is unclean
// and settled, bound at the generation's newest L0, so no box keeps a local
// copy that may be ahead of it. A second point, at the copy, copies again.
func TestPointAtTheCurrentGenerationCopiesIt(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	fx.seed(t, time.Minute, 3)
	g2, t2 := fx.takeAndWrite(t, 4)
	fx.truncate(t, t2+50)
	before := fx.lockView(t)
	oldHead, oldETag, _ := fx.head(t)
	fx.setPhase("point")
	res, err := fx.point(t, g2, t2, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HeadWritten || !res.LockWritten || res.HeadETag != oldETag {
		t.Fatalf("point %+v", res)
	}
	head, etag, _ := fx.head(t)
	next := replicagen.Name(before.Lock.Generation + 1)
	if head.Generation != next || res.NewGeneration != next || etag == oldETag || head.Predecessor != g2 || head.StartTXID != t2 ||
		head.CreatedBy.Box != lease.PointCreator || len(head.History) != len(oldHead.History)+1 || head.History[0].Generation != g2 {
		t.Fatalf("head after the point %+v, was %+v", head, oldHead)
	}
	want := *before.Lock.Release
	want.Clean, want.Settled, want.TXID, want.MinTXID = false, true, 0, t2
	if got := fx.lockView(t).Lock.Release; got == nil || *got != want {
		t.Fatalf("marker after the point: %+v, want %+v", got, want)
	}
	fx.setPhase("again")
	if res, err = fx.point(t, next, t2, true); err != nil || !res.HeadWritten || !res.LockWritten || res.NewGeneration != replicagen.Name(before.Lock.Generation+2) {
		t.Fatalf("second point %+v %v", res, err)
	}
}

// The bound a point leaves is exactly the TXID it accepted, raised as well
// as lowered (Task 14 R1): over an unclean marker with no bound, a point
// at the newest L0 still binds the next take to it, so if that L0 later
// goes (a delete an earlier holder sent lands late), the next take refuses
// a plan that ends below it instead of silently losing the rest. The copy's
// own start in head.json is the same TXID, and it is what refuses first.
func TestPointSetsAnExactBound(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	g1, t1 := fx.seedSyncs(t, time.Minute, 3, 3)
	v := fx.lockView(t)
	m := *v.Lock.Release
	m.Clean, m.Settled, m.TXID, m.MinTXID = false, true, 0, 0
	body, err := hafresh.MarkerBody(v.Lock.Generation, m)
	if err != nil {
		t.Fatal(err)
	}
	fx.m.Put(fx.bucket, fx.loc+"/lock.json", body)
	if b := fx.lockView(t).TakeBound(); b != 0 {
		t.Fatalf("fixture: bound %d, want 0", b)
	}
	res, err := fx.point(t, g1, t1, true)
	if err != nil {
		t.Fatal(err)
	}
	after := fx.lockView(t)
	if after.TakeBound() != t1 || after.Lock.Release.MinTXID != t1 || after.Lock.Release.Clean || !after.Lock.Release.Settled {
		t.Fatalf("lock after the point %+v, want an unclean settled marker bound at %d", after.Lock.Release, t1)
	}
	newest := ""
	for _, k := range fx.current(t, replicagen.Prefix(fx.loc, res.NewGeneration)+"0000/") {
		if strings.HasSuffix(k, fmt.Sprintf("-%016x.ltx", t1)) {
			newest = k
		}
	}
	if newest == "" {
		t.Fatalf("fixture: no L0 file ends at %d", t1)
	}
	fx.m.BareDelete(fx.bucket, newest)
	h := fx.acquire(t, time.Minute)
	_, err = h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L1"})
	var sr *lease.StartRefusal
	if !errors.As(err, &sr) || sr.Reason != lease.RefuseNoL0 {
		t.Fatalf("the take after the L0 went: %v, want no_l0", err)
	}
	if err := h.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

// A switch an expired holder already sent (its PUT in flight, conditional
// on the head ETag it read) cannot land after a point, even a point at the
// generation head.json already names: the point's own conditional
// rewrite changed the ETag first (Task 14 R1). That holder's own lock,
// expired but not released, is refused: it may still owe its release. A
// wake over it that is given up releases it, and the point goes ahead.
func TestPointFencesADelayedSwitch(t *testing.T) {
	haBox(t)
	clock := boxClockAhead(t) // the box's clock, and the store's (its Date header)
	fx := newGenFixture(t, func(b *leasetest.VersionedBucket) { b.Date = clock.now })
	g1, t1 := fx.seed(t, time.Minute, 3)
	const ttl = time.Second
	h := fx.acquire(t, ttl)
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L2"})
	if err != nil {
		t.Fatal(err)
	}
	fx.setPhase("a")
	arrived, release := heldSwitch(fx)
	t.Cleanup(release)
	done := make(chan error, 1)
	go func() { done <- tk.Switch(ctx) }()
	<-arrived
	lease.AbandonHeldForTest(h) // the holder dies with its switch in flight
	held := fx.lockView(t)
	if held.Lock.Release != nil || held.Lock.GenName == "" {
		t.Fatalf("fixture: %+v, want a held generations lock", held.Lock)
	}
	// The store's clock (whole seconds) past the expiry and its margin,
	// and the box's with it.
	clock.set(time.Until(held.Lock.ExpiresAt.Add(lease.RenewMargin + 1500*time.Millisecond)))

	fx.setPhase("point")
	_, err = fx.point(t, g1, t1, true)
	var pr *lease.PointRefusal
	if !errors.As(err, &pr) || pr.Reason != lease.PointNotReleased || pr.Owner != held.Lock.Owner || pr.Until.IsZero() {
		t.Fatalf("point over an expired lock nobody released: %v, want not_released", err)
	}
	if w := fx.keys("point", false); len(w) != 0 {
		t.Fatalf("a refused point wrote %v", w)
	}
	given := fx.acquire(t, time.Minute)
	if err := given.Release(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := fx.point(t, g1, t1, true)
	if err != nil || !res.HeadWritten || !res.LockWritten {
		t.Fatalf("point %+v: %v", res, err)
	}
	if got := fx.lockView(t); got.TakeBound() != t1 || got.Lock.Release == nil || got.Lock.Generation != held.Lock.Generation+2 {
		t.Fatalf("lock after the point %+v, want a marker two generations on bound at %d", got.Lock, t1)
	}
	release()
	if err := <-done; !errors.Is(err, lease.ErrHeadMoved) {
		t.Fatalf("the delayed switch: %v, want ErrHeadMoved", err)
	}
	if head, _, _ := fx.head(t); head.Generation != res.NewGeneration {
		t.Fatalf("head names %s after the delayed switch, want the point's %s", head.Generation, res.NewGeneration)
	}
	fx.setPhase("")
	next := fx.acquire(t, time.Minute)
	tk2, err := next.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L3"})
	if err != nil || tk2.Predecessor != res.NewGeneration || tk2.StartTXID != t1 || tk2.Bound != t1 {
		t.Fatalf("the take after the point %+v: %v, want from %s at %d", tk2, err, res.NewGeneration, t1)
	}
	if err := next.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

// Refusals write nothing: a live held lock, a TXID that is not the
// generation's newest L0 (above or below), a generation head.json neither
// names nor keeps in history (absent or abandoned), one that fails
// verify, and a head.json that moved while the point verified.
func TestPointRefusalsWriteNothing(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	g1, t1, _, _ := refusedHost(t, fx)
	refused := func(t *testing.T, reason string, gen string, txid uint64, verify func(context.Context, string) (uint64, error)) *lease.PointRefusal {
		t.Helper()
		before := fx.m.Snapshot()
		fx.setPhase(t.Name())
		if verify == nil {
			verify = fx.pointVerify(t)
		}
		_, err := lease.PointGeneration(ctx, lease.PointRequest{Bucket: fx.bucket, Loc: fx.loc, Region: fx.region,
			Generation: gen, TXID: txid, Write: true, Verify: verify})
		var pr *lease.PointRefusal
		if !errors.As(err, &pr) || pr.Reason != reason {
			t.Fatalf("point: %v, want refusal %s", err, reason)
		}
		if w := fx.keys(t.Name(), false); len(w) != 0 || fx.m.Snapshot() != before {
			t.Fatalf("a refused point wrote %v", w)
		}
		return pr
	}
	t.Run("above", func(t *testing.T) {
		if pr := refused(t, lease.PointTXIDAbove, g1, t1+1, nil); pr.End != t1 {
			t.Fatalf("refusal %+v", pr)
		}
	})
	t.Run("below", func(t *testing.T) {
		if pr := refused(t, lease.PointTXIDMismatch, g1, t1-1, nil); pr.End != t1 {
			t.Fatalf("refusal %+v", pr)
		}
	})
	t.Run("absent", func(t *testing.T) {
		refused(t, lease.PointNotRetained, replicagen.Name(9), t1, nil)
	})
	t.Run("abandoned", func(t *testing.T) {
		// A complete prefix no head.json ever named (or no longer keeps):
		// an earlier holder's retirement may still be deleting it.
		for _, k := range fx.current(t, replicagen.Prefix(fx.loc, g1)) {
			body, _ := fx.m.Current(fx.bucket, k)
			fx.m.Put(fx.bucket, strings.Replace(k, g1, replicagen.Name(9), 1), body)
		}
		refused(t, lease.PointNotRetained, replicagen.Name(9), t1, nil)
	})
	t.Run("head-changed", func(t *testing.T) {
		head := mustCurrent(t, fx, "head.json")
		lock := mustCurrent(t, fx, "lock.json")
		fx.setPhase(t.Name())
		_, err := lease.PointGeneration(ctx, lease.PointRequest{Bucket: fx.bucket, Loc: fx.loc, Region: fx.region,
			Generation: g1, TXID: t1, Write: true, Verify: func(ctx context.Context, gen string) (uint64, error) {
				fx.m.Put(fx.bucket, fx.loc+"/head.json", append(slices.Clone(head), ' ')) // a late switch lands
				return fx.pointVerify(t)(ctx, gen)
			}})
		var pr *lease.PointRefusal
		if !errors.As(err, &pr) || pr.Reason != lease.PointHeadChanged {
			t.Fatalf("point: %v, want head_changed", err)
		}
		if w := fx.keys(t.Name(), false); len(w) != 0 || !bytes.Equal(mustCurrent(t, fx, "lock.json"), lock) {
			t.Fatalf("a refused point wrote %v", w)
		}
		fx.m.Put(fx.bucket, fx.loc+"/head.json", head)
	})
	t.Run("generation-changed", func(t *testing.T) {
		before := fx.keys("", false)
		var late string
		_, err := lease.PointGeneration(ctx, lease.PointRequest{Bucket: fx.bucket, Loc: fx.loc, Region: fx.region,
			Generation: g1, TXID: t1, Write: true, Verify: func(ctx context.Context, gen string) (uint64, error) {
				n, err := fx.pointVerify(t)(ctx, gen)
				late = fx.lateUpload(g1, t1)
				return n, err
			}})
		var pr *lease.PointRefusal
		if !errors.As(err, &pr) || pr.Reason != lease.PointGenChanged {
			t.Fatalf("point: %v, want generation_changed", err)
		}
		if after := fx.keys("", false); !slices.Equal(after, before) {
			t.Fatalf("a refused point wrote: %v, before it %v", after, before)
		}
		fx.m.BareDelete(fx.bucket, late)
	})
	t.Run("verify", func(t *testing.T) {
		refused(t, lease.PointVerifyFailed, g1, t1, func(context.Context, string) (uint64, error) {
			return 0, errors.New("integrity_check: page 2 is never used")
		})
	})
	t.Run("verify-elsewhere", func(t *testing.T) {
		refused(t, lease.PointVerifyFailed, g1, t1, func(context.Context, string) (uint64, error) { return t1 - 1, nil })
	})
	t.Run("held", func(t *testing.T) {
		h := fx.acquire(t, time.Minute)
		defer h.Release(ctx)
		if pr := refused(t, lease.PointLockHeld, g1, t1, nil); pr.Owner == "" || pr.Until.IsZero() {
			t.Fatalf("refusal %+v", pr)
		}
	})
}

// A lost condition on a write: lock.json changed since the point read it
// (nothing written), head.json did (what a wake starts from is unchanged),
// or lock.json changed after head.json was rewritten (head written, the
// bound not; the error says which).
func TestPointConditionalWrites(t *testing.T) {
	haBox(t)
	t.Run("head", func(t *testing.T) {
		fx := newGenFixture(t)
		g1, t1, _, _ := refusedHost(t, fx)
		head := mustCurrent(t, fx, "head.json")
		bound := fx.lockView(t).TakeBound()
		fx.setHook(func(r *http.Request, keys []string) func(int) {
			if r.Method == http.MethodPut && slices.Contains(keys, fx.loc+"/head.json") {
				fx.m.Put(fx.bucket, fx.loc+"/head.json", append(slices.Clone(head), ' '))
			}
			return nil
		})
		_, err := fx.point(t, g1, t1, true)
		var we *lease.PointWriteError
		if !errors.As(err, &we) || we.Doc != "head.json" || !we.Conflict || we.HeadWritten {
			t.Fatalf("point: %v, want a head.json conflict", err)
		}
		if got := fx.lockView(t).TakeBound(); got != bound {
			t.Fatalf("the bound is %d after a head conflict, was %d", got, bound)
		}
	})
	t.Run("lock-first", func(t *testing.T) {
		fx := newGenFixture(t)
		g1, t1, _, _ := refusedHost(t, fx)
		lock := mustCurrent(t, fx, "lock.json")
		fx.setPhase("point")
		fx.setHook(func(r *http.Request, keys []string) func(int) {
			if r.Method == http.MethodPut {
				fx.m.Put(fx.bucket, fx.loc+"/lock.json", append(slices.Clone(lock), ' '))
			}
			return nil
		})
		res, err := fx.point(t, g1, t1, true)
		var we *lease.PointWriteError
		if !errors.As(err, &we) || we.Doc != "lock.json" || !we.Conflict || we.HeadWritten || res.FenceWritten {
			t.Fatalf("point %+v: %v, want a conflict on the first write", res, err)
		}
		if w := fx.keys("point", false); !slices.Equal(w, []string{fx.loc + "/lock.json"}) {
			t.Fatalf("wrote %v after the first write's conflict", w)
		}
	})
	t.Run("lock", func(t *testing.T) {
		fx := newGenFixture(t)
		g1, t1, _, _ := refusedHost(t, fx)
		fx.setHook(fx.lockMovesAtHead(t))
		res, err := fx.point(t, g1, t1, true)
		var we *lease.PointWriteError
		if !errors.As(err, &we) || we.Doc != "lock.json" || !we.Conflict || !we.HeadWritten || !res.HeadWritten || res.LockWritten {
			t.Fatalf("point %+v: %v, want a lock.json conflict after head.json was written", res, err)
		}
		if h, _, _ := fx.head(t); h.Generation != res.NewGeneration {
			t.Fatalf("head names %s, want %s", h.Generation, res.NewGeneration)
		}
	})
}

// lockMovesAtHead rewrites lock.json as head.json is written, so that a
// point's last write loses its condition.
func (fx *genFixture) lockMovesAtHead(t *testing.T) func(*http.Request, []string) func(int) {
	return func(r *http.Request, keys []string) func(int) {
		if r.Method == http.MethodPut && slices.Contains(keys, fx.loc+"/head.json") {
			fx.m.Put(fx.bucket, fx.loc+"/lock.json", append(slices.Clone(mustCurrent(t, fx, "lock.json")), ' '))
		}
		return nil
	}
}

// list: head.json, every generation with its newest L0, and the lock.
func TestListGenerations(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	g1, t1, g2, t2 := refusedHost(t, fx)
	got, err := lease.ListGenerations(ctx, fx.bucket, fx.loc, fx.region)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HeadFound || got.Head.Generation != g2 || got.Lock.Lock.Release == nil || got.Lock.TakeBound() != t2+50 || got.At.IsZero() {
		t.Fatalf("list %+v", got)
	}
	// The refused take's g-3 is empty: it never copied (the plan refused).
	want := []lease.GenerationInfo{{Name: g1, End: t1}, {Name: g2, End: t2}}
	if !slices.Equal(got.Generations, want) {
		t.Fatalf("generations %+v, want %+v", got.Generations, want)
	}
}
