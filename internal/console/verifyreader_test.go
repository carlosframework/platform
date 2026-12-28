package console

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/release"
)

// The restore-test reader's tests (member backups slice 2b, Task 2). Every
// request the reader makes goes through vrStore, which counts it; the
// fixture's own writes, bumps and watch polls go to the raw store and are
// never counted.

var vrT0 = time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)

type vrClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *vrClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *vrClock) add(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return c.t
}

// vrStore counts the reader's requests: LISTs and ListMods by prefix, GETs
// (plain and conditional) by key.
type vrStore struct {
	*release.DirStore
	mu       sync.Mutex
	lists    map[string]int
	listMods map[string]int
	gets     map[string]int
	failList func(prefix string) error
	failGet  func(key string) error
}

func newVRStore(d *release.DirStore) *vrStore {
	return &vrStore{DirStore: d, lists: map[string]int{}, listMods: map[string]int{}, gets: map[string]int{}}
}

func (s *vrStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	s.lists[prefix]++
	fail := s.failList
	s.mu.Unlock()
	if fail != nil {
		if err := fail(prefix); err != nil {
			return nil, err
		}
	}
	return s.DirStore.List(ctx, prefix)
}

func (s *vrStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	s.mu.Lock()
	s.listMods[prefix]++
	s.mu.Unlock()
	return s.DirStore.ListMod(ctx, prefix)
}

func (s *vrStore) getErr(key string) error {
	s.mu.Lock()
	s.gets[key]++
	fail := s.failGet
	s.mu.Unlock()
	if fail != nil {
		return fail(key)
	}
	return nil
}

func (s *vrStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := s.getErr(key); err != nil {
		return nil, "", err
	}
	return s.DirStore.Get(ctx, key)
}

func (s *vrStore) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	if err := s.getErr(key); err != nil {
		return nil, "", false, err
	}
	return s.DirStore.GetIfChanged(ctx, key, etag)
}

func (s *vrStore) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lists, s.listMods, s.gets = map[string]int{}, map[string]int{}, map[string]int{}
}

func (s *vrStore) listsOf(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lists[prefix]
}

func (s *vrStore) listModsOf(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listMods[prefix]
}

func (s *vrStore) getsOf(ref string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gets[dbverify.KeyFor(ref)]
}

// total is every request of any kind.
func (s *vrStore) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range []map[string]int{s.lists, s.listMods, s.gets} {
		for _, c := range m {
			n += c
		}
	}
	return n
}

type vrFx struct {
	t     *testing.T
	ctx   context.Context
	root  string
	raw   *release.DirStore
	st    *vrStore
	clk   *vrClock
	watch *release.ChangeWatch
}

func newVRFx(t *testing.T, withWatch bool) *vrFx {
	t.Helper()
	root := t.TempDir()
	raw := release.NewDirStore(root)
	f := &vrFx{t: t, ctx: context.Background(), root: root, raw: raw, st: newVRStore(raw), clk: &vrClock{t: vrT0}}
	if withWatch {
		f.watch = release.NewChangeWatch(raw)
		f.poll()
	}
	return f
}

func (f *vrFx) reader() *verifyReader {
	return newVerifyReader(f.st, f.watch, f.clk.now)
}

func vrVerdict(host, result string, at time.Time) dbverify.Verdict {
	return dbverify.Verdict{
		Result:          result,
		Identity:        dbverify.Identity{Account: "acct", App: "shop", Host: host, Incarnation: "inc-1"},
		BracketOpenedAt: at.Add(-time.Minute),
		VerifiedAt:      at,
	}
}

func vrPass(host string, at time.Time) dbverify.Verdict {
	return vrVerdict(host, dbverify.ResultPassed, at)
}

// publish writes ref's record without bumping the index.
func (f *vrFx) publish(ref string, checkedAt time.Time, vs ...dbverify.Verdict) {
	f.t.Helper()
	rec := &dbverify.Record{V: 2, Box: ref, CheckedAt: checkedAt, Hosts: map[string]dbverify.Verdict{}}
	for _, v := range vs {
		rec.Hosts[v.Identity.Host] = v
	}
	if err := dbverify.Publish(f.ctx, f.raw, rec); err != nil {
		f.t.Fatal(err)
	}
}

func (f *vrFx) putRaw(ref string, body []byte) {
	f.t.Helper()
	if _, err := f.raw.Put(f.ctx, dbverify.KeyFor(ref), body, ""); err != nil {
		f.t.Fatal(err)
	}
}

// bump moves ref's scope in the index and polls the watch.
func (f *vrFx) bump(refs ...string) {
	f.t.Helper()
	for _, ref := range refs {
		if err := release.BumpChangeIndex(f.ctx, f.raw, dbverify.KeyFor(ref)); err != nil {
			f.t.Fatal(err)
		}
	}
	f.poll()
}

func (f *vrFx) poll() {
	f.t.Helper()
	if f.watch == nil {
		return
	}
	if _, err := f.watch.Poll(f.ctx); err != nil {
		f.t.Fatal(err)
	}
}

// status writes ref's status/boxes object, modified age before the clock.
func (f *vrFx) status(ref string, age time.Duration) {
	f.t.Helper()
	key := "status/boxes/" + ref + ".json"
	if _, err := f.raw.Put(f.ctx, key, []byte(`{}`), ""); err != nil {
		f.t.Fatal(err)
	}
	mod := f.clk.now().Add(-age)
	if err := os.Chtimes(filepath.Join(f.root, filepath.FromSlash(key)), mod, mod); err != nil {
		f.t.Fatal(err)
	}
}

func (f *vrFx) start(r *verifyReader) {
	f.t.Helper()
	if err := r.start(f.ctx); err != nil {
		f.t.Fatal(err)
	}
	if !r.Loaded() {
		f.t.Fatal("start succeeded but the reader is not loaded")
	}
}

// tickOne advances the clock a minute and ticks.
func (f *vrFx) tickOne(r *verifyReader) {
	r.tick(f.ctx, f.clk.add(verifyTick))
}

// tickFor ticks once a minute for d.
func (f *vrFx) tickFor(r *verifyReader, d time.Duration) {
	for end := f.clk.now().Add(d); f.clk.now().Before(end); {
		f.tickOne(r)
	}
}

func (r *verifyReader) relistAt() time.Time {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.nextRelist
}

// tickUntilRelist ticks until a relist has run (one more LIST of
// control/verify/), failing after seven hours.
func (f *vrFx) tickUntilRelist(r *verifyReader) {
	f.t.Helper()
	before := f.st.listsOf(verifyScopePrefix)
	for end := f.clk.now().Add(7 * time.Hour); f.clk.now().Before(end); {
		f.tickOne(r)
		if f.st.listsOf(verifyScopePrefix) > before {
			return
		}
	}
	f.t.Fatal("no relist within seven hours")
}

func vrBoxesOf(bvs []boxVerdict) []string {
	var out []string
	for _, bv := range bvs {
		out = append(out, bv.Box)
	}
	sort.Strings(out)
	return out
}

func vrHas(bvs []boxVerdict, box, result string, at time.Time) bool {
	for _, bv := range bvs {
		if bv.Box == box && bv.V.Result == result && bv.V.VerifiedAt.Equal(at) {
			return true
		}
	}
	return false
}

func TestVerifyReaderStartReadsEveryRecord(t *testing.T) {
	f := newVRFx(t, false)
	at := vrT0.Add(-2 * time.Hour)
	f.publish("box-a", at, vrPass("h1", at))
	f.publish("box-b", at, vrPass("h2", at))
	f.publish("box-c", at, vrVerdict("h1", dbverify.ResultFailed, at.Add(time.Minute)))
	for _, ref := range []string{"box-a", "box-b", "box-c"} {
		f.status(ref, time.Minute)
	}
	r := f.reader()
	if r.Loaded() {
		t.Fatal("loaded before start")
	}
	f.start(r)

	if got := vrBoxesOf(r.For("h1")); strings.Join(got, ",") != "box-a,box-c" {
		t.Fatalf("For(h1) boxes = %v", got)
	}
	if !vrHas(r.For("h1"), "box-a", dbverify.ResultPassed, at) || !vrHas(r.For("h1"), "box-c", dbverify.ResultFailed, at.Add(time.Minute)) {
		t.Fatalf("For(h1) = %+v", r.For("h1"))
	}
	if !vrHas(r.For("h2"), "box-b", dbverify.ResultPassed, at) || len(r.For("h2")) != 1 {
		t.Fatalf("For(h2) = %+v", r.For("h2"))
	}
	if got := r.For("h1")[0].LastSeen; !got.Equal(f.clk.now().Add(-time.Minute)) {
		t.Fatalf("LastSeen = %v, want the status object's modified time", got)
	}
	if n := f.st.listsOf(verifyScopePrefix); n != 1 {
		t.Fatalf("LISTs of %s = %d, want 1", verifyScopePrefix, n)
	}
	for _, ref := range []string{"box-a", "box-b", "box-c"} {
		if n := f.st.getsOf(ref); n != 1 {
			t.Fatalf("GETs of %s = %d, want 1", ref, n)
		}
	}
	if n := f.st.listModsOf("status/boxes/"); n != 1 {
		t.Fatalf("ListMods of status/boxes/ = %d, want 1", n)
	}
	if n := f.st.total(); n != 5 {
		t.Fatalf("requests at start = %d, want 5 (1 LIST + 3 GETs + 1 ListMod)", n)
	}
	if len(r.Boxes()) != 3 {
		t.Fatalf("Boxes = %+v", r.Boxes())
	}
}

func TestVerifyReaderRereadsOnlyMovedScope(t *testing.T) {
	f := newVRFx(t, true)
	at := vrT0.Add(-2 * time.Hour)
	for _, ref := range []string{"box-a", "box-b", "box-c"} {
		f.publish(ref, at, vrPass("h-"+ref, at))
		f.status(ref, time.Minute)
	}
	f.bump("box-a", "box-b", "box-c")
	r := f.reader()
	f.start(r)
	f.st.reset()

	later := vrT0.Add(-time.Minute)
	f.publish("box-b", later, vrVerdict("h-box-b", dbverify.ResultFailed, later))
	f.bump("box-b")
	f.tickOne(r)

	if n := f.st.getsOf("box-b"); n != 1 {
		t.Fatalf("GETs of box-b = %d, want 1", n)
	}
	if n := f.st.total(); n != 1 {
		t.Fatalf("requests on the tick = %d, want only box-b's GET", n)
	}
	if !vrHas(r.For("h-box-b"), "box-b", dbverify.ResultFailed, later) {
		t.Fatalf("For(h-box-b) = %+v, want the new failed verdict", r.For("h-box-b"))
	}
	// Quiet scopes stay quiet on later ticks.
	f.st.reset()
	f.tickFor(r, 30*time.Minute)
	if n := f.st.total(); n != 0 {
		t.Fatalf("requests over 30 quiet minutes = %d, want 0", n)
	}
}

func TestVerifyReaderMaxAgeRereadsLostBump(t *testing.T) {
	f := newVRFx(t, true)
	at := vrT0.Add(-2 * time.Hour)
	f.publish("box-a", at, vrPass("h1", at))
	f.status("box-a", time.Minute)
	f.bump("box-a")
	r := f.reader()
	f.start(r)

	// The box rewrites its record and its index bump is lost.
	later := vrT0.Add(time.Minute)
	f.publish("box-a", later, vrVerdict("h1", dbverify.ResultFailed, later))
	f.tickFor(r, verifyReadMaxAge)
	if !vrHas(r.For("h1"), "box-a", dbverify.ResultFailed, later) {
		t.Fatalf("after 6 hours For(h1) = %+v, want the rewritten verdict", r.For("h1"))
	}
}

func TestVerifyReaderNoWatchNoPerMinuteReads(t *testing.T) {
	check := func(t *testing.T, f *vrFx) {
		t.Helper()
		at := vrT0.Add(-2 * time.Hour)
		f.publish("box-a", at, vrPass("h1", at))
		f.publish("box-b", at, vrPass("h2", at))
		f.status("box-a", time.Minute)
		f.status("box-b", time.Minute)
		r := f.reader()
		f.start(r)
		f.st.reset()

		// Records move every hour; without a usable watch nothing is
		// read between relists.
		relist := r.relistAt()
		for f.clk.now().Add(verifyTick).Before(relist) {
			f.tickOne(r)
			if f.clk.now().Sub(vrT0)%time.Hour == 0 {
				moved := f.clk.now()
				f.publish("box-a", moved, vrPass("h1", moved))
			}
		}
		if n := f.st.total(); n != 0 {
			t.Fatalf("requests before the relist = %d, want 0", n)
		}
		changed := f.clk.now()
		f.publish("box-a", changed, vrVerdict("h1", dbverify.ResultFailed, changed))
		f.tickUntilRelist(r)
		if n := f.st.listModsOf("status/boxes/"); n != 1 {
			t.Fatalf("ListMods at the relist = %d, want 1", n)
		}
		if a, b := f.st.getsOf("box-a"), f.st.getsOf("box-b"); a != 1 || b != 1 {
			t.Fatalf("GETs at the relist = %d, %d, want 1 each", a, b)
		}
		if n := f.st.total(); n != 4 {
			t.Fatalf("requests at the relist = %d, want 4", n)
		}
		if !vrHas(r.For("h1"), "box-a", dbverify.ResultFailed, changed) {
			t.Fatalf("the relist did not see the changed record: %+v", r.For("h1"))
		}
		// And quiet again until the next relist.
		f.st.reset()
		relist = r.relistAt()
		for f.clk.now().Add(verifyTick).Before(relist) {
			f.tickOne(r)
		}
		if n := f.st.total(); n != 0 {
			t.Fatalf("requests after the relist = %d, want 0", n)
		}
	}
	t.Run("nil watch", func(t *testing.T) {
		check(t, newVRFx(t, false))
	})
	t.Run("index read fails", func(t *testing.T) {
		f := newVRFx(t, false)
		broken := newVRStore(f.raw)
		broken.failGet = func(key string) error {
			if key == release.ChangeIndexKey {
				return errors.New("access denied")
			}
			return nil
		}
		f.watch = release.NewChangeWatch(broken)
		if _, err := f.watch.Poll(f.ctx); err == nil || f.watch.Usable() {
			t.Fatalf("the broken watch polled: %v", err)
		}
		if err := release.BumpChangeIndex(f.ctx, f.raw, dbverify.KeyFor("box-a")); err != nil {
			t.Fatal(err)
		}
		check(t, f)
	})
}

func TestVerifyReaderFindsNewBoxFromIndex(t *testing.T) {
	f := newVRFx(t, true)
	at := vrT0.Add(-2 * time.Hour)
	f.publish("box-a", at, vrPass("h1", at))
	f.status("box-a", time.Minute)
	f.bump("box-a")
	r := f.reader()
	f.start(r)
	f.st.reset()

	first := vrT0.Add(30 * time.Second)
	f.publish("box-new", first, vrPass("h-new", first))
	f.bump("box-new")
	f.tickOne(r)

	if n := f.st.getsOf("box-new"); n != 1 {
		t.Fatalf("GETs of box-new = %d, want 1", n)
	}
	if n := f.st.listsOf(verifyScopePrefix); n != 0 {
		t.Fatalf("a LIST ran (%d); the new box must come from the index", n)
	}
	if !vrHas(r.For("h-new"), "box-new", dbverify.ResultPassed, first) {
		t.Fatalf("For(h-new) = %+v", r.For("h-new"))
	}
}

func TestVerifyReaderDropsDeletedAndGoneBoxes(t *testing.T) {
	f := newVRFx(t, false)
	fresh := vrT0.Add(-time.Hour)
	old := vrT0.Add(-8 * 24 * time.Hour)
	f.publish("box-del", fresh, vrPass("h-del", fresh))
	f.status("box-del", time.Minute)
	f.publish("box-old", old, vrPass("h-old", old))
	f.status("box-old", 8*24*time.Hour)
	f.publish("box-fleet", fresh, vrPass("h-fleet", fresh)) // no status object
	f.publish("box-live", fresh, vrPass("h-live", fresh))
	f.status("box-live", time.Minute)
	r := f.reader()
	f.start(r)

	if got := r.For("h-old"); len(got) != 0 {
		t.Fatalf("a box last seen 8 days ago still has verdicts: %+v", got)
	}
	if !vrHas(r.For("h-fleet"), "box-fleet", dbverify.ResultPassed, fresh) {
		t.Fatalf("the fleet box (no status, fresh record) lost its verdicts: %+v", r.For("h-fleet"))
	}
	if !vrHas(r.For("h-del"), "box-del", dbverify.ResultPassed, fresh) {
		t.Fatalf("For(h-del) = %+v", r.For("h-del"))
	}

	if err := f.raw.Delete(f.ctx, dbverify.KeyFor("box-del")); err != nil {
		t.Fatal(err)
	}
	f.tickUntilRelist(r)
	if got := r.For("h-del"); len(got) != 0 {
		t.Fatalf("a deleted record's verdicts stayed after the relist: %+v", got)
	}
	for _, b := range r.Boxes() {
		if b.Ref == "box-del" {
			t.Fatalf("Boxes still lists the deleted record: %+v", b)
		}
	}
	if got := r.For("h-old"); len(got) != 0 {
		t.Fatalf("the gone box came back at the relist: %+v", got)
	}
	if !vrHas(r.For("h-fleet"), "box-fleet", dbverify.ResultPassed, fresh) || !vrHas(r.For("h-live"), "box-live", dbverify.ResultPassed, fresh) {
		t.Fatal("live boxes lost their verdicts at the relist")
	}
}

func TestVerifyReaderSkipsBadRecords(t *testing.T) {
	f := newVRFx(t, false)
	at := vrT0.Add(-time.Hour)
	f.publish("box-good", at, vrPass("h-good", at))

	v1, _ := json.Marshal(dbverify.Record{V: 1, Box: "box-v1", CheckedAt: at, Hosts: map[string]dbverify.Verdict{"h-v1": vrPass("h-v1", at)}})
	f.putRaw("box-v1", v1)
	f.putRaw("box-junk", []byte("not json"))
	mis, _ := json.Marshal(dbverify.Record{V: 2, Box: "box-other", CheckedAt: at, Hosts: map[string]dbverify.Verdict{"h-mis": vrPass("h-mis", at)}})
	f.putRaw("box-mis", mis)
	big, _ := json.Marshal(dbverify.Record{V: 2, Box: "box-big", CheckedAt: at, Hosts: map[string]dbverify.Verdict{
		"h-big": func() dbverify.Verdict {
			v := vrPass("h-big", at)
			v.Detail = strings.Repeat("x", verifyRecordMax)
			return v
		}(),
	}})
	f.putRaw("box-big", big)
	// Keys the reader must not take for a box's record.
	if _, err := f.raw.Put(f.ctx, "control/verify/nested/box.json", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.raw.Put(f.ctx, "control/verify/box notes.txt", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}

	r := f.reader()
	f.start(r)
	if !vrHas(r.For("h-good"), "box-good", dbverify.ResultPassed, at) {
		t.Fatalf("the good record is not served: %+v", r.For("h-good"))
	}
	for _, h := range []string{"h-v1", "h-mis", "h-big"} {
		if got := r.For(h); len(got) != 0 {
			t.Fatalf("For(%s) = %+v, want nothing from a bad record", h, got)
		}
	}
	got := map[string]verifyBox{}
	for _, b := range r.Boxes() {
		got[b.Ref] = b
	}
	if len(got) != 5 {
		t.Fatalf("Boxes = %+v, want the five records and nothing else", r.Boxes())
	}
	for _, ref := range []string{"box-v1", "box-junk", "box-mis", "box-big"} {
		b := got[ref]
		if b.Rec != nil || b.Err == "" || b.ETag == "" {
			t.Fatalf("%s: Rec=%v Err=%q ETag=%q, want skipped with Err and its ETag kept", ref, b.Rec, b.Err, b.ETag)
		}
	}
	if b := got["box-good"]; b.Rec == nil || b.Err != "" {
		t.Fatalf("box-good = %+v", b)
	}
	f.st.mu.Lock()
	for key := range f.st.gets {
		if strings.Contains(key, "nested") || strings.Contains(key, "notes") {
			t.Errorf("read %s, which is not a box's record", key)
		}
	}
	f.st.mu.Unlock()

	// The next relist's conditional reads find the bad records unchanged:
	// they stay skipped and the good one stays served.
	f.tickUntilRelist(r)
	if !vrHas(r.For("h-good"), "box-good", dbverify.ResultPassed, at) {
		t.Fatal("the good record is not served after the relist")
	}
	for _, b := range r.Boxes() {
		if b.Ref != "box-good" && (b.Rec != nil || b.Err == "") {
			t.Fatalf("after the relist %s = %+v", b.Ref, b)
		}
	}
}

func TestVerifyReaderPublishedSafely(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := dbverify.Publish(ctx, st, &dbverify.Record{V: 2, Box: "box-a", CheckedAt: time.Now(), Hosts: map[string]dbverify.Verdict{"h1": vrPass("h1", time.Now())}}); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(Config{Releases: st}, openTestStore(t))
	if err != nil {
		t.Fatal(err)
	}
	// Not started without a deployment store, nor on a host-claim console.
	srv.cfg.Releases = nil
	srv.StartVerifyReader(ctx, nil)
	if srv.verify.Load() != nil {
		t.Fatal("started with no deployment store")
	}
	srv.cfg.Releases, srv.cfg.HostClaim = st, true
	srv.StartVerifyReader(ctx, nil)
	if srv.verify.Load() != nil {
		t.Fatal("started on a host-claim console")
	}
	srv.cfg.HostClaim = false

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var started, stop atomic.Bool
	var wg sync.WaitGroup
	errs := make(chan string, 8)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				after := started.Load()
				r := srv.verify.Load()
				if r == nil {
					if after {
						errs <- "a load after StartVerifyReader returned nil"
						return
					}
					continue
				}
				_ = r.For("h1")
				_ = r.Loaded()
				_ = r.Boxes()
			}
		}()
	}
	srv.StartVerifyReader(runCtx, nil)
	started.Store(true)
	if srv.verify.Load() == nil {
		t.Fatal("StartVerifyReader returned before storing the reader")
	}
	deadline := time.Now().Add(10 * time.Second)
	for !srv.verify.Load().Loaded() {
		if time.Now().After(deadline) {
			t.Fatal("the reader never loaded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := srv.verify.Load().For("h1"); len(got) != 1 {
		t.Fatalf("For(h1) = %+v", got)
	}
	stop.Store(true)
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
}

func TestVerifyReaderStopsReadingGoneBoxes(t *testing.T) {
	f := newVRFx(t, true)
	old := vrT0.Add(-8 * 24 * time.Hour)
	fresh := vrT0.Add(-time.Hour)
	f.publish("box-old", old, vrPass("h-old", old))
	f.status("box-old", 8*24*time.Hour)
	f.publish("box-live", fresh, vrPass("h-live", fresh))
	f.status("box-live", time.Minute)
	f.bump("box-old", "box-live")
	r := f.reader()
	f.start(r)
	f.st.reset()

	for i := 0; i < 4; i++ {
		f.tickUntilRelist(r)
	}
	if n := f.st.listsOf(verifyScopePrefix); n != 4 {
		t.Fatalf("relists = %d, want 4", n)
	}
	if n := f.st.getsOf("box-old"); n != 0 {
		t.Fatalf("the gone box's record was read %d times with an unchanged generation", n)
	}
	if n := f.st.getsOf("box-live"); n < 4 {
		t.Fatalf("the live box was read %d times over four relists", n)
	}

	f.bump("box-old")
	f.tickOne(r)
	if n := f.st.getsOf("box-old"); n != 1 {
		t.Fatalf("GETs after the gone box's scope moved = %d, want 1", n)
	}
	f.tickUntilRelist(r)
	f.tickFor(r, time.Hour)
	if n := f.st.getsOf("box-old"); n != 1 {
		t.Fatalf("the gone box was read again without a move: %d", n)
	}
	if got := r.For("h-old"); len(got) != 0 {
		t.Fatalf("For(h-old) = %+v", got)
	}
}

func TestVerifyReaderSeedsReassignedHost(t *testing.T) {
	f := newVRFx(t, true)
	passAt := vrT0.Add(-2 * time.Hour)
	f.publish("box-a", passAt, vrPass("H", passAt), vrPass("other", passAt))
	f.status("box-a", time.Minute)
	f.status("box-b", time.Minute)
	f.bump("box-a")
	r := f.reader()
	f.start(r)

	// A's next record drops H.
	f.publish("box-a", vrT0, vrPass("other", vrT0.Add(-time.Minute)))
	f.bump("box-a")
	f.tickOne(r)
	got := r.For("H")
	if len(got) != 1 || !vrHas(got, "box-a", dbverify.ResultPassed, passAt) {
		t.Fatalf("For(H) after A dropped it = %+v, want A's pass from memory", got)
	}

	// B tests H and publishes a newer verdict.
	failAt := vrT0.Add(30 * time.Minute)
	f.clk.add(30 * time.Minute)
	f.publish("box-b", failAt, vrVerdict("H", dbverify.ResultFailed, failAt))
	f.bump("box-b")
	f.tickOne(r)
	got = r.For("H")
	if len(got) != 2 || !vrHas(got, "box-a", dbverify.ResultPassed, passAt) || !vrHas(got, "box-b", dbverify.ResultFailed, failAt) {
		t.Fatalf("For(H) after B's verdict = %+v, want both", got)
	}
}

func TestVerifyReaderRelistNeverLaterThanSixHours(t *testing.T) {
	low := verifyReadMaxAge - verifyReadMaxAge/10
	for i := 0; i < 1000; i++ {
		p := verifyRelistPeriod()
		if p <= low || p > verifyReadMaxAge {
			t.Fatalf("relist period %v outside (%v, %v]", p, low, verifyReadMaxAge)
		}
	}
}

func TestVerifyReaderFailedStartBacksOff(t *testing.T) {
	f := newVRFx(t, false)
	at := vrT0.Add(-time.Hour)
	f.publish("box-a", at, vrPass("h1", at))
	f.status("box-a", time.Minute)
	failures := 1
	f.st.failList = func(string) error {
		if failures > 0 {
			failures--
			return errors.New("throttled")
		}
		return nil
	}
	r := f.reader()
	r.tick(f.ctx, f.clk.now())
	if r.Loaded() {
		t.Fatal("loaded after a failed LIST")
	}
	if n := f.st.total(); n != 1 {
		t.Fatalf("requests on the failed start = %d, want 1", n)
	}
	f.tickFor(r, 5*time.Hour)
	if n := f.st.total(); n != 1 {
		t.Fatalf("requests over 5 hours after a failed start = %d, want 1", n)
	}
	for end := vrT0.Add(verifyReadMaxAge); !r.Loaded(); {
		if f.clk.now().After(end) {
			t.Fatal("the start was not retried by the relist time")
		}
		f.tickOne(r)
	}
	if n := f.st.listsOf(verifyScopePrefix); n != 2 {
		t.Fatalf("LISTs = %d, want 2", n)
	}
	if !vrHas(r.For("h1"), "box-a", dbverify.ResultPassed, at) {
		t.Fatalf("For(h1) = %+v", r.For("h1"))
	}
}

func TestVerifyReaderFailedGetBacksOff(t *testing.T) {
	f := newVRFx(t, true)
	at := vrT0.Add(-time.Hour)
	f.publish("box-a", at, vrPass("h-a", at))
	f.publish("box-b", at, vrPass("h-b", at))
	f.status("box-a", time.Minute)
	f.status("box-b", time.Minute)
	f.bump("box-a", "box-b")
	f.st.failGet = func(key string) error {
		if key == dbverify.KeyFor("box-a") {
			return errors.New("slow down")
		}
		return nil
	}
	r := f.reader()
	f.start(r)
	if got := f.st.getsOf("box-a"); got != 1 {
		t.Fatalf("GETs of box-a at start = %d", got)
	}
	var unreadable bool
	for _, b := range r.Boxes() {
		if b.Ref == "box-a" && b.Rec == nil && b.Err != "" {
			unreadable = true
		}
	}
	if !unreadable {
		t.Fatalf("box-a is not shown unreadable: %+v", r.Boxes())
	}

	end := vrT0.Add(12 * time.Hour)
	for f.clk.now().Before(end) {
		f.tickOne(r)
		if f.clk.now().Sub(vrT0)%(10*time.Minute) == 0 {
			f.bump("box-a")
		}
		if f.clk.now().Sub(vrT0)%time.Hour == 0 {
			b := f.clk.now()
			f.publish("box-b", b, vrPass("h-b", b))
			f.bump("box-b")
			f.tickOne(r)
			if !vrHas(r.For("h-b"), "box-b", dbverify.ResultPassed, b) {
				t.Fatalf("box-b's moved scope was not read at %v: %+v", f.clk.now(), r.For("h-b"))
			}
		}
	}
	if got := f.st.getsOf("box-a"); got > 3 || got < 2 {
		t.Fatalf("box-a was tried %d times in 12 hours, want start plus at most two relists", got)
	}
}

func TestVerifyReaderDeletedScopeNotPolled(t *testing.T) {
	f := newVRFx(t, true)
	at := vrT0.Add(-time.Hour)
	f.publish("box-a", at, vrPass("h-a", at))
	f.publish("box-b", at, vrPass("h-b", at))
	f.status("box-a", time.Minute)
	f.status("box-b", time.Minute)
	f.bump("box-a", "box-b")
	r := f.reader()
	f.start(r)
	f.st.reset()

	if err := f.raw.Delete(f.ctx, dbverify.KeyFor("box-a")); err != nil {
		t.Fatal(err)
	}
	f.bump("box-a") // the delete's own bump; the index keeps the entry
	f.tickOne(r)
	if n := f.st.getsOf("box-a"); n != 1 {
		t.Fatalf("GETs of the deleted record = %d, want 1", n)
	}
	if got := r.For("h-a"); len(got) != 0 {
		t.Fatalf("the absent record's verdicts stayed: %+v", got)
	}

	f.tickFor(r, 12*time.Hour)
	if n := f.st.getsOf("box-a"); n != 1 {
		t.Fatalf("the absent ref was polled: %d GETs over 12 hours", n)
	}

	again := f.clk.now()
	f.publish("box-a", again, vrPass("h-a", again))
	f.bump("box-a")
	f.tickOne(r)
	if n := f.st.getsOf("box-a"); n != 2 {
		t.Fatalf("GETs after the scope moved = %d, want 2", n)
	}
	if !vrHas(r.For("h-a"), "box-a", dbverify.ResultPassed, again) {
		t.Fatalf("For(h-a) = %+v", r.For("h-a"))
	}

	// A record deleted with no bump at all leaves at the relist, which
	// records its index entry as absent: it is not read again when the
	// gate's maximum age comes round.
	if err := f.raw.Delete(f.ctx, dbverify.KeyFor("box-b")); err != nil {
		t.Fatal(err)
	}
	f.tickUntilRelist(r)
	if got := r.For("h-b"); len(got) != 0 {
		t.Fatalf("box-b's verdicts stayed after the relist: %+v", got)
	}
	f.st.reset()
	f.tickFor(r, 12*time.Hour)
	if n := f.st.getsOf("box-b"); n != 0 {
		t.Fatalf("the relisted-away ref was read %d times", n)
	}
}

// Fix round 1, P1: a failed read of a gone box's moved scope must not
// consume the move. The retry comes after the backoff (6 hours or the
// relist, R1-2) with no further bump, and the recovered box is served.
func TestVerifyReaderGoneBoxFailedReadRetried(t *testing.T) {
	f := newVRFx(t, true)
	old := vrT0.Add(-8 * 24 * time.Hour)
	f.publish("box-old", old, vrPass("h-old", old))
	f.status("box-old", 8*24*time.Hour)
	f.bump("box-old")
	r := f.reader()
	f.start(r)
	if got := r.For("h-old"); len(got) != 0 {
		t.Fatalf("the gone box is served: %+v", got)
	}
	f.st.reset()

	// The box comes back: a fresh record and a move of its scope. The
	// first read of it fails.
	back := f.clk.add(time.Minute)
	f.publish("box-old", back, vrPass("h-old", back))
	f.bump("box-old")
	failures := 1
	f.st.failGet = func(key string) error {
		if key == dbverify.KeyFor("box-old") && failures > 0 {
			failures--
			return errors.New("slow down")
		}
		return nil
	}
	f.tickOne(r)
	if n := f.st.getsOf("box-old"); n != 1 {
		t.Fatalf("GETs after the move = %d, want 1 (failed)", n)
	}
	retryAt := f.clk.now().Add(verifyReadMaxAge)
	if rl := r.relistAt(); rl.Before(retryAt) {
		retryAt = rl
	}
	for f.clk.now().Add(verifyTick).Before(retryAt) {
		f.tickOne(r)
	}
	if n := f.st.getsOf("box-old"); n != 1 {
		t.Fatalf("retried before the backoff ended: %d GETs", n)
	}
	for end := retryAt.Add(time.Hour); f.st.getsOf("box-old") < 2; {
		if f.clk.now().After(end) {
			t.Fatal("the failed read of the moved scope was never retried")
		}
		f.tickOne(r)
	}
	if !vrHas(r.For("h-old"), "box-old", dbverify.ResultPassed, back) {
		t.Fatalf("the recovered box is not served: %+v", r.For("h-old"))
	}
}

// Fix round 1, P2: a remembered verdict is folded into the box's current
// one only when every field a surface reads or the acceptance rule checks
// is the same. A same-time replacement differing in Prefix stays a second
// candidate.
func TestVerifyReaderKeepsDistinctSameTimeVerdict(t *testing.T) {
	f := newVRFx(t, true)
	at := vrT0.Add(-time.Hour)
	first := vrPass("H", at)
	first.Prefix = "hibernate/one/H"
	f.publish("box-a", at, first)
	f.status("box-a", time.Minute)
	f.bump("box-a")
	r := f.reader()
	f.start(r)

	second := first
	second.Prefix = "hibernate/two/H"
	f.publish("box-a", at, second)
	f.bump("box-a")
	f.tickOne(r)
	got := map[string]bool{}
	for _, bv := range r.For("H") {
		got[bv.V.Prefix] = true
	}
	if len(r.For("H")) != 2 || !got[first.Prefix] || !got[second.Prefix] {
		t.Fatalf("For(H) = %+v, want both prefixes as candidates", r.For("H"))
	}
}

// Every Verdict field is classified: compared by sameVerdict (a surface or
// the acceptance rule reads it) or bookkeeping. A new field fails here
// until it is classified.
func TestSameVerdictComparesAcceptanceFields(t *testing.T) {
	compared := map[string]bool{
		"Result": true, "Reason": true, "Identity": true, "Prefix": true,
		"BracketOpenedAt": true, "VerifiedAt": true, "WrittenAt": true,
		"Plain": true,
	}
	ignored := map[string]bool{
		"AttemptedAt": true, "TXID": true, "RestoredBytes": true, "Freshness": true,
		"Detail": true, "UnverifiedRuns": true, "FirstSeen": true, "LastDecidedAt": true,
		// ImageCheck explains the journal result. Console surfaces use
		// Result and Reason, both compared above. ImageMismatch binds the
		// previous observation and MismatchSince dates it. The next drill
		// reads both directly from the box record, never this candidate set.
		"ImageCheck": true, "ImageMismatch": true, "MismatchSince": true,
		// No console surface reads the full copy's date or age: the box
		// raises verify_snapshot from its own record.
		"SnapshotAt": true, "SnapshotOld": true,
	}
	base := vrPass("H", vrT0)
	base.Prefix = "p"
	typ := reflect.TypeOf(base)
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		if !compared[name] && !ignored[name] {
			t.Errorf("dbverify.Verdict.%s is not classified for sameVerdict", name)
			continue
		}
		changed := base
		fv := reflect.ValueOf(&changed).Elem().Field(i)
		switch v := fv.Addr().Interface().(type) {
		case *string:
			*v += "-other"
		case *time.Time:
			*v = v.Add(time.Second)
		case *bool:
			*v = !*v
		case *int:
			*v++
		case *int64:
			*v++
		case *uint64:
			*v++
		case *dbverify.Identity:
			v.Incarnation += "-other"
		case **dbverify.PlainOutcome:
			*v = &dbverify.PlainOutcome{LastAttempt: "off", LastAttemptAt: vrT0}
		default:
			t.Fatalf("field %s of type %s: extend this test", name, fv.Type())
		}
		if same := sameVerdict(base, changed); same == compared[name] {
			t.Errorf("sameVerdict with %s changed = %v", name, same)
		}
	}
}

// TestSameVerdictComparesPlainContents: the plain outcome is compared by
// what it says, not by pointer. Two different outcomes are two
// candidates; two equal outcomes decoded into separate pointers are one;
// an outcome beside none is two.
func TestSameVerdictComparesPlainContents(t *testing.T) {
	decode := func(js string) *dbverify.PlainOutcome {
		t.Helper()
		var p dbverify.PlainOutcome
		if err := json.Unmarshal([]byte(js), &p); err != nil {
			t.Fatal(err)
		}
		return &p
	}
	const off = `{"last_attempt":"off","last_attempt_at":"2026-11-12T03:00:00Z","failed_days":0}`
	const copied = `{"last_ok_at":"2026-11-12T03:00:00Z","last_ok_key":"plain/r7/hosts/H/1/0/79798887.sqlite3","last_ok_time_known":true,"last_attempt":"ok","last_attempt_at":"2026-11-12T03:00:00Z","failed_days":0}`
	a, b := vrPass("H", vrT0), vrPass("H", vrT0)
	a.Plain, b.Plain = decode(off), decode(off)
	if a.Plain == b.Plain {
		t.Fatal("sanity: the two outcomes share a pointer")
	}
	if !sameVerdict(a, b) {
		t.Fatalf("equal outcomes in separate pointers are not the same: %+v, %+v", *a.Plain, *b.Plain)
	}
	b.Plain = decode(copied)
	if sameVerdict(a, b) {
		t.Fatalf("different outcomes are the same: %+v, %+v", *a.Plain, *b.Plain)
	}
	b.Plain = nil
	if sameVerdict(a, b) || sameVerdict(b, a) {
		t.Fatal("an outcome beside none is the same")
	}
	a.Plain = nil
	if !sameVerdict(a, b) {
		t.Fatal("two verdicts with no outcome differ")
	}
}
