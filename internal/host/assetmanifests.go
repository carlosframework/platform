package host

import (
	"context"
	"slices"
	"sync"

	"github.com/carlosframework/platform/internal/release"
)

// assetManifestCache holds the asset paths and image sizes each build
// declares (edge asset cache design §4.1, edge image resize spec §4), read from the bucket's release manifest with
// release.GetManifest. Never the staged copy under /opt/carlos/versions: an
// older binary may have re-marshalled it without the assets key.
//
// A manifest is immutable once shipped, so a build's declaration is read once
// and kept, and only the declaration is kept. A read that fails is not kept: that
// build publishes nothing until a later read succeeds. Only the builds a
// local route references are kept (prune, called by the edges file writer at
// the end of each pass), so what is held is bounded by twice the box's
// routes whatever the deploy history, and a rollback to a dropped build reads
// its manifest again.
type assetManifestCache struct {
	store release.Store

	mu    sync.Mutex
	byKey map[string]release.Assets
}

func newAssetManifestCache(s release.Store) *assetManifestCache {
	return &assetManifestCache{store: s, byKey: map[string]release.Assets{}}
}

func assetManifestKey(acct, app, version string) string {
	return acct + "/" + app + "/" + version
}

// cloneAssets is a deep copy, so no caller shares the cache's slices.
func cloneAssets(a release.Assets) release.Assets {
	a.Paths = slices.Clone(a.Paths)
	a.Sizes = slices.Clone(a.Sizes)
	return a
}

// declared answers build version of acct/app's asset declaration, reading the
// bucket if it has not been read yet. False when the read fails; a build that
// declares nothing answers the zero value and true. An empty version names no
// build and answers the same without a read. A nil cache (not bound yet)
// reads nothing and answers false.
func (c *assetManifestCache) declared(ctx context.Context, acct, app, version string) (release.Assets, bool) {
	if c == nil {
		return release.Assets{}, false
	}
	if version == "" {
		return release.Assets{}, true
	}
	if a, ok := c.held(acct, app, version); ok {
		return a, true
	}
	m, err := release.GetManifest(ctx, c.store, acct, app, version)
	if err != nil {
		return release.Assets{}, false
	}
	var a release.Assets
	if m.Assets != nil {
		a = cloneAssets(*m.Assets)
	}
	c.mu.Lock()
	c.byKey[assetManifestKey(acct, app, version)] = a
	c.mu.Unlock()
	return cloneAssets(a), true
}

// held is declared without a read: false when the build has not been read,
// or the cache is nil.
func (c *assetManifestCache) held(acct, app, version string) (release.Assets, bool) {
	if c == nil {
		return release.Assets{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.byKey[assetManifestKey(acct, app, version)]
	return cloneAssets(a), ok
}

// paths is declared's paths alone.
func (c *assetManifestCache) paths(ctx context.Context, acct, app, version string) ([]string, bool) {
	a, ok := c.declared(ctx, acct, app, version)
	return a.Paths, ok
}

// cached is held's paths alone.
func (c *assetManifestCache) cached(acct, app, version string) ([]string, bool) {
	a, ok := c.held(acct, app, version)
	return a.Paths, ok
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

// all is a copy of every held build's paths, by assetManifestKey; nil for a
// nil cache.
func (c *assetManifestCache) all() map[string][]string {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string][]string, len(c.byKey))
	for k, v := range c.byKey {
		out[k] = slices.Clone(v.Paths)
	}
	return out
}

// size is how many builds are held.
func (c *assetManifestCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.byKey)
}
