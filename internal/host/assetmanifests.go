package host

import (
	"context"
	"slices"
	"sync"

	"github.com/carlosframework/platform/internal/release"
)

// assetManifestCache holds the asset paths each build declares (edge asset
// cache design §4.1), read from the bucket's release manifest with
// release.GetManifest. Never the staged copy under /opt/carlos/versions: an
// older binary may have re-marshalled it without the assets key.
//
// A manifest is immutable once shipped, so a build's paths are read once and
// kept, and only the paths are kept. A read that fails is not kept: that
// build publishes nothing until a later read succeeds. Only the builds a
// local route references are kept (prune, called by the edges file writer at
// the end of each pass), so what is held is bounded by twice the box's
// routes whatever the deploy history, and a rollback to a dropped build reads
// its manifest again.
type assetManifestCache struct {
	store release.Store

	mu    sync.Mutex
	byKey map[string][]string
}

func newAssetManifestCache(s release.Store) *assetManifestCache {
	return &assetManifestCache{store: s, byKey: map[string][]string{}}
}

func assetManifestKey(acct, app, version string) string {
	return acct + "/" + app + "/" + version
}

// paths answers build version of acct/app's declared asset paths, reading the
// bucket if it has not been read yet. False when the read fails; a build that
// declares nothing answers no paths and true. An empty version names no build
// and answers no paths without a read. A nil cache (not bound yet) reads
// nothing and answers false.
func (c *assetManifestCache) paths(ctx context.Context, acct, app, version string) ([]string, bool) {
	if c == nil {
		return nil, false
	}
	if version == "" {
		return nil, true
	}
	if p, ok := c.cached(acct, app, version); ok {
		return p, true
	}
	m, err := release.GetManifest(ctx, c.store, acct, app, version)
	if err != nil {
		return nil, false
	}
	var p []string
	if m.Assets != nil {
		p = slices.Clone(m.Assets.Paths)
	}
	c.mu.Lock()
	c.byKey[assetManifestKey(acct, app, version)] = p
	c.mu.Unlock()
	return slices.Clone(p), true
}

// cached is paths without a read: false when the build has not been read,
// or the cache is nil.
func (c *assetManifestCache) cached(acct, app, version string) ([]string, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.byKey[assetManifestKey(acct, app, version)]
	return slices.Clone(p), ok
}

// prune drops every build whose assetManifestKey is not in keep. A nil
// cache holds nothing to drop.
func (c *assetManifestCache) prune(keep map[string]bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.byKey {
		if !keep[k] {
			delete(c.byKey, k)
		}
	}
}

// all is a copy of every build held, by assetManifestKey; nil for a nil
// cache.
func (c *assetManifestCache) all() map[string][]string {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string][]string, len(c.byKey))
	for k, v := range c.byKey {
		out[k] = slices.Clone(v)
	}
	return out
}

// size is how many builds are held.
func (c *assetManifestCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.byKey)
}
