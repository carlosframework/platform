package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/release"
)

const planLimitsPassInterval = time.Minute

// planLimitsPassBatch is how many rows one query reads; the pass pages
// through every due row regardless. A var so a test can shrink it.
var planLimitsPassBatch = 200

// StartPlanLimitsPass keeps every account's limits record in the bucket in
// step with its plan row and the configured catalog: now, then every
// minute (StartExpiryPass's shape). With no catalog it does nothing at all.
func (s *Server) StartPlanLimitsPass(ctx context.Context) {
	if s.cfg.Releases == nil || s.cfg.PlanCatalog == nil {
		return
	}
	t := time.NewTicker(planLimitsPassInterval)
	defer t.Stop()
	for {
		_ = s.jobs.Run(ctx, "StartPlanLimitsPass", func(ctx context.Context) error { s.planLimitsPass(ctx, time.Now()); return nil })
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// planLimitsPass is one pass at the given clock: give unassigned accounts
// the default plan, then publish every row the bucket is behind on. One
// account's failure never stops the others.
func (s *Server) planLimitsPass(ctx context.Context, now time.Time) {
	cat := s.cfg.PlanCatalog
	if s.cfg.Releases == nil || cat == nil {
		return
	}
	if _, err := s.store.EnsureDefaultPlans(cat.DefaultPlan, now); err != nil {
		log.Printf("console: plan limits: default plans: %v", err)
		jobFailed(ctx, fmt.Errorf("plan limits: default plans: %w", err))
		return
	}
	s.settlePlanExempt(ctx, now)
	if !s.settleKeptStorage(ctx, now) {
		return
	}
	s.operatorActionsPass(ctx, now)
	// Page by account id: a row that cannot be published (an orphaned
	// assignment) stays due, but never holds a later account back.
	var after int64
	for {
		rows, err := s.store.PlansToPublish(cat.ID(), after, planLimitsPassBatch)
		if err != nil {
			log.Printf("console: plan limits: list: %v", err)
			jobFailed(ctx, fmt.Errorf("plan limits: list: %w", err))
			return
		}
		for _, row := range rows {
			if ctx.Err() != nil {
				return
			}
			if err := s.publishAccountLimits(ctx, row, now); err != nil {
				log.Printf("console: plan limits: %s: %v", row.Sqid, err)
				jobFailed(ctx, fmt.Errorf("plan limits: %s: %w", row.Sqid, err))
			}
			after = row.AccountID
		}
		if len(rows) < planLimitsPassBatch {
			return
		}
	}
}

// publishAccountLimits writes row's effective limits to its account's
// record. An assignment the catalog cannot price (a plan or pack it no
// longer has) writes nothing, so boxes keep the last good record. A record
// already at this revision or newer, under this catalog, is left alone.
// The exempt account's row writes nothing and is not marked: it has no
// record, which boxes read as no limits.
func (s *Server) publishAccountLimits(ctx context.Context, row AccountPlanRow, now time.Time) error {
	cat := s.cfg.PlanCatalog
	if cat == nil {
		return errNoPlanCatalog
	}
	if s.store.planExempt(row.AccountID) {
		return nil
	}
	limits, err := cat.Effective(row.Plan, row.Packs, row.Sponsored)
	if err != nil {
		return err
	}
	limits = limits.WithKept(row.Kept)
	rec := &plans.Record{
		Account:   row.Sqid,
		CatalogID: cat.ID(),
		Plan:      row.Plan,
		Source:    row.Source,
		Revision:  row.Revision,
		Limits:    limits,
		IssuedAt:  now.UTC().Truncate(time.Second),
		Throttle:  row.Throttle,
		Disabled:  mergedDisabled(row),
	}
	for attempt := 0; attempt < 2; attempt++ {
		cur, etag, err := plans.GetLimits(ctx, s.cfg.Releases, row.Sqid)
		if err != nil {
			return err
		}
		if cur != nil && cur.CatalogID == rec.CatalogID && cur.Revision >= rec.Revision {
			return s.store.MarkPlanPublished(row.AccountID, row.Revision, cat.ID())
		}
		_, err = plans.PutLimits(ctx, s.cfg.Releases, rec, etag)
		if errors.Is(err, release.ErrCASConflict) {
			continue
		}
		if err != nil {
			return err
		}
		return s.store.MarkPlanPublished(row.AccountID, row.Revision, cat.ID())
	}
	return errors.New("lost two write races; the next pass retries")
}

// EffectiveLimits is EffectiveLimitsContext for callers with no request to
// follow.
func (s *Server) EffectiveLimits(acct *Account) (*plans.Limits, error) {
	return s.EffectiveLimitsContext(context.Background(), acct)
}

// EffectiveLimitsContext is acct's limits under the configured catalog, or
// nil when plans are off or the account is exempt (planExempt). An account
// with no row is on the default plan. Its read runs under ctx.
func (s *Server) EffectiveLimitsContext(ctx context.Context, acct *Account) (*plans.Limits, error) {
	l, _, err := s.limitsAndCeilings(ctx, acct)
	return l, err
}

// limitsAndCeilings is EffectiveLimitsContext and planCeilings from one read
// of the account's plan, so the two always belong to the same plan.
func (s *Server) limitsAndCeilings(ctx context.Context, acct *Account) (*plans.Limits, plans.Limits, error) {
	cat := s.cfg.PlanCatalog
	if cat == nil || s.store.planExempt(acct.ID) {
		return nil, plans.Limits{}, nil
	}
	row, err := s.store.AccountPlanContext(ctx, acct.ID)
	if err != nil {
		return nil, plans.Limits{}, err
	}
	plan, packs := cat.DefaultPlan, map[string]int(nil)
	var sponsored, kept *plans.Limits
	if row != nil {
		plan, packs, sponsored, kept = row.Plan, row.Packs, row.Sponsored, row.Kept
	}
	l, err := cat.Effective(plan, packs, sponsored)
	if err != nil {
		return nil, plans.Limits{}, err
	}
	l = l.WithKept(kept)
	return &l, cat.CeilingsFor(plan), nil
}

// planCeilings is the ceilings of acct's plan (Catalog.CeilingsFor): the
// catalog's, unless the plan sets its own. Plans must be on.
func (s *Server) planCeilings(ctx context.Context, acct *Account) plans.Limits {
	cat := s.cfg.PlanCatalog
	plan := cat.DefaultPlan
	if row, err := s.store.AccountPlanContext(ctx, acct.ID); err == nil && row != nil {
		plan = row.Plan
	}
	return cat.CeilingsFor(plan)
}
