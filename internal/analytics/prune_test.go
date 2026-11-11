package analytics

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// pruneNow is mid-afternoon UTC so a wrong time-of-day rule would show.
// 400 days before 2026-11-11 is 2025-10-07: that date is kept, 2025-10-06 goes.
var pruneNow = time.Date(2026, 11, 11, 15, 30, 0, 0, time.UTC)

type pruneLog struct{ lines []string }

func (l *pruneLog) logf(f string, a ...any) { l.lines = append(l.lines, fmt.Sprintf(f, a...)) }
func (l *pruneLog) has(sub string) bool {
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// pruneStore is a Store wrapper that exposes PageLister (and nothing else
// optional: no BatchDeleter), counts calls, and lets a test replace the
// listings.
type pruneStore struct {
	release.Store
	inner     *release.DirStore
	pageCalls int
	dirCalls  int
	deletes   []string
	page      func(ctx context.Context, prefix, after string, limit int) ([]string, error)
	dirs      func(prefix string) ([]string, error)
	pageSeen  []string
	afterPage func(n int)
}

func newPruneStore(t *testing.T) *pruneStore {
	t.Helper()
	d := release.NewDirStore(t.TempDir())
	return &pruneStore{Store: d, inner: d}
}

func (s *pruneStore) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	s.pageCalls++
	s.pageSeen = append(s.pageSeen, prefix)
	if s.afterPage != nil {
		defer s.afterPage(s.pageCalls)
	}
	if s.page != nil {
		return s.page(ctx, prefix, after, limit)
	}
	return s.inner.ListPage(ctx, prefix, after, limit)
}

func (s *pruneStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.dirCalls++
	if s.dirs != nil {
		return s.dirs(prefix)
	}
	return s.inner.ListDirs(ctx, prefix)
}

func (s *pruneStore) Delete(ctx context.Context, key string) error {
	s.deletes = append(s.deletes, key)
	return s.inner.Delete(ctx, key)
}

// batchStore adds a BatchDeleter whose behaviour the test controls.
type batchStore struct {
	*pruneStore
	batches [][]string
	failing map[string]bool
}

func (b *batchStore) DeleteKeys(ctx context.Context, keys []string) error {
	b.batches = append(b.batches, slices.Clone(keys))
	failed := map[string]error{}
	for _, k := range keys {
		if b.failing[k] {
			failed[k] = errors.New("denied")
			continue
		}
		if err := b.inner.Delete(ctx, k); err != nil {
			failed[k] = err
		}
	}
	if len(failed) > 0 {
		return &release.BatchDeleteError{Failed: failed}
	}
	return nil
}

func putKey(t *testing.T, st release.Store, key string) {
	t.Helper()
	if _, err := st.Put(context.Background(), key, []byte("{}"), ""); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func dayAgo(t *testing.T, acct, app, box string, n int) string {
	t.Helper()
	k, err := DayKey(acct, app, box, pruneNow.AddDate(0, 0, -n).Format("2006-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func allKeys(t *testing.T, st release.Store) []string {
	t.Helper()
	keys, err := st.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(keys)
	return keys
}

func mustNotExist(t *testing.T, st release.Store, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, _, err := st.Get(context.Background(), k); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s should be deleted, Get err = %v", k, err)
		}
	}
}

func mustExist(t *testing.T, st release.Store, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, _, err := st.Get(context.Background(), k); err != nil {
			t.Errorf("%s should be kept: %v", k, err)
		}
	}
}

func runPrune(t *testing.T, st release.Store, opt PruneOptions) (PruneStats, *pruneLog) {
	t.Helper()
	l := &pruneLog{}
	opt.Logf = l.logf
	stats, err := Prune(context.Background(), st, pruneNow, opt)
	if err != nil {
		t.Fatalf("Prune: %v (stats %+v)", err, stats)
	}
	return stats, l
}

func TestPruneCutoffIsUTCDate(t *testing.T) {
	want := time.Date(2025, 10, 7, 0, 0, 0, 0, time.UTC)
	if got := RetentionCutoff(pruneNow, 400); !got.Equal(want) {
		t.Fatalf("cutoff = %v, want %v", got, want)
	}
	// 22:00 in UTC-8 on Nov 11 is already Nov 12 in UTC.
	west := time.Date(2026, 11, 11, 22, 0, 0, 0, time.FixedZone("W", -8*3600))
	want = time.Date(2025, 10, 8, 0, 0, 0, 0, time.UTC)
	if got := RetentionCutoff(west, 400); !got.Equal(want) {
		t.Fatalf("zoned cutoff = %v, want %v", got, want)
	}
	// Midnight and the last second of the same UTC day agree.
	a := RetentionCutoff(time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC), 400)
	b := RetentionCutoff(time.Date(2026, 11, 11, 23, 59, 59, 0, time.UTC), 400)
	if !a.Equal(b) {
		t.Fatalf("cutoff moved within a day: %v vs %v", a, b)
	}
}

func TestPruneBoundariesForConfiguredRetention(t *testing.T) {
	for _, retention := range []int{30, 400} {
		t.Run(fmt.Sprintf("%d days", retention), func(t *testing.T) {
			st := newPruneStore(t)
			keys := map[int]string{}
			for _, age := range []int{retention - 1, retention, retention + 1} {
				keys[age] = dayAgo(t, "acme", "shop", "b1", age)
				putKey(t, st, keys[age])
			}
			stats, _ := runPrune(t, st, PruneOptions{RetentionDays: retention})
			mustNotExist(t, st, keys[retention+1])
			mustExist(t, st, keys[retention-1], keys[retention])
			if stats.Deleted != 1 || stats.Errors != 0 || stats.Malformed != 0 {
				t.Fatalf("stats = %+v", stats)
			}
		})
	}
}

func TestPruneDisabledRetentionMakesNoStoreCalls(t *testing.T) {
	for _, dry := range []bool{false, true} {
		t.Run(fmt.Sprintf("dry-run=%t", dry), func(t *testing.T) {
			stats, err := Prune(context.Background(), nil, pruneNow, PruneOptions{RetentionDays: 0, DryRun: dry})
			if err != nil || stats != (PruneStats{}) {
				t.Fatalf("Prune disabled: stats=%+v err=%v", stats, err)
			}
		})
	}
}

func TestPruneNegativeRetentionFailsBeforeStoreCalls(t *testing.T) {
	stats, err := Prune(context.Background(), nil, pruneNow, PruneOptions{RetentionDays: -1})
	if err == nil || stats != (PruneStats{Errors: 1}) {
		t.Fatalf("Prune negative retention: stats=%+v err=%v", stats, err)
	}
}

func TestPruneBoundaryUsesUTCNotLocalZone(t *testing.T) {
	st := newPruneStore(t)
	k1007 := "apps/acme/shop/analytics/b1/days/2025-10-07.json"
	k1008 := "apps/acme/shop/analytics/b1/days/2025-10-08.json"
	putKey(t, st, k1007)
	putKey(t, st, k1008)
	west := time.Date(2026, 11, 11, 22, 0, 0, 0, time.FixedZone("W", -8*3600)) // UTC Nov 12
	if _, err := Prune(context.Background(), st, west, PruneOptions{RetentionDays: 400, Logf: func(string, ...any) {}}); err != nil {
		t.Fatal(err)
	}
	mustNotExist(t, st, k1007)
	mustExist(t, st, k1008)
}

func TestPruneMultipleAppsAndBoxes(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	type loc struct{ acct, app, box string }
	locs := []loc{
		{"acme", "shop", "b1"}, {"acme", "shop", "b2"}, {"acme", "blog", "b1"},
		{"zeta", "docs", "b9"}, {"zeta", "docs", "b10"},
	}
	var old, keep []string
	for _, l := range locs {
		for _, n := range []int{900, 500, 401} {
			k := dayAgo(t, l.acct, l.app, l.box, n)
			putKey(t, st, k)
			old = append(old, k)
		}
		for _, n := range []int{400, 100, 0} {
			k := dayAgo(t, l.acct, l.app, l.box, n)
			putKey(t, st, k)
			keep = append(keep, k)
		}
	}
	stats, _ := runPrune(t, st, PruneOptions{RetentionDays: 400})
	mustNotExist(t, st, old...)
	mustExist(t, st, keep...)
	if stats.Apps != 3 || stats.Boxes != 5 || stats.Deleted != len(old) || stats.NextBox != "" {
		t.Fatalf("stats = %+v", stats)
	}
	// Batch path was used (DirStore is a BatchDeleter): one call per box.
	if stats.DeleteCalls != 5 {
		t.Fatalf("DeleteCalls = %d, want 5", stats.DeleteCalls)
	}
}

func TestPrunePagingFindsEveryOldKeyAndStopsEarly(t *testing.T) {
	st := newPruneStore(t)
	var old []string
	var keep []string
	for i := 0; i < 5; i++ {
		k := dayAgo(t, "acme", "shop", "b1", 900-i)
		putKey(t, st, k)
		old = append(old, k)
	}
	for _, n := range []int{300, 200, 1} {
		k := dayAgo(t, "acme", "shop", "b1", n)
		putKey(t, st, k)
		keep = append(keep, k)
	}
	stats, _ := runPrune(t, st, PruneOptions{RetentionDays: 400, PageSize: 2})
	mustNotExist(t, st, old...)
	mustExist(t, st, keep...)
	// Pages: [o1 o2] [o3 o4] [o5 n1]; n1 is past the cutoff, so no 4th page.
	if st.pageCalls != 3 {
		t.Fatalf("ListPage calls = %d, want 3", st.pageCalls)
	}
	if stats.ListCalls != st.pageCalls+st.dirCalls {
		t.Fatalf("ListCalls = %d, want %d", stats.ListCalls, st.pageCalls+st.dirCalls)
	}
	if stats.Deleted != 5 || stats.Listed != 6 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestPrunePagingAllOldExactPageMultiple(t *testing.T) {
	st := newPruneStore(t)
	var old []string
	for i := 0; i < 4; i++ {
		k := dayAgo(t, "acme", "shop", "b1", 700-i)
		putKey(t, st, k)
		old = append(old, k)
	}
	stats, _ := runPrune(t, st, PruneOptions{RetentionDays: 400, PageSize: 2})
	mustNotExist(t, st, old...)
	// [o o] [o o] [] : the empty third page ends the box.
	if st.pageCalls != 3 || stats.Deleted != 4 {
		t.Fatalf("pageCalls %d stats %+v", st.pageCalls, stats)
	}
}

func TestPrunePagingTwoBoxesSmallPages(t *testing.T) {
	st := newPruneStore(t)
	var old []string
	for _, box := range []string{"b1", "b2"} {
		for i := 0; i < 7; i++ {
			k := dayAgo(t, "acme", "shop", box, 800-i)
			putKey(t, st, k)
			old = append(old, k)
		}
		putKey(t, st, dayAgo(t, "acme", "shop", box, 10))
	}
	stats, _ := runPrune(t, st, PruneOptions{RetentionDays: 400, PageSize: 2})
	mustNotExist(t, st, old...)
	if stats.Deleted != 14 || len(allKeys(t, st)) != 2 {
		t.Fatalf("stats %+v keys %v", stats, allKeys(t, st))
	}
}

func TestPruneLeavesAdjacentKeysAndLogsMalformed(t *testing.T) {
	st := newPruneStore(t)
	oldKey := "apps/acme/shop/analytics/b1/days/2020-01-01.json"
	putKey(t, st, oldKey)
	untouched := []string{
		// adjacent families with old-looking names
		"apps/acme/shop/logs/b1/2020-01-01.json",
		"apps/acme/shop/errors/b1/2020-01-01.json",
		"apps/acme/shop/site/2020-01-01.json",
		// sibling files in the box dir and the analytics dir
		"apps/acme/shop/analytics/b1/2020-01-01.json",
		"apps/acme/shop/analytics/b1/meta.json",
		"apps/acme/shop/analytics/b1/days-old/2020-01-01.json",
		"apps/acme/shop/analytics/2020-01-01.json",
		// nested under days/
		"apps/acme/shop/analytics/b1/days/nested/2020-01-01.json",
		"apps/acme/shop/analytics/b1/days/2019-01-01/2020-01-01.json",
		// malformed leaves directly under days/
		"apps/acme/shop/analytics/b1/days/2025-13-40.json",
		"apps/acme/shop/analytics/b1/days/2020-01-01.json.bak",
		"apps/acme/shop/analytics/b1/days/2020-1-1.json",
		"apps/acme/shop/analytics/b1/days/2020-01-01.JSON",
		"apps/acme/shop/analytics/b1/days/notadate.json",
		// another app's box
		"apps/acme/shop2/analytics/b1/days/2020-01-01.json",
	}
	for _, k := range untouched {
		putKey(t, st, k)
	}
	// shop2 is a real app and IS pruned; take it out of the untouched set.
	untouched = untouched[:len(untouched)-1]
	stats, l := runPrune(t, st, PruneOptions{RetentionDays: 400})
	mustNotExist(t, st, oldKey, "apps/acme/shop2/analytics/b1/days/2020-01-01.json")
	mustExist(t, st, untouched...)
	if stats.Deleted != 2 {
		t.Fatalf("Deleted = %d, want 2 (shop and shop2)", stats.Deleted)
	}
	for _, bad := range []string{"2025-13-40.json", "2020-01-01.json.bak", "2020-1-1.json", "2020-01-01.JSON", "notadate.json", "nested/2020-01-01.json"} {
		if !l.has("malformed") || !l.has(bad) {
			t.Errorf("no malformed log for %s; log: %v", bad, l.lines)
		}
	}
	if stats.Malformed < 7 {
		t.Fatalf("Malformed = %d, want at least 7", stats.Malformed)
	}
}

func TestPruneDryRunDeletesNothing(t *testing.T) {
	st := newPruneStore(t)
	old1 := dayAgo(t, "acme", "shop", "b1", 500)
	old2 := dayAgo(t, "acme", "shop", "b2", 401)
	keep := dayAgo(t, "acme", "shop", "b1", 400)
	for _, k := range []string{old1, old2, keep} {
		putKey(t, st, k)
	}
	before := allKeys(t, st)
	stats, l := runPrune(t, st, PruneOptions{RetentionDays: 400, DryRun: true})
	if got := allKeys(t, st); !slices.Equal(got, before) {
		t.Fatalf("dry run changed the store: %v -> %v", before, got)
	}
	if stats.WouldDelete != 2 || stats.Deleted != 0 || stats.DeleteCalls != 0 || len(st.deletes) != 0 {
		t.Fatalf("stats = %+v deletes %v", stats, st.deletes)
	}
	if !l.has(fmt.Sprintf("would delete %q", old1)) || !l.has(fmt.Sprintf("would delete %q", old2)) {
		t.Fatalf("dry run did not log both keys: %v", l.lines)
	}
	if l.has(keep) {
		t.Fatalf("dry run mentioned a kept key: %v", l.lines)
	}
}

func TestPruneIsIdempotent(t *testing.T) {
	st := newPruneStore(t)
	for _, n := range []int{900, 450, 401, 400, 5} {
		putKey(t, st, dayAgo(t, "acme", "shop", "b1", n))
	}
	first, _ := runPrune(t, st, PruneOptions{RetentionDays: 400, PageSize: 2})
	if first.Deleted != 3 {
		t.Fatalf("first = %+v", first)
	}
	after := allKeys(t, st)
	second, _ := runPrune(t, st, PruneOptions{RetentionDays: 400, PageSize: 2})
	if second.Deleted != 0 || second.DeleteCalls != 0 || second.WouldDelete != 0 || second.Errors != 0 {
		t.Fatalf("second = %+v", second)
	}
	if got := allKeys(t, st); !slices.Equal(got, after) {
		t.Fatalf("second run changed the store: %v -> %v", after, got)
	}
}

func TestPruneFallsBackToPerKeyDeleteWithoutBatchDeleter(t *testing.T) {
	st := newPruneStore(t) // PageLister yes, BatchDeleter no
	if _, ok := release.Store(st).(release.BatchDeleter); ok {
		t.Fatal("fixture unexpectedly has a BatchDeleter")
	}
	if _, ok := release.Store(st).(release.PageLister); !ok {
		t.Fatal("fixture lost its PageLister")
	}
	var old []string
	for i := 0; i < 5; i++ {
		k := dayAgo(t, "acme", "shop", "b1", 600+i)
		putKey(t, st, k)
		old = append(old, k)
	}
	keep := dayAgo(t, "acme", "shop", "b1", 399)
	putKey(t, st, keep)
	stats, _ := runPrune(t, st, PruneOptions{RetentionDays: 400, PageSize: 2})
	mustNotExist(t, st, old...)
	mustExist(t, st, keep)
	if stats.Deleted != 5 || stats.DeleteCalls != 5 || len(st.deletes) != 5 {
		t.Fatalf("stats %+v deletes %v", stats, st.deletes)
	}
}

func TestPruneFailsClosedWithoutPageLister(t *testing.T) {
	d := release.NewDirStore(t.TempDir())
	k := "apps/acme/shop/analytics/b1/days/2020-01-01.json"
	putKey(t, d, k)
	var bare release.Store = struct{ release.Store }{d} // hides ListPage and DeleteKeys
	l := &pruneLog{}
	stats, err := Prune(context.Background(), bare, pruneNow, PruneOptions{RetentionDays: 400, Logf: l.logf})
	if err == nil || !strings.Contains(err.Error(), "paging") {
		t.Fatalf("err = %v, want a bounded-paging refusal", err)
	}
	if stats.Deleted != 0 || stats.ListCalls != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	mustExist(t, d, k)
}

func TestPruneMaxDeletesAndNextBoxResume(t *testing.T) {
	st := newPruneStore(t)
	boxes := []string{"b1", "b2", "b3"}
	var old []string
	for _, b := range boxes {
		for i := 0; i < 2; i++ {
			k := dayAgo(t, "acme", "shop", b, 700+i)
			putKey(t, st, k)
			old = append(old, k)
		}
		putKey(t, st, dayAgo(t, "acme", "shop", b, 1))
	}
	opt := PruneOptions{RetentionDays: 400, MaxDeletes: 3}
	first, _ := runPrune(t, st, opt)
	if first.Deleted != 3 {
		t.Fatalf("first pass deleted %d, want exactly 3: %+v", first.Deleted, first)
	}
	wantNext, _ := BoxPrefix("acme", "shop", "b2")
	if first.NextBox != wantNext {
		t.Fatalf("NextBox = %q, want %q", first.NextBox, wantNext)
	}
	remaining := 0
	for _, k := range old {
		if _, _, err := st.Get(context.Background(), k); err == nil {
			remaining++
		}
	}
	if remaining != 3 {
		t.Fatalf("remaining old keys = %d, want 3", remaining)
	}
	// Resume the next day from the saved box until the pass completes.
	next := first.NextBox
	for pass := 0; pass < 5 && next != ""; pass++ {
		opt.StartAt = next
		s, _ := runPrune(t, st, opt)
		if s.Deleted > 3 {
			t.Fatalf("pass %d deleted %d > MaxDeletes", pass, s.Deleted)
		}
		next = s.NextBox
	}
	if next != "" {
		t.Fatal("resume never completed")
	}
	mustNotExist(t, st, old...)
	if got := len(allKeys(t, st)); got != 3 {
		t.Fatalf("kept keys = %d, want 3", got)
	}
}

func TestPruneResumeSkipsEarlierBoxesAndApps(t *testing.T) {
	st := newPruneStore(t)
	early := dayAgo(t, "acme", "blog", "b1", 700)
	earlyBox := dayAgo(t, "acme", "shop", "b1", 700)
	late := dayAgo(t, "acme", "shop", "b2", 700)
	for _, k := range []string{early, earlyBox, late} {
		putKey(t, st, k)
	}
	start, _ := BoxPrefix("acme", "shop", "b2")
	stats, _ := runPrune(t, st, PruneOptions{RetentionDays: 400, StartAt: start})
	mustNotExist(t, st, late)
	mustExist(t, st, early, earlyBox)
	if stats.Deleted != 1 || stats.NextBox != "" {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestPruneCancelledBeforeStartDeletesNothing(t *testing.T) {
	st := newPruneStore(t)
	k := dayAgo(t, "acme", "shop", "b1", 700)
	putKey(t, st, k)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stats, err := Prune(ctx, st, pruneNow, PruneOptions{RetentionDays: 400, Logf: func(string, ...any) {}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if stats.Deleted != 0 || stats.Errors == 0 || st.pageCalls != 0 {
		t.Fatalf("stats = %+v pageCalls %d", stats, st.pageCalls)
	}
	mustExist(t, st, k)
}

func TestPruneCancelledMidRunStopsBetweenPages(t *testing.T) {
	st := newPruneStore(t)
	var old []string
	for i := 0; i < 6; i++ {
		k := dayAgo(t, "acme", "shop", "b1", 700+i)
		putKey(t, st, k)
		old = append(old, k)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st.afterPage = func(n int) {
		if n == 1 {
			cancel()
		}
	}
	l := &pruneLog{}
	stats, err := Prune(ctx, st, pruneNow, PruneOptions{RetentionDays: 400, PageSize: 2, Logf: l.logf})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if st.pageCalls != 1 {
		t.Fatalf("ListPage calls after cancel = %d, want 1", st.pageCalls)
	}
	if stats.Deleted > 2 {
		t.Fatalf("deleted %d after cancellation, want at most the first page", stats.Deleted)
	}
	if stats.NextBox == "" {
		t.Fatal("NextBox must be kept so the next pass resumes")
	}
	// A later pass finishes the job.
	runPrune(t, st, PruneOptions{RetentionDays: 400, StartAt: stats.NextBox})
	mustNotExist(t, st, old...)
}

func TestPruneNeverDeletesKeysOutsideTheDaysPrefix(t *testing.T) {
	st := newPruneStore(t)
	days, _ := BoxPrefix("acme", "shop", "b1")
	foreign := []string{
		"apps/acme/shop/logs/b1/2020-01-01.json",
		"apps/acme/shop/analytics/b2/days/2020-01-01.json", // other box
		"apps/acme/shop/analytics/b1/days/x/2020-01-01.json",
		"apps/acme/shop/analytics/b1/2020-01-01.json",
		"apps/other/shop/analytics/b1/days/2020-01-01.json",
		"config/2020-01-01.json",
		days + "../2020-01-01.json",
		days + "2020-01-01.json/",
		"2020-01-01.json",
		"",
	}
	for _, k := range foreign {
		if k != "" && !strings.Contains(k, "..") && !strings.HasSuffix(k, "/") {
			putKey(t, st, k)
		}
	}
	putKey(t, st, days+"2030-01-01.json") // so the box exists
	st.dirs = func(prefix string) ([]string, error) {
		switch prefix {
		case "apps/":
			return []string{"apps/acme/"}, nil
		case "apps/acme/":
			return []string{"apps/acme/shop/"}, nil
		}
		return []string{"apps/acme/shop/analytics/b1/"}, nil
	}
	st.page = func(_ context.Context, prefix, after string, limit int) ([]string, error) {
		// A broken adapter ignores the prefix; keys are sorted and bounded.
		out := slices.Clone(foreign)
		slices.Sort(out)
		out = slices.DeleteFunc(out, func(k string) bool { return k <= after || k == "" })
		return out[:min(len(out), limit)], nil
	}
	l := &pruneLog{}
	stats, err := Prune(context.Background(), st, pruneNow, PruneOptions{RetentionDays: 400, PageSize: 1000, Logf: l.logf})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if len(st.deletes) != 0 || stats.Deleted != 0 || stats.DeleteCalls != 0 {
		t.Fatalf("deleted foreign keys: %v stats %+v", st.deletes, stats)
	}
	if stats.Malformed == 0 || !l.has("malformed") {
		t.Fatalf("foreign keys were not reported: %+v", stats)
	}
	for _, k := range foreign {
		if k != "" && !strings.Contains(k, "..") && !strings.HasSuffix(k, "/") {
			mustExist(t, st, k)
		}
	}
}

func TestPruneRefusesBrokenPages(t *testing.T) {
	good := "apps/acme/shop/analytics/b1/days/2020-01-01.json"
	cases := map[string]func(prefix, after string, limit int) []string{
		"unsorted":      func(p, a string, l int) []string { return []string{p + "2020-01-02.json", good} },
		"duplicate":     func(p, a string, l int) []string { return []string{good, good} },
		"not after":     func(p, a string, l int) []string { return []string{p + "2019-01-01.json"}[:0:0] },
		"over limit":    func(p, a string, l int) []string { return []string{good, p + "2020-01-02.json", p + "2020-01-03.json"} },
		"empty segment": func(p, a string, l int) []string { return []string{""} },
	}
	delete(cases, "not after") // an empty page is legal; covered elsewhere
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			st := newPruneStore(t)
			putKey(t, st, good)
			putKey(t, st, "apps/acme/shop/analytics/b1/days/2020-01-02.json")
			st.page = func(_ context.Context, p, a string, l int) ([]string, error) { return fn(p, a, l), nil }
			stats, err := Prune(context.Background(), st, pruneNow, PruneOptions{RetentionDays: 400, PageSize: 2, Logf: func(string, ...any) {}})
			if err == nil || !strings.Contains(err.Error(), "invalid page") {
				t.Fatalf("err = %v, want invalid page", err)
			}
			if stats.Deleted != 0 || len(st.deletes) != 0 {
				t.Fatalf("deleted from a broken page: %+v %v", stats, st.deletes)
			}
			mustExist(t, st, good)
		})
	}
}

func TestPruneSkipsUnsafeAccountAppAndBoxSegments(t *testing.T) {
	st := newPruneStore(t)
	legit := "apps/acme/shop/analytics/b1/days/2020-01-01.json"
	putKey(t, st, legit)
	st.dirs = func(prefix string) ([]string, error) {
		switch prefix {
		case "apps/":
			return []string{"apps/BAD/", "apps/ab/", "apps/acme/", "apps/../", "apps/./", "apps/ac me/", "apps/acme/x/"}, nil
		case "apps/acme/":
			return []string{"apps/acme/Shop/", "apps/acme/1shop/", "apps/acme/shop/", "apps/acme/../", "apps/acme/sh_op/", "apps/acme/shop/x/"}, nil
		case "apps/acme/shop/analytics/":
			return []string{
				"apps/acme/shop/analytics/b1/", "apps/acme/shop/analytics/../", "apps/acme/shop/analytics/./",
				"apps/acme/shop/analytics/a\\b/", "apps/acme/shop/analytics/a/b/", "apps/acme/shop/analytics//",
				"apps/acme/shop/analytics/", "apps/acme/shop/other/b1/",
			}, nil
		}
		return nil, nil // unsafe accounts/apps must not even be listed
	}
	var listed []string
	st.page = func(ctx context.Context, prefix, after string, limit int) ([]string, error) {
		listed = append(listed, prefix)
		return st.inner.ListPage(ctx, prefix, after, limit)
	}
	stats, _ := runPrune(t, st, PruneOptions{RetentionDays: 400})
	if want := []string{"apps/acme/shop/analytics/b1/days/"}; !slices.Equal(listed, want) {
		t.Fatalf("ListPage prefixes = %v, want %v", listed, want)
	}
	mustNotExist(t, st, legit)
	if stats.Boxes != 1 || stats.Apps != 1 || stats.Malformed == 0 {
		t.Fatalf("stats = %+v", stats)
	}
	for _, k := range st.deletes {
		if k != legit {
			t.Fatalf("deleted %q", k)
		}
	}
}

func TestPruneBatchPartialFailureCountsSuccesses(t *testing.T) {
	b := &batchStore{pruneStore: newPruneStore(t), failing: map[string]bool{}}
	var old []string
	for i := 0; i < 4; i++ {
		k := dayAgo(t, "acme", "shop", "b1", 700+i)
		putKey(t, b, k)
		old = append(old, k)
	}
	b.failing[old[2]] = true
	l := &pruneLog{}
	stats, err := Prune(context.Background(), b, pruneNow, PruneOptions{RetentionDays: 400, Logf: l.logf})
	if err == nil || release.FailedKeys(err)[old[2]] == nil {
		t.Fatalf("err = %v, want the per-key failure", err)
	}
	if stats.Deleted != 3 || stats.Errors != 1 || stats.DeleteCalls != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	mustNotExist(t, b, old[0], old[1], old[3])
	mustExist(t, b, old[2])
	// The failed key is retried on the next pass.
	b.failing = map[string]bool{}
	stats2, err := Prune(context.Background(), b, pruneNow, PruneOptions{RetentionDays: 400, Logf: l.logf})
	if err != nil || stats2.Deleted != 1 {
		t.Fatalf("retry: %v %+v", err, stats2)
	}
	mustNotExist(t, b, old[2])
}

func TestPruneBatchWholeCallFailureCountsNothing(t *testing.T) {
	st := newPruneStore(t)
	k := dayAgo(t, "acme", "shop", "b1", 700)
	putKey(t, st, k)
	w := &wholeFail{pruneStore: st}
	stats, err := Prune(context.Background(), w, pruneNow, PruneOptions{RetentionDays: 400, Logf: func(string, ...any) {}})
	if err == nil || stats.Deleted != 0 || stats.Errors != 1 {
		t.Fatalf("err %v stats %+v", err, stats)
	}
	mustExist(t, st, k)
}

type wholeFail struct{ *pruneStore }

func (wholeFail) DeleteKeys(context.Context, []string) error { return errors.New("boom") }

func TestPruneListErrorIsCountedAndOtherBoxesContinue(t *testing.T) {
	st := newPruneStore(t)
	b1 := dayAgo(t, "acme", "shop", "b1", 700)
	b2 := dayAgo(t, "acme", "shop", "b2", 700)
	putKey(t, st, b1)
	putKey(t, st, b2)
	bad, _ := BoxPrefix("acme", "shop", "b1")
	st.page = func(ctx context.Context, prefix, after string, limit int) ([]string, error) {
		if prefix == bad {
			return nil, errors.New("list failed")
		}
		return st.inner.ListPage(ctx, prefix, after, limit)
	}
	stats, err := Prune(context.Background(), st, pruneNow, PruneOptions{RetentionDays: 400, Logf: func(string, ...any) {}})
	if err == nil || stats.Errors != 1 || stats.Deleted != 1 {
		t.Fatalf("err %v stats %+v", err, stats)
	}
	mustExist(t, st, b1)
	mustNotExist(t, st, b2)
}

func TestPruneDiscoveryFailurePreservesResume(t *testing.T) {
	start, _ := BoxPrefix("bab", "shop", "box")
	for _, prefix := range []string{"apps/", "apps/bab/", "apps/bab/shop/analytics/"} {
		t.Run(prefix, func(t *testing.T) {
			st := newPruneStore(t)
			putKey(t, st, dayAgo(t, "bab", "shop", "box", 401))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			st.dirs = func(p string) ([]string, error) {
				if p == prefix {
					cancel()
					return nil, ctx.Err()
				}
				return st.inner.ListDirs(ctx, p)
			}
			stats, err := Prune(ctx, st, pruneNow, PruneOptions{RetentionDays: 400, StartAt: start, Logf: func(string, ...any) {}})
			if !errors.Is(err, context.Canceled) || stats.NextBox != start || stats.Errors != 1 || stats.Deleted != 0 {
				t.Fatalf("stats=%+v err=%v", stats, err)
			}
		})
	}
	st := newPruneStore(t)
	st.dirs = func(string) ([]string, error) { return nil, errors.New("transient LIST error") }
	stats, err := Prune(context.Background(), st, pruneNow, PruneOptions{RetentionDays: 400, StartAt: start, Logf: func(string, ...any) {}})
	if err == nil || stats.NextBox != start {
		t.Fatalf("lost resume after root LIST failure: %+v %v", stats, err)
	}
}

func TestPruneDiscoveryTimeoutStopsOnceAndResumesNextApp(t *testing.T) {
	st := newPruneStore(t)
	for _, app := range []string{"aaa", "bbb", "ccc", "ddd"} {
		putKey(t, st, dayAgo(t, "bab", app, "box", 401))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := "apps/bab/bbb/analytics/"
	st.dirs = func(p string) ([]string, error) {
		if p == stopped {
			cancel()
			return nil, ctx.Err()
		}
		if p > stopped {
			t.Errorf("continued discovery after timeout: %s", p)
		}
		return st.inner.ListDirs(ctx, p)
	}
	stats, err := Prune(ctx, st, pruneNow, PruneOptions{RetentionDays: 400, Logf: func(string, ...any) {}})
	if !errors.Is(err, context.Canceled) || stats.Errors != 1 || stats.NextBox != stopped || stats.Deleted != 1 {
		t.Fatalf("%+v %v", stats, err)
	}
	st.dirs = nil
	next, _ := runPrune(t, st, PruneOptions{RetentionDays: 400, StartAt: stats.NextBox})
	if next.Deleted != 3 || next.NextBox != "" {
		t.Fatalf("resume: %+v", next)
	}
}

func TestPruneSmallFirstPageReachesMatureBoxesWithinBudget(t *testing.T) {
	st := newPruneStore(t)
	st.dirs = func(p string) ([]string, error) {
		switch p {
		case "apps/":
			return []string{"apps/bab/"}, nil
		case "apps/bab/":
			return []string{"apps/bab/shop/"}, nil
		case "apps/bab/shop/analytics/":
			var dirs []string
			for i := 0; i < 12; i++ {
				dirs = append(dirs, fmt.Sprintf("%sbox-%02d/", p, i))
			}
			return dirs, nil
		}
		t.Fatalf("unexpected directory: %s", p)
		return nil, nil
	}
	st.page = func(ctx context.Context, p, after string, limit int) ([]string, error) {
		if after != "" {
			t.Fatalf("listed beyond cutoff: %q", after)
		}
		var keys []string
		for age := 401; age >= 0 && len(keys) < limit; age-- {
			keys = append(keys, p+pruneNow.AddDate(0, 0, -age).Format("2006-01-02")+".json")
		}
		return keys, nil
	}
	stats, _ := runPrune(t, st, PruneOptions{RetentionDays: 400, MaxKeys: 100})
	if stats.Boxes != 12 || stats.Deleted != 12 || stats.Listed > 100 || stats.NextBox != "" {
		t.Fatalf("mature boxes: %+v", stats)
	}
}

func TestPruneLargeRetentionKeepsEveryValidDate(t *testing.T) {
	st := newPruneStore(t)
	keys := []string{
		"apps/acme/shop/analytics/b1/days/0000-01-01.json",
		dayAgo(t, "acme", "shop", "b1", 401),
		dayAgo(t, "acme", "shop", "b1", 0),
	}
	for _, key := range keys {
		putKey(t, st, key)
	}
	stats, _ := runPrune(t, st, PruneOptions{RetentionDays: int(^uint(0) >> 1)})
	if stats.Deleted != 0 || stats.DeleteCalls != 0 || stats.Errors != 0 {
		t.Fatalf("large retention expired valid dates: %+v", stats)
	}
	mustExist(t, st, keys...)
}
