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
// dataDir/page-cache) and hands it to enable (the edge's EnablePageCache).
// It returns the index, or nil when unarmed, with no store, or when the
// index will not open; none of those fails the agent.
func armEdgePageCache(getenv func(string) string, dataDir string, store *assetcache.Store, enable func(*pageindex.Index)) *pageindex.Index {
	if !pageCacheArmed(getenv) {
		return nil
	}
	if store == nil {
		log.Printf("agent: page cache needs the asset cache")
		return nil
	}
	dir := filepath.Join(dataDir, pageCacheDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("agent: page cache off: %v", err)
		return nil
	}
	x, err := pageindex.Open(pageindex.Config{Store: store, MarkDir: dir})
	if err != nil {
		log.Printf("agent: page cache off: %v", err)
		return nil
	}
	log.Printf("agent: page cache armed (marks at %s)", dir)
	enable(x)
	return x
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
