package edge

import (
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/registry"
)

// Arming and the sweep (edge asset cache design §6, §7, §10; plan 3 Task 7).
//
// Not acceptance: Task 5's and Task 6's scenes (one Edge, a real plan 2
// store, a fake policy or a fake home), armed through EnableAssetCache
// rather than by setting the edge's state directly. Task 9 is the two-edge
// acceptance gate.

// armForTest arms e through the production entry point and stops its sweep
// loop when the test ends.
func armForTest(t *testing.T, e *Edge, s *assetcache.Store, local LocalAssets) {
	t.Helper()
	e.EnableAssetCache(s, local)
	t.Cleanup(e.stopAssetSweep)
}

// openStoreAt opens a store on dir, the way a restarted box reopens its
// cache directory.
func openStoreAt(t *testing.T, dir string) *assetcache.Store {
	t.Helper()
	st, err := assetcache.Open(assetcache.Config{Dir: dir, Budget: 1 << 30, FS: bigFS{}})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return st
}

// publishOwner lands betty's edges file with laHost owned by acct/app under
// gen, confirmed now.
func (s *farScene) publishOwner(t *testing.T, acct, app, gen string) {
	t.Helper()
	putJSON(t, s.m.s, "control/edges/betty.json", fmt.Sprintf(
		`{"v":1,"box":"betty","eip":%q,"hosts":{%q:{"role":"home","account":%q,"app":%q,`+
			`"assets":{"paths":["/assets/"],"gen":%q,"at":%d,"primary":%q}}}}`,
		s.eip, laHost, acct, app, gen, time.Now().Unix(), laHost))
	refreshHomeMap(t, s.m)
}

func TestUnarmedEdgeForwardsAsToday(t *testing.T) {
	t.Run("a fresh edge is unarmed", func(t *testing.T) {
		e, err := New(openReg(t), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.probers.Stop)
		if e.assets.Load() != nil {
			t.Fatal("New armed the asset cache")
		}
	})
	t.Run("local", func(t *testing.T) {
		s := newLAScene(t, assetOK(laBody))
		s.e.assets.Store(nil) // as New leaves it: no EnableAssetCache
		// The second request may be the shared LRU's (today's behaviour for
		// a cacheable response); neither is the asset cache's.
		for i := 0; i < 2; i++ {
			rec := s.get(t, "/assets/app.js")
			if rec.Code != http.StatusOK || rec.Body.String() != laBody {
				t.Fatalf("request %d = %d %q", i, rec.Code, rec.Body.String())
			}
			if v := rec.Header().Values("Carlos-Cache"); len(v) > 0 {
				t.Fatalf("an unarmed edge answered Carlos-Cache %q", v)
			}
			if i == 0 && s.b.n.Load() != 1 {
				t.Fatalf("the first request was not proxied (the app saw %d)", s.b.n.Load())
			}
		}
		if st := s.store.Stats(); st.Entries != 0 {
			t.Fatalf("an unarmed edge stored %+v", st)
		}
	})
	t.Run("far", func(t *testing.T) {
		s := newFarScene(t, assetOK(laBody))
		s.e.assets.Store(nil)
		for i := 0; i < 2; i++ {
			rec := s.get(t, "/assets/app.js")
			if rec.Code != http.StatusOK || rec.Body.String() != laBody {
				t.Fatalf("request %d = %d %q", i, rec.Code, rec.Body.String())
			}
			if v := rec.Header().Values("Carlos-Cache"); len(v) > 0 {
				t.Fatalf("an unarmed edge answered Carlos-Cache %q", v)
			}
		}
		if seen := s.rec.get(); seen.n != 2 || seen.fill != "" || seen.hop != "1" {
			t.Fatalf("home saw n=%d fill=%q hop=%q, want two plain hops", seen.n, seen.fill, seen.hop)
		}
		if st := s.store.Stats(); st.Entries != 0 {
			t.Fatalf("an unarmed edge stored %+v", st)
		}
	})
	t.Run("a nil store leaves it off", func(t *testing.T) {
		s := newFarScene(t, assetOK(laBody))
		s.e.assets.Store(nil)
		s.e.EnableAssetCache(nil, nil)
		if s.e.assets.Load() != nil {
			t.Fatal("EnableAssetCache(nil) armed the edge")
		}
		rec := s.get(t, "/assets/app.js")
		if v := rec.Header().Values("Carlos-Cache"); len(v) > 0 || s.rec.get().fill != "" {
			t.Fatalf("Carlos-Cache %q, fill %q after a nil store", v, s.rec.get().fill)
		}
	})
}

func TestSweepDropsAnOldGeneration(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		s := newLAScene(t, assetOK(laBody))
		armForTest(t, s.e, s.store, s.local)
		wantCache(t, s.get(t, "/assets/a.js"), "miss")
		wantCache(t, s.get(t, "/assets/b.js"), "miss")
		// A purge: the route row and the policy both move to a new token.
		purged := laAssets()
		purged.Gen = "fedcba9876543210"
		s.local.set(laHost, purged)
		s.setRouteGen(t, purged.Gen)
		wantCache(t, s.get(t, "/assets/a.js"), "miss") // stored under the new generation
		if n := s.e.sweepAssets(time.Now()); n != 2 {
			t.Fatalf("sweep dropped %d entries, want the 2 of the old generation", n)
		}
		old := assetcache.Key{Account: "abc", App: "shop", Gen: laGen, Host: laHost, Path: "/assets/a.js"}
		if _, ok := s.store.Get(old); ok {
			t.Fatal("an old-generation entry survived the sweep")
		}
		cur := old
		cur.Gen = purged.Gen
		if _, ok := s.store.Get(cur); !ok {
			t.Fatal("the sweep dropped the current generation's entry")
		}
		wantCache(t, s.get(t, "/assets/a.js"), "hit")
	})
	t.Run("far", func(t *testing.T) {
		s := newFarScene(t, assetOK(laBody))
		armForTest(t, s.e, s.store, nil)
		wantCache(t, s.get(t, "/assets/a.js"), "miss")
		if n := s.e.sweepAssets(time.Now()); n != 0 {
			t.Fatalf("sweep dropped %d current entries", n)
		}
		s.publishOwner(t, "abc", "shop", "fedcba9876543210")
		if n := s.e.sweepAssets(time.Now()); n != 1 {
			t.Fatalf("sweep dropped %d entries, want the old generation's 1", n)
		}
		if st := s.store.Stats(); st.Entries != 0 {
			t.Fatalf("after the sweep the store holds %+v", st)
		}
	})
}

func TestSweepDropsAChangedOwner(t *testing.T) {
	t.Run("local app", func(t *testing.T) {
		s := newLAScene(t, assetOK(laBody))
		armForTest(t, s.e, s.store, s.local)
		wantCache(t, s.get(t, "/assets/a.js"), "miss")
		moved := laAssets()
		moved.App = "other"
		s.local.set(laHost, moved)
		if n := s.e.sweepAssets(time.Now()); n != 1 {
			t.Fatalf("sweep dropped %d entries, want the old owner's 1", n)
		}
	})
	t.Run("local account", func(t *testing.T) {
		s := newLAScene(t, assetOK(laBody))
		armForTest(t, s.e, s.store, s.local)
		wantCache(t, s.get(t, "/assets/a.js"), "miss")
		moved := laAssets()
		moved.Account = "xyz"
		s.local.set(laHost, moved)
		if n := s.e.sweepAssets(time.Now()); n != 1 {
			t.Fatalf("sweep dropped %d entries, want the old owner's 1", n)
		}
	})
	t.Run("far", func(t *testing.T) {
		s := newFarScene(t, assetOK(laBody))
		armForTest(t, s.e, s.store, nil)
		wantCache(t, s.get(t, "/assets/a.js"), "miss")
		s.publishOwner(t, "xyz", "shop", laGen)
		if n := s.e.sweepAssets(time.Now()); n != 1 {
			t.Fatalf("sweep dropped %d entries, want the old owner's 1", n)
		}
	})
}

// A host neither authority catches for any more (its home stopped
// publishing, or the policy no longer catches it) is swept too.
func TestSweepDropsAHostNothingCatches(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		s := newLAScene(t, assetOK(laBody))
		armForTest(t, s.e, s.store, s.local)
		wantCache(t, s.get(t, "/assets/a.js"), "miss")
		s.local.mu.Lock()
		delete(s.local.hosts, laHost)
		s.local.mu.Unlock()
		if n := s.e.sweepAssets(time.Now()); n != 1 {
			t.Fatalf("sweep dropped %d entries, want 1", n)
		}
	})
	t.Run("far", func(t *testing.T) {
		s := newFarScene(t, assetOK(laBody))
		armForTest(t, s.e, s.store, nil)
		wantCache(t, s.get(t, "/assets/a.js"), "miss")
		putJSON(t, s.m.s, "control/edges/betty.json", fmt.Sprintf(`{"v":1,"box":"betty","eip":%q,"hosts":{}}`, s.eip))
		refreshHomeMap(t, s.m)
		if n := s.e.sweepAssets(time.Now()); n != 1 {
			t.Fatalf("sweep dropped %d entries, want 1", n)
		}
	})
}

// notReadyLocal is a policy that has not taken its first settled snapshot.
type notReadyLocal struct{ fakeLocalAssets }

func (*notReadyLocal) AssetsReady() bool { return false }

// Before either authority has given its first answer, nothing it would
// answer for can be judged, so a sweep keeps the warm store whole (§7).
func TestSweepKeepsEverythingBeforeTheFirstAnswers(t *testing.T) {
	t.Run("home map not read", func(t *testing.T) {
		s := newFarScene(t, assetOK(laBody))
		armForTest(t, s.e, s.store, nil)
		wantCache(t, s.get(t, "/assets/a.js"), "miss")
		s.e.homes.Store(newHomeMap(s.m.s, "annie"))
		if n := s.e.sweepAssets(time.Now()); n != 0 {
			t.Fatalf("sweep dropped %d entries before the first hosts read", n)
		}
		if st := s.store.Stats(); st.Entries != 1 {
			t.Fatalf("store = %+v, want the entry kept", st)
		}
	})
	t.Run("policy not settled", func(t *testing.T) {
		s := newLAScene(t, assetOK(laBody))
		armForTest(t, s.e, s.store, s.local)
		wantCache(t, s.get(t, "/assets/a.js"), "miss")
		armForTest(t, s.e, s.store, &notReadyLocal{fakeLocalAssets{hosts: map[string]HostAssets{}, builds: map[string]bool{}}})
		if n := s.e.sweepAssets(time.Now()); n != 0 {
			t.Fatalf("sweep dropped %d entries before the policy's first snapshot", n)
		}
	})
}

// The loop EnableAssetCache starts sweeps on its own (every 5 minutes in
// production; shortened here).
func TestSweepLoopRunsOnItsTicker(t *testing.T) {
	s := newLAScene(t, assetOK(laBody))
	s.e.enableAssetCache(s.store, s.local, 10*time.Millisecond)
	t.Cleanup(s.e.stopAssetSweep)
	wantCache(t, s.get(t, "/assets/a.js"), "miss")
	moved := laAssets()
	moved.Gen = "fedcba9876543210"
	s.local.set(laHost, moved)
	deadline := time.Now().Add(5 * time.Second)
	for s.store.Stats().Entries != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the sweep loop never dropped the old generation: %+v", s.store.Stats())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if assetSweepEvery != 5*time.Minute {
		t.Fatalf("assetSweepEvery = %v, want the spec's 5 minutes", assetSweepEvery)
	}
}

// setRouteGen rewrites laHost's route row with gen and reloads the edge.
func (s *laScene) setRouteGen(t *testing.T, gen string) {
	t.Helper()
	if err := s.reg.Upsert(registry.Route{Host: laHost, Kind: "instance", Addr: s.b.srv.Listener.Addr().String(),
		Status: "ready", Account: "abc", App: "shop", AssetGen: gen, Version: laBuild}); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
}

// D13 (§7 "after a restart"): a box restarts with a warm store and a fresh
// home map. Until the map's first hosts read a far request gets no disk
// answer and today's unresolved-host behaviour; after it the warm entry is
// caught and an uncaught path forwards.
func TestServesNothingBeforeTheFirstHomeMapRead(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	dir := filepath.Join(t.TempDir(), "asset-cache")
	armForTest(t, s.e, openStoreAt(t, dir), nil)
	wantCache(t, s.get(t, "/assets/app.js"), "miss")
	if n := s.rec.get().n; n != 1 {
		t.Fatalf("the home saw %d requests filling, want 1", n)
	}

	// The restart: the store reopened from its directory, the map empty.
	warm := openStoreAt(t, dir)
	if st := warm.Stats(); st.Entries != 1 {
		t.Fatalf("the reopened store holds %+v, want the warm entry", st)
	}
	fresh := newHomeMap(s.m.s, "annie")
	s.e.homes.Store(fresh)
	armForTest(t, s.e, warm, nil)

	for _, path := range []string{"/assets/app.js", "/index.html"} {
		rec := s.get(t, path)
		if rec.Code != http.StatusNotFound || rec.Header().Get("Carlos-Cache") != "" {
			t.Fatalf("%s before the first read = %d (Carlos-Cache %q), want the unknown-host 404",
				path, rec.Code, rec.Header().Get("Carlos-Cache"))
		}
	}
	if n := s.rec.get().n; n != 1 {
		t.Fatalf("the home saw %d requests before the first read, want none past the fill", n)
	}
	if n := s.e.sweepAssets(time.Now()); n != 0 {
		t.Fatalf("a sweep before the first read dropped %d entries", n)
	}

	refreshHomeMap(t, fresh)
	rec := s.get(t, "/assets/app.js")
	wantCache(t, rec, "hit")
	if rec.Body.String() != laBody {
		t.Fatalf("hit body = %q", rec.Body.String())
	}
	if n := s.rec.get().n; n != 1 {
		t.Fatalf("the hit reached the home (%d requests)", n)
	}
	if rec := s.get(t, "/index.html"); rec.Code != http.StatusOK || rec.Header().Get("Carlos-Cache") != "" {
		t.Fatalf("an uncaught path after the read = %d (Carlos-Cache %q), want a plain backhaul",
			rec.Code, rec.Header().Get("Carlos-Cache"))
	}
	if seen := s.rec.get(); seen.n != 2 || seen.fill != "" {
		t.Fatalf("home saw n=%d fill=%q, want the uncaught path forwarded as a plain hop", seen.n, seen.fill)
	}
}

func TestSweepAssetsKeepsPageKeys(t *testing.T) {
	s := newLAScene(t, assetOK(laBody))
	armForTest(t, s.e, s.store, s.local)
	// Both authorities are ready and name neither key below.
	asset := assetcache.Key{Account: "abc", App: "shop", Gen: "oldgen", Host: laHost, Path: "/assets/old.js"}
	page := assetcache.Key{Account: "abc", App: "shop", Gen: "page:x:1:a", Host: laHost, Path: "/"}
	for _, k := range []assetcache.Key{asset, page} {
		f, err := s.store.Reserve(k, 4)
		if err != nil {
			t.Fatalf("Reserve: %v", err)
		}
		if _, err := f.Write([]byte("body")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		m := assetcache.Meta{Header: serveHeader(), Lifetime: time.Hour, Expires: time.Now().Add(time.Hour)}
		if err := f.Commit(m, false); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	}
	if n := s.e.sweepAssets(time.Now()); n != 1 {
		t.Fatalf("sweep dropped %d entries, want only the asset key", n)
	}
	if _, ok := s.store.Get(asset); ok {
		t.Fatal("the asset key survived the sweep")
	}
	if _, ok := s.store.Get(page); !ok {
		t.Fatal("the page key was swept")
	}
}
