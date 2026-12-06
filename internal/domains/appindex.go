package domains

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// AppIndex is the domains pass's view of apps/ kept between passes (S3
// polling 5 design §3.3), so an idle pass need not list the whole tree. Per
// app directory apps/<a>/<b>/ it holds what the apps steps read: the
// directory's top-level object keys, one marker key per child directory
// (apps/<a>/<b>/<child>/, which appKeyOwner parses like any key under it, so
// an app with only logs/ still has its owner) and every key under
// channels/canary/. Keys are kept for every account directory, known or
// not: appKeyOwner filters by the known set at use.
//
// It is refreshed by the change index's app scopes. Beside the keys it keeps
// the generation it last applied for every apps/ scope the watch has
// observed, including scopes whose listing came back empty: the index never
// drops an entry, so an empty answer is recorded, not treated as unknown.
//
// The index can be stale (a lost bump; a write under a data prefix, which
// never bumps), up to the backstop. Reconcile therefore trusts it only to
// say "nothing to do": any planned change sends the pass to a fresh flat
// listing. These rails are fail-safe only, not a tenancy boundary.
//
// Safe for concurrent use; the mutex is held across the listings, since one
// domains loop is its only caller.
type AppIndex struct {
	mu        sync.Mutex
	keys      map[[2]string][]string // (account dir, app dir) -> its keys, sorted
	applied   map[string]uint64      // apps/<a>/<b> scope -> generation applied
	builtAt   time.Time
	needBuild bool
}

// NewAppIndex is an empty index: its first Keys builds.
func NewAppIndex() *AppIndex {
	return &AppIndex{keys: map[[2]string][]string{}, applied: map[string]uint64{}}
}

// Keys answers the pass's apps keys, building or refreshing the index first.
// A build (index never built, last build backstop old or older, or a refresh
// failed since) polls the watch, notes every observed app scope's
// generation, lists apps/ flat and applies every noted scope, keys or none.
// A refresh polls the watch and, for every apps/ scope whose observed
// generation differs from the applied one or was never applied, notes the
// generation, lists the app directory one level (ListTop), lists
// channels/canary/ when the directory has channels/, replaces the app's keys
// and applies the noted generation. A generation is always noted before its
// listing, so a write the listing missed leaves a bump the next poll sees.
//
// Any refresh error marks the index for a build on the next call and is
// returned: the caller walks flat this pass. built is true when this call
// listed apps/ flat.
func (ix *AppIndex) Keys(ctx context.Context, s release.Store, w *release.ChangeWatch, now time.Time, backstop time.Duration) (keys []string, built bool, err error) {
	if w == nil {
		return nil, false, errors.New("domains: app index: no change watch")
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.builtAt.IsZero() || ix.needBuild || now.Sub(ix.builtAt) >= backstop {
		if _, err := w.Poll(ctx); err != nil {
			ix.needBuild = true
			return nil, false, fmt.Errorf("domains: app index: poll the change index: %w", err)
		}
		keys, err := ix.buildLocked(ctx, s, w, now)
		if err != nil {
			return nil, false, err
		}
		return keys, true, nil
	}
	if err := ix.refreshLocked(ctx, s, w); err != nil {
		ix.needBuild = true
		return nil, false, err
	}
	return ix.allLocked(), false, nil
}

// rebuild is a build from a flat apps/ listing without a new poll: the
// observation of the poll this pass already made is noted before the
// listing, so the fence holds. Reconcile's live pass reads its keys through
// it, so the walk it pays for also renews the index. It returns the whole
// listing, unfiltered, which is what the live pass reads.
func (ix *AppIndex) rebuild(ctx context.Context, s release.Store, w *release.ChangeWatch, now time.Time) ([]string, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	var obs map[string]uint64
	ok := false
	if w != nil {
		obs, ok = w.Observed()
	}
	keys, err := s.List(ctx, "apps/")
	if err != nil {
		ix.needBuild = true
		return nil, err
	}
	if !ok {
		// Nothing to note the listing against: use it for this pass and
		// build afresh on the next.
		ix.needBuild = true
		return keys, nil
	}
	ix.applyBuildLocked(keys, obs, now)
	return keys, nil
}

// buildLocked notes the watch's observation, then lists apps/ flat.
func (ix *AppIndex) buildLocked(ctx context.Context, s release.Store, w *release.ChangeWatch, now time.Time) ([]string, error) {
	obs, ok := w.Observed()
	if !ok {
		ix.needBuild = true
		return nil, errors.New("domains: app index: the change watch is unusable")
	}
	keys, err := s.List(ctx, "apps/")
	if err != nil {
		ix.needBuild = true
		return nil, fmt.Errorf("domains: app index: list apps/: %w", err)
	}
	ix.applyBuildLocked(keys, obs, now)
	return ix.allLocked(), nil
}

// applyBuildLocked replaces the index with a flat listing taken after obs was
// noted, and applies every noted app scope at its noted generation.
func (ix *AppIndex) applyBuildLocked(keys []string, obs map[string]uint64, now time.Time) {
	ix.keys = map[[2]string][]string{}
	for dir, ks := range indexShape(keys) {
		ix.keys[dir] = ks
	}
	ix.applied = map[string]uint64{}
	for scope, gen := range obs {
		if _, ok := appScopeDir(scope); ok {
			ix.applied[scope] = gen
		}
	}
	ix.builtAt = now
	ix.needBuild = false
}

// refreshLocked lists every app scope that moved since it was applied.
func (ix *AppIndex) refreshLocked(ctx context.Context, s release.Store, w *release.ChangeWatch) error {
	tl, ok := release.AsTopLister(s)
	if !ok {
		return errors.New("domains: app index: the store has no ListTop")
	}
	if _, err := w.Poll(ctx); err != nil {
		return fmt.Errorf("domains: app index: poll the change index: %w", err)
	}
	obs, ok := w.Observed()
	if !ok {
		return errors.New("domains: app index: the change watch is unusable")
	}
	for _, scope := range slices.Sorted(maps.Keys(obs)) {
		dir, ok := appScopeDir(scope)
		if !ok {
			continue
		}
		gen := obs[scope] // noted before the listing
		if old, applied := ix.applied[scope]; applied && old == gen {
			continue
		}
		prefix := scope + "/"
		files, dirs, err := tl.ListTop(ctx, prefix)
		if err != nil {
			return fmt.Errorf("domains: app index: list %s: %w", prefix, err)
		}
		ks := make([]string, 0, len(files)+len(dirs))
		ks = append(ks, files...)
		ks = append(ks, dirs...)
		if slices.Contains(dirs, prefix+"channels/") {
			canary, err := s.List(ctx, prefix+"channels/canary/")
			if err != nil {
				return fmt.Errorf("domains: app index: list %schannels/canary/: %w", prefix, err)
			}
			ks = append(ks, canary...)
		}
		ks = indexShape(ks)[dir] // the build's shape, whatever the store answered
		if len(ks) == 0 {
			delete(ix.keys, dir)
		} else {
			ix.keys[dir] = ks
		}
		ix.applied[scope] = gen
	}
	return nil
}

// allLocked is every key the index holds, sorted as a flat listing is.
func (ix *AppIndex) allLocked() []string {
	var out []string
	for _, ks := range ix.keys {
		out = append(out, ks...)
	}
	slices.Sort(out)
	return out
}

// appScopeDir is the app directory of an apps/<a>/<b> change scope.
func appScopeDir(scope string) ([2]string, bool) {
	rest, ok := strings.CutPrefix(scope, "apps/")
	if !ok {
		return [2]string{}, false
	}
	a, b, ok := strings.Cut(rest, "/")
	if !ok || a == "" || b == "" || strings.Contains(b, "/") {
		return [2]string{}, false
	}
	return [2]string{a, b}, true
}

// indexShape files keys under apps/ by app directory, in the index's shape:
// each top-level object, one marker per child directory and every key under
// channels/canary/. Keys outside an app directory are dropped (appKeyOwner
// reads none of them).
func indexShape(keys []string) map[[2]string][]string {
	sets := map[[2]string]map[string]bool{}
	add := func(dir [2]string, k string) {
		if sets[dir] == nil {
			sets[dir] = map[string]bool{}
		}
		sets[dir][k] = true
	}
	for _, key := range keys {
		rest, ok := strings.CutPrefix(key, "apps/")
		if !ok {
			continue
		}
		parts := strings.SplitN(rest, "/", 3)
		if len(parts) < 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			continue
		}
		dir := [2]string{parts[0], parts[1]}
		prefix := "apps/" + parts[0] + "/" + parts[1] + "/"
		child, _, nested := strings.Cut(parts[2], "/")
		if !nested {
			add(dir, key)
			continue
		}
		add(dir, prefix+child+"/")
		if strings.HasPrefix(parts[2], "channels/canary/") && !strings.HasSuffix(key, "/") {
			add(dir, key)
		}
	}
	out := make(map[[2]string][]string, len(sets))
	for dir, set := range sets {
		out[dir] = slices.Sorted(maps.Keys(set))
	}
	return out
}
