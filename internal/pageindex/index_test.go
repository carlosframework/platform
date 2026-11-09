package pageindex

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
)

// roomyFS reports a large, empty filesystem, so only the budget limits fills.
type roomyFS struct{}

func (roomyFS) Space(string) (uint64, uint64, error) { return 64 << 30, 64 << 30, nil }

var testNow = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

var shop = Scope{Account: "acct-1", App: "shop", Instance: "shop-1"}

const testHost = "shop.example.com"

func pageKey(path, rawQuery string) Key {
	return Key{Host: testHost, Path: path, RawQuery: rawQuery}
}

// rig is a page index over a store in a temporary directory.
type rig struct {
	t       *testing.T
	dir     string
	markDir string
	store   *assetcache.Store
	x       *Index
}

func newRig(t *testing.T, budget int64, mod func(*Config)) *rig {
	t.Helper()
	r := &rig{t: t, dir: t.TempDir(), markDir: t.TempDir()}
	s, err := assetcache.Open(assetcache.Config{Dir: r.dir, Budget: budget, FS: roomyFS{}, Now: func() time.Time { return testNow }})
	if err != nil {
		t.Fatal(err)
	}
	r.store = s
	r.x = r.open(mod)
	return r
}

// open opens a new index over the rig's store and mark directory.
func (r *rig) open(mod func(*Config)) *Index {
	r.t.Helper()
	cfg := Config{Store: r.store, MarkDir: r.markDir, Now: func() time.Time { return testNow }}
	if mod != nil {
		mod(&cfg)
	}
	x, err := Open(cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	return x
}

func pageMeta() assetcache.Meta {
	return assetcache.Meta{
		Header:   http.Header{"Content-Type": {"text/html"}},
		Lifetime: time.Hour,
		Expires:  testNow.Add(time.Hour),
	}
}

// reserveWrite reserves k for ticket tk and writes body into it.
func reserveWrite(t *testing.T, x *Index, tk Ticket, k Key, body string) *Pending {
	t.Helper()
	p, err := x.Reserve(tk, k, int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	return p
}

// finish runs Finish and fails the test on an error.
func finish(t *testing.T, p *Pending, ignore []string) bool {
	t.Helper()
	ok, err := p.Finish(pageMeta(), ignore)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// publish renders body for k from start to finish and requires it be indexed.
func publish(t *testing.T, x *Index, s Scope, k Key, inputs, body string, ignore []string) {
	t.Helper()
	p := reserveWrite(t, x, x.Begin(s, inputs), k, body)
	if !finish(t, p, ignore) {
		t.Fatalf("Finish for %+v = false, want true", k)
	}
}

func readEntry(t *testing.T, e *assetcache.Entry) string {
	t.Helper()
	rd, err := e.Open(false)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	b, err := io.ReadAll(rd)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// lookupBody is Lookup that reads the body of a hit.
func lookupBody(t *testing.T, x *Index, s Scope, k Key, inputs string, cookies []string) (string, Miss) {
	t.Helper()
	e, miss := x.Lookup(s, k, inputs, cookies)
	if miss != MissNone {
		if e != nil {
			t.Fatalf("Lookup(%+v) = entry with miss %v", k, miss)
		}
		return "", miss
	}
	if e == nil {
		t.Fatalf("Lookup(%+v) = no entry and no miss", k)
	}
	return readEntry(t, e), miss
}

func wantHit(t *testing.T, x *Index, k Key, inputs, body string) {
	t.Helper()
	got, miss := lookupBody(t, x, shop, k, inputs, nil)
	if miss != MissNone || got != body {
		t.Fatalf("Lookup(%+v) = %q, %v; want %q, a hit", k, got, miss, body)
	}
}

func wantMiss(t *testing.T, x *Index, k Key, inputs string, want Miss) {
	t.Helper()
	got, miss := lookupBody(t, x, shop, k, inputs, nil)
	if miss != want {
		t.Fatalf("Lookup(%+v) = %q, %v; want miss %v", k, got, miss, want)
	}
}

// pageKeys lists the page keys the store holds, without touching recency.
func pageKeys(s *assetcache.Store) []assetcache.Key {
	var out []assetcache.Key
	s.Retain(func(k assetcache.Key) bool {
		if assetcache.IsPageKey(k) {
			out = append(out, k)
		}
		return true
	})
	return out
}

// recordCount is the number of records the index holds over every scope.
func recordCount(x *Index) int {
	n := 0
	for _, s := range x.Scopes() {
		st := x.lookupScope(s)
		st.mu.Lock()
		n += len(st.records)
		st.mu.Unlock()
	}
	return n
}

func TestPublishThenLookup(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	k := pageKey("/", "")
	publish(t, r.x, shop, k, "b1", "<p>home</p>", nil)
	wantHit(t, r.x, k, "b1", "<p>home</p>")
}

func TestLookupNeedsInputs(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	k := pageKey("/", "")
	publish(t, r.x, shop, k, "b1", "home", nil)
	wantMiss(t, r.x, k, "b2", MissInputs)
	wantHit(t, r.x, k, "b1", "home")
}

func TestClearRemovesMatching(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	a, ax, b := pageKey("/a", ""), pageKey("/a", "x=1"), pageKey("/b", "")
	publishAll := func() {
		publish(t, r.x, shop, a, "b1", "a", nil)
		publish(t, r.x, shop, ax, "b1", "ax", nil)
		publish(t, r.x, shop, b, "b1", "b", nil)
	}

	publishAll()
	r.x.Clear(shop, Clear{Targets: []Target{{Kind: TargetPath, Path: "/a"}}})
	wantMiss(t, r.x, a, "b1", MissAbsent)
	wantMiss(t, r.x, ax, "b1", MissAbsent)
	wantHit(t, r.x, b, "b1", "b")
	if n := len(pageKeys(r.store)); n != 1 {
		t.Fatalf("store holds %d page objects after the path clear, want 1", n)
	}

	publishAll()
	r.x.Clear(shop, Clear{Targets: []Target{{Kind: TargetURL, Path: "/a", RawQuery: "x=1"}}})
	wantHit(t, r.x, a, "b1", "a")
	wantMiss(t, r.x, ax, "b1", MissAbsent)
	wantHit(t, r.x, b, "b1", "b")

	// A clear on another host leaves this one alone; one with no targets on
	// this host takes everything on it.
	r.x.Clear(shop, Clear{Hosts: []string{"other.example.com"}})
	wantHit(t, r.x, a, "b1", "a")
	r.x.Clear(shop, Clear{Hosts: []string{testHost}})
	wantMiss(t, r.x, a, "b1", MissAbsent)
	wantMiss(t, r.x, b, "b1", MissAbsent)
	if n := len(pageKeys(r.store)); n != 0 {
		t.Fatalf("store holds %d page objects after the host clear, want 0", n)
	}
}

func TestClearBetweenBeginAndFinishFences(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	k := pageKey("/a", "")
	p := reserveWrite(t, r.x, r.x.Begin(shop, "b1"), k, "stale")
	r.x.Clear(shop, Clear{Targets: []Target{{Kind: TargetPath, Path: "/a"}}})
	if finish(t, p, nil) {
		t.Fatal("Finish after a matching clear = true, want false")
	}
	wantMiss(t, r.x, k, "b1", MissAbsent)
	if keys := pageKeys(r.store); len(keys) != 0 {
		t.Fatalf("store holds page objects %v after a refused Finish, want none", keys)
	}
}

func TestUnrelatedClearDoesNotFence(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	k := pageKey("/a", "")
	p := reserveWrite(t, r.x, r.x.Begin(shop, "b1"), k, "fresh")
	r.x.Clear(shop, Clear{Targets: []Target{{Kind: TargetPath, Path: "/other"}}})
	if !finish(t, p, nil) {
		t.Fatal("Finish after an unrelated clear = false, want true")
	}
	wantHit(t, r.x, k, "b1", "fresh")
}

func TestLogGapRefuses(t *testing.T) {
	r := newRig(t, 64<<20, func(c *Config) { c.LogMax = 2 })
	k := pageKey("/a", "")
	p := reserveWrite(t, r.x, r.x.Begin(shop, "b1"), k, "unknown")
	for range 3 {
		r.x.Clear(shop, Clear{Targets: []Target{{Kind: TargetPath, Path: "/other"}}})
	}
	if finish(t, p, nil) {
		t.Fatal("Finish across a gap in the clear log = true, want false")
	}
	wantMiss(t, r.x, k, "b1", MissAbsent)
	if keys := pageKeys(r.store); len(keys) != 0 {
		t.Fatalf("store holds page objects %v after a refused Finish, want none", keys)
	}
}

// TestStaleCommitCannotReplaceFreshPage is P1-1: a render fenced by a clear
// commits after a fresh render has published. Its bytes must never be served
// and its refusal must not delete the fresh page.
func TestStaleCommitCannotReplaceFreshPage(t *testing.T) {
	var armed atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	r := newRig(t, 64<<20, func(c *Config) {
		c.afterCommit = func() {
			if armed.CompareAndSwap(true, false) {
				close(entered)
				<-release
			}
		}
	})
	k := pageKey("/a", "")

	pa := reserveWrite(t, r.x, r.x.Begin(shop, "b1"), k, "A")
	r.x.Clear(shop, Clear{Targets: []Target{{Kind: TargetURL, Path: "/a"}}})
	publish(t, r.x, shop, k, "b1", "B", nil)
	eb, miss := r.x.Lookup(shop, k, "b1", nil)
	if miss != MissNone {
		t.Fatalf("Lookup after B = %v, want a hit", miss)
	}
	physB := eb.Meta.Key

	armed.Store(true)
	type result struct {
		ok  bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, err := pa.Finish(pageMeta(), nil)
		done <- result{ok, err}
	}()
	<-entered
	wantHit(t, r.x, k, "b1", "B")
	close(release)
	res := <-done
	if res.err != nil || res.ok {
		t.Fatalf("A's Finish = %v, %v; want false, nil", res.ok, res.err)
	}
	wantHit(t, r.x, k, "b1", "B")
	if _, ok := r.store.Get(physB); !ok {
		t.Fatal("B's physical object is gone after A's refusal")
	}
	if keys := pageKeys(r.store); len(keys) != 1 || keys[0] != physB {
		t.Fatalf("store page objects = %v, want only B's %v", keys, physB)
	}
}

func TestRepublishDeletesPreviousObject(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	k := pageKey("/a", "")
	publish(t, r.x, shop, k, "b1", "one", nil)
	publish(t, r.x, shop, k, "b1", "two", nil)
	wantHit(t, r.x, k, "b1", "two")
	if keys := pageKeys(r.store); len(keys) != 1 {
		t.Fatalf("store holds page objects %v after two publishes, want exactly one", keys)
	}
}

func TestResetDropsAndChangesEpoch(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	k := pageKey("/a", "")
	publish(t, r.x, shop, k, "b1", "old", nil)
	before := r.x.Begin(shop, "b1")
	p := reserveWrite(t, r.x, before, k, "in flight")

	r.x.Reset(shop)
	wantMiss(t, r.x, k, "b1", MissAbsent)
	if after := r.x.Begin(shop, "b1"); after.Epoch == before.Epoch {
		t.Fatalf("epoch after Reset = %x, unchanged", after.Epoch)
	}
	if finish(t, p, nil) {
		t.Fatal("Finish of a ticket from before Reset = true, want false")
	}
	wantMiss(t, r.x, k, "b1", MissAbsent)
	if keys := pageKeys(r.store); len(keys) != 0 {
		t.Fatalf("store holds page objects %v after Reset, want none", keys)
	}
}

func TestIgnoreCookies(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	k := pageKey("/a", "")
	publish(t, r.x, shop, k, "b1", "page", []string{"consent"})
	if got, miss := lookupBody(t, r.x, shop, k, "b1", []string{"consent"}); miss != MissNone || got != "page" {
		t.Fatalf("Lookup with an ignored cookie = %q, %v; want a hit", got, miss)
	}
	if _, miss := lookupBody(t, r.x, shop, k, "b1", []string{"consent", "sid"}); miss != MissCookies {
		t.Fatalf("Lookup with an unlisted cookie = %v, want MissCookies", miss)
	}
}

func TestEvictedObjectIsMissAbsent(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	k := pageKey("/a", "")
	publish(t, r.x, shop, k, "b1", "page", nil)
	e, miss := r.x.Lookup(shop, k, "b1", nil)
	if miss != MissNone {
		t.Fatalf("Lookup = %v, want a hit", miss)
	}
	if !r.store.Delete(e.Meta.Key) {
		t.Fatal("Store.Delete found no object for the hit")
	}
	wantMiss(t, r.x, k, "b1", MissAbsent)
	if n := recordCount(r.x); n != 0 {
		t.Fatalf("index holds %d records after the miss, want 0", n)
	}
}

func TestOpenDropsEarlierPages(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	k := pageKey("/a", "")
	publish(t, r.x, shop, k, "b1", "page", nil)

	// An asset entry beside the page, which the new index must leave alone.
	asset := assetcache.Key{Account: shop.Account, App: shop.App, Gen: "build-1", Host: testHost, Path: "/app.css"}
	f, err := r.store.Reserve(asset, 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("a{} ")); err != nil {
		t.Fatal(err)
	}
	if err := f.Commit(pageMeta(), false); err != nil {
		t.Fatal(err)
	}

	x2 := r.open(nil)
	wantMiss(t, x2, k, "b1", MissAbsent)
	if keys := pageKeys(r.store); len(keys) != 0 {
		t.Fatalf("store holds page objects %v after Open, want none", keys)
	}
	if _, ok := r.store.Get(asset); !ok {
		t.Fatal("Open dropped an asset entry")
	}
}

// TestSweepBoundsRecords is R2-8: records whose objects the store evicted
// are dropped by Sweep, with no Reset.
func TestSweepBoundsRecords(t *testing.T) {
	const bodySize = 8 << 10
	// One fill's reservation (identity, gzip copy and meta), plus room for
	// about ten committed entries.
	budget := int64(2*bodySize+64<<10) + 10*(bodySize+1<<10)
	r := newRig(t, budget, nil)
	rnd := rand.New(rand.NewSource(1))
	body := make([]byte, bodySize)
	// Each publish fsyncs several times; -short keeps the run quick and still
	// publishes several times what the store can hold.
	pages := 500
	if testing.Short() {
		pages = 60
	}
	for i := range pages {
		rnd.Read(body) // incompressible, so no gzip copy
		k := pageKey("/list", "page="+strconv.Itoa(i))
		publish(t, r.x, shop, k, "b1", string(body), nil)
	}
	stored := len(pageKeys(r.store))
	if stored == 0 || stored > 20 {
		t.Fatalf("store holds %d page objects, want about 10", stored)
	}
	if n := recordCount(r.x); n <= stored {
		t.Fatalf("index holds %d records before Sweep, want more than the %d stored (the test does not bite)", n, stored)
	}
	dropped := r.x.Sweep()
	if n := recordCount(r.x); n > len(pageKeys(r.store)) {
		t.Fatalf("index holds %d records after Sweep, more than the %d page objects stored", n, len(pageKeys(r.store)))
	}
	if dropped < pages-stored {
		t.Fatalf("Sweep = %d, want at least %d", dropped, pages-stored)
	}
}

func TestOptInMarkSurvivesOpen(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	other := Scope{Account: shop.Account, App: shop.App, Instance: "shop-2"}
	if r.x.OptedIn(shop) {
		t.Fatal("OptedIn before MarkOptInFor = true")
	}
	if ok, err := r.x.MarkOptInFor(r.x.Begin(shop, "b1")); err != nil || !ok {
		t.Fatalf("MarkOptInFor = %v, %v", ok, err)
	}
	if !r.x.OptedIn(shop) {
		t.Fatal("OptedIn after MarkOptInFor = false")
	}
	sum := sha256.Sum256([]byte(shop.Account + "\x00" + shop.App + "\x00" + shop.Instance))
	if _, err := os.Stat(filepath.Join(r.markDir, hex.EncodeToString(sum[:]))); err != nil {
		t.Fatalf("mark file: %v", err)
	}

	x2 := r.open(nil)
	if !x2.OptedIn(shop) {
		t.Fatal("OptedIn after re-Open = false, want true")
	}
	if x2.OptedIn(other) {
		t.Fatal("another instance is opted in after re-Open")
	}
	if err := x2.ClearOptIn(shop); err != nil {
		t.Fatal(err)
	}
	if x2.OptedIn(shop) {
		t.Fatal("OptedIn after ClearOptIn = true")
	}
	if x3 := r.open(nil); x3.OptedIn(shop) {
		t.Fatal("OptedIn after ClearOptIn and re-Open = true, want false")
	}
}

// A render's mark is fenced by its ticket's epoch: once a Reset has ended
// it, MarkOptInFor writes nothing, whether the Reset cleared the mark or
// not, and a later ticket marks as before.
func TestMarkOptInForFencedByReset(t *testing.T) {
	for _, c := range []struct {
		name  string
		reset func(x *Index)
	}{
		{"ResetAndClearOptIn", func(x *Index) {
			if err := x.ResetAndClearOptIn(shop); err != nil {
				t.Fatal(err)
			}
		}},
		{"Reset", func(x *Index) { x.Reset(shop) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, 64<<20, nil)
			old := r.x.Begin(shop, "b1")
			c.reset(r.x)
			if ok, err := r.x.MarkOptInFor(old); err != nil || ok {
				t.Fatalf("MarkOptInFor(a ticket from before the reset) = %v, %v; want false, nil", ok, err)
			}
			if r.x.OptedIn(shop) {
				t.Fatal("a ticket from before the reset marked the scope")
			}
			if ents, _ := os.ReadDir(r.markDir); len(ents) != 0 {
				t.Fatalf("the mark directory holds %d files", len(ents))
			}
			if ok, err := r.x.MarkOptInFor(r.x.Begin(shop, "b1")); err != nil || !ok {
				t.Fatalf("MarkOptInFor(a fresh ticket) = %v, %v", ok, err)
			}
			if !r.x.OptedIn(shop) {
				t.Fatal("a fresh ticket did not mark the scope")
			}
		})
	}
	t.Run("marked already", func(t *testing.T) {
		r := newRig(t, 64<<20, nil)
		if ok, err := r.x.MarkOptInFor(r.x.Begin(shop, "b1")); err != nil || !ok {
			t.Fatalf("MarkOptInFor = %v, %v", ok, err)
		}
		old := r.x.Begin(shop, "b1")
		r.x.Reset(shop)
		if ok, _ := r.x.MarkOptInFor(old); ok {
			t.Fatal("MarkOptInFor of an ended epoch = true on a marked scope")
		}
		if !r.x.OptedIn(shop) {
			t.Fatal("a plain Reset cleared the mark")
		}
	})
}

// A departure that starts while a mark is being written waits for it and
// then clears it: the mark is never left behind. The write is held in the
// window after the epoch check; ResetAndClearOptIn must not finish while it
// is held, and the scope ends unmarked.
func TestResetAndClearOptInWaitsForMarkWrite(t *testing.T) {
	var armed atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	r := newRig(t, 64<<20, func(c *Config) {
		c.beforeMarkWrite = func() {
			if armed.CompareAndSwap(true, false) {
				close(entered)
				<-release
			}
		}
	})
	tk := r.x.Begin(shop, "b1")
	armed.Store(true)
	marked := make(chan error, 1)
	go func() {
		_, err := r.x.MarkOptInFor(tk)
		marked <- err
	}()
	<-entered
	departed := make(chan error, 1)
	go func() { departed <- r.x.ResetAndClearOptIn(shop) }()
	select {
	case err := <-departed:
		t.Fatalf("ResetAndClearOptIn finished (%v) while a mark write was held", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-marked; err != nil {
		t.Fatal(err)
	}
	if err := <-departed; err != nil {
		t.Fatal(err)
	}
	if r.x.OptedIn(shop) {
		t.Fatal("the scope is still marked after the departure")
	}
	if ents, _ := os.ReadDir(r.markDir); len(ents) != 0 {
		t.Fatalf("the mark directory holds %d files", len(ents))
	}
	if x2 := r.open(nil); x2.OptedIn(shop) {
		t.Fatal("the mark came back on re-Open")
	}
}

func TestTooLargeAborts(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	k := pageKey("/big", "")
	tk := r.x.Begin(shop, "b1")
	if _, err := r.x.Reserve(tk, k, MaxBody+1); err == nil {
		t.Fatal("Reserve with a length past MaxBody succeeded")
	}
	p, err := r.x.Reserve(tk, k, -1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Write(make([]byte, MaxBody)); err != nil {
		t.Fatalf("writing MaxBody: %v", err)
	}
	if _, err := p.Write([]byte{0}); err == nil {
		t.Fatal("writing past MaxBody succeeded")
	}
	p.Abort()
	ents, err := os.ReadDir(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("store directory holds %d files after Abort, want none", len(ents))
	}
	if st := r.store.Stats(); st.Reserved != 0 || st.Entries != 0 {
		t.Fatalf("store stats after Abort = %+v, want nothing reserved or held", st)
	}
	wantMiss(t, r.x, k, "b1", MissAbsent)
}

// TestAbortRetriesCleanup: when the store cannot remove a fill's temporaries,
// a later Abort retries, after an earlier Abort and after a failed Finish,
// until the files are gone and nothing stays reserved.
func TestAbortRetriesCleanup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	for _, name := range []string{"after Abort", "after a failed Finish"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, 64<<20, nil)
			p, err := r.x.Reserve(r.x.Begin(shop, "b1"), pageKey("/a", ""), 4)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Write([]byte("abcd")); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(r.dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(r.dir, 0o700) })
			if name == "after Abort" {
				p.Abort()
			} else {
				if _, err := p.Write([]byte("past the reservation")); err == nil {
					t.Fatal("write past the reservation succeeded")
				}
				if ok, err := p.Finish(pageMeta(), nil); ok || err == nil {
					t.Fatalf("Finish of a failed fill = %v, %v; want false and an error", ok, err)
				}
			}
			if ents, _ := os.ReadDir(r.dir); len(ents) == 0 || r.store.Stats().Reserved == 0 {
				t.Fatalf("the failed cleanup removed everything (%d files, %d reserved); the test does not bite", len(ents), r.store.Stats().Reserved)
			}

			if err := os.Chmod(r.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			p.Abort()
			if ents, err := os.ReadDir(r.dir); err != nil || len(ents) != 0 {
				t.Fatalf("store directory after the retry holds %d files (%v), want none", len(ents), err)
			}
			if got := r.store.Stats().Reserved; got != 0 {
				t.Fatalf("Reserved after the retry = %d, want 0", got)
			}
		})
	}
}

// TestDepartedScopesAreRetired (final review finding 6): instance churn on
// a long-running box. Each instance publishes a page and opts in, a render
// takes a ticket, and the instance departs (ResetAndClearOptIn). The index
// keeps no state for any of them afterwards, however many came and went,
// and the ticket each took before it left still never publishes, never
// writes a mark and brings no state back. An instance that returns starts
// on a new epoch.
func TestDepartedScopesAreRetired(t *testing.T) {
	r := newRig(t, 64<<20, nil)
	x := r.x
	const churn = 200
	for i := 0; i < churn; i++ {
		s := Scope{Account: "acct-1", App: "shop", Instance: "i" + strconv.Itoa(i) + ".example.com"}
		publish(t, x, s, pageKey("/p", ""), "in", "body", nil)
		if ok, err := x.MarkOptInFor(x.Begin(s, "in")); !ok || err != nil {
			t.Fatalf("mark %s: %v %v", s.Instance, ok, err)
		}
		stale := x.Begin(s, "in")
		p := reserveWrite(t, x, stale, pageKey("/q", ""), "late")
		if err := x.ResetAndClearOptIn(s); err != nil {
			t.Fatal(err)
		}
		if finish(t, p, nil) {
			t.Fatalf("%s: a ticket from before the departure published", s.Instance)
		}
		if ok, err := x.MarkOptInFor(stale); ok || err != nil {
			t.Fatalf("%s: a ticket from before the departure marked: %v %v", s.Instance, ok, err)
		}
		if x.OptedIn(s) {
			t.Fatalf("%s is still opted in", s.Instance)
		}
		if n := len(x.Scopes()); n != 0 {
			t.Fatalf("after %d departures the index holds %d scopes", i+1, n)
		}
		if i == churn-1 {
			if back := x.Begin(s, "in"); back.Epoch == stale.Epoch {
				t.Fatal("a returning instance reuses its departed epoch")
			}
		}
	}
	if keys := pageKeys(r.store); len(keys) != 0 {
		t.Fatalf("%d page objects survive the churn", len(keys))
	}
	if ents, _ := os.ReadDir(r.markDir); len(ents) != 0 {
		t.Fatalf("%d mark files survive the churn", len(ents))
	}
}
