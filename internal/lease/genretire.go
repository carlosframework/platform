package lease

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Retirement (spec 2026-11-12 region HA storage generations, §8): after
// its switch, the new holder deletes the current objects of the replica
// generations no reader can need any more. Deletes are by bare key, so
// each leaves a delete marker: every version of the key is then
// noncurrent and the bucket's noncurrent-version rule expires it (7 days).
// A version is never deleted by id: deleting the current version would
// make an older one current again.

// AbandonedAge is how old every current object of an abandoned generation
// (a g-* prefix no head.json names) must be before retirement deletes it.
const AbandonedAge = 24 * time.Hour

// RetireGrace is how long past the restore window a history entry stays
// in head.json: the switch trims history at SnapshotRetention plus
// RetireGrace, and only what that trim drops is handed to retirement
// (left). Until then the entry is in history, so it is kept, never an
// abandoned candidate. The hour covers a point-in-time read that resolved
// the entry just before the switch that drops it. No box's clock is in
// it: every time the trim and retirement compare is the store's (see
// RetireGenerations).
const RetireGrace = time.Hour

// RetireStats is what one retirement pass did.
type RetireStats struct {
	// Retired is each generation whose current objects the pass deleted,
	// in name order: replicagen.Root for the root layout's LTX files.
	Retired []string
	// Objects is the number of current objects deleted (delete markers
	// written), across every generation, a partly retired one included.
	Objects int
	// Young is each abandoned generation kept because an object in it is
	// under AbandonedAge old.
	Young []string
}

// retireCandidate is a generation a pass may delete: left is true when it
// left head.json's history at this switch (deleted whatever its age);
// otherwise it is abandoned and goes only when every object is old.
type retireCandidate struct {
	name     string
	prefixes []string // the listings: the generation prefix, or the root's level directories
	left     bool
}

// RetireGenerations is one retirement pass over s3://bucket/loc for the
// holder of lock generation mine, whose switch wrote head (head names
// replicagen.Name(mine)). left is the history entries that switch dropped
// (the pre-trim history less what head keeps). st is the bucket as a
// release.Store (ListDirs and bare-key deletes), vs the same bucket by
// version (listings with LastModified). healthy is the holder's lease
// check; it runs before each generation, and a failure ends the pass. now
// is the store's time of the switch that wrote head (Take.SwitchedAt, the
// Date header of its PUT), never the box's clock.
//
// One ListDirs of loc/; then, for each generation that may go, one
// version listing (one per level directory for the root) and one bare
// DELETE per current key:
//
//   - g-<M> is never touched if M >= mine, nor any g- name that is not
//     replicagen.Valid; neither is listed.
//   - head's generation, its predecessor and every history entry stay.
//   - a generation in left is deleted.
//   - any other g-<M> (abandoned: a §4 step 5 412, or a generation an
//     earlier pass did not finish) is deleted only when every current
//     object in it is over AbandonedAge old.
//   - the root layout is a generation like the others once @root is not
//     in history: only its LTX files (<loc>/<level>/<min>-<max>.ltx, level
//     0 to 9) go, never lock.json, head.json, files/ or any g-*.
//
// A failed listing or delete leaves that generation for the next take
// and the pass goes on; the error joins every failure.
//
// Safety with a stale head (the invariant the pass rests on): head is
// what this holder's switch wrote, and the pass may run on after a newer
// holder (lock generation above mine) has switched, before healthy
// notices the lost lease. That is safe. Every later head names the
// generation its take created (above mine, so never a candidate) and a
// history that is this head's own generation and history, trimmed further
// by time: all in keep. An abandoned g-<M> below mine that this head does
// not name was never current after it, so no later head names it either.
// So nothing any later head names is deleted, whether healthy is checked
// before each generation, each delete, or never; the per-generation check
// only stops a lost holder sooner.
//
// Time: all retirement ages are store time. A history entry's ended_at
// was written by the switch that ended it, from that holder's store clock
// (storeclock.go: the store's Date plus the monotonic time since); the
// switch that wrote head trimmed history, and so chose left, by its own
// store clock; now, the abandoned-age cutoff, is the Date of that
// switch's PUT; and an abandoned generation's age is its objects'
// LastModified. No box's wall clock enters any of them, so a box whose
// clock is off, by any amount, deletes nothing still inside the window by
// the bucket's time. (The store's refusal of a request signed far off its
// clock is a provider property this no longer rests on.)
func RetireGenerations(ctx context.Context, st release.Store, vs VersionedStore, bucket, loc string, head Head, mine int64, left []HeadHistory, healthy func() error, now time.Time) (RetireStats, error) {
	var stats RetireStats
	if st == nil || vs == nil || healthy == nil || bucket == "" {
		return stats, errors.New("lease: retire generations: a store, a versioned store, a bucket and a health check are required")
	}
	if loc == "" || strings.HasSuffix(loc, "/") {
		return stats, fmt.Errorf("lease: retire generations: location %q: want a location without a trailing slash", loc)
	}
	if err := head.validate(); err != nil {
		return stats, fmt.Errorf("lease: retire generations: %w", err)
	}
	if mine <= 0 || head.Generation != replicagen.Name(mine) {
		return stats, fmt.Errorf("lease: retire generations: head.json names %s, the holder's lock generation is %d", head.Generation, mine)
	}
	if err := healthy(); err != nil {
		return stats, fmt.Errorf("lease: retire generations: %w", err)
	}
	keep := map[string]bool{head.Generation: true}
	if head.Predecessor != "" {
		keep[head.Predecessor] = true
	}
	for _, e := range head.History {
		keep[e.Generation] = true
	}
	gone := map[string]bool{}
	for _, e := range left {
		gone[e.Generation] = true
	}

	base := loc + "/"
	dirs, err := st.ListDirs(ctx, base)
	if err != nil {
		return stats, fmt.Errorf("lease: retire generations: list %s: %w", base, err)
	}
	var cands []retireCandidate
	var rootLevels []string
	for _, d := range dirs {
		name, ok := strings.CutPrefix(d, base)
		if !ok {
			continue
		}
		name = strings.TrimSuffix(name, "/")
		if isLevelDir(name) {
			rootLevels = append(rootLevels, d)
			continue
		}
		if name == replicagen.Root || !replicagen.Valid(name) || keep[name] {
			continue
		}
		m, err := strconv.ParseInt(strings.TrimPrefix(name, "g-"), 10, 64)
		if err != nil || m >= mine {
			continue
		}
		cands = append(cands, retireCandidate{name: name, prefixes: []string{replicagen.Prefix(loc, name)}, left: gone[name]})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].name < cands[j].name })
	if len(rootLevels) > 0 && !keep[replicagen.Root] {
		sort.Strings(rootLevels)
		cands = append(cands, retireCandidate{name: replicagen.Root, prefixes: rootLevels, left: gone[replicagen.Root]})
	}

	var errs []error
	for _, c := range cands {
		if err := ctx.Err(); err != nil {
			return stats, errors.Join(append(errs, fmt.Errorf("lease: retire generations: %w", err))...)
		}
		if err := healthy(); err != nil {
			return stats, errors.Join(append(errs, fmt.Errorf("lease: retire generations: before %s: %w", c.name, err))...)
		}
		n, retired, young, err := retireOne(ctx, st, vs, bucket, base, c, now)
		stats.Objects += n
		if retired {
			stats.Retired = append(stats.Retired, c.name)
		}
		if young {
			stats.Young = append(stats.Young, c.name)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("lease: retire %s/%s: %w", loc, c.name, err))
		}
	}
	return stats, errors.Join(errs...)
}

// retireOne lists c's current objects and deletes them by bare key: all of
// them if c left history, else only if every one is older than
// AbandonedAge (young true otherwise). n counts the keys deleted; retired
// is true when every one went.
func retireOne(ctx context.Context, st release.Store, vs VersionedStore, bucket, base string, c retireCandidate, now time.Time) (n int, retired, young bool, err error) {
	cutoff := now.Add(-AbandonedAge)
	var keys []string
	for _, p := range c.prefixes {
		versions, err := vs.ListVersions(ctx, bucket, p)
		if err != nil {
			return 0, false, false, err
		}
		for _, v := range versions {
			if !v.IsLatest || v.DeleteMarker || !strings.HasPrefix(v.Key, p) {
				continue
			}
			if c.name == replicagen.Root {
				if _, ok := parseLTXKey(base, v.Key); !ok {
					continue
				}
			}
			if !c.left && !v.LastModified.Before(cutoff) {
				young = true
			}
			keys = append(keys, v.Key)
		}
	}
	if young {
		return 0, false, true, nil
	}
	if len(keys) == 0 {
		return 0, false, false, nil
	}
	n, err = deleteKeys(ctx, st, keys)
	return n, err == nil, false, err
}

// retireDeletes is how many bare-key deletes a pass runs at once.
const retireDeletes = 8

// deleteKeys deletes each key by bare key (Store.Delete: a delete marker
// on a versioned bucket), at most retireDeletes at a time. n is how many
// went; the error joins every failure.
func deleteKeys(ctx context.Context, st release.Store, keys []string) (int, error) {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		n    int
		errs []error
	)
	sem := make(chan struct{}, retireDeletes)
	for _, k := range keys {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			err := st.Delete(ctx, k)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Errorf("delete %s: %w", k, err))
				return
			}
			n++
		}()
	}
	wg.Wait()
	return n, errors.Join(errs...)
}

// isLevelDir reports a Litestream level directory name: four lowercase
// hex digits, level 0 to SnapshotLevel (9), as the S3 client writes it.
func isLevelDir(name string) bool {
	_, ok := parseLTXKey("", name+"/0000000000000001-0000000000000001.ltx")
	return ok
}

// Retire runs one retirement pass (RetireGenerations) for h's take, once
// its switch has landed: the head that switch wrote, the history entries
// it dropped, h's lock generation, and as now the store's time of that
// switch (Take.SwitchedAt), never the box's clock. st and vs are the
// stores the take used; healthy is the lease check of whoever holds the
// lease now (the Replicator's Err once Replicate has spent h). Before a
// successful switch it is ErrGenerationNotSwitched; when the switch's
// store gave no time it is ErrNoStoreTime; neither makes a request.
func (h *Held) Retire(ctx context.Context, st release.Store, vs VersionedStore, healthy func() error) (RetireStats, error) {
	if h == nil || h.leaser == nil {
		return RetireStats{}, errors.New("lease: retire: no held lease")
	}
	h.mu.Lock()
	t := h.take
	h.mu.Unlock()
	if t == nil {
		return RetireStats{}, ErrGenerationNotSwitched
	}
	head, left, at, ok := t.switchedHead()
	if !ok {
		return RetireStats{}, ErrGenerationNotSwitched
	}
	if at.IsZero() {
		return RetireStats{}, ErrNoStoreTime
	}
	return RetireGenerations(ctx, st, vs, h.leaser.Bucket, t.loc, head, h.lockGen, left, healthy, at)
}

// leftHistory is the entries of h TrimHistory(h, now, window) drops:
// those whose EndedAt is not after now-window, in their order. The switch
// passes the same window to both (SnapshotRetention plus RetireGrace).
func leftHistory(h []HeadHistory, now time.Time, window time.Duration) []HeadHistory {
	cutoff := now.Add(-window)
	var out []HeadHistory
	for _, e := range h {
		if !e.EndedAt.After(cutoff) {
			out = append(out, e)
		}
	}
	return out
}
