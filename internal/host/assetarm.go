package host

import (
	"log"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/edge"
)

// assetCacheDirName is the store's directory under $CARLOS_DATA_DIR (design
// §7).
const assetCacheDirName = "asset-cache"

// assetCacheBudget is the store's budget (design §7): CARLOS_ASSET_CACHE_MAX
// bytes when it is set to a positive integer, else the default for a data
// filesystem of total bytes (the smaller of 4 GiB and a tenth of it).
func assetCacheBudget(getenv func(string) string, total uint64) int64 {
	if v := strings.TrimSpace(getenv("CARLOS_ASSET_CACHE_MAX")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return assetcache.DefaultBudget(total)
}

// armEdgeAssetCache is the ready hook's arming (design §10): on a box with
// CARLOS_ASSET_CACHE=1 it opens the store at dataDir/asset-cache and hands
// enable (the edge's EnableAssetCache) the store and policy, the one policy
// the edges file loop fills (drift D12). Unarmed, or with no policy, it does
// nothing and the edge forwards as today. Only a successful open lets the
// edges file writer publish the policy's assets blocks (assetPolicy.active),
// so a Statfs or Open error, logged, leaves the box exactly as if it were
// unarmed: no edge cache and nothing published. It returns the store it
// handed over, or nil.
func armEdgeAssetCache(getenv func(string) string, dataDir string, fs assetcache.FS, policy *assetPolicy, enable func(*assetcache.Store, edge.LocalAssets)) *assetcache.Store {
	if !assetCacheArmed(getenv) || policy == nil {
		return nil
	}
	dir := filepath.Join(dataDir, assetCacheDirName)
	total, _, err := fs.Space(dataDir)
	if err != nil {
		log.Printf("agent: asset cache off: free space of %s: %v", dataDir, err)
		return nil
	}
	budget := assetCacheBudget(getenv, total)
	s, err := assetcache.Open(assetcache.Config{Dir: dir, Budget: budget, FS: fs})
	if err != nil {
		log.Printf("agent: asset cache off: %v", err)
		return nil
	}
	st := s.Stats()
	log.Printf("agent: asset cache armed at %s (budget %d bytes, %d entries on disk)", dir, budget, st.Entries)
	// The edge first, then the gate: by the time a far edge reads this
	// box's assets blocks, its edge can answer and acknowledge the fills.
	enable(s, policy)
	policy.allowPublication()
	return s
}
