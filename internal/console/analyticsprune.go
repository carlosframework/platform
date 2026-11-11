package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
)

const (
	analyticsPruneTimeout = 10 * time.Minute
	// A busy app-box-day has 24*60/5 = 288 versions. Two million covers
	// about 6,944 such days, or 2,000 full DeleteObjects batches of 1,000.
	// Allow ten listed entries per deletion for retained or malformed keys;
	// these are safety bounds, with the ten-minute deadline limiting work.
	analyticsPruneMaxDeletes = 2_000_000
	analyticsPruneMaxKeys    = 10 * analyticsPruneMaxDeletes
)

func parseAnalyticsRetention(daysRaw, dryRunRaw string) (days int, dryRun bool, err error) {
	if daysRaw != "" {
		days, err = strconv.Atoi(daysRaw)
		if err != nil || days <= 0 {
			return 0, false, fmt.Errorf("CARLOS_ANALYTICS_RETENTION_DAYS must be empty or a positive integer")
		}
	}
	switch dryRunRaw {
	case "", "0", "false":
	case "1", "true":
		dryRun = true
	default:
		return 0, false, fmt.Errorf("CARLOS_ANALYTICS_RETENTION_DRY_RUN must be empty, 1, 0, true or false")
	}
	return days, dryRun, nil
}

// analyticsPrunePass rides the existing hourly economics worker. Only this
// local SQL admission runs on the hourly tick: object listings run at most
// once in 24 hours, including after a crash or console restart. Recording the
// attempt before I/O deliberately defers a failed or interrupted pass until
// tomorrow instead of issuing another bucket sweep on each boot.
func (s *Server) analyticsPrunePass(ctx context.Context, now time.Time) error {
	return s.analyticsPrunePassWithLimits(ctx, now, analyticsPruneMaxDeletes, analyticsPruneMaxKeys)
}

func (s *Server) analyticsPrunePassWithLimits(ctx context.Context, now time.Time, maxDeletes, maxKeys int) error {
	days, dryRun, err := parseAnalyticsRetention(s.cfg.AnalyticsRetentionDays, s.cfg.AnalyticsRetentionDryRun)
	if err != nil {
		return err
	}
	if days == 0 || s.cfg.Releases == nil {
		return nil
	}
	if s.cfg.HostClaim {
		return fmt.Errorf("analytics prune: unavailable on a host-claim console")
	}
	ctx, cancel := context.WithTimeout(ctx, analyticsPruneTimeout)
	defer cancel()
	var cursor string
	// One conditional UPDATE is the admission even if two callers arrive
	// together. The singleton exists from migration; no row means no run.
	err = s.store.db.QueryRowContext(ctx, `UPDATE analytics_prune_state SET last_started = ?
 WHERE id = 1 AND (last_started IS NULL OR last_started <= ?)
 RETURNING next_box`, now.Unix(), now.Add(-24*time.Hour).Unix()).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("analytics prune: daily admission: %w", err)
	}
	if !dryRun {
		s.pruneAnalyticsCaches(now)
	}
	stats, pruneErr := analytics.Prune(ctx, s.cfg.Releases, now, analytics.PruneOptions{
		RetentionDays: days, DryRun: dryRun, PageSize: 1000, MaxDeletes: maxDeletes, MaxKeys: maxKeys, StartAt: cursor,
	})
	warning := ""
	if stats.NextBox != "" || ctx.Err() != nil || errors.Is(pruneErr, context.DeadlineExceeded) {
		warning = "warning: backlog remains: "
		// Returning this error also fails the economics job through its
		// existing jobFailed call, even when the store itself succeeded.
		pruneErr = errors.Join(pruneErr, fmt.Errorf("analytics prune: backlog remains: entries_listed=%d deleted=%d would_delete=%d next_box=%q", stats.Listed, stats.Deleted, stats.WouldDelete, stats.NextBox))
	}
	log.Printf("console: analytics prune: %sretention_days=%d dry_run=%t apps=%d boxes=%d entries_listed=%d deleted=%d would_delete=%d keys_listed=%d versions_listed=%d keys_deleted=%d versions_deleted=%d keys_would_delete=%d versions_would_delete=%d skipped_malformed=%d errors=%d list_requests=%d delete_requests=%d next_box=%q",
		warning, days, dryRun, stats.Apps, stats.Boxes, stats.Listed, stats.Deleted, stats.WouldDelete, stats.KeysListed, stats.VersionsListed, stats.KeysDeleted, stats.VersionsDeleted, stats.KeysWouldDelete, stats.VersionsWouldDelete, stats.Malformed, stats.Errors, stats.ListCalls, stats.DeleteCalls, stats.NextBox)
	// A timeout must not prevent saving progress. This final local write has
	// its own small deadline, independent of the bucket work's deadline.
	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer saveCancel()
	if _, err := s.store.db.ExecContext(saveCtx, `UPDATE analytics_prune_state SET next_box = ? WHERE id = 1 AND last_started = ?`, stats.NextBox, now.Unix()); err != nil {
		return fmt.Errorf("analytics prune: save progress: %w (pass: %v)", err, pruneErr)
	}
	return pruneErr
}

// Cache TTLs control reads; an idle entry can otherwise remain allocated long
// after its last view. The daily deletion sweep also drops those old summaries.
func (s *Server) pruneAnalyticsCaches(now time.Time) {
	s.usageDays.prune(now)
	s.trafficMemo.mu.Lock()
	defer s.trafficMemo.mu.Unlock()
	for key, entry := range s.trafficMemo.m {
		if now.Sub(entry.at) >= analyticsMemoTTL || now.Before(entry.at) {
			delete(s.trafficMemo.m, key)
		}
	}
}
