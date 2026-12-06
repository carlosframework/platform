package host

import (
	"log"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/pageindex"
	"github.com/carlosframework/platform/internal/registry"
)

// pageCacheDirName is the page index's mark directory under
// $CARLOS_DATA_DIR. Only marks live here; page bytes stay in asset-cache.
const pageCacheDirName = "page-cache"

// pageCacheArmed reports whether this box opted in with CARLOS_PAGE_CACHE=1.
func pageCacheArmed(getenv func(string) string) bool {
	return getenv("CARLOS_PAGE_CACHE") == "1"
}

// armEdgePageCache arms the page cache over the asset store: with
// CARLOS_PAGE_CACHE=1 and a store it opens the index (marks under
// dataDir/page-cache) and hands it to enable (the edge's PublishPageIndex)
// through handoff, the edge's ArmUnlessStopping (nil runs it at once). It
// returns the index it handed over, or nil when unarmed, with no store,
// when the index will not open, or once the edge's shutdown began; none of
// those fails the agent. The caller reloads the edge after a handoff
// (ReloadAfterPageArm), outside it.
//
// noStore reports that there was no asset store to open over. The caller
// (armEdgeCaches) ends the page-cache-opening state for it only when no
// asset cache is configured; a configured store that failed to open, like
// a mark directory or index that will not open, leaves the opt-in marks
// unread, so the state stays and every instance stays off the LRU.
func armEdgePageCache(getenv func(string) string, dataDir string, store *assetcache.Store, enable func(*pageindex.Index), handoff func(func()) bool) (x *pageindex.Index, noStore bool) {
	if !pageCacheArmed(getenv) || !handOff(handoff, func() {}) {
		return nil, false
	}
	if store == nil {
		log.Printf("agent: page cache needs the asset cache")
		return nil, true
	}
	dir := filepath.Join(dataDir, pageCacheDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("agent: page cache off: %v (instances stay off the LRU: their opt-in marks are unread)", err)
		return nil, false
	}
	x, err := pageindex.Open(pageindex.Config{Store: store, MarkDir: dir})
	if err != nil {
		log.Printf("agent: page cache off: %v (instances stay off the LRU: their opt-in marks are unread)", err)
		return nil, false
	}
	if !handOff(handoff, func() { enable(x) }) {
		log.Printf("agent: page cache not armed: the edge is shutting down")
		return nil, false
	}
	log.Printf("agent: page cache armed (marks at %s)", dir)
	return x, false
}

// currentInputsSource is what answers a route's current inputs: the exec
// backend. RetainInputs forgets the reads of departed instances.
type currentInputsSource interface {
	CurrentInputs(registry.Route) (string, bool)
	RetainInputs(keep func(host string) bool)
}

// wireCurrentInputs gives the shared edge cache the backend's answer, and
// the backend the edge's word on which hosts are still on the box.
func wireCurrentInputs(c *edge.Cache, src currentInputsSource) {
	c.SetCurrentInputs(src.CurrentInputs)
	c.SetRetainInputs(src.RetainInputs)
}
