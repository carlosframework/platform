package host

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/edge"
)

// Arming the edge asset cache (design §7, §10; plan 3 Task 7).
//
// Not acceptance: the store is a real plan 2 store on a temporary data
// directory with a fake free-space source, and the edge is a recorder of
// what EnableAssetCache was handed. The tests use t.Setenv, so none is
// parallel.

// spaceFS reports a fixed filesystem size, or an error.
type spaceFS struct {
	total, free uint64
	err         error
}

func (f spaceFS) Space(string) (uint64, uint64, error) { return f.total, f.free, f.err }

// enableRecorder stands in for (*edge.Edge).EnableAssetCache.
type enableRecorder struct {
	calls int
	store *assetcache.Store
	local edge.LocalAssets
}

func (r *enableRecorder) enable(s *assetcache.Store, local edge.LocalAssets) {
	r.calls++
	r.store, r.local = s, local
}

// armFromEnv is the ready hook's arming, as the agent runs it: the policy
// from armAssetPolicy over the process environment, the store under
// dataDir().
func armFromEnv(t *testing.T, w *assetWorld, fs assetcache.FS) (*assetPolicy, *enableRecorder) {
	t.Helper()
	p := armAssetPolicy(os.Getenv, w.reg, w.auth, w.cache, w.servingBuild)
	rec := &enableRecorder{}
	armEdgeAssetCache(os.Getenv, dataDir(), fs, p, rec.enable, nil)
	return p, rec
}

var roomyFS = spaceFS{total: 100 << 30, free: 50 << 30}

func TestAssetCacheArmingReadsTheEnv(t *testing.T) {
	for _, v := range []string{"", "0", "true", "yes", " 1", "1 "} {
		data := t.TempDir()
		t.Setenv("CARLOS_DATA_DIR", data)
		t.Setenv("CARLOS_ASSET_CACHE", v)
		p, rec := armFromEnv(t, newAssetWorld(t), roomyFS)
		if p != nil || rec.calls != 0 {
			t.Fatalf("CARLOS_ASSET_CACHE=%q: policy %v, %d EnableAssetCache call(s), want none", v, p != nil, rec.calls)
		}
		if _, err := os.Stat(filepath.Join(data, "asset-cache")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("CARLOS_ASSET_CACHE=%q: the cache directory exists (%v)", v, err)
		}
	}

	data := t.TempDir()
	t.Setenv("CARLOS_DATA_DIR", data)
	t.Setenv("CARLOS_ASSET_CACHE", "1")
	p, rec := armFromEnv(t, newAssetWorld(t), roomyFS)
	if p == nil || rec.calls != 1 || rec.store == nil {
		t.Fatalf("armed: policy %v, %d call(s), store %v; want one call with a store", p != nil, rec.calls, rec.store != nil)
	}
	if got, ok := rec.local.(*assetPolicy); !ok || got != p {
		t.Fatalf("the edge was handed %T %p, want the policy itself %p (drift D12)", rec.local, rec.local, p)
	}
	fi, err := os.Stat(filepath.Join(data, "asset-cache"))
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("cache directory = %v, %v; want a 0700 directory under $CARLOS_DATA_DIR", fi, err)
	}
}

// catchingWorld is an asset world with one host that catches /assets/ once
// its box publishes: shipped, routed and confirmed.
func catchingWorld(t *testing.T) *assetWorld {
	t.Helper()
	w := newAssetWorld(t)
	w.ship("v1", "/assets/")
	w.instance("shop.example.com", assetGen1, "v1")
	w.confirm()
	return w
}

// wantNothingPublished runs a production writer pass with p and asserts
// the file it wrote carries no assets block at all, as on an unarmed box.
func wantNothingPublished(t *testing.T, w *assetWorld, p *assetPolicy, when string) {
	t.Helper()
	w.policy = p
	wantNoAssets(t, w.hosts(), "shop.example.com")
	if raw := w.raw()["shop.example.com"]; bytes.Contains(raw, []byte(`"assets"`)) {
		t.Fatalf("%s: the writer published %s", when, raw)
	}
}

// wantPublished runs a production writer pass with p and asserts the host's
// block is out.
func wantPublished(t *testing.T, w *assetWorld, p *assetPolicy) {
	t.Helper()
	w.policy = p
	wantAssets(t, w.hosts(), "shop.example.com", []string{"/assets/"}, assetGen1, assetT0)
}

// D12: the edge answers from the policy the edges file writer fills. The
// agent creates it before the loop has a store, so the loop binds its
// manifest cache. Until the ready hook has opened the store the writer
// publishes nothing (a far edge must never be told to fill from a home that
// cannot acknowledge, review fix 1); after it, the edge sees the writer's
// first settled snapshot.
func TestAssetCacheArmingSharesTheWritersPolicy(t *testing.T) {
	t.Setenv("CARLOS_DATA_DIR", t.TempDir())
	t.Setenv("CARLOS_ASSET_CACHE", "1")
	w := catchingWorld(t)

	p := armAssetPolicy(os.Getenv, w.reg, w.auth, nil, w.servingBuild) // as the agent builds it
	p.bindManifests(w.cache)                                           // what edgesFileLoop does with its store
	// The window before the ready hook: the loop may already be running.
	if p.active() != nil || p.active().rewriteDue() {
		t.Fatal("a policy whose store is not open is active for the writer")
	}
	wantNothingPublished(t, w, p, "before arming")
	if p.AssetsReady() {
		t.Fatal("a writer pass before arming stored a snapshot")
	}

	rec := &enableRecorder{}
	armEdgeAssetCache(os.Getenv, dataDir(), roomyFS, p, rec.enable, nil)
	if rec.local == nil {
		t.Fatal("the edge was handed no policy")
	}
	if _, ok := rec.local.For("shop.example.com"); ok {
		t.Fatal("the edge's policy answered before the writer's first armed pass")
	}
	if r, ok := rec.local.(interface{ AssetsReady() bool }); !ok || r.AssetsReady() {
		t.Fatalf("AssetsReady before the first snapshot: implemented %v", ok)
	}

	wantPublished(t, w, p)
	a, ok := rec.local.For("shop.example.com")
	if !ok || a.Gen != assetGen1 || a.Account != "abc" || a.App != "shop" {
		t.Fatalf("after the writer's pass the edge's policy answers %+v %v", a, ok)
	}
	if !rec.local.Declared("shop.example.com", "v1", "/assets/app.js") {
		t.Fatal("the edge's policy does not see v1's declared paths")
	}
	if !rec.local.(interface{ AssetsReady() bool }).AssetsReady() {
		t.Fatal("AssetsReady is false after the first snapshot")
	}
}

// An Open or Statfs error leaves the cache off as if the box were unarmed:
// nothing handed to the edge, and no assets block in the edges file (review
// fix 1). A later successful open starts publishing.
func TestAssetCacheArmingFailureLeavesItOff(t *testing.T) {
	t.Setenv("CARLOS_ASSET_CACHE", "1")
	t.Run("statfs", func(t *testing.T) {
		t.Setenv("CARLOS_DATA_DIR", t.TempDir())
		w := catchingWorld(t)
		p, rec := armFromEnv(t, w, spaceFS{err: assetcache.ErrUnsupported})
		if rec.calls != 0 {
			t.Fatalf("%d EnableAssetCache call(s) after a Statfs error", rec.calls)
		}
		wantNothingPublished(t, w, p, "after a Statfs error")
		wantNothingPublished(t, w, p, "on the next pass")

		armEdgeAssetCache(os.Getenv, dataDir(), roomyFS, p, rec.enable, nil)
		if rec.calls != 1 {
			t.Fatalf("%d EnableAssetCache call(s) after the open succeeded", rec.calls)
		}
		wantPublished(t, w, p)
	})
	t.Run("open", func(t *testing.T) {
		data := t.TempDir()
		t.Setenv("CARLOS_DATA_DIR", data)
		// A file where the cache directory goes: Open cannot create it.
		blocker := filepath.Join(data, "asset-cache")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		w := catchingWorld(t)
		p, rec := armFromEnv(t, w, roomyFS)
		if rec.calls != 0 {
			t.Fatalf("%d EnableAssetCache call(s) after an Open error", rec.calls)
		}
		wantNothingPublished(t, w, p, "after an Open error")

		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}
		armEdgeAssetCache(os.Getenv, dataDir(), roomyFS, p, rec.enable, nil)
		if rec.calls != 1 {
			t.Fatalf("%d EnableAssetCache call(s) after the open succeeded", rec.calls)
		}
		wantPublished(t, w, p)
	})
}

func TestAssetCacheBudgetOverride(t *testing.T) {
	const total = 20 << 30 // a 20 GiB box gets 2 GiB (§7)
	for _, tc := range []struct {
		max  string
		want int64
	}{
		{"", 2 << 30},
		{"12345", 12345},
		{"1073741824", 1 << 30},
		{"0", 2 << 30},
		{"-5", 2 << 30},
		{"lots", 2 << 30},
		{"1.5e9", 2 << 30},
	} {
		t.Setenv("CARLOS_ASSET_CACHE_MAX", tc.max)
		if got := assetCacheBudget(os.Getenv, total); got != tc.want {
			t.Errorf("CARLOS_ASSET_CACHE_MAX=%q: budget %d, want %d", tc.max, got, tc.want)
		}
	}
	if got := assetCacheBudget(os.Getenv, 100<<30); got != assetcache.DefaultBudget(100<<30) {
		t.Errorf("a large box's default budget %d, want DefaultBudget's %d", got, assetcache.DefaultBudget(100<<30))
	}

	// Through the store: on a filesystem too small for any default budget,
	// only the override arms the cache.
	t.Setenv("CARLOS_ASSET_CACHE", "1")
	tiny := spaceFS{total: 9, free: 9}
	t.Setenv("CARLOS_DATA_DIR", t.TempDir())
	t.Setenv("CARLOS_ASSET_CACHE_MAX", "")
	if _, rec := armFromEnv(t, newAssetWorld(t), tiny); rec.calls != 0 {
		t.Fatal("a zero default budget armed the cache")
	}
	t.Setenv("CARLOS_DATA_DIR", t.TempDir())
	t.Setenv("CARLOS_ASSET_CACHE_MAX", "1048576")
	if _, rec := armFromEnv(t, newAssetWorld(t), tiny); rec.calls != 1 || rec.store == nil {
		t.Fatalf("the override did not arm the cache (%d call(s))", rec.calls)
	}
}
