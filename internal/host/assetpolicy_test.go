package host

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The page cache's view of the asset declarations (edge page cache plan 1,
// Task 7, R2-5 and R3-6): DeclaresPrefix answers from the manifest cache
// alone, never a bucket read on the request, whatever AssetsOff says, and
// queues a background read for a build it has not read.

// gatedGetStore blocks every Get until open is called, and counts them, so a
// test can tell a read on the caller's goroutine (which would block) from a
// background one.
type gatedGetStore struct {
	release.Store
	gate chan struct{}
	once sync.Once
	gets atomic.Int64
}

func newGatedGetStore(s release.Store) *gatedGetStore {
	return &gatedGetStore{Store: s, gate: make(chan struct{})}
}

func (g *gatedGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	g.gets.Add(1)
	select {
	case <-g.gate:
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	return g.Store.Get(ctx, key)
}

func (g *gatedGetStore) open() { g.once.Do(func() { close(g.gate) }) }

// declaresWithin calls DeclaresPrefix on another goroutine and fails if it
// does not return within a second: a request-time bucket read would block on
// the gated store.
func declaresWithin(t *testing.T, p *assetPolicy, acct, app, build, path string) (declared, known bool) {
	t.Helper()
	type answer struct{ declared, known bool }
	ch := make(chan answer, 1)
	go func() {
		d, k := p.DeclaresPrefix(acct, app, build, path)
		ch <- answer{d, k}
	}()
	select {
	case a := <-ch:
		return a.declared, a.known
	case <-time.After(time.Second):
		t.Fatalf("DeclaresPrefix(%s, %s, %s, %s) blocked: it read the bucket on the request", acct, app, build, path)
		return false, false
	}
}

// waitDeclared polls DeclaresPrefix until it knows the answer.
func waitDeclared(t *testing.T, p *assetPolicy, acct, app, build, path string) (declared bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if d, k := p.DeclaresPrefix(acct, app, build, path); k {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("DeclaresPrefix(%s, %s, %s, %s) never became known", acct, app, build, path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// An assets-off instance's build is read in the background, so it goes from
// unknown to known without any read on the request path; the answer is the
// build's declaration whatever AssetsOff says, the same as for an instance
// that catches assets, and concurrent asks read the manifest once.
func TestDeclaresPrefixIgnoresAssetsOff(t *testing.T) {
	for _, assetsOff := range []bool{true, false} {
		name := "assets-on"
		if assetsOff {
			name = "assets-off"
		}
		t.Run(name, func(t *testing.T) {
			w := newAssetWorld(t)
			gated := newGatedGetStore(w.store)
			w.cache = newAssetManifestCache(gated)
			w.policy = armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
			w.policy.allowPublication()
			w.ship("v1", "/assets/")
			w.instance("shop.example.com", assetGen1, "v1", func(r *registry.Route) { r.AssetsOff = assetsOff })
			w.confirm()
			if !assetsOff {
				// The writer's own pass reads an asset-catching build's
				// manifest itself; let it, so the ask below is the cache's.
				gated.open()
			}
			w.pass()
			if !assetsOff {
				if got := waitDeclared(t, w.policy, "abc", "shop", "v1", "/assets/app.js"); !got {
					t.Fatal("an asset-catching build's prefix is not declared")
				}
				return
			}
			if n := gated.gets.Load(); n != 0 {
				t.Fatalf("the writer read %d objects for an assets-off build; the test assumes it reads none", n)
			}
			for i := 0; i < 10; i++ {
				if _, known := declaresWithin(t, w.policy, "abc", "shop", "v1", "/assets/app.js"); known {
					t.Fatal("an unread build's declaration was known")
				}
			}
			gated.open()
			if !waitDeclared(t, w.policy, "abc", "shop", "v1", "/assets/app.js") {
				t.Fatal("an assets-off build's declared prefix is not declared")
			}
			if d, k := w.policy.DeclaresPrefix("abc", "shop", "v1", "/p"); !k || d {
				t.Fatalf("an undeclared path = (%v, %v), want (false, true)", d, k)
			}
			if n := gated.gets.Load(); n != 1 {
				t.Fatalf("the manifest was read %d times, want once", n)
			}
			// An empty owner or build stays unknown, and queues nothing.
			for _, a := range [][3]string{{"", "shop", "v1"}, {"abc", "", "v1"}, {"abc", "shop", ""}} {
				if _, k := w.policy.DeclaresPrefix(a[0], a[1], a[2], "/p"); k {
					t.Fatalf("DeclaresPrefix(%q) was known", a)
				}
			}
			if n := gated.gets.Load(); n != 1 {
				t.Fatalf("an empty argument read the bucket (%d reads)", n)
			}
		})
	}
}

// Requests ask DeclaresPrefix before, and while, the edges file loop binds
// the manifest cache late (R3-6). Every answer given entirely before the
// bind is unknown. Calls that run concurrently with the bind may answer
// either way; they must not panic, and the race detector must see the
// publication as ordered. After the bind the declaration becomes known.
func TestDeclaresPrefixBeforeBindIsUnknown(t *testing.T) {
	w := newAssetWorld(t)
	w.policy = armAssetPolicy(armedAssetEnv, w.reg, w.auth, nil, w.servingBuild)
	w.policy.allowPublication()
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1", func(r *registry.Route) { r.AssetsOff = true })
	w.confirm()
	w.pass() // a pass with no manifest cache publishes its snapshot all the same

	ask := func() bool {
		_, k := w.policy.DeclaresPrefix("abc", "shop", "v1", "/assets/app.js")
		return k
	}
	// run calls ask from n goroutines until stop closes, and counts the
	// known answers.
	run := func(n int, stop <-chan struct{}) (wait func() int64) {
		var known atomic.Int64
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					if ask() {
						known.Add(1)
					}
				}
			}()
		}
		return func() int64 { wg.Wait(); return known.Load() }
	}

	// Before the bind: every call starts and ends before it.
	stop := make(chan struct{})
	wait := run(8, stop)
	time.Sleep(20 * time.Millisecond)
	close(stop)
	if n := wait(); n != 0 {
		t.Fatalf("%d answers before the bind were known", n)
	}

	// Across the bind: answers may be either; none panics.
	stop = make(chan struct{})
	wait = run(8, stop)
	time.Sleep(5 * time.Millisecond)
	w.policy.bindManifests(newAssetManifestCache(w.store))
	if !waitDeclared(t, w.policy, "abc", "shop", "v1", "/assets/app.js") {
		t.Fatal("after the bind the declared prefix is not declared")
	}
	close(stop)
	wait()

	// A second bind changes nothing: the first cache stays.
	first := w.policy.manifests.Load()
	w.policy.bindManifests(newAssetManifestCache(w.store))
	if w.policy.manifests.Load() != first {
		t.Fatal("a second bind replaced the manifest cache")
	}
}

// The answer is the serving app's manifest, named by the caller: a route
// whose owner changed (here, its app) before the settled snapshot caught
// up gets the new app's declaration, never the old app's cached one for the
// same build name.
func TestDeclaresPrefixUsesTheServingAppsManifest(t *testing.T) {
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	m := release.Manifest{App: "blog", Version: "v1", Kind: "binary",
		Artifacts: map[string]release.Artifact{"linux-arm64": {}}, Assets: &release.Assets{Paths: []string{"/static/"}}}
	if err := release.Ship(context.Background(), w.store.Store, "abc", m, map[string][]byte{"linux-arm64": []byte("blog v1")}); err != nil {
		t.Fatal(err)
	}
	w.instance("shop.example.com", assetGen1, "v1")
	w.confirm()
	w.pass() // shop's v1 is read and cached: /assets/
	if !waitDeclared(t, w.policy, "abc", "shop", "v1", "/assets/app.js") {
		t.Fatal("shop's v1 does not declare /assets/")
	}
	// The row moves to app blog; no writer pass runs, so the snapshot still
	// says shop.
	w.instance("shop.example.com", assetGen1, "v1", func(r *registry.Route) { r.App = "blog" })
	if _, k := w.policy.DeclaresPrefix("abc", "blog", "v1", "/static/x"); k {
		t.Fatal("blog's unread v1 was answered, from shop's manifest")
	}
	if !waitDeclared(t, w.policy, "abc", "blog", "v1", "/static/x") {
		t.Fatal("blog's v1 does not declare /static/")
	}
	if d, _ := w.policy.DeclaresPrefix("abc", "blog", "v1", "/assets/app.js"); d {
		t.Fatal("blog's v1 was answered with shop's /assets/ prefix")
	}
	if d, _ := w.policy.DeclaresPrefix("abc", "shop", "v1", "/static/x"); d {
		t.Fatal("shop's v1 was answered with blog's /static/ prefix")
	}
}

// A build whose manifest cannot be read is not asked for again on every
// request: the loader waits before retrying it, and the queue is bounded.
func TestDeclaresPrefixFailedReadIsNotRetriedAtOnce(t *testing.T) {
	w := newAssetWorld(t)
	w.instance("shop.example.com", assetGen1, "v9", func(r *registry.Route) { r.AssetsOff = true })
	w.confirm()
	w.pass() // v9 was never shipped: its manifest read fails
	for i := 0; i < 50; i++ {
		if _, k := w.policy.DeclaresPrefix("abc", "shop", "v9", "/p"); k {
			t.Fatal("an unreadable build was known")
		}
		time.Sleep(time.Millisecond)
	}
	key := release.ManifestKey("abc", "shop", "v9")
	deadline := time.Now().Add(5 * time.Second)
	for w.store.getsOf(key) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the unreadable manifest was never read in the background")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := w.store.getsOf(key); n > 2 {
		t.Fatalf("the unreadable manifest was read %d times in 50 asks", n)
	}
	for i := 0; i < 3*assetDeclarationsQueueMax; i++ {
		w.policy.WantDeclarations("abc", "shop", "q"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	w.policy.wantMu.Lock()
	n := len(w.policy.wantQueue)
	w.policy.wantMu.Unlock()
	if n > assetDeclarationsQueueMax {
		t.Fatalf("the queue holds %d builds, want at most %d", n, assetDeclarationsQueueMax)
	}
}
