package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/release"
)

// settleKeptStorage grandfathers object storage (#1076): every account on a
// plan with kept_storage (plans.Plan.KeptStorage) whose object storage an
// operator approved before the plan's cutoff keeps the plan's earlier
// storage, recorded on its plan row (SetAccountKept) and merged into its
// limits from then on. Free's catalog 2026-11-15-v1 is the first: 1 GB for
// an account approved before 2026-11-15, where the plan now gives 50 MB.
//
// The cutoff is in the past and an approval is never back-dated, so the
// set of accounts is closed: this runs once per console start and catalog,
// from the first limits pass, and is done only once every account it found
// was recorded. A failure leaves it not done, and the next pass retries.
// It only ever raises what is kept: an account that moves to another plan
// keeps the figure, and a later catalog without kept_storage leaves it as
// it is. Writes are revision bumps, so the publish pass that follows in the
// same run carries them to the record.
//
// Until it has succeeded, nothing may act on a lowered storage figure that
// it might yet raise (Astra #1076 R1 finding 3): the limits pass publishes
// nothing (settleKeptStorage reports false), and the grace pass leaves the
// storage cap unmeasured (keptUnsettled), so no account is warned or
// denied at the new figure before its kept one is recorded.
func (s *Server) settleKeptStorage(ctx context.Context, now time.Time) bool {
	cat := s.cfg.PlanCatalog
	if cat == nil || s.cfg.Releases == nil || !s.keptUnsettled() {
		return true
	}
	if err := s.keepApprovedStorage(ctx, cat, now); err != nil {
		log.Printf("console: plan limits: kept storage: %v", err)
		jobFailed(ctx, fmt.Errorf("plan limits: kept storage: %w", err))
		return false
	}
	id := cat.ID()
	s.keptSettled.Store(&id)
	return true
}

// keptUnsettled reports whether the catalog keeps storage for some plan and
// settleKeptStorage has not yet finished for it.
func (s *Server) keptUnsettled() bool {
	cat := s.cfg.PlanCatalog
	if cat == nil || !slices.ContainsFunc(sortedPlanKeys(cat), func(name string) bool { return cat.Plans[name].KeptStorage != nil }) {
		return false
	}
	done := s.keptSettled.Load()
	return done == nil || *done != cat.ID()
}

// errKeptUnsettled is the storage cap's measurement while kept storage is
// unsettled: unknown, so the grace pass leaves the cap's row alone.
var errKeptUnsettled = errors.New("console: kept storage is not settled yet")

func (s *Server) keepApprovedStorage(ctx context.Context, cat *plans.Catalog, now time.Time) error {
	if !slices.ContainsFunc(sortedPlanKeys(cat), func(name string) bool { return cat.Plans[name].KeptStorage != nil }) {
		return nil
	}
	keys, err := s.cfg.Releases.List(ctx, "store/entitlements/")
	if err != nil {
		return fmt.Errorf("list entitlements: %w", err)
	}
	slices.Sort(keys)
	for _, key := range keys {
		const prefix, suffix = "store/entitlements/", ".json"
		sqid := strings.TrimSuffix(strings.TrimPrefix(key, prefix), suffix)
		if !strings.HasPrefix(key, prefix) || !strings.HasSuffix(key, suffix) ||
			!release.ValidAccount(sqid) || objstore.EntitlementKey(sqid) != key {
			continue
		}
		e, _, err := objstore.GetEntitlement(ctx, s.cfg.Releases, sqid)
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		if !e.Approved() {
			continue
		}
		acct, err := s.store.AccountBySqid(sqid)
		if err != nil {
			return fmt.Errorf("account %s: %w", sqid, err)
		}
		if acct == nil || s.store.planExempt(acct.ID) {
			continue
		}
		row, err := s.store.AccountPlan(acct.ID)
		if err != nil {
			return fmt.Errorf("account %s: plan: %w", sqid, err)
		}
		plan := cat.DefaultPlan
		if row != nil {
			plan = row.Plan
		}
		k := cat.Plans[plan].KeptStorage
		if k == nil || !e.Decision.At.Before(k.Cutoff()) {
			continue
		}
		if row != nil && row.Kept != nil && row.Kept.StorageBytes >= k.StorageBytes {
			continue
		}
		if row == nil {
			// Every account has a row once EnsureDefaultPlans ran this
			// pass; one that has none yet is kept on the next.
			return fmt.Errorf("account %s has no plan row yet", sqid)
		}
		kept := plans.Limits{}
		if row.Kept != nil {
			kept = *row.Kept
		}
		kept.StorageBytes = k.StorageBytes
		changed, err := s.store.SetAccountKept(acct.ID, &kept, now)
		if err != nil {
			return fmt.Errorf("account %s: %w", sqid, err)
		}
		if changed {
			s.audit(acct, "", "plans", "plan.kept",
				fmt.Sprintf("kept %d bytes of object storage, approved before %s", k.StorageBytes, k.ApprovedBefore))
		}
	}
	return nil
}

// sortedPlanKeys is the catalog's plan keys in order.
func sortedPlanKeys(cat *plans.Catalog) []string {
	keys := make([]string, 0, len(cat.Plans))
	for k := range cat.Plans {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
