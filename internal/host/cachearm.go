package host

import (
	"context"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/pageindex"
)

// edgeCacheTarget is the edge armEdgeCaches arms: *edge.Edge.
type edgeCacheTarget interface {
	EnableAssetCache(*assetcache.Store, edge.LocalAssets)
	PublishPageIndex(*pageindex.Index)
	ReloadAfterPageArm()
	SetPageCacheOpening(bool)
	OnServing(func())
	ArmUnlessStopping(func()) bool
	EnableImageResize(edge.ImageResizeConfig)
}

// armEdgeCaches arms the edge asset cache (armEdgeAssetCache), then the page
// cache over its store (armEdgePageCache), then image resizing, which keeps
// its copies there (armEdgeImageResize), once the edge serves, and returns at
// once. The ready hook calls it right after the edge-rules gate,
// before anything hands the edge to a request handler, because nothing listens on :80
// or :443 until that hook returns: assetcache.Open reads every entry's
// .meta and pageindex.Open deletes every page object the store holds, and
// on the flagship hub (34,555 entries) the two held the bind for 37 s, past
// the release gate's 20 s (v0.47.0, amadan discussion #421).
//
// The work starts from the edge's serving notification (OnServing), after
// the public listeners are taken and served, so no open, deletion or
// publication happens while the edge cannot answer. Before that, here, with
// the page cache configured, it sets the page-cache-opening state: until
// the index is published every instance route stays off the LRU (lookups
// and stores both), because the opt-in marks on disk are not read yet and
// an opted-in instance must never use the LRU (page cache design §5.3).
// Otherwise, until each open finishes the edge serves as with that cache
// off, and the edges file publishes no assets block (assetPolicy.active).
//
// Each final in-memory handoff (EnableAssetCache with the publication
// permit; PublishPageIndex) runs under edge.ArmUnlessStopping, so it either
// lands before the graceful shutdown begins or not at all; the opens and
// the reload run outside it. A page cache with no asset cache configured
// under it ends the opening state the same way (the edge then serves as
// with the page cache off). Every failure keeps it, because the opt-in
// marks stay unread: a configured asset store that will not open (Statfs,
// Open), a mark directory or index that will not open; and so does the
// shutdown. Every instance then stays off the LRU for the process's life. Shutdown never waits for the work: an open still running when
// the process exits is abandoned, which is safe on disk because Open only
// removes what is broken or orphaned and the next Open rebuilds its index
// from the files. The returned channel closes when arming is over.
func armEdgeCaches(ctx context.Context, getenv func(string) string, dataDir string, fs assetcache.FS, policy *assetPolicy, images imageHelper, e edgeCacheTarget) <-chan struct{} {
	done := make(chan struct{})
	pages := pageCacheArmed(getenv)
	if pages {
		e.SetPageCacheOpening(true)
	}
	e.OnServing(func() {
		defer close(done)
		store := armEdgeAssetCache(getenv, dataDir, fs, policy, e.EnableAssetCache, e.ArmUnlessStopping)
		x, noStore := armEdgePageCache(getenv, dataDir, store, e.PublishPageIndex, e.ArmUnlessStopping)
		switch {
		case x != nil:
			e.ReloadAfterPageArm()
		case noStore && !assetCacheConfigured(getenv, policy):
			// No asset cache by configuration: no page cache this
			// process, as with CARLOS_PAGE_CACHE off.
			e.ArmUnlessStopping(func() { e.SetPageCacheOpening(false) })
		}
		// Last, as it may wait for the image helper.
		if store != nil {
			armEdgeImageResize(ctx, getenv, images, e.EnableImageResize, e.ArmUnlessStopping)
		}
	})
	return done
}

// handOff runs f through handoff (the edge's ArmUnlessStopping), or at once
// when handoff is nil, and reports whether it ran.
func handOff(handoff func(func()) bool, f func()) bool {
	if handoff == nil {
		f()
		return true
	}
	return handoff(f)
}
