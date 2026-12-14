package edge

import (
	"log"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
)

// assetSweepEvery is how often an armed edge sweeps its store (design §6,
// plan 3 global constraints: every 5 minutes).
const assetSweepEvery = 5 * time.Minute

// EnableAssetCache arms the edge asset cache (design §10): s is the box's
// disk store, local the home's own catch (internal/host's asset policy, the
// same one its edges file writer fills, drift D12). It starts the sweep loop,
// which runs for the life of the process. A nil s leaves the cache off and
// changes nothing. Called once, from the agent's ready hook; a second call
// replaces the first and stops its sweep.
func (e *Edge) EnableAssetCache(s *assetcache.Store, local LocalAssets) {
	if s == nil {
		return
	}
	e.enableAssetCache(s, local, assetSweepEvery)
}

// enableAssetCache is EnableAssetCache with the sweep interval as a seam.
func (e *Edge) enableAssetCache(s *assetcache.Store, local LocalAssets, every time.Duration) {
	done := make(chan struct{})
	var once sync.Once
	st := &assetState{store: s, local: local, stop: func() { once.Do(func() { close(done) }) }}
	if old := e.assets.Swap(st); old != nil && old.stop != nil {
		old.stop()
	}
	go e.assetSweepLoop(st, every, done)
}

// stopAssetSweep stops the current sweep loop, if one runs. Tests only: in
// production the loop lives as long as the process.
func (e *Edge) stopAssetSweep() {
	if st := e.assets.Load(); st != nil && st.stop != nil {
		st.stop()
	}
}

func (e *Edge) assetSweepLoop(st *assetState, every time.Duration, done <-chan struct{}) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if n := e.sweepAssets(st.clock()); n > 0 {
				log.Printf("edge: asset cache sweep dropped %d entries no longer current", n)
			}
			e.retainImageKeys()
			// The page index's records whose objects the store no longer
			// has (EnablePageCache), on the same tick.
			if x := e.pages.Load(); x != nil {
				if n := x.Sweep(); n > 0 {
					log.Printf("edge: page cache sweep dropped %d pages the store no longer holds", n)
				}
			}
		}
	}
}

// assetsReadier is a LocalAssets that can say whether it holds its first
// settled answer. internal/host's policy implements it; a LocalAssets that
// does not is taken as ready.
type assetsReadier interface {
	AssetsReady() bool
}

// sweepAssets drops every entry whose generation or owner is no longer
// current (design §6): it keeps a key only when the home's own catch
// (local.For) or the home map (AssetsFor) answers for its host with the same
// account, app and generation. Everything else is garbage: a purged
// generation, a host that changed owner, a host nothing catches for any
// more, and a far host whose home has not been heard from within the hour.
// It returns how many entries it dropped.
//
// Until both authorities have given their first answer (the home map's first
// successful hosts read, the policy's first settled snapshot) a sweep drops
// nothing: neither has said anything about a host yet, and a box that
// restarts keeps its warm store for when they do (§7, drift D13).
func (e *Edge) sweepAssets(now time.Time) int {
	st := e.assets.Load()
	if st == nil || st.store == nil {
		return 0
	}
	m := e.homes.Load()
	if m != nil && !m.snapshot().read {
		return 0
	}
	if r, ok := st.local.(assetsReadier); ok && !r.AssetsReady() {
		return 0
	}
	same := func(a HostAssets, k assetcache.Key) bool {
		return a.Account == k.Account && a.App == k.App && a.Gen == k.Gen
	}
	return st.store.Retain(func(k assetcache.Key) bool {
		if assetcache.IsPageKey(k) {
			return true
		}
		if st.local != nil {
			if a, ok := st.local.For(k.Host); ok && same(a, k) {
				return true
			}
		}
		a, ok := m.AssetsFor(k.Host, now)
		return ok && same(a, k)
	})
}
