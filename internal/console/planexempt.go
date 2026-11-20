package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/plans"
)

// The ops account is exempt from plans (Paul, 2026-10-28). Account #1 is
// the deployment operator's built-in account: it runs the console and the
// platform's own apps, and its owners are the operators. It has no plan:
//
//   - no limits: the console never writes its limits record, and a box
//     reads an account with no record as having no limits (internal/host's
//     plansPass), the same as a deployment with plans off;
//   - no caps, warnings, grace, after-grace stages, throttle or lapse;
//   - owning it is not owning a free account;
//   - no billing: the billing page says there is nothing to buy; every
//     billing door refuses it at its entry (billingOwner), and no billing
//     hold can be had for it (holdBilling), so no door, pass, webhook sync
//     or invite acts on its billing state;
//   - the operator plan door refuses it.
//
// An account_plans row it already holds (dev's sponsored row) is ignored,
// never migrated or deleted. Every path above asks planExempt
// (TestPlanExemptConsulted).

// planExempt reports whether plans never govern the account: the built-in
// ops account (Store.planExemptID, always OpsAccountID).
func (s *Store) planExempt(accountID int64) bool { return accountID == s.planExemptID }

// errPlanExempt refuses a plan change for the exempt account.
var errPlanExempt = errors.New("console: " + planCopyExempt)

// errBillingExempt refuses a billing door for the exempt account.
var errBillingExempt = billingRefusal{Key: "notice.exempt"}

// errBillingPlatform refuses billing for a linked account (platform
// accounts spec §8): its plan is its platform's, and it never gets a
// payment customer (holdBilling).
var errBillingPlatform = billingRefusal{Key: "notice.platform_generic"}

// settlePlanExempt is the one place that clears what a plan left on the
// exempt account before it was exempt. It runs once per console start,
// from the first limits pass, and is done only when both steps succeeded;
// a failure leaves it not done, and the next pass retries. Each step
// changes nothing when its state is absent:
//
//   - the limits record (plans 2; accounts/<sqid>/limits.json), which is
//     how the plan's limits, the 4c throttle and the 4d turned-off hosts
//     reach the boxes: deleted, so boxes read no limits, no throttle and
//     nothing turned off;
//   - cap rows (4a, plan_cap_state), behind warning emails, banners and CLI
//     warning headers: deleted.
//
// Nothing else is cleared (Paul's cut, discussion 455): no storage deny,
// plan mail pause or lapse item can exist on ops on any deployment. The
// flagship never had a plan catalog, and dev's ops was sponsored a minute
// after plans went on there, days before the storage, email or lapse
// stages could act. The exemption stops new ones: EffectiveLimits is nil
// for ops, so no grace pass measures it.
//
// The account's plan row (its throttle, lapse mark and turned-off column)
// is left as it is: nothing reads it for ops, and it is never published.
func (s *Server) settlePlanExempt(ctx context.Context, now time.Time) {
	if s.planExemptSettled.Load() {
		return
	}
	acct, err := s.store.AccountByID(s.store.planExemptID)
	if err != nil {
		log.Printf("console: plan limits: exempt account: %v", err)
		jobFailed(ctx, fmt.Errorf("plan limits: exempt account: %w", err))
		return
	}
	if acct == nil {
		s.planExemptSettled.Store(true)
		return
	}
	defer s.lapseLock(acct.ID)()
	if err := s.clearPlanState(ctx, acct); err != nil {
		log.Printf("console: plan limits: exempt account %s: %v", acct.Sqid, err)
		jobFailed(ctx, fmt.Errorf("plan limits: exempt account %s: %w", acct.Sqid, err))
		return
	}
	s.planExemptSettled.Store(true)
}

// clearPlanState is settlePlanExempt's two steps. Both run whatever the
// other did, and every error comes back.
func (s *Server) clearPlanState(ctx context.Context, acct *Account) error {
	var errs []error
	if err := s.cfg.Releases.Delete(ctx, plans.LimitsKey(acct.Sqid)); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, fmt.Errorf("limits record: %w", err))
	}
	states, err := s.store.CapStates(acct.ID)
	if err != nil {
		errs = append(errs, fmt.Errorf("cap rows: %w", err))
	}
	for _, st := range states {
		if err := s.store.DeleteCapState(acct.ID, st.Cap); err != nil {
			errs = append(errs, fmt.Errorf("cap row %s: %w", st.Cap, err))
		}
	}
	return errors.Join(errs...)
}
