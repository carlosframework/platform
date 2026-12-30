package lease

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

// A restore to an earlier moment (#2137). It holds what had arrived at the
// store by then. The uploads are merged within the hour and removed, and the
// merged file arrives later than they did: a restore that goes by when files
// arrived stops before it, and leaves out uploads that were there. So a
// merged file is dated by the upload it ends at, for as long as anything
// listed ends there too (DateMerged).
//
// Every reader that restores to a moment asks AtMoment, and restores from the
// listing it gives back.

// Moment is a restore to an earlier moment.
type Moment struct {
	// Files is the listing to restore from, with its merged files dated.
	Files []ltx.FileInfo
	// MayStopShort: only a merged file goes on past the restore's end, and
	// nothing says when the changes in it were made. Some may have been there
	// by that moment.
	MayStopShort bool
}

// MomentGapError is a restore to a moment that stops before a file that had
// arrived by then, with the files between them gone.
type MomentGapError struct {
	Reach, Next ltx.TXID // where the restore would end, and that file's start
}

func (e *MomentGapError) Error() string {
	return fmt.Sprintf("a restore to that moment ends at %s, and the next file starts at %s: %v", e.Reach, e.Next, ErrChainGap)
}

func (e *MomentGapError) Unwrap() error { return ErrChainGap }

// AtMoment judges a restore to at, which is not zero, from infos, a listing
// of rd that dates each file by its arrival. It refuses every moment of a
// backup whose numbers two boxes used, and one that a gap keeps the restore
// from reaching. With no error the restore may still not exist: a plan that
// fails is the restore's own answer to give.
func AtMoment(ctx context.Context, rd ReplicaReader, infos []ltx.FileInfo, at time.Time) (Moment, error) {
	m := Moment{Files: DateMerged(infos)}
	plan, err := litestream.CalcRestorePlan(ctx, &pinnedLTX{infos: m.Files}, 0, at, slog.Default())
	if err != nil || len(plan) == 0 {
		return m, nil
	}
	if err := (&hiddenCheck{rd: rd, infos: infos, made: map[fileKey]time.Time{}}).reused(ctx); err != nil {
		return Moment{}, err
	}
	m.MayStopShort, err = stopsShort(m.Files, plan[len(plan)-1].MaxTXID, at)
	return m, err
}

// DateMerged is infos with every merged file dated by the first arrival of a
// file that ends at the same number: it holds nothing newer than that one.
// An upload inside it that arrived later dates it instead, for as long as it is
// there, and a file nothing else ends with keeps its own arrival. So a restore
// to a moment can stop early, but holds no change made after it.
func DateMerged(infos []ltx.FileInfo) []ltx.FileInfo {
	out := slices.Clone(infos)
	var uploads []ltx.FileInfo
	for _, f := range out {
		if f.Level == 0 {
			uploads = append(uploads, f)
		}
	}
	slices.SortFunc(uploads, func(a, b ltx.FileInfo) int { return cmp.Compare(a.MinTXID, b.MinTXID) })
	ends := map[ltx.TXID]time.Time{} // when a file ending there had arrived
	for level := 0; level < litestream.SnapshotLevel; level++ {
		for i, f := range out {
			if f.Level != level {
				continue
			}
			date, ok := ends[f.MaxTXID]
			if !ok {
				continue
			}
			j, _ := slices.BinarySearchFunc(uploads, f.MinTXID, func(u ltx.FileInfo, id ltx.TXID) int { return cmp.Compare(u.MinTXID, id) })
			for ; j < len(uploads) && uploads[j].MinTXID <= f.MaxTXID; j++ {
				if u := uploads[j]; u.MaxTXID <= f.MaxTXID && u.CreatedAt.After(date) {
					date = u.CreatedAt
				}
			}
			if date.Before(f.CreatedAt) {
				out[i].CreatedAt = date
			}
		}
		for _, f := range out {
			if t, ok := ends[f.MaxTXID]; f.Level == level && (!ok || f.CreatedAt.Before(t)) {
				ends[f.MaxTXID] = f.CreatedAt
			}
		}
	}
	return out
}

// stopsShort says that nothing dates the changes in the file that goes on where
// a restore to at ends. It is false for a restore that holds everything that had
// arrived: nothing goes on, or the next upload does and came later.
func stopsShort(infos []ltx.FileInfo, reach ltx.TXID, at time.Time) (bool, error) {
	var by, next *ltx.FileInfo // the first that had arrived, and the one that goes on
	for i, f := range infos {
		if f.MaxTXID <= reach {
			continue
		}
		if f.CreatedAt.Before(at) && (by == nil || f.MinTXID < by.MinTXID) {
			by = &infos[i]
		}
		// One that goes on from the end itself, an upload before a merge.
		order := func(f ltx.FileInfo) (ltx.TXID, int) { return max(f.MinTXID, reach+1), f.Level }
		if next == nil {
			next = &infos[i]
			continue
		}
		start, level := order(f)
		if s, l := order(*next); start < s || start == s && level < l {
			next = &infos[i]
		}
	}
	if by != nil {
		return false, &MomentGapError{Reach: reach, Next: by.MinTXID}
	}
	return next != nil && (next.Level > 0 || next.MinTXID > reach+1), nil
}
