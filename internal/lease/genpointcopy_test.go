package lease_test

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/replicagen"
)

// #2192: an operator gives up everything after t1, and an upload the
// generation's last holder had sent lands in it afterwards.

// lateUpload lands an L0 file one transaction after t1 in gen, and returns
// its key.
func (fx *genFixture) lateUpload(gen string, t1 uint64) string {
	key := fmt.Sprintf("%s0000/%016x-%016x.ltx", replicagen.Prefix(fx.loc, gen), t1+1, t1+1)
	fx.m.Put(fx.bucket, key, []byte("late"))
	return key
}

// takesExactly is the next wake: it starts at gen's transaction t1 and
// restores rows rows.
func (fx *genFixture) takesExactly(t *testing.T, gen string, t1 uint64, rows int) {
	t.Helper()
	h := fx.acquire(t, time.Minute)
	defer h.Release(ctx)
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L1"})
	if err != nil {
		t.Fatalf("the take after the point: %v", err)
	}
	if tk.Predecessor != gen || tk.StartTXID != t1 {
		t.Fatalf("the take starts from %s at %d, want %s at %d", tk.Predecessor, tk.StartTXID, gen, t1)
	}
	path := filepath.Join(t.TempDir(), "after.db")
	if ok, err := lease.RestoreTake(ctx, path, tk); err != nil || !ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	if n := witnessCount(t, path, "1=1"); n != rows {
		t.Fatalf("restored %d rows, want %d", n, rows)
	}
	if err := tk.Switch(ctx); err != nil {
		t.Fatal(err)
	}
}

// Neither a reader that goes through head.json nor the next wake sees it.
func TestALateUploadAfterAPointIsNotRead(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	g1, t1, _, _ := refusedHost(t, fx)
	res, err := fx.point(t, g1, t1, true)
	if err != nil {
		t.Fatal(err)
	}
	fx.lateUpload(g1, t1)
	path := filepath.Join(t.TempDir(), "read.db")
	if ok, err := lease.Restore(ctx, path, fx.bucket, fx.loc, fx.region); err != nil || !ok {
		t.Fatalf("a read through head.json: %v %v", ok, err)
	}
	if n := witnessCount(t, path, "1=1"); n != 3 {
		t.Fatalf("a read through head.json has %d rows, want 3", n)
	}
	fx.takesExactly(t, res.NewGeneration, t1, 3)
}

// A point whose last write failed is finished by a point at the copy it
// made, which a late upload cannot have reached.
func TestAPointThatLostItsLastWriteIsFinishedFromTheCopy(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	g1, t1, _, _ := refusedHost(t, fx)
	fx.setHook(fx.lockMovesAtHead(t))
	first, err := fx.point(t, g1, t1, true)
	if err == nil || !first.HeadWritten || first.LockWritten {
		t.Fatalf("fixture: point %+v, %v; want only the last write to fail", first, err)
	}
	fx.setHook(nil)
	fx.lateUpload(g1, t1)
	second, err := fx.point(t, first.NewGeneration, t1, true)
	if err != nil {
		t.Fatalf("the point again: %v", err)
	}
	fx.takesExactly(t, second.NewGeneration, t1, 3)
}

// A copy that fails part of the way leaves the host where it stood, refused
// by the same bound, and the next point does not meet what it left.
func TestAPointWhoseCopyFailsIsRepeated(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	g1, t1, g2, t2 := refusedHost(t, fx)
	before := fx.lockView(t)
	head := string(mustCurrent(t, fx, "head.json"))
	next := replicagen.Name(before.Lock.Generation + 1)
	fx.setHook(func(r *http.Request, keys []string) func(int) {
		for _, k := range keys {
			if r.Method == http.MethodPut && strings.HasPrefix(k, replicagen.Prefix(fx.loc, next)+"0000/") {
				fx.m.Put(fx.bucket, k, []byte("in the way"))
			}
		}
		return nil
	})
	res, err := fx.point(t, g1, t1, true)
	if err == nil || !res.FenceWritten || res.Copied || res.HeadWritten {
		t.Fatalf("fixture: point %+v, %v; want the copy to fail", res, err)
	}
	fx.setHook(nil)
	if got := string(mustCurrent(t, fx, "head.json")); got != head {
		t.Fatalf("head.json %s, was %s", got, head)
	}
	after := fx.lockView(t)
	if after.TakeBound() != before.TakeBound() || after.TakeBound() <= t2 || after.Lock.Release == nil || after.Lock.Release.Clean {
		t.Fatalf("lock %+v, want the bound %d still above %s's %d", after.Lock, before.TakeBound(), g2, t2)
	}
	res, err = fx.point(t, g1, t1, true)
	if err != nil {
		t.Fatalf("the point again: %v", err)
	}
	if left := fx.current(t, replicagen.Prefix(fx.loc, next)); len(left) == 0 || slices.ContainsFunc(left, func(k string) bool { return strings.Contains(k, res.NewGeneration) }) {
		t.Fatalf("the second point used %s, where the first left %v", res.NewGeneration, left)
	}
	fx.takesExactly(t, res.NewGeneration, t1, 3)
}

// The copy becomes current when it is done, not when the point began: a
// read at a time during the copy still finds the generation that was
// current then.
func TestAPointIsDatedAfterItsCopy(t *testing.T) {
	haBox(t)
	clock := boxClockAhead(t)
	fx := newGenFixture(t, func(b *leasetest.VersionedBucket) { b.Date = clock.now })
	g1, t1, g2, _ := refusedHost(t, fx)
	next := replicagen.Name(fx.lockView(t).Lock.Generation + 1)
	began := clock.now()
	var once sync.Once
	fx.setHook(func(r *http.Request, keys []string) func(int) {
		if r.Method == http.MethodPut && slices.ContainsFunc(keys, func(k string) bool { return strings.HasPrefix(k, replicagen.Prefix(fx.loc, next)) }) {
			once.Do(func() { clock.set(20 * time.Second) }) // a slow copy
		}
		return nil
	})
	if _, err := fx.point(t, g1, t1, true); err != nil {
		t.Fatal(err)
	}
	fx.setHook(nil)
	head, _, _ := fx.head(t)
	if head.CreatedBy.At.Before(began.Add(20*time.Second)) || !head.History[0].EndedAt.Equal(head.CreatedBy.At) {
		t.Fatalf("head %+v, want it dated after a copy that ended 20 s after %s", head, began)
	}
	for at, want := range map[time.Time]string{began.Add(10 * time.Second): g2, head.CreatedBy.At: next} {
		if r, err := lease.ResolveReplicaAt(ctx, fx.bucket, fx.loc, fx.region, at); err != nil || r.Generation != want {
			t.Fatalf("a read at %s finds %s (%v), want %s", at, r.Generation, err, want)
		}
	}
}
