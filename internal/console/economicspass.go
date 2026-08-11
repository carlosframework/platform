package console

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// economicsPassInterval is how often the pass wakes. Each day's objects are
// create-only, so waking hourly costs one conditional GET per family once
// the day is written — and catches up promptly after a console restart.
const economicsPassInterval = time.Hour

// StartEconomicsPass runs economicsPass immediately and then hourly until
// ctx is done. Started from cmd/console's serve(), deliberately NOT from
// NewServer — the StartAlertWatcher rule: test servers never grow
// goroutines (alertwatch.go:44).
func (s *Server) StartEconomicsPass(ctx context.Context) {
	t := time.NewTicker(economicsPassInterval)
	defer t.Stop()
	for {
		if err := s.economicsPass(ctx, time.Now()); err != nil {
			log.Printf("console: economics pass: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// economicsPass runs the daily economics writes for now's UTC day: census,
// storage sweep, statements, bill pull. Each stage degrades independently —
// a failed stage logs and the next still runs, because a missing census day
// must not cost the month's statements (spec: error handling).
func (s *Server) economicsPass(ctx context.Context, now time.Time) error {
	date := usage.DayOf(now)
	if err := s.censusPass(ctx, date); err != nil {
		log.Printf("console: census pass %s: %v", date, err)
	}
	// Task 9 adds: s.storagePass(ctx, date)
	// Task 10 adds: s.statementsPass(ctx, now)
	// Task 12 adds: s.billPass(ctx, now)
	return nil
}

// censusPass snapshots per-account app/route counts, create-only. Counted by
// account NAME: release.RouteAccount normalizes a route with no account
// (Route.Account == "") to release.OpsAccount, the deployment operator's
// built-in account — so pre-accounts routes land in one place instead of
// scattering under "".
func (s *Server) censusPass(ctx context.Context, date string) error {
	key := usage.CensusDayKey(date)
	if _, _, err := s.cfg.Releases.Get(ctx, key); err == nil {
		return nil // today already written (by us or a sibling console)
	}
	// Guard both the unconfigured and the unmounted-volume case before
	// opening: registry.Open goes through sql.Open, which creates and
	// migrates an EMPTY sqlite file at whatever path it's given, missing
	// file or not. Left unguarded, a console booted with no registry path
	// or an unmounted registry volume would read that empty DB as zero
	// routes and CreateDayObject an all-zero census day — create-only, so
	// that day could never be corrected, plus a stray sqlite file left at
	// the registry path. Mirrors instanceHealth's same-shaped guard for the
	// empty-string case (apiinstances.go:207).
	if s.cfg.Registry == "" {
		return fmt.Errorf("console: census pass: no registry configured")
	}
	if _, err := os.Stat(s.cfg.Registry); err != nil {
		return fmt.Errorf("console: census pass: registry %s: %w", s.cfg.Registry, err)
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return err
	}
	routes, err := reg.List()
	if err != nil {
		return err
	}
	accounts := map[string]usage.CensusAccount{}
	apps := map[string]map[string]bool{}
	for _, rt := range routes {
		acct := release.RouteAccount(rt)
		c := accounts[acct]
		c.Routes++
		if apps[acct] == nil {
			apps[acct] = map[string]bool{}
		}
		if rt.App != "" && !apps[acct][rt.App] {
			apps[acct][rt.App] = true
			c.Apps++
		}
		accounts[acct] = c
	}
	day := usage.CensusDay{V: 1, Date: date, Accounts: accounts}
	_, err = usage.CreateDayObject(ctx, s.cfg.Releases, key, day)
	return err
}
