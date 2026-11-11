package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/release"
)

// Keep the original order so continuation markers still work after deletion.
// The nil Store makes any fallback to current-key operations fail the test.
type analyticsPruneVersionStore struct {
	release.Store
	versions []release.ObjectVersion
	removed  map[release.ObjectVersion]bool
	pages    []string
	wait     bool
}

func newAnalyticsPruneVersionStore(t *testing.T, apps, boxes, versions int) *analyticsPruneVersionStore {
	t.Helper()
	st := &analyticsPruneVersionStore{removed: make(map[release.ObjectVersion]bool)}
	for app := 0; app < apps; app++ {
		for box := 0; box < boxes; box++ {
			key, err := analytics.DayKey("bab", fmt.Sprintf("app-%02d", app), fmt.Sprintf("box-%02d", box), "2020-01-01")
			if err != nil {
				t.Fatal(err)
			}
			for v := 0; v < versions; v++ {
				st.versions = append(st.versions, release.ObjectVersion{Key: key, VersionID: fmt.Sprintf("v%d", v), IsDeleteMarker: v == 0})
			}
		}
	}
	return st
}

func (s *analyticsPruneVersionStore) ListVersionDirsWithCount(ctx context.Context, prefix string) ([]string, int, error) {
	seen := map[string]bool{}
	for _, v := range s.versions {
		if s.removed[v] {
			continue
		}
		if rest, ok := strings.CutPrefix(v.Key, prefix); ok {
			if child, _, ok := strings.Cut(rest, "/"); ok {
				seen[prefix+child+"/"] = true
			}
		}
	}
	var dirs []string
	for dir := range seen {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	return dirs, 1, ctx.Err()
}

func (s *analyticsPruneVersionStore) ListVersionsPage(ctx context.Context, prefix, keyMarker, versionMarker string, limit int) ([]release.ObjectVersion, string, string, error) {
	s.pages = append(s.pages, prefix)
	if s.wait {
		<-ctx.Done()
		return nil, "", "", ctx.Err()
	}
	start := 0
	if keyMarker != "" || versionMarker != "" {
		found := false
		for i, v := range s.versions {
			if v.Key == keyMarker && v.VersionID == versionMarker {
				start, found = i+1, true
				break
			}
		}
		if !found {
			return nil, "", "", fmt.Errorf("unknown version continuation %q %q", keyMarker, versionMarker)
		}
	}
	var page []release.ObjectVersion
	for _, v := range s.versions[start:] {
		if !strings.HasPrefix(v.Key, prefix) || s.removed[v] {
			continue
		}
		if len(page) == limit {
			last := page[len(page)-1]
			return page, last.Key, last.VersionID, nil
		}
		page = append(page, v)
	}
	return page, "", "", ctx.Err()
}

func (s *analyticsPruneVersionStore) DeleteVersions(ctx context.Context, versions []release.ObjectVersion) error {
	if len(versions) > 1000 {
		return fmt.Errorf("oversized delete batch: %d", len(versions))
	}
	for _, v := range versions {
		if s.removed[v] {
			return fmt.Errorf("version deleted twice: %+v", v)
		}
		s.removed[v] = true
	}
	return ctx.Err()
}

func TestAnalyticsPruneDefaultCapsClearBusyFleet(t *testing.T) {
	const apps, boxes, versions = 4, 12, 288
	st := newAnalyticsPruneVersionStore(t, apps, boxes, versions)
	srv := &Server{store: openTestStore(t), cfg: Config{Releases: st, AnalyticsRetentionDays: "400"}}
	if err := srv.analyticsPrunePass(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(st.removed) != apps*boxes*versions {
		t.Fatalf("deleted %d versions, want %d", len(st.removed), apps*boxes*versions)
	}
	var cursor string
	if err := srv.store.db.QueryRow(`SELECT next_box FROM analytics_prune_state WHERE id = 1`).Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	if cursor != "" {
		t.Fatalf("completed pass saved cursor %q", cursor)
	}
}

func TestAnalyticsPruneBacklogFailsJobAndResumes(t *testing.T) {
	for _, stop := range []string{"deletes", "listed", "deadline"} {
		t.Run(stop, func(t *testing.T) {
			st := newAnalyticsPruneVersionStore(t, 1, 2, 288)
			srv := &Server{store: openTestStore(t), cfg: Config{Releases: st, AnalyticsRetentionDays: "400"}}
			now := time.Now()
			jobs := newJobRegistry(func() time.Time { return now })
			var logs bytes.Buffer
			oldWriter := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(oldWriter) })
			maxDeletes, maxKeys, wantDeleted := analyticsPruneMaxDeletes, analyticsPruneMaxKeys, 300
			ctx := t.Context()
			switch stop {
			case "deletes":
				maxDeletes = 300
			case "listed":
				maxKeys = 300
			case "deadline":
				st.wait, wantDeleted = true, 0
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 250*time.Millisecond)
				defer cancel()
			}
			// Economics records a prune error with jobFailed and continues
			// its other stages. Exercise that same job-registry path here.
			var pruneErr error
			if err := jobs.Run(ctx, "economics", func(ctx context.Context) error {
				pruneErr = srv.analyticsPrunePassWithLimits(ctx, now, maxDeletes, maxKeys)
				jobFailed(ctx, pruneErr)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if pruneErr == nil || !strings.Contains(pruneErr.Error(), "backlog remains") {
				t.Fatalf("unfinished pass error: %v", pruneErr)
			}
			if stop == "deadline" && !errors.Is(pruneErr, context.DeadlineExceeded) {
				t.Fatalf("deadline error lost: %v", pruneErr)
			}
			status := jobs.Snapshot()[0]
			if status.State != JobFailed || !strings.Contains(status.Err, "backlog remains") {
				t.Fatalf("unfinished pass job status: %+v", status)
			}
			if len(st.removed) != wantDeleted {
				t.Fatalf("deleted %d versions, want %d", len(st.removed), wantDeleted)
			}
			for _, field := range []string{"warning: backlog remains:", "apps=1", "boxes=", "entries_listed=", fmt.Sprintf("deleted=%d", wantDeleted), "versions_deleted=", "list_requests=", "delete_requests=", "next_box="} {
				if !strings.Contains(logs.String(), field) {
					t.Errorf("backlog log missing %q: %s", field, &logs)
				}
			}
			var cursor string
			if err := srv.store.db.QueryRow(`SELECT next_box FROM analytics_prune_state WHERE id = 1`).Scan(&cursor); err != nil || cursor == "" {
				t.Fatalf("saved cursor=%q err=%v", cursor, err)
			}
			pageCount := len(st.pages)
			if err := srv.analyticsPrunePass(t.Context(), now.Add(23*time.Hour)); err != nil || len(st.pages) != pageCount {
				t.Fatalf("early retry: pages=%d, want %d, err=%v", len(st.pages), pageCount, err)
			}
			st.wait = false
			logs.Reset()
			now = now.Add(24 * time.Hour)
			// The next day's pass uses the same caps and the persisted cursor.
			if err := jobs.Run(t.Context(), "economics", func(ctx context.Context) error {
				return srv.analyticsPrunePassWithLimits(ctx, now, maxDeletes, maxKeys)
			}); err != nil {
				t.Fatal(err)
			}
			if len(st.removed) != len(st.versions) || st.pages[pageCount] != cursor {
				t.Fatalf("resume: removed=%d/%d first prefix=%q want=%q", len(st.removed), len(st.versions), st.pages[pageCount], cursor)
			}
			if err := srv.store.db.QueryRow(`SELECT next_box FROM analytics_prune_state WHERE id = 1`).Scan(&cursor); err != nil || cursor != "" {
				t.Fatalf("finished cursor=%q err=%v", cursor, err)
			}
			if status := jobs.Snapshot()[0]; status.State != JobOK || strings.Contains(logs.String(), "warning:") {
				t.Fatalf("completed pass: status=%+v logs=%s", status, &logs)
			}
		})
	}
}
