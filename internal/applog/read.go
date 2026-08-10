package applog

import (
	"context"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// ReadWindow assembles one app's merged timeline from the bucket: every
// box's chunks whose hour directories intersect [f.Since, f.Until], decoded,
// filtered through f, merged in (ts, box, seq) order. Hour pruning happens
// at the PREFIX level — an hour outside the window is never listed, which
// is what makes a 1h read over 7d of history cheap (spec §3).
//
// collectCap bounds memory against a pathological window: past it the
// OLDEST records go (the tail is what a log reader came for), and the
// second return says so. Store errors fail the read — a partial answer
// that looks whole is the one thing this must never produce.
func ReadWindow(ctx context.Context, s release.Store, acct, app string, f Filter, collectCap int) ([]Record, bool, error) {
	boxDirs, err := s.ListDirs(ctx, Prefix(acct, app))
	if err != nil {
		return nil, false, err
	}
	trimmed := false
	perBox := make([][]Record, 0, len(boxDirs))
	for _, boxDir := range boxDirs {
		hourDirs, err := s.ListDirs(ctx, boxDir)
		if err != nil {
			return nil, false, err
		}
		var recs []Record
		for _, hourDir := range hourDirs { // lexically sorted = chronological
			if !hourIntersects(hourNameOfDir(hourDir), f.Since, f.Until) {
				continue
			}
			keys, err := s.List(ctx, hourDir)
			if err != nil {
				return nil, false, err
			}
			for _, key := range keys { // lexically sorted = seq order
				body, _, err := s.Get(ctx, key)
				if err != nil {
					return nil, false, err
				}
				chunk, err := DecodeChunk(body)
				if err != nil {
					return nil, false, err
				}
				for _, r := range chunk {
					if f.Match(r) {
						recs = append(recs, r)
					}
				}
				if over := len(recs) - collectCap; over > 0 {
					recs = recs[over:]
					trimmed = true
				}
			}
		}
		perBox = append(perBox, recs)
	}
	merged := MergeRecords(perBox...)
	if over := len(merged) - collectCap; over > 0 {
		merged = merged[over:]
		trimmed = true
	}
	return merged, trimmed, nil
}

// hourIntersects reports whether the hour directory named hour overlaps
// [since, until] (zero = unbounded). Unparsable names never match — an
// alien directory is not silently read as data.
func hourIntersects(hour string, since, until time.Time) bool {
	start, err := time.ParseInLocation(hourFormat, hour, time.UTC)
	if err != nil {
		return false
	}
	end := start.Add(time.Hour)
	if !since.IsZero() && !end.After(since) {
		return false
	}
	if !until.IsZero() && start.After(until) {
		return false
	}
	return true
}

// hourNameOfDir extracts the final path segment of a "/"-terminated prefix.
func hourNameOfDir(dir string) string {
	trimmed := strings.TrimSuffix(dir, "/")
	if i := strings.LastIndexByte(trimmed, '/'); i >= 0 {
		return trimmed[i+1:]
	}
	return trimmed
}
