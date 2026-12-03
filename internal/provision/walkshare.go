package provision

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// WalkShare is one pass's record listing, read once and handed to the legs
// of that pass the fresh-read rules allow to reuse it (fleet first
// reconcile plan, Task 5, "Fresh-read rules"). On a fleet box each record
// walk lists the account's whole apps subtree over the store door, and a
// pass made one walk per leg.
//
// It holds listings only: the account set (accounts/ and every account
// manifest) and the key listings under apps/. Never a record body or an
// incarnation slot: every leg GETs each record it acts on itself, so a body
// that changed after the listing is seen by every leg.
//
// It holds a listing only when it read cleanly: no listing error, no
// unreadable manifest, no partial app listing. Anything less is listed again
// by the next leg, as before. Its life is the caller's: one reconcile hold,
// or the boot walk to the end of the first tick. Nothing here expires it,
// and nothing is kept across passes.
//
// A nil *WalkShare shares nothing: every method lists, as before.
type WalkShare struct {
	mu     sync.Mutex
	at     time.Time           // when the earliest read it holds began
	known  map[string]bool     // the account set; nil until read cleanly
	lists  map[string][]string // keys by listing: wholeTree, or the sub
	reused int
}

// wholeTree is the listing key of a store listed whole (List("apps/")): one
// listing answers every sub.
const wholeTree = ""

// NewWalkShare returns an empty share.
func NewWalkShare() *WalkShare { return &WalkShare{lists: map[string][]string{}} }

// ListedAt reports when the earliest read the share holds began; ok is false
// while it holds nothing. A pass that took anything from the share read the
// bucket as of this time, not as of its own start.
func (w *WalkShare) ListedAt() (at time.Time, ok bool) {
	if w == nil {
		return time.Time{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at, !w.at.IsZero()
}

// Reused reports how many listings the share has answered.
func (w *WalkShare) Reused() int {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reused
}

func (w *WalkShare) noteLocked(start time.Time) {
	if w.at.IsZero() || start.Before(w.at) {
		w.at = start
	}
}

// accounts is knownAccountsNaming through w: the share's account set if it
// holds one, else a fresh read, kept when it read cleanly.
func (w *WalkShare) accounts(ctx context.Context, s release.Store) (known, failed map[string]bool, err error) {
	if w == nil {
		return knownAccountsNaming(ctx, s)
	}
	w.mu.Lock()
	if w.known != nil {
		known = maps.Clone(w.known)
		w.reused++
		w.mu.Unlock()
		return known, map[string]bool{}, nil
	}
	w.mu.Unlock()
	start := time.Now()
	known, failed, err = knownAccountsNaming(ctx, s)
	if err == nil && len(failed) == 0 {
		w.mu.Lock()
		if w.known == nil {
			w.known = maps.Clone(known)
			w.noteLocked(start)
		}
		w.mu.Unlock()
	}
	return known, failed, err
}

// subtree is listAppSubtree through w. A store listed whole answers every
// sub from one listing; a bucket-shaped one, or the fleet door, is listed
// per sub, and its listing depends on the account set, so it is shared only
// under the share's own account set.
func (w *WalkShare) subtree(ctx context.Context, s release.Store, known map[string]bool, sub string) (keys []string, partial bool, err error) {
	if w == nil {
		return listAppSubtree(ctx, s, known, sub)
	}
	id := wholeTree
	if release.HasBucketListDirs(s) || release.HasAccountListDirs(s) {
		// Walked per sub (the fleet door's walk too, listDoorApps): one
		// sub's listing never answers another's.
		id = sub
	}
	w.mu.Lock()
	usable := id == wholeTree || (w.known != nil && maps.Equal(w.known, known))
	if got, ok := w.lists[id]; ok && usable {
		keys = slices.Clone(got)
		w.reused++
		w.mu.Unlock()
		return keys, false, nil
	}
	w.mu.Unlock()
	start := time.Now()
	keys, partial, err = listAppSubtree(ctx, s, known, sub)
	if err == nil && !partial && usable {
		w.mu.Lock()
		if _, ok := w.lists[id]; !ok {
			w.lists[id] = slices.Clone(keys)
			w.noteLocked(start)
		}
		w.mu.Unlock()
	}
	return keys, partial, err
}

// liveWalk is the pass's shared walk (cfg.Walk) for a scan over s: nil over
// a record view snapshot, whose reads are the snapshot's (S3 change-index
// §4.3), so a snapshot pass neither takes from nor fills the share.
func (cfg ReconcileConfig) liveWalk(s release.Store) *WalkShare {
	if onSnapshot(s) {
		return nil
	}
	return cfg.Walk
}
