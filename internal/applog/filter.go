package applog

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Filter is the read-side match: zero values mean "no constraint", so the
// zero Filter matches everything. Applied console-side (spec §6) so the
// whole window never crosses the wire just to be discarded.
type Filter struct {
	Since  time.Time // inclusive; zero = unbounded
	Until  time.Time // inclusive; zero = unbounded
	Stream string
	Host   string
	// Level is a threshold, not an exact match: "warn" admits warn and
	// error. A record with no level NEVER satisfies a set threshold —
	// levels are never guessed (spec §4), so an unleveled record cannot
	// claim to clear a bar it never set.
	Level  string
	Grep   *regexp.Regexp    // matched against Msg
	Fields map[string]string // every listed key must be present and equal
	// Keep, when set, is one more test a record must pass: a predicate the
	// fields above cannot say (the console's protection matches). Match
	// runs it, so ReadWindow applies it inside the read, before any cap
	// trims the window. It must be safe for concurrent use.
	Keep func(Record) bool
}

// Match reports whether r survives f.
func (f Filter) Match(r Record) bool {
	if !f.Since.IsZero() && r.TS.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && r.TS.After(f.Until) {
		return false
	}
	if f.Stream != "" && r.Stream != f.Stream {
		return false
	}
	if f.Host != "" && r.Host != f.Host {
		return false
	}
	if f.Level != "" {
		want := levelRank(f.Level)
		got := levelRank(r.Level)
		if got < 0 || got < want {
			return false
		}
	}
	if f.Grep != nil && !f.Grep.MatchString(r.Msg) {
		return false
	}
	for k, v := range f.Fields {
		if r.Fields[k] != v {
			return false
		}
	}
	if f.Keep != nil && !f.Keep(r) {
		return false
	}
	return true
}

// MergeRecords folds per-source slices into one timeline ordered by
// (TS, Box, Seq). Per-box order is exact (Seq is monotonic per box);
// cross-box order is best-effort by box clock with a deterministic
// tiebreak — the only promise the spec makes (§4).
func MergeRecords(slices ...[]Record) []Record {
	var out []Record
	for _, s := range slices {
		out = append(out, s...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.TS.Equal(b.TS) {
			return a.TS.Before(b.TS)
		}
		if a.Box != b.Box {
			return a.Box < b.Box
		}
		return a.Seq < b.Seq
	})
	return out
}

// ParseTimeArg reads a -since/-until value: RFC3339, or a Go duration
// shorthand ("15m", "1h") meaning that long before now. Empty is the zero
// time (no constraint), not an error.
func ParseTimeArg(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return time.Time{}, fmt.Errorf("negative duration %q", s)
		}
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("cannot parse %q: want RFC3339 (2026-08-10T11:00:00Z) or a duration (15m, 1h)", s)
}

// ParseFieldArg reads one -field k=v argument.
func ParseFieldArg(s string) (k, v string, err error) {
	k, v, ok := strings.Cut(s, "=")
	if !ok || k == "" {
		return "", "", fmt.Errorf("cannot parse field %q: want key=value", s)
	}
	return k, v, nil
}
