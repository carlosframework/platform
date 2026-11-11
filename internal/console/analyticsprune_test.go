package console

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/release"
)

func TestAnalyticsPruneDailyAndRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 11, 18, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "console.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st := release.NewDirStore(t.TempDir())
	key, _ := analytics.DayKey("bab", "shop", "box-1", now.AddDate(0, 0, -401).Format("2006-01-02"))
	put := func() {
		t.Helper()
		if _, err := st.Put(ctx, key, []byte("{}"), ""); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(want bool) {
		t.Helper()
		_, _, err := st.Get(ctx, key)
		if (err == nil) != want || err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("exists=%v: %v", want, err)
		}
	}
	srv := &Server{store: db, cfg: Config{Releases: st, AnalyticsRetentionDays: "400"}}
	put()
	if err := srv.analyticsPrunePass(ctx, now); err != nil {
		t.Fatal(err)
	}
	exists(false)
	put()
	if err := srv.analyticsPrunePass(ctx, now.Add(23*time.Hour)); err != nil {
		t.Fatal(err)
	}
	exists(true)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv.store = db
	if err := srv.analyticsPrunePass(ctx, now.Add(23*time.Hour)); err != nil {
		t.Fatal(err)
	}
	exists(true)
	if err := srv.analyticsPrunePass(ctx, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	exists(false)
}

func TestAnalyticsPruneSettings(t *testing.T) {
	for _, tc := range []struct {
		name, days, dry   string
		admitted, deleted bool
	}{
		{"unset", "", "", false, false},
		{"unset-dry", "", "1", false, false},
		{"dry-one", "400", "1", true, false},
		{"dry-true", "400", "true", true, false},
		{"delete-default", "400", "", true, true},
		{"delete-zero", "400", "0", true, true},
		{"delete-false", "400", "false", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
			st := release.NewDirStore(t.TempDir())
			key, _ := analytics.DayKey("bab", "shop", "box-1", "2020-01-01")
			if _, err := st.Put(ctx, key, []byte("{}"), ""); err != nil {
				t.Fatal(err)
			}
			db := openTestStore(t)
			srv, err := NewServer(Config{Releases: st, AnalyticsRetentionDays: tc.days, AnalyticsRetentionDryRun: tc.dry}, db)
			if err != nil {
				t.Fatal(err)
			}
			if err := srv.analyticsPrunePass(ctx, now); err != nil {
				t.Fatal(err)
			}
			_, _, err = st.Get(ctx, key)
			if tc.deleted {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected deletion: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			var stamp *int64
			if err := db.db.QueryRowContext(ctx, `SELECT last_started FROM analytics_prune_state WHERE id=1`).Scan(&stamp); err != nil {
				t.Fatal(err)
			}
			if (stamp != nil) != tc.admitted {
				t.Fatalf("stamp=%v, admitted=%v", stamp, tc.admitted)
			}
		})
	}
}

func TestAnalyticsPruneInvalidSettingsRefuseStartup(t *testing.T) {
	for _, days := range []string{"0", "-1", "-400", "30.5", "on", "1e2", " ", " 30", "30\n", "9999999999999999999999999999999"} {
		t.Run("days/"+days, func(t *testing.T) {
			srv, err := NewServer(Config{AnalyticsRetentionDays: days}, nil)
			if err == nil || srv != nil || !strings.Contains(err.Error(), "CARLOS_ANALYTICS_RETENTION_DAYS") {
				t.Fatalf("invalid days: server=%v err=%v", srv, err)
			}
		})
	}
	for _, days := range []string{"", "30"} {
		for _, dry := range []string{"2", "-1", "yes", "TRUE", "False", "t", "f", "on", " ", "1 "} {
			t.Run("dry/"+days+"/"+dry, func(t *testing.T) {
				srv, err := NewServer(Config{AnalyticsRetentionDays: days, AnalyticsRetentionDryRun: dry}, nil)
				if err == nil || srv != nil || !strings.Contains(err.Error(), "CARLOS_ANALYTICS_RETENTION_DRY_RUN") {
					t.Fatalf("invalid dry-run: server=%v err=%v", srv, err)
				}
			})
		}
	}
}

func TestAnalyticsPruneUnsetMakesNoStoreCalls(t *testing.T) {
	for _, dry := range []string{"", "0", "1", "true", "false"} {
		t.Run(dry, func(t *testing.T) {
			// Any bucket method panics through the nil embedded Store. No SQL
			// store is supplied either: unset must return before admission.
			st := struct{ release.Store }{}
			srv := &Server{cfg: Config{Releases: st, AnalyticsRetentionDryRun: dry}}
			if err := srv.analyticsPrunePass(context.Background(), time.Now()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAnalyticsPruneConfiguredBoundary(t *testing.T) {
	for _, days := range []int{30, 400} {
		t.Run(strconv.Itoa(days), func(t *testing.T) {
			now := time.Date(2026, 11, 11, 18, 0, 0, 0, time.UTC)
			st := release.NewDirStore(t.TempDir())
			keys := make(map[int]string)
			for _, age := range []int{days - 1, days, days + 1} {
				key, err := analytics.DayKey("bab", "shop", "box-1", now.AddDate(0, 0, -age).Format("2006-01-02"))
				if err != nil {
					t.Fatal(err)
				}
				keys[age] = key
				if _, err := st.Put(t.Context(), key, []byte("{}"), ""); err != nil {
					t.Fatal(err)
				}
			}
			srv, err := NewServer(Config{Releases: st, AnalyticsRetentionDays: strconv.Itoa(days)}, openTestStore(t))
			if err != nil {
				t.Fatal(err)
			}
			if err := srv.analyticsPrunePass(t.Context(), now); err != nil {
				t.Fatal(err)
			}
			for age, key := range keys {
				_, _, err := st.Get(t.Context(), key)
				if age > days && !errors.Is(err, os.ErrNotExist) || age <= days && err != nil {
					t.Errorf("age %d, retention %d: %v", age, days, err)
				}
			}
		})
	}
}

func TestAnalyticsPruneAcceptsLargeRetention(t *testing.T) {
	raw := strconv.Itoa(int(^uint(0) >> 1))
	if _, err := NewServer(Config{AnalyticsRetentionDays: raw}, openTestStore(t)); err != nil {
		t.Fatal(err)
	}
}

// The admission is persisted before I/O even when the store fails. Concurrent
// attempts and a restart must not turn a failing LIST into repeated paid work.
func TestAnalyticsPruneFailedAttemptAndConcurrentAdmission(t *testing.T) {
	db := openTestStore(t)
	base := release.NewDirStore(t.TempDir())
	st := &pruneFailListingStore{DirStore: base}
	srv := &Server{store: db, cfg: Config{Releases: st, AnalyticsRetentionDays: "400"}}
	now := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = srv.analyticsPrunePass(context.Background(), now) }()
	}
	wg.Wait()
	if st.calls != 1 {
		t.Fatalf("LISTs=%d, want one", st.calls)
	}
	if err := srv.analyticsPrunePass(context.Background(), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if st.calls != 1 {
		t.Fatalf("second pass listed: %d", st.calls)
	}
}

type pruneFailListingStore struct {
	*release.DirStore
	calls int
}

func (s *pruneFailListingStore) ListDirs(context.Context, string) ([]string, error) {
	s.calls++
	return nil, errors.New("test LIST failure")
}

func TestAnalyticsPruneHostClaimRefuses(t *testing.T) {
	srv := &Server{cfg: Config{HostClaim: true, AnalyticsRetentionDays: "400", Releases: release.NewDirStore(t.TempDir())}}
	if err := srv.analyticsPrunePass(context.Background(), time.Now()); err == nil {
		t.Fatal("host-claim mutation was not refused")
	}
}

func TestAnalyticsPruneTrimsIdleCachesOnlyWhenOn(t *testing.T) {
	for _, cfg := range []Config{{}, {AnalyticsRetentionDays: "400", AnalyticsRetentionDryRun: "1"}, {AnalyticsRetentionDays: "400"}} {
		t.Run(fmt.Sprintf("days=%s,dry=%s", cfg.AnalyticsRetentionDays, cfg.AnalyticsRetentionDryRun), func(t *testing.T) {
			now := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
			old := now.AddDate(0, 0, -401)
			cfg.Releases = release.NewDirStore(t.TempDir())
			srv := &Server{store: openTestStore(t), cfg: cfg}
			srv.trafficMemo.put("old", analytics.Summary{PV: 1}, old)
			entry := usageDayEntry{date: old.Format("2006-01-02"), at: old, body: []byte("{}")}
			srv.usageDays.entries = map[string]usageDayEntry{"old": entry}
			srv.usageDays.bytes = entry.size("old")
			if err := srv.analyticsPrunePass(context.Background(), now); err != nil {
				t.Fatal(err)
			}
			kept := 1
			if cfg.AnalyticsRetentionDays != "" && cfg.AnalyticsRetentionDryRun != "1" {
				kept = 0
			}
			if n, _ := srv.usageDays.held(); n != kept || len(srv.trafficMemo.m) != kept {
				t.Fatalf("cache entries: usage=%d memo=%d want=%d", n, len(srv.trafficMemo.m), kept)
			}
		})
	}
}

func TestAnalyticsPruneHostClaimRefusesStartup(t *testing.T) {
	for _, dry := range []string{"", "1"} {
		if srv, err := NewServer(Config{HostClaim: true, AnalyticsRetentionDays: "30", AnalyticsRetentionDryRun: dry}, nil); err == nil || srv != nil || !strings.Contains(err.Error(), "host-claim") {
			t.Fatalf("host-claim startup with dry=%q: server=%v err=%v", dry, srv, err)
		}
	}
}
