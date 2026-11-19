package lease_test

import (
	"encoding/json"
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

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Retirement (spec 2026-11-12 region HA storage generations, §8): after
// its switch the new holder deletes, by bare key, the current objects of
// generations that left head.json's history, of abandoned g-* prefixes
// over a day old, and of the root layout's LTX files once @root has left
// history. Over the versioned fake through the real clients.

// retireEpoch is the fake bucket's clock at its first write; every write
// adds a second, so the fixtures' objects are all a few seconds after it.
var retireEpoch = time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)

var (
	retireOld   = retireEpoch.Add(48 * time.Hour) // every planted object is over a day old
	retireYoung = retireEpoch.Add(time.Hour)      // every planted object is under a day old
)

// rkey is an LTX key of generation gen under fx.loc.
func rkey(fx *genFixture, gen string, level int, min, max uint64) string {
	return fmt.Sprintf("%s%04x/%s", replicagen.Prefix(fx.loc, gen), level, ltx.FormatFilename(ltx.TXID(min), ltx.TXID(max)))
}

// plant writes two LTX files into each generation.
func plant(fx *genFixture, gens ...string) {
	for _, g := range gens {
		fx.m.Put(fx.bucket, rkey(fx, g, 0, 1, 1), []byte("l0 of "+g))
		fx.m.Put(fx.bucket, rkey(fx, g, 9, 1, 1), []byte("snapshot of "+g))
	}
}

// retireHead is the head.json of the holder of lock generation mine, with
// history hist (newest first).
func retireHead(mine int64, pred string, hist ...string) lease.Head {
	h := lease.Head{V: 1, Generation: replicagen.Name(mine), Predecessor: pred, CreatedBy: lease.HeadCreator{LockGeneration: mine, At: retireEpoch}}
	for _, g := range hist {
		h.History = append(h.History, lease.HeadHistory{Generation: g, EndedAt: retireEpoch})
	}
	return h
}

func entries(gens ...string) []lease.HeadHistory {
	var out []lease.HeadHistory
	for _, g := range gens {
		out = append(out, lease.HeadHistory{Generation: g, EndedAt: retireEpoch.Add(-8 * 24 * time.Hour)})
	}
	return out
}

func healthyAlways() error { return nil }

// retire runs RetireGenerations in phase p.
func (fx *genFixture) retire(p string, head lease.Head, left []lease.HeadHistory, healthy func() error, now time.Time) (lease.RetireStats, error) {
	fx.setPhase(p)
	defer fx.setPhase("")
	return lease.RetireGenerations(ctx, fx.st, fx.vs, fx.bucket, fx.loc, head, head.CreatedBy.LockGeneration, left, healthy, now)
}

// gone fails unless no key under prefix holds a current object.
func (fx *genFixture) requireGone(t *testing.T, prefixes ...string) {
	t.Helper()
	for _, p := range prefixes {
		if got := fx.current(t, p); len(got) != 0 {
			t.Errorf("%s still holds current objects: %v", p, got)
		}
	}
}

// requireKept fails unless every key is still current, unchanged.
func (fx *genFixture) requireKept(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, ok := fx.m.Current(fx.bucket, k); !ok {
			t.Errorf("%s: no longer current", k)
		}
	}
}

// requireNoVersionDeletes fails on any request that named a version id:
// retirement deletes by bare key only (delete markers).
func (fx *genFixture) requireNoVersionDeletes(t *testing.T, phase string) {
	t.Helper()
	for _, r := range fx.requests(phase) {
		if strings.Contains(r, "versionId=") && (strings.HasPrefix(r, "DELETE ") || strings.HasPrefix(r, "POST ")) {
			t.Errorf("a version delete: %s", r)
		}
	}
}

// The current generation, its predecessor and every history entry stay,
// whatever their age; so do lock.json, head.json and files/.
func TestRetireKeepsCurrentAndHistory(t *testing.T) {
	fx := newGenFixture(t)
	g := replicagen.Name
	plant(fx, g(5), g(4), g(3), g(2))
	fx.m.Put(fx.bucket, fx.loc+"/lock.json", []byte("{}"))
	fx.m.Put(fx.bucket, fx.loc+"/files/0/manifest.json", []byte("{}"))
	head := retireHead(5, g(4), g(4), g(3), g(2))
	st, err := fx.retire("retire", head, nil, healthyAlways, retireOld)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Retired) != 0 || st.Objects != 0 {
		t.Fatalf("stats %+v, want nothing retired", st)
	}
	if d := fx.deletes("retire"); len(d) != 0 {
		t.Fatalf("deleted %v", d)
	}
	for _, gen := range []string{g(5), g(4), g(3), g(2)} {
		fx.requireKept(t, rkey(fx, gen, 0, 1, 1), rkey(fx, gen, 9, 1, 1))
	}
	fx.requireKept(t, fx.loc+"/lock.json", fx.loc+"/files/0/manifest.json")
}

// A generation that left history (left, the pre-trim entries the switch
// dropped) is deleted whatever its age, by bare key: a delete marker on
// each key, so every version, the older ones of a key written three times
// included, is noncurrent and lifecycle expires it. No version is deleted.
func TestRetireDeletesLeftHistory(t *testing.T) {
	fx := newGenFixture(t)
	g := replicagen.Name
	plant(fx, g(3), g(2))
	three := rkey(fx, g(2), 0, 2, 2)
	for i := range 3 {
		fx.m.Put(fx.bucket, three, []byte(fmt.Sprintf("version %d", i)))
	}
	before, err := fx.m.ListVersions(ctx, fx.bucket, replicagen.Prefix(fx.loc, g(2)))
	if err != nil {
		t.Fatal(err)
	}
	head := retireHead(4, g(3), g(3))
	st, err := fx.retire("retire", head, entries(g(2)), healthyAlways, retireYoung)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Retired, []string{g(2)}) || st.Objects != 3 {
		t.Fatalf("stats %+v, want %s retired, 3 objects", st, g(2))
	}
	fx.requireGone(t, replicagen.Prefix(fx.loc, g(2)))
	fx.requireKept(t, rkey(fx, g(3), 0, 1, 1), rkey(fx, g(3), 9, 1, 1))
	fx.requireNoVersionDeletes(t, "retire")
	after, err := fx.m.ListVersions(ctx, fx.bucket, replicagen.Prefix(fx.loc, g(2)))
	if err != nil {
		t.Fatal(err)
	}
	// Every version is still there, now noncurrent, under one delete
	// marker per key.
	markers := 0
	for _, v := range after {
		if v.DeleteMarker {
			markers++
		}
	}
	if markers != 3 || len(after) != len(before)+3 {
		t.Fatalf("after: %d versions, %d delete markers; before %d versions", len(after), markers, len(before))
	}
	versions := 0
	for _, v := range after {
		if v.Key == three && !v.DeleteMarker {
			versions++
		}
	}
	if versions != 3 {
		t.Fatalf("%s keeps %d versions, want all 3", three, versions)
	}
}

// An abandoned g-* (no head named it: a §4 step 5 412, or one whose
// retirement an earlier take left unfinished) goes only when every
// current object in it is over a day old.
func TestRetireAbandonedOnlyAfterADay(t *testing.T) {
	fx := newGenFixture(t)
	g := replicagen.Name
	plant(fx, g(3), g(2))
	head := retireHead(4, "")
	st, err := fx.retire("young", head, nil, healthyAlways, retireYoung)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Retired) != 0 || !slices.Equal(st.Young, []string{g(2), g(3)}) {
		t.Fatalf("stats %+v, want both kept young", st)
	}
	if d := fx.deletes("young"); len(d) != 0 {
		t.Fatalf("deleted young objects: %v", d)
	}

	st, err = fx.retire("old", head, nil, healthyAlways, retireOld)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Retired, []string{g(2), g(3)}) || st.Objects != 4 {
		t.Fatalf("stats %+v, want both retired past a day", st)
	}
	fx.requireGone(t, replicagen.Prefix(fx.loc, g(2)), replicagen.Prefix(fx.loc, g(3)))
	fx.requireNoVersionDeletes(t, "old")
}

// The age is every current object's: one young object keeps the whole
// abandoned generation.
func TestRetireAbandonedKeptByOneYoungObject(t *testing.T) {
	fx := newGenFixture(t)
	g := replicagen.Name
	first := rkey(fx, g(2), 9, 1, 1)
	fx.m.Put(fx.bucket, first, []byte("old"))
	for i := range 10 { // ten seconds pass on the bucket's clock
		fx.m.Put(fx.bucket, "elsewhere/tick", []byte(fmt.Sprint(i)))
	}
	second := rkey(fx, g(2), 0, 2, 2)
	fx.m.Put(fx.bucket, second, []byte("young"))
	vs, err := fx.m.ListVersions(ctx, fx.bucket, second)
	if err != nil || len(vs) != 1 {
		t.Fatal(vs, err)
	}
	// first is a day and nine seconds old; second a second short of a day.
	st, err := fx.retire("retire", retireHead(4, ""), nil, healthyAlways, vs[0].LastModified.Add(24*time.Hour-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Retired) != 0 || !slices.Equal(st.Young, []string{g(2)}) {
		t.Fatalf("stats %+v, want %s kept young", st, g(2))
	}
	fx.requireKept(t, first, second)
	if d := fx.deletes("retire"); len(d) != 0 {
		t.Fatalf("deleted %v", d)
	}
}

// A g-<M> with M at or above the holder's own lock generation is never
// touched, even named in left; nor is a g- name that is not a generation
// name (a claim generation, a short or overlong id).
func TestRetireNeverTouchesNewerGeneration(t *testing.T) {
	fx := newGenFixture(t)
	g := replicagen.Name
	plant(fx, g(5), g(7), g(9))
	odd := []string{"g-abc", "g-0000000000000000001", "g-000000000000000000001", "g-99999999999999999999"}
	for _, n := range odd {
		fx.m.Put(fx.bucket, fx.loc+"/"+n+"/0000/0000000000000001-0000000000000001.ltx", []byte(n))
	}
	head := retireHead(5, "")
	st, err := fx.retire("retire", head, entries(g(7), g(9)), healthyAlways, retireOld)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Retired) != 0 || st.Objects != 0 {
		t.Fatalf("stats %+v, want nothing retired", st)
	}
	if d := fx.deletes("retire"); len(d) != 0 {
		t.Fatalf("deleted %v", d)
	}
	for _, r := range fx.requests("retire") {
		if strings.Contains(r, "versions") {
			t.Errorf("listed a generation it may not touch: %s", r)
		}
	}
	for _, gen := range []string{g(5), g(7), g(9)} {
		fx.requireKept(t, rkey(fx, gen, 0, 1, 1))
	}
	for _, n := range odd {
		fx.requireKept(t, fx.loc+"/"+n+"/0000/0000000000000001-0000000000000001.ltx")
	}
}

// The root layout is retired once @root has left history: only its LTX
// files (<loc>/<level>/<min>-<max>.ltx, level 0 to 9) go; lock.json,
// head.json, files/, a stray object in a level directory, an LTX name
// one level too deep or at the location itself, and every g-* stay.
func TestRetireRootLeavesLockHeadFiles(t *testing.T) {
	fx := newGenFixture(t)
	g := replicagen.Name
	plant(fx, g(3))
	rootLTX := []string{
		fx.loc + "/0000/0000000000000001-0000000000000001.ltx",
		fx.loc + "/0000/0000000000000002-0000000000000002.ltx",
		fx.loc + "/0009/0000000000000001-0000000000000002.ltx",
	}
	stays := []string{
		fx.loc + "/lock.json",
		fx.loc + "/files/0/manifest.json",
		fx.loc + "/files/0/0000/0000000000000001-0000000000000001.ltx",
		fx.loc + "/0000/notes.txt",
		fx.loc + "/0000/sub/0000000000000001-0000000000000001.ltx",
		fx.loc + "/0000000000000001-0000000000000001.ltx",
		fx.loc + "/000a/0000000000000001-0000000000000001.ltx",
		fx.loc + "/0000/0000000000000002-0000000000000001.ltx",
	}
	for _, k := range append(slices.Clone(rootLTX), stays...) {
		fx.m.Put(fx.bucket, k, []byte(k))
	}
	head := retireHead(4, g(3), g(3))
	if _, err := lease.PutHead(ctx, fx.st, fx.loc, head, ""); err != nil {
		t.Fatal(err)
	}
	stays = append(stays, fx.loc+"/head.json")

	// @root still in history: nothing goes.
	inHistory := retireHead(4, g(3), g(3), replicagen.Root)
	if st, err := fx.retire("kept", inHistory, nil, healthyAlways, retireOld); err != nil || st.Objects != 0 {
		t.Fatalf("root in history: %+v %v", st, err)
	}
	if d := fx.deletes("kept"); len(d) != 0 {
		t.Fatalf("deleted with @root in history: %v", d)
	}

	st, err := fx.retire("retire", head, entries(replicagen.Root), healthyAlways, retireYoung)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Retired, []string{replicagen.Root}) || st.Objects != len(rootLTX) {
		t.Fatalf("stats %+v, want the root's %d LTX files", st, len(rootLTX))
	}
	for _, k := range rootLTX {
		if _, ok := fx.m.Current(fx.bucket, k); ok {
			t.Errorf("%s: still current", k)
		}
	}
	fx.requireKept(t, stays...)
	fx.requireKept(t, rkey(fx, g(3), 0, 1, 1), rkey(fx, g(3), 9, 1, 1))
	fx.requireNoVersionDeletes(t, "retire")
	for _, k := range fx.deletes("retire") {
		if !slices.Contains(rootLTX, k) {
			t.Errorf("deleted %s", k)
		}
	}
}

// The lease is checked before each generation: once it fails, no later
// generation is listed or deleted, and the error says why.
func TestRetireStopsOnUnhealthyLease(t *testing.T) {
	lost := errors.New("lease lost")
	var deleted atomic.Bool
	fx := newGenFixture(t)
	g := replicagen.Name
	plant(fx, g(1), g(2), g(3))
	fx.setHook(func(r *http.Request, _ []string) func(int) {
		if r.Method == http.MethodPost || r.Method == http.MethodDelete {
			return func(int) { deleted.Store(true) }
		}
		return nil
	})
	healthy := func() error {
		if deleted.Load() {
			return lost
		}
		return nil
	}
	st, err := fx.retire("retire", retireHead(4, ""), entries(g(1), g(2), g(3)), healthy, retireOld)
	if !errors.Is(err, lost) {
		t.Fatalf("err %v, want the lease's", err)
	}
	if !slices.Equal(st.Retired, []string{g(1)}) {
		t.Fatalf("stats %+v, want only %s retired", st, g(1))
	}
	fx.requireGone(t, replicagen.Prefix(fx.loc, g(1)))
	fx.requireKept(t, rkey(fx, g(2), 0, 1, 1), rkey(fx, g(3), 0, 1, 1))
	for _, r := range fx.requests("retire") {
		if strings.Contains(r, replicagen.Name(2)) || strings.Contains(r, replicagen.Name(3)) {
			t.Errorf("a request for a generation after the lease failed: %s", r)
		}
	}
}

// retireRequests classifies phase's requests: ListDirs (a delimited
// ListObjectsV2), version listings, delete requests, and anything else.
func (fx *genFixture) retireRequests(phase string) (dirs, lists, deletes int, other []string) {
	for _, r := range fx.requests(phase) {
		switch {
		case strings.HasPrefix(r, "GET ") && strings.Contains(r, "list-type=2") && strings.Contains(r, "delimiter="):
			dirs++
		case strings.HasPrefix(r, "GET ") && strings.Contains(r, "versions"):
			lists++
		case strings.HasPrefix(r, "POST ") && strings.Contains(r, "delete"), strings.HasPrefix(r, "DELETE "):
			deletes++
		default:
			other = append(other, r)
		}
	}
	return dirs, lists, deletes, other
}

// The request budget: one ListDirs, one version listing per candidate (a
// generation that may go; a kept one is not listed), and one bare DELETE
// per current object retired. Nothing else: no read of head.json, no
// clock check.
func TestRetireRequestCount(t *testing.T) {
	fx := newGenFixture(t)
	g := replicagen.Name
	plant(fx, g(1), g(2), g(3), g(4), g(5), g(6))
	head := retireHead(6, g(5), g(5), g(4))
	// g-3 left history; g-1 is abandoned and old. g-2 is abandoned too.
	st, err := fx.retire("retire", head, entries(g(3)), healthyAlways, retireOld)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Retired, []string{g(1), g(2), g(3)}) {
		t.Fatalf("stats %+v", st)
	}
	dirs, lists, deletes, other := fx.retireRequests("retire")
	if dirs != 1 || lists != 3 || deletes != 6 || len(other) != 0 {
		t.Fatalf("%d ListDirs, %d listings, %d deletes, other %v; want 1, 3, 6, none (%v)", dirs, lists, deletes, other, fx.requests("retire"))
	}

	// Nothing left to retire: one ListDirs and nothing more.
	if _, err := fx.retire("again", head, nil, healthyAlways, retireOld); err != nil {
		t.Fatal(err)
	}
	if dirs, lists, deletes, other := fx.retireRequests("again"); dirs != 1 || lists != 0 || deletes != 0 || len(other) != 0 {
		t.Fatalf("again: %d ListDirs, %d listings, %d deletes, other %v", dirs, lists, deletes, other)
	}
}

// A delete that fails leaves its key current and the pass's error says
// so; the other keys and generations still go. The next take, for which
// that generation is no longer in left, finds it abandoned and old and
// finishes it.
func TestRetirePartialFailureFinishedByNextTake(t *testing.T) {
	var fail sync.Map
	fx := newGenFixture(t, func(m *leasetest.VersionedBucket) {
		m.FailOn = func(op, key string) error {
			if _, ok := fail.Load(key); ok && op == "delete" {
				// Answered 412, which the SDK does not retry (a 500 it
				// retries, with backoff, for seconds).
				return fmt.Errorf("injected delete failure: %w", lease.ErrExists)
			}
			return nil
		}
	})
	g := replicagen.Name
	plant(fx, g(1), g(2), g(3), g(4), g(5))
	stuck := rkey(fx, g(2), 9, 1, 1)
	fail.Store(stuck, true)
	head := retireHead(5, g(4), g(4))
	st, err := fx.retire("first", head, entries(g(3), g(2), g(1)), healthyAlways, retireYoung)
	if err == nil || !strings.Contains(err.Error(), g(2)) {
		t.Fatalf("err %v, want a failure naming %s", err, g(2))
	}
	if !slices.Equal(st.Retired, []string{g(1), g(3)}) || st.Objects != 5 {
		t.Fatalf("stats %+v, want %s and %s retired, 5 objects", st, g(1), g(3))
	}
	fx.requireGone(t, replicagen.Prefix(fx.loc, g(1)), replicagen.Prefix(fx.loc, g(3)))
	if got := fx.current(t, replicagen.Prefix(fx.loc, g(2))); !slices.Equal(got, []string{stuck}) {
		t.Fatalf("%s holds %v, want only %s", g(2), got, stuck)
	}

	fail.Delete(stuck)
	next := retireHead(6, g(5), g(5), g(4))
	fx.setPhase("next")
	st, err = lease.RetireGenerations(ctx, fx.st, fx.vs, fx.bucket, fx.loc, next, 6, nil, healthyAlways, retireOld)
	fx.setPhase("")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Retired, []string{g(2)}) || st.Objects != 1 {
		t.Fatalf("next take: %+v, want %s finished", st, g(2))
	}
	fx.requireGone(t, replicagen.Prefix(fx.loc, g(2)))
	fx.requireKept(t, rkey(fx, g(4), 0, 1, 1), rkey(fx, g(5), 0, 1, 1))
}

// Inputs that cannot be right refuse before any request: a head that
// does not name the holder's generation, a location with a slash, no
// health check.
func TestRetireRefusesBadInputs(t *testing.T) {
	fx := newGenFixture(t)
	head := retireHead(4, "")
	for name, run := range map[string]func() error{
		"head of another generation": func() error {
			_, err := lease.RetireGenerations(ctx, fx.st, fx.vs, fx.bucket, fx.loc, head, 5, nil, healthyAlways, retireOld)
			return err
		},
		"trailing slash": func() error {
			_, err := lease.RetireGenerations(ctx, fx.st, fx.vs, fx.bucket, fx.loc+"/", head, 4, nil, healthyAlways, retireOld)
			return err
		},
		"no health check": func() error {
			_, err := lease.RetireGenerations(ctx, fx.st, fx.vs, fx.bucket, fx.loc, head, 4, nil, nil, retireOld)
			return err
		},
	} {
		fx.setPhase(name)
		if err := run(); err == nil {
			t.Errorf("%s: no error", name)
		}
		if r := fx.requests(name); len(r) != 0 {
			t.Errorf("%s: requests %v", name, r)
		}
	}
	fx.setPhase("")
}

// The take hands retirement exactly what its switch's trim dropped. The
// trim is the restore window plus RetireGrace (an hour): an entry ended 7
// days 2 hours ago leaves head.json and its generation (here the root
// layout the migration left) is deleted; one ended 7 days 30 minutes ago
// stays in history, so it is kept, not an abandoned candidate, even though
// its objects (written weeks ago on the bucket's clock) are long past a
// day old. The predecessor the take copied is never touched.
func TestSwitchHandsRetirementTheLeftHistory(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	seedGen, _ := fx.seed(t, time.Minute, 3)
	rootLTX := fx.loc + "/0000/0000000000000001-0000000000000001.ltx"
	fx.m.Put(fx.bucket, rootLTX, []byte("a root file"))
	graceKey := rkey(fx, replicagen.Name(0), 0, 1, 1)
	fx.m.Put(fx.bucket, graceKey, []byte("inside the grace"))
	if vs, err := fx.m.ListVersions(ctx, fx.bucket, graceKey); err != nil || len(vs) != 1 || time.Since(vs[0].LastModified) < 7*24*time.Hour {
		t.Fatalf("the grace generation's object: %v %v, want one over a week old", vs, err)
	}
	h, etag, found := fx.head(t)
	if !found {
		t.Fatal("no head after the seed")
	}
	h.History = []lease.HeadHistory{
		{Generation: replicagen.Name(0), EndedAt: time.Now().Add(-lease.SnapshotRetention - 30*time.Minute)},
		{Generation: replicagen.Root, EndedAt: time.Now().Add(-lease.SnapshotRetention - 2*time.Hour)},
	}
	if _, err := lease.PutHead(ctx, fx.st, fx.loc, h, etag); err != nil {
		t.Fatal(err)
	}

	held := fx.acquire(t, time.Minute)
	tk, err := held.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Retire(ctx, fx.st, fx.vs, healthyAlways); !errors.Is(err, lease.ErrGenerationNotSwitched) {
		t.Fatalf("retire before the switch: %v, want ErrGenerationNotSwitched", err)
	}
	path := filepath.Join(t.TempDir(), "w.example.com.db")
	if _, err := lease.RestoreTake(ctx, path, tk); err != nil {
		t.Fatal(err)
	}
	if err := tk.Switch(ctx); err != nil {
		t.Fatal(err)
	}
	head, _, _ := fx.head(t)
	var names []string
	for _, e := range head.History {
		names = append(names, e.Generation)
	}
	if !slices.Equal(names, []string{seedGen, replicagen.Name(0)}) {
		t.Fatalf("head history %v, want %s and the grace entry %s", names, seedGen, replicagen.Name(0))
	}
	fx.setPhase("retire")
	st, err := held.Retire(ctx, fx.st, fx.vs, held.Err)
	fx.setPhase("")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Retired, []string{replicagen.Root}) || st.Objects != 1 || len(st.Young) != 0 {
		t.Fatalf("stats %+v, want only the root's one LTX file", st)
	}
	if _, ok := fx.m.Current(fx.bucket, rootLTX); ok {
		t.Fatal("the root LTX file is still current")
	}
	fx.requireKept(t, graceKey)
	for _, r := range fx.requests("retire") {
		if strings.Contains(r, replicagen.Name(0)) {
			t.Errorf("the grace generation was listed or deleted: %s", r)
		}
	}
	if got := fx.current(t, replicagen.Prefix(fx.loc, seedGen)); len(got) == 0 {
		t.Fatalf("the predecessor %s was retired", seedGen)
	}
	if err := held.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

// The stale-head invariant: a successor (lock generation 7) switches
// head.json mid-pass, and this holder's lease check has not noticed. The
// pass goes on with its own head, and deletes nothing the successor's
// head names: its own generation (copied before the pass began, so in
// ListDirs) and its history, which is this head's generation and history.
func TestRetireSuccessorSwitchMidPass(t *testing.T) {
	var once sync.Once
	fx := newGenFixture(t)
	g := replicagen.Name
	plant(fx, g(1), g(2), g(3), g(4), g(5), g(7))
	successor := retireHead(7, g(5), g(5), g(4))
	body, err := json.Marshal(successor)
	if err != nil {
		t.Fatal(err)
	}
	fx.setHook(func(r *http.Request, _ []string) func(int) {
		if r.Method != http.MethodDelete {
			return nil
		}
		return func(int) { once.Do(func() { fx.m.Put(fx.bucket, fx.loc+"/head.json", body) }) }
	})
	mine := retireHead(5, g(4), g(4))
	st, err := fx.retire("retire", mine, entries(g(1)), healthyAlways, retireOld)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Retired, []string{g(1), g(2), g(3)}) {
		t.Fatalf("stats %+v, want g-1..g-3", st)
	}
	stored, _, _ := fx.head(t)
	if stored.Generation != g(7) {
		t.Fatalf("head %+v: the successor never switched mid-pass", stored)
	}
	named := []string{stored.Generation, stored.Predecessor}
	for _, e := range stored.History {
		named = append(named, e.Generation)
	}
	for _, n := range named {
		if got := fx.current(t, replicagen.Prefix(fx.loc, n)); len(got) != 2 {
			t.Errorf("%s, named by the successor's head, holds %v", n, got)
		}
	}
	for _, k := range fx.deletes("retire") {
		if !strings.HasPrefix(k, replicagen.Prefix(fx.loc, g(1))) && !strings.HasPrefix(k, replicagen.Prefix(fx.loc, g(2))) && !strings.HasPrefix(k, replicagen.Prefix(fx.loc, g(3))) {
			t.Errorf("deleted %s", k)
		}
	}
}

// A first wake's head.json (no predecessor, no history) with root LTX
// files present, which only a fenced old binary could have left after
// PrefixEmpty: @root is not in history, so the root is abandoned. Its LTX
// files stay while any is under a day old and go once all are older.
func TestRetireFirstWakeHeadWithRootFiles(t *testing.T) {
	fx := newGenFixture(t)
	root := fx.loc + "/0000/0000000000000001-0000000000000001.ltx"
	fx.m.Put(fx.bucket, root, []byte("left by an old binary"))
	fx.m.Put(fx.bucket, fx.loc+"/lock.json", []byte("{}"))
	head := retireHead(1, "")
	if _, err := lease.PutHead(ctx, fx.st, fx.loc, head, ""); err != nil {
		t.Fatal(err)
	}
	st, err := fx.retire("young", head, nil, healthyAlways, retireYoung)
	if err != nil || len(st.Retired) != 0 || !slices.Equal(st.Young, []string{replicagen.Root}) {
		t.Fatalf("young: %+v %v, want the root kept young", st, err)
	}
	fx.requireKept(t, root)
	st, err = fx.retire("old", head, nil, healthyAlways, retireOld)
	if err != nil || !slices.Equal(st.Retired, []string{replicagen.Root}) || st.Objects != 1 {
		t.Fatalf("old: %+v %v, want the root's LTX file retired", st, err)
	}
	fx.requireGone(t, root)
	fx.requireKept(t, fx.loc+"/lock.json", fx.loc+"/head.json")
}

// Claim generations and retirement (the invariant): a claim writes
// g-<gen> under the same location, and ValidClaim refuses every gen whose
// g-<gen> is a head.json generation name (twenty digits), so no claim can
// own a prefix retirement may delete. A claim's real name (32 hex
// characters) fails Valid and is never listed, at any age. A g-<20
// digits> below mine that no head names is therefore HA's own abandoned
// generation, and goes once a day old.
func TestRetireClaimGenerationsAreNeverCandidates(t *testing.T) {
	fx := newGenFixture(t)
	claim := replicagen.ClaimName("0123456789abcdef0123456789abcdef")
	claimKey := fx.loc + "/" + claim + "/0000/0000000000000001-0000000000000001.ltx"
	fx.m.Put(fx.bucket, claimKey, []byte("a claim's"))
	twenty := "00000000000000000002"
	if replicagen.ValidClaim(twenty) {
		t.Fatalf("ValidClaim(%q): a claim could own g-%s", twenty, twenty)
	}
	stray := fx.loc + "/" + replicagen.ClaimName(twenty) + "/0000/0000000000000001-0000000000000001.ltx"
	fx.m.Put(fx.bucket, stray, []byte("abandoned"))
	st, err := fx.retire("retire", retireHead(5, ""), nil, healthyAlways, retireOld)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Retired, []string{replicagen.Name(2)}) {
		t.Fatalf("stats %+v, want the twenty-digit prefix retired", st)
	}
	fx.requireKept(t, claimKey)
	for _, r := range fx.requests("retire") {
		if strings.Contains(r, claim) {
			t.Errorf("a request for the claim's prefix: %s", r)
		}
	}
}
