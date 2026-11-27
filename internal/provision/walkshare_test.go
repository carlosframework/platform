package provision

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// walkCounter counts the walk's reads on a whole-tree store (DirStore makes
// no bucket-shape promise, as the fleet door does not): listings by prefix,
// and GETs of record keys and of account manifests. failList fails one
// listing prefix while set.
type walkCounter struct {
	release.Store
	mu       sync.Mutex
	lists    map[string]int
	gets     map[string]int
	failList string
}

func newWalkCounter(s release.Store) *walkCounter {
	return &walkCounter{Store: s, lists: map[string]int{}, gets: map[string]int{}}
}

func (c *walkCounter) List(ctx context.Context, prefix string) ([]string, error) {
	c.mu.Lock()
	c.lists[prefix]++
	fail := prefix == c.failList
	c.mu.Unlock()
	if fail {
		return nil, errors.New("listing refused")
	}
	return c.Store.List(ctx, prefix)
}

func (c *walkCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.mu.Lock()
	switch {
	case strings.Contains(key, "/instances/"), strings.HasSuffix(key, "/account.json"):
		c.gets[key]++
	}
	c.mu.Unlock()
	return c.Store.Get(ctx, key)
}

func (c *walkCounter) counts() (lists, gets map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	lists, gets = map[string]int{}, map[string]int{}
	for k, v := range c.lists {
		lists[k] = v
	}
	for k, v := range c.gets {
		gets[k] = v
	}
	return lists, gets
}

// One pass (the instance pass, then the sidecar pass) lists accounts/ and
// apps/ once through a share, against twice without one, and reads every
// record and manifest it read before: the share holds listings only.
func TestWalkShareOnePassListsOnce(t *testing.T) {
	for _, shared := range []bool{false, true} {
		s, sqid := setup(t)
		if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
			t.Fatal(err)
		}
		c := newWalkCounter(s)
		reg := regWith(t)
		cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
		if shared {
			cfg.Walk = NewWalkShare()
		}
		if err := Reconcile(ctx, c, reg, cfg); err != nil {
			t.Fatal(err)
		}
		if err := ReconcileSidecars(ctx, c, reg, cfg); err != nil {
			t.Fatal(err)
		}
		mustGet(t, reg, "acme.go.tito.io")
		lists, gets := c.counts()
		want := 2
		if shared {
			want = 1
		}
		if lists["apps/"] != want || lists["accounts/"] != want {
			t.Errorf("shared=%v: listed apps/ %d and accounts/ %d times, want %d each", shared, lists["apps/"], lists["accounts/"], want)
		}
		rec := RecordKey(sqid, "tito", "acme.go.tito.io")
		if gets[rec] < 1 {
			t.Errorf("shared=%v: the record was not read by the pass (%v)", shared, gets)
		}
		if shared && cfg.Walk.Reused() != 2 {
			t.Errorf("the sidecar pass took %d listings from the share, want 2 (accounts and apps)", cfg.Walk.Reused())
		}
	}
}

// A listing that did not read cleanly is never kept: the next leg lists
// again, and the share holds nothing until a clean read.
func TestWalkShareKeepsOnlyCleanListings(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	c := newWalkCounter(s)
	w := NewWalkShare()

	// An unreadable manifest: the account set is not kept.
	putReplace(t, s, "accounts/"+sqid+"/account.json", []byte("not json"))
	if _, failed, err := w.accounts(ctx, c); err != nil || len(failed) == 0 {
		t.Fatalf("broken manifest: failed %v err %v, want the account named", failed, err)
	}
	if _, ok := w.ListedAt(); ok {
		t.Fatal("the share kept an account set that did not read cleanly")
	}
	putReplace(t, s, "accounts/"+sqid+"/account.json", accountManifestBody(acctID, sqid, "Tito"))
	known, failed, err := w.accounts(ctx, c)
	if err != nil || len(failed) != 0 || !known[sqid] {
		t.Fatalf("repaired manifest: known %v failed %v err %v", known, failed, err)
	}

	// A failed listing: not kept, and the next one lists again.
	c.failList = "apps/"
	if _, _, err := w.subtree(ctx, c, known, "instances/"); err == nil {
		t.Fatal("a refused listing came back without an error")
	}
	c.failList = ""
	keys, partial, err := w.subtree(ctx, c, known, "instances/")
	if err != nil || partial {
		t.Fatalf("listing: partial %v err %v", partial, err)
	}
	if _, _, err := w.subtree(ctx, c, known, "sidecars/"); err != nil {
		t.Fatal(err)
	}
	lists, _ := c.counts()
	if lists["apps/"] != 2 || lists["accounts/"] != 2 {
		t.Errorf("listed apps/ %d and accounts/ %d times, want 2 each (one failed, one kept and reused)", lists["apps/"], lists["accounts/"])
	}
	want, _, _ := listAppSubtree(ctx, s, known, "instances/")
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("the shared listing differs from a fresh one: %v, want %v", keys, want)
	}
}

// ListedAt is the start of the earliest read the share holds, so a pass that
// took anything from it reports a walk no later than that read.
func TestWalkShareListedAtIsTheEarliestRead(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	w := NewWalkShare()
	if _, ok := w.ListedAt(); ok {
		t.Fatal("an empty share has a listing time")
	}
	before := time.Now()
	known, _, err := w.accounts(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	if _, _, err := w.subtree(ctx, s, known, "instances/"); err != nil {
		t.Fatal(err)
	}
	at, ok := w.ListedAt()
	if !ok || at.Before(before) || at.After(after) {
		t.Fatalf("ListedAt %v (ok %v), want the account read's start, in [%v, %v]", at, ok, before, after)
	}
	var nilShare *WalkShare
	if _, ok := nilShare.ListedAt(); ok || nilShare.Reused() != 0 {
		t.Fatal("a nil share holds something")
	}
}

// On a bucket-shaped store each sub is its own listing, and a listing is
// shared only under the account set it was made with.
func TestWalkShareBucketShapedIsPerSub(t *testing.T) {
	b := &bucketShaped{Store: seedAppListingBucket(t)}
	known := map[string]bool{"bab": true, "bad": true}
	w := NewWalkShare()
	w.known = map[string]bool{"bab": true, "bad": true} // as accounts() keeps it

	first, _, err := w.subtree(ctx, b, known, "instances/")
	if err != nil {
		t.Fatal(err)
	}
	dirs := len(b.dirs)
	again, _, err := w.subtree(ctx, b, known, "instances/")
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatalf("reused listing %v err %v, want %v", again, err, first)
	}
	if len(b.dirs) != dirs {
		t.Errorf("the same sub was listed twice under the same account set")
	}
	side, _, err := w.subtree(ctx, b, known, "sidecars/")
	if err != nil {
		t.Fatal(err)
	}
	want, _, _ := listAppSubtree(ctx, b, known, "sidecars/")
	if !reflect.DeepEqual(side, want) {
		t.Errorf("sidecars/ came back %v, want its own listing %v", side, want)
	}
	dirs = len(b.dirs)
	other := map[string]bool{"bab": true}
	if _, _, err := w.subtree(ctx, b, other, "instances/"); err != nil {
		t.Fatal(err)
	}
	if len(b.dirs) == dirs {
		t.Error("a listing was shared under a different account set")
	}
}

// The snapshot pass's live re-walk is a "no" leg (S3 change-index §4.4:
// removals are decided by the bucket's walk): handed a share whose listing
// predates a record, a pass over a snapshot that lacks the record lists the
// bucket itself, finds it and keeps its row. Neither the snapshot pass nor
// the re-walk takes from the share.
func TestWalkShareSnapshotRewalkListsItself(t *testing.T) {
	s, sqid := setup(t)
	v := staleView(t, s)
	share := NewWalkShare()
	known, _, err := share.accounts(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := share.subtree(ctx, s, known, "instances/"); err != nil {
		t.Fatal(err)
	}
	rec := acmeRecord(sqid)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil { // a walking pass mints the row
		t.Fatal(err)
	}
	mustGet(t, reg, rec.Host)
	sn := completeSnapshot(t, v)
	if recs, err := ListAllRecords(ctx, sn.Store(s)); err != nil || len(recs) != 0 {
		t.Fatalf("fixture: the snapshot has records %v, %v; it should lack the unbumped one", recs, err)
	}
	cfg.Walk = share
	if err := Reconcile(ctx, sn.Store(s), reg, cfg); err != nil {
		t.Fatal(err)
	}
	if err := ReconcileSidecars(ctx, sn.Store(s), reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, rec.Host) // kept: the re-walk listed the bucket, not the share
	if n := share.Reused(); n != 0 {
		t.Errorf("a pass over a snapshot took %d listings from the share, want 0", n)
	}
}
