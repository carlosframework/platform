package console

import (
	"context"
	"fmt"
	"log"
	"time"
)

// discrepancyScanCap bounds one app's record listing. ListRecords treats
// max=0 as "list nothing", so the cap must be explicit.
const discrepancyScanCap = 10000

// LogPlacementDiscrepancies is spec §5.7 step 4, run once at console
// start. For each app holding a non-home region, it lists records with an
// empty region created after the app — the shape a console rolled back
// below the floor would have written. Shapes that never inherit the app
// default are skipped (static, addr-backed, replica, pooled, fleet). A
// deliberate home override looks the same and the record keeps no
// provenance, so each line is a CANDIDATE for review, worded as one (C29).
// It only logs: an error is reported and skipped, never returned, so the
// check can neither block nor fail console start.
//
// It reads instance records, so it runs as a unit of record work
// (lifetimes_cutover.go): admitted as a read, and retried every
// lifetimesWatchInterval while the console is still starting.
func (s *Server) LogPlacementDiscrepancies(ctx context.Context) {
	for !s.lifetimesIteration(ctx, "placement check", false, false, func(ctx context.Context) {
		_ = s.jobs.Run(ctx, "LogPlacementDiscrepancies", func(ctx context.Context) error {
			s.logPlacementDiscrepancies(ctx, discrepancyScanCap)
			return nil
		})
	}) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(lifetimesWatchInterval):
		}
	}
}

func (s *Server) logPlacementDiscrepancies(ctx context.Context, scanCap int) {
	if s.cfg.Releases == nil {
		return
	}
	apps, err := s.store.NonHomeAppRegions()
	if err != nil {
		log.Printf("console: placement discrepancy check: %v", err)
		jobFailed(ctx, fmt.Errorf("placement discrepancy check: %w", err))
		return
	}
	for _, a := range apps {
		recs, truncated, err := s.listRecords(ctx, a.Sqid, a.App, scanCap)
		if err != nil {
			log.Printf("console: placement discrepancy check %s/%s: %v", a.Sqid, a.App, err)
			jobFailed(ctx, fmt.Errorf("placement discrepancy check %s/%s: %w", a.Sqid, a.App, err))
			continue
		}
		if truncated {
			log.Printf("console: placement discrepancy check %s/%s: only the first %d records were checked", a.Sqid, a.App, scanCap)
		}
		for _, r := range recs {
			if r.Region != "" || r.Role != "" || r.Pool != "" || !r.DerivesPaths() || r.CreatedAt.Before(a.CreatedAt) {
				continue
			}
			log.Print("console: " + msgPlacementDiscrepancy(r.Host, a.App, a.Region))
		}
	}
}
