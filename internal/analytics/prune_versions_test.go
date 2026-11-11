package analytics

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The original order remains available after deletion, just as an opaque S3
// continuation can point to a version that the preceding page deleted.
type versionPruneStore struct {
	*pruneStore
	versions                             []release.ObjectVersion
	removed                              map[release.ObjectVersion]bool
	markers                              [][2]string
	deleted                              []release.ObjectVersion
	listDenied, deleteDenied, dirsDenied bool
	pageHook                             func([]release.ObjectVersion) []release.ObjectVersion
	deleteHook                           func([]release.ObjectVersion) error
}

func newVersionPruneStore(t *testing.T) *versionPruneStore {
	return &versionPruneStore{pruneStore: newPruneStore(t), removed: map[release.ObjectVersion]bool{}}
}

func (s *versionPruneStore) add(key string, n int, marker bool) {
	for i := 0; i < n; i++ {
		s.versions = append(s.versions, release.ObjectVersion{Key: key, VersionID: fmt.Sprintf("v%d", i), IsDeleteMarker: marker && i == 0})
	}
	slices.SortStableFunc(s.versions, func(a, b release.ObjectVersion) int { return strings.Compare(a.Key, b.Key) })
}

func (s *versionPruneStore) ListVersionDirsWithCount(_ context.Context, prefix string) ([]string, int, error) {
	if s.dirsDenied {
		return nil, 1, release.ErrVersionAccessDenied
	}
	seen := map[string]bool{}
	for _, v := range s.versions {
		if s.removed[v] {
			continue
		}
		rest, ok := strings.CutPrefix(v.Key, prefix)
		if !ok {
			continue
		}
		child, _, ok := strings.Cut(rest, "/")
		if ok {
			seen[prefix+child+"/"] = true
		}
	}
	var dirs []string
	for d := range seen {
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)
	return dirs, 1, nil
}

func (s *versionPruneStore) ListVersionsPage(_ context.Context, prefix, keyMarker, versionMarker string, limit int) ([]release.ObjectVersion, string, string, error) {
	s.markers = append(s.markers, [2]string{keyMarker, versionMarker})
	if s.listDenied {
		return nil, "", "", release.ErrVersionAccessDenied
	}
	start := 0
	if versionMarker != "" {
		found := false
		for i, v := range s.versions {
			if v.Key == keyMarker && v.VersionID == versionMarker {
				start = i + 1
				found = true
				break
			}
		}
		if !found {
			return nil, "", "", fmt.Errorf("unknown continuation %q %q", keyMarker, versionMarker)
		}
	}
	var available []release.ObjectVersion
	for _, v := range s.versions[start:] {
		if strings.HasPrefix(v.Key, prefix) && !s.removed[v] {
			available = append(available, v)
		}
	}
	page := available[:min(limit, len(available))]
	nextKey, nextVersion := "", ""
	if len(available) > limit {
		last := page[len(page)-1]
		nextKey, nextVersion = last.Key, last.VersionID
	}
	if s.pageHook != nil {
		page = s.pageHook(page)
	}
	return page, nextKey, nextVersion, nil
}

func (s *versionPruneStore) DeleteVersions(_ context.Context, versions []release.ObjectVersion) error {
	if s.deleteDenied {
		return release.ErrVersionAccessDenied
	}
	if s.deleteHook != nil {
		return s.deleteHook(versions)
	}
	for _, v := range versions {
		s.deleted = append(s.deleted, v)
		s.removed[v] = true
	}
	return nil
}

func TestPruneVersionsBoundariesForConfiguredRetention(t *testing.T) {
	for _, retention := range []int{30, 400} {
		t.Run(fmt.Sprintf("%d days", retention), func(t *testing.T) {
			s := newVersionPruneStore(t)
			for _, age := range []int{retention - 1, retention, retention + 1} {
				s.add(dayAgo(t, "acme", "shop", "b1", age), 2, true)
			}
			stats, _ := runPrune(t, s, PruneOptions{RetentionDays: retention, PageSize: 2})
			if stats.VersionsDeleted != 2 || stats.KeysDeleted != 1 || stats.Deleted != 2 {
				t.Fatalf("stats=%+v", stats)
			}
			for _, age := range []int{retention - 1, retention} {
				key := dayAgo(t, "acme", "shop", "b1", age)
				for _, v := range s.versions {
					if v.Key == key && s.removed[v] {
						t.Fatalf("retained age %d version was deleted: %+v", age, v)
					}
				}
			}
		})
	}
}

func TestPruneVersionsBoundariesAndHiddenTrees(t *testing.T) {
	s := newVersionPruneStore(t)
	for _, age := range []int{399, 400, 401} {
		s.add(dayAgo(t, "acme", "shop", "b1", age), 3, true)
	}
	hidden := dayAgo(t, "hidden", "gone", "b2", 401)
	s.add(hidden, 4, true) // no current keys anywhere in this account/app/box
	protected := []string{"apps/acme/shop/logs/b1/2025-01-01.json", "apps/acme/shop/analytics/b1/2025-01-01.json", "apps/acme/shop/analytics/b1/days/2025-00-01.json", "apps/acme/shop/analytics/b1/days/2025-01-01.json/nested"}
	for _, k := range protected {
		s.add(k, 2, true)
	}
	stats, logs := runPrune(t, s, PruneOptions{RetentionDays: 400, PageSize: 2})
	if stats.VersionsDeleted != 7 || stats.KeysDeleted != 2 || stats.Deleted != 7 || stats.Apps != 2 || stats.Boxes != 2 || s.pageCalls != 0 {
		t.Fatalf("stats=%+v current pages=%d", stats, s.pageCalls)
	}
	if stats.Malformed != 4 || !logs.has("skipped malformed") {
		t.Fatalf("malformed=%d logs=%v", stats.Malformed, logs.lines)
	}
	for _, v := range s.deleted {
		expired, valid := pruneEligible(strings.TrimSuffix(v.Key, v.Key[strings.LastIndex(v.Key, "/")+1:]), v.Key, RetentionCutoff(pruneNow, 400))
		if !valid || !expired {
			t.Fatalf("deleted ineligible %+v", v)
		}
	}
	for _, v := range s.versions {
		if slices.Contains(protected, v.Key) && s.removed[v] {
			t.Fatalf("deleted protected %+v", v)
		}
	}
	if !slices.ContainsFunc(s.markers, func(m [2]string) bool { return m[0] == hidden && m[1] != "" }) {
		t.Fatalf("never resumed inside hidden key: %v", s.markers)
	}
	again, _ := runPrune(t, s, PruneOptions{RetentionDays: 400, PageSize: 2})
	if again.Deleted != 0 {
		t.Fatalf("second pass=%+v", again)
	}
}

func TestPruneVersionsDryRunAndCaps(t *testing.T) {
	for _, dry := range []bool{false, true} {
		t.Run(fmt.Sprint(dry), func(t *testing.T) {
			s := newVersionPruneStore(t)
			key := dayAgo(t, "acme", "shop", "b1", 401)
			s.add(key, 9, true)
			stats, _ := runPrune(t, s, PruneOptions{RetentionDays: 400, DryRun: dry, PageSize: 2, MaxDeletes: 5})
			if stats.NextBox != "apps/acme/shop/analytics/b1/days/" {
				t.Fatalf("cursor=%q", stats.NextBox)
			}
			if dry {
				if stats.WouldDelete != 5 || stats.VersionsWouldDelete != 5 || stats.KeysWouldDelete != 1 || len(s.deleted) != 0 {
					t.Fatalf("dry=%+v", stats)
				}
			} else {
				if stats.VersionsDeleted != 5 || stats.KeysDeleted != 1 {
					t.Fatalf("cap=%+v", stats)
				}
				next, _ := runPrune(t, s, PruneOptions{RetentionDays: 400, StartAt: stats.NextBox, PageSize: 2})
				if next.VersionsDeleted != 4 {
					t.Fatalf("resume=%+v", next)
				}
			}
		})
	}
	s := newVersionPruneStore(t)
	s.add(dayAgo(t, "acme", "shop", "b1", 401), 10, true)
	stats, _ := runPrune(t, s, PruneOptions{RetentionDays: 400, PageSize: 2, MaxKeys: 3})
	if stats.Listed != 3 || stats.VersionsDeleted != 3 || stats.NextBox == "" {
		t.Fatalf("listing cap=%+v", stats)
	}
}

func TestPruneVersionsAccessDeniedFallsBackOnce(t *testing.T) {
	for _, where := range []string{"discovery", "listing", "deletion", "partial deletion"} {
		t.Run(where, func(t *testing.T) {
			s := newVersionPruneStore(t)
			for _, box := range []string{"b1", "b2"} {
				old := dayAgo(t, "acme", "shop", box, 401)
				s.add(old, 3, true)
				putKey(t, s, old)
				keep := dayAgo(t, "acme", "shop", box, 400)
				s.add(keep, 2, false)
				putKey(t, s, keep)
			}
			adjacent := "apps/acme/shop/analytics/b1/2025-01-01.json"
			s.add(adjacent, 2, false)
			putKey(t, s, adjacent)
			switch where {
			case "discovery":
				s.dirsDenied = true
			case "listing":
				s.listDenied = true
			case "deletion":
				s.deleteDenied = true
			case "partial deletion":
				s.deleteHook = func(vs []release.ObjectVersion) error {
					failed := map[release.ObjectVersion]error{}
					for i, v := range vs {
						if i == 0 {
							s.removed[v] = true
							s.deleted = append(s.deleted, v)
						} else {
							failed[v] = release.ErrVersionAccessDenied
						}
					}
					return &release.VersionDeleteError{Failed: failed}
				}
			}
			logs := &pruneLog{}
			stats, err := Prune(context.Background(), s, pruneNow, PruneOptions{RetentionDays: 400, PageSize: 8, Logf: logs.logf})
			if !errors.Is(err, release.ErrVersionAccessDenied) || stats.Errors != 1 || len(s.deletes) != 2 || stats.KeysDeleted != 2 {
				t.Fatalf("stats=%+v err=%v deletes=%v", stats, err, s.deletes)
			}
			warnings := 0
			for _, l := range logs.lines {
				if strings.Contains(l, "noncurrent versions remain") {
					warnings++
				}
			}
			perm := "s3:ListBucketVersions"
			if strings.Contains(where, "deletion") {
				perm = "s3:DeleteObjectVersion"
			}
			if warnings != 1 || !logs.has(perm) {
				t.Fatalf("logs=%v", logs.lines)
			}
			if where == "partial deletion" && stats.VersionsDeleted != 1 {
				t.Fatalf("partial=%+v", stats)
			}
			mustExist(t, s, adjacent, dayAgo(t, "acme", "shop", "b1", 400), dayAgo(t, "acme", "shop", "b2", 400))
		})
	}
}

func TestPruneVersionsRejectBrokenPagesAndForeignKeys(t *testing.T) {
	for _, kind := range []string{"foreign", "duplicate", "empty version", "unordered"} {
		t.Run(kind, func(t *testing.T) {
			s := newVersionPruneStore(t)
			key := dayAgo(t, "acme", "shop", "b1", 401)
			s.add(key, 2, false)
			s.pageHook = func(vs []release.ObjectVersion) []release.ObjectVersion {
				out := slices.Clone(vs)
				switch kind {
				case "foreign":
					for i := range out {
						out[i].Key = "apps/acme/shop/logs/b1/2025-01-01.json"
					}
				case "duplicate":
					out[1] = out[0]
				case "empty version":
					out[0].VersionID = ""
				case "unordered":
					out[0].Key = dayAgo(t, "acme", "shop", "b1", 399)
				}
				return out
			}
			stats, err := Prune(context.Background(), s, pruneNow, PruneOptions{RetentionDays: 400, Logf: func(string, ...any) {}})
			if stats.Deleted != 0 || len(s.deleted) != 0 {
				t.Fatalf("unsafe delete: %+v", stats)
			}
			if kind == "foreign" {
				if stats.Malformed != 2 {
					t.Fatalf("foreign=%+v err=%v", stats, err)
				}
			} else if err == nil {
				t.Fatal("invalid page accepted")
			}
		})
	}
}

func TestPruneVersionsCancellationKeepsCursor(t *testing.T) {
	s := newVersionPruneStore(t)
	s.add(dayAgo(t, "acme", "shop", "b1", 401), 6, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.deleteHook = func(vs []release.ObjectVersion) error {
		for _, v := range vs {
			s.removed[v] = true
		}
		cancel()
		return nil
	}
	stats, err := Prune(ctx, s, pruneNow, PruneOptions{RetentionDays: 400, PageSize: 2, Logf: func(string, ...any) {}})
	if !errors.Is(err, context.Canceled) || stats.VersionsDeleted != 2 || stats.NextBox != "apps/acme/shop/analytics/b1/days/" {
		t.Fatalf("stats=%+v err=%v", stats, err)
	}
}

func TestPruneVersionsStopsAtRetainedDate(t *testing.T) {
	s := newVersionPruneStore(t)
	s.add(dayAgo(t, "acme", "shop", "b1", 401), 3, true)
	for age := 400; age >= 0; age-- {
		s.add(dayAgo(t, "acme", "shop", "b1", age), 3, true)
	}
	stats, _ := runPrune(t, s, PruneOptions{RetentionDays: 400, PageSize: 2})
	if stats.VersionsListed != 4 || stats.VersionsDeleted != 3 || len(s.markers) != 2 {
		t.Fatalf("early stop=%+v pages=%d", stats, len(s.markers))
	}
}

func TestPruneVersionsFailureDoesNotClaimSuccess(t *testing.T) {
	s := newVersionPruneStore(t)
	s.add(dayAgo(t, "acme", "shop", "b1", 401), 3, true)
	s.deleteHook = func(vs []release.ObjectVersion) error { return errors.New("backend unavailable") }
	stats, err := Prune(context.Background(), s, pruneNow, PruneOptions{RetentionDays: 400, Logf: func(string, ...any) {}})
	if err == nil || stats.Errors != 1 || stats.VersionsDeleted != 0 || stats.KeysDeleted != 0 || s.pageCalls != 0 {
		t.Fatalf("stats=%+v err=%v", stats, err)
	}
}
