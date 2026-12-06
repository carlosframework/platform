package appconfig

// The agent's cache of which instances of an app have an overlay (S3
// polling 5 design §3.2). SyncExec runs many times an hour on a box (the
// fast converge loop, configGenTick, every wake), and each pass used to list
// apps/<a>/<b>/instances-config/ once per app. With the change index armed,
// a pass serves that listing from this index while the app's scope has not
// moved and the last listing is younger than the backstop.
//
// The cache only ever certifies "nothing to do". A route whose render from a
// cached host set would write, replace or remove its file, or restart its
// unit, is resolved again from a live listing in the same pass before
// anything happens (Confirm, and SyncExec's route loop). The per-host GET of
// an overlay named by the listing is never cached.

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// OverlayIndex is one process's cache of instances-config/ listings, keyed by
// (account, app) and gated by the change index. It is safe for concurrent
// use; every SyncExec pass of the agent shares the one index, so a listing
// any pass makes stands in for the next pass's.
type OverlayIndex struct {
	gate *release.ReadGate
	now  func() time.Time

	mu    sync.Mutex
	hosts map[[2]string]map[string]bool
	// stamps count the stores per app. A pass that memoized a cached answer
	// sees the stamp move when a listing is stored after it (its own
	// Confirm), and takes that listing as live for the rest of the pass.
	stamps map[[2]string]uint64
	seq    uint64
}

// NewOverlayIndex gates listings on w with maxAge as the longest a listing
// stands in for the next one (release.ChangeIndexBackstop on the agent). A
// nil w makes every call list, as without the index.
func NewOverlayIndex(w *release.ChangeWatch, maxAge time.Duration) *OverlayIndex {
	return &OverlayIndex{
		gate:   release.NewReadGate(w, maxAge),
		now:    time.Now,
		hosts:  map[[2]string]map[string]bool{},
		stamps: map[[2]string]uint64{},
	}
}

// WithOverlayIndex serves one SyncExec pass's instance overlay listings from
// ix while their app's scope is unchanged. Nil leaves the pass listing every
// app, as without the option.
func WithOverlayIndex(ix *OverlayIndex) SyncOption {
	return func(o *syncOptions) { o.overlays = ix }
}

// overlayScope is the change-index scope every instances-config/ key of the
// app bumps (release.ChangeScope of apps/<a>/<b>/...).
func overlayScope(acct, app string) string {
	return strings.TrimSuffix(release.AppPrefix(acct, app), "/")
}

// lookup answers the app's host set: from the index when the gate says the
// scope is not due (cached true), otherwise from a listing it stores. stamp
// is the store the answer came from.
func (ix *OverlayIndex) lookup(ctx context.Context, s release.Store, acct, app string) (hosts map[string]bool, cached bool, stamp uint64, err error) {
	scope := overlayScope(acct, app)
	now := ix.now()
	gen, due := ix.gate.Due(scope, now)
	if !due {
		ix.mu.Lock()
		h, ok := ix.hosts[[2]string{acct, app}]
		stamp = ix.stamps[[2]string{acct, app}]
		ix.mu.Unlock()
		if ok {
			return h, true, stamp, nil
		}
	}
	hosts, stamp, err = ix.list(ctx, s, acct, app, scope, gen, now)
	return hosts, false, stamp, err
}

// list reads the app's instances-config/ live. gen is the generation Due
// returned before the read, as ReadGate requires: a write landing during the
// listing leaves the scope due. A failed listing forgets the scope's mark
// (an unmarked scope is due, so the next lookup lists again) and stores
// nothing. The gate holds a mark only for an app the host map holds: marks
// and host sets change together under ix.mu, so retain, which walks the
// host map, frees every mark.
func (ix *OverlayIndex) list(ctx context.Context, s release.Store, acct, app, scope string, gen uint64, now time.Time) (map[string]bool, uint64, error) {
	hosts, err := instanceOverlays(ctx, s, acct, app)
	if err != nil {
		ix.gate.Forget(scope)
		return nil, 0, err
	}
	k := [2]string{acct, app}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.seq++
	stamp := ix.seq
	ix.hosts[k] = hosts
	ix.stamps[k] = stamp
	ix.gate.Mark(scope, gen, now, true)
	return hosts, stamp, nil
}

// stored is the app's last stored listing and its stamp.
func (ix *OverlayIndex) stored(acct, app string) (map[string]bool, uint64, bool) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	h, ok := ix.hosts[[2]string{acct, app}]
	return h, ix.stamps[[2]string{acct, app}], ok
}

// Confirm lists the app's instances-config/ live, stores the result and marks
// the scope, whatever the gate says. A loader that served a cached answer for
// the app earlier in its pass sees the new store and resolves every later
// call for the app from it. An error means nothing was stored: the caller
// leaves the route as it is.
func (ix *OverlayIndex) Confirm(ctx context.Context, s release.Store, acct, app string) error {
	scope := overlayScope(acct, app)
	now := ix.now()
	gen, _ := ix.gate.Due(scope, now)
	_, _, err := ix.list(ctx, s, acct, app, scope, gen, now)
	return err
}

// retain drops every app not in apps from the index, its host set and its
// gate mark, so the cache is bounded by the apps routed on the box rather
// than by every app the agent has ever served. Only a pass that saw the
// complete route set may call it (newRouteOverlays: no WithRouteFilter): a
// filtered pass's routes are a subset, and pruning by them would evict
// active apps. Evicting is always safe, since an app missing from the index
// is listed live at its next lookup.
func (ix *OverlayIndex) retain(apps map[[2]string]bool) {
	if ix == nil {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	for k := range ix.hosts {
		if !apps[k] {
			delete(ix.hosts, k)
			delete(ix.stamps, k)
			ix.gate.Forget(overlayScope(k[0], k[1]))
		}
	}
}
