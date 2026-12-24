package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/usage"
)

// planMailPauseAt is the day's send count at which the account's mail is
// paused (plans 4b, spec §5.6): twice the plan's daily limit, never above
// the catalog's email ceiling. 0 means the plan sets no email limit.
func planMailPauseAt(l *plans.Limits, ceilings plans.Limits) int64 {
	if l == nil || l.EmailPerDay <= 0 {
		return 0
	}
	at := 2 * int64(l.EmailPerDay)
	if c := int64(ceilings.EmailPerDay); c > 0 && at > c {
		at = c
	}
	return at
}

// enforceAccountMail pauses every sender of the account once its sends for
// the UTC day reach planMailPauseAt. The pause does not wait for notice:
// email's grace ends at 2x within the day, and sending reputation is
// shared by every tenant (Paul, 2026-10-25). An app sender in per-instance
// mode is left alone: it cannot be resumed automatically, and pausing it
// would deactivate every instance's key.
func (s *Server) enforceAccountMail(ctx context.Context, acct string) (bool, error) {
	now := s.now()
	if s.cfg.PlanCatalog == nil {
		return false, nil
	}
	a, err := s.store.AccountBySqid(acct)
	if err != nil || a == nil {
		return false, err
	}
	l, err := s.EffectiveLimitsContext(ctx, a)
	if err != nil || l == nil {
		return false, err
	}
	// The day's pause first: it holds until the day rolls, so it is the
	// one to take when both are due.
	kind, audit := "", ""
	if at := planMailPauseAt(l, s.planCeilings(ctx, a)); at > 0 {
		sent, err := s.store.AccountSends(ctx, acct, usage.DayOf(now))
		if err != nil {
			return false, err
		}
		if sent >= at {
			kind = mail.PauseKindPlan
			audit = fmt.Sprintf("plan: %d of %d emails today, paused at twice the limit until the UTC day rolls", sent, l.EmailPerDay)
		}
	}
	// The hour's (#1076): held back once the hour's sends reach the
	// plan's hourly limit, until the hour rolls (resumePlanMail).
	if kind == "" && l.EmailPerHour > 0 {
		sent, err := s.store.AccountHourSends(ctx, acct, now)
		if err != nil {
			return false, err
		}
		if sent >= int64(l.EmailPerHour) {
			kind = mail.PauseKindPlanHour
			audit = fmt.Sprintf(freeStorageCopy["mail.plan_hour.paused"], sent, l.EmailPerHour)
		}
	}
	if kind == "" {
		return false, nil
	}
	apps, err := s.store.AppsIn(a.ID)
	if err != nil {
		return false, err
	}
	// Every app and sender is tried; one that fails does not hold the rest
	// back (Astra plans-4b finding 4).
	paused := false
	var errs []error
	// A sender anything can send as, and that is not already paused: the
	// pause is read through mail.EffectivePause (decision 8). The day's
	// pause also replaces an hourly one (Astra #1076 R1 finding 2): left as
	// plan-hour, it would lift at the hour roll with the day's allowance
	// spent.
	free := func(cur *mail.Sender) bool {
		pz := mail.EffectivePause(cur)
		return pz == nil || (kind == mail.PauseKindPlan && pz.LiftsAtHourRoll())
	}
	eligible := func(cur *mail.Sender) bool {
		return mail.CanSend(cur) && free(cur) && !cur.PerInstance && s.planHoldCurrent(kind, now)
	}
	for _, app := range apps {
		// A per-instance app is held by one write the mailer reads for every
		// instance (instance senders decision 16 (a)), before any listing.
		if handled, err := s.planPausePerInstanceApp(ctx, a, app, kind, audit, now); handled || err != nil {
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", app, err))
			} else {
				paused = true
			}
			continue
		}
		senders, err := mail.ListSenders(ctx, s.cfg.Releases, acct, app)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", app, err))
			continue
		}
		for _, sn := range senders {
			// Whether it is already paused is asked only under the app lock
			// (eligible, below): a resume may be lifting that pause now.
			if !mail.CanSend(sn) {
				continue
			}
			if sn.PerInstance {
				log.Printf("console: plan mail %s: %s/%s is per-instance; left to its own cap", acct, app, sn.ID)
				continue
			}
			if _, err := mail.SetSenderPausedIf(ctx, s.claimMailStore(), s.cfg.MailProvisioner, acct, app, sn.ID, true, kind, now, eligible); err != nil {
				if !errors.Is(err, mail.ErrNotEligible) {
					errs = append(errs, fmt.Errorf("%s/%s: %w", app, sn.ID, err))
				}
				continue
			}
			paused = true
			s.audit(a, app, "ses", "mail.paused", fmt.Sprintf("%s: %s", mailAuditSubject(app, sn.ID), audit))
		}
	}
	return paused, errors.Join(errs...)
}

// planHoldCurrent says the day or hour a plan hold of this kind was measured
// in, at, is not over. Asked where the hold is written: one that is over
// would stop an account that has a fresh allowance.
func (s *Server) planHoldCurrent(kind string, at time.Time) bool {
	if kind == mail.PauseKindPlanHour {
		return mailHour(at) == mailHour(s.now())
	}
	return usage.DayOf(at) == usage.DayOf(s.now())
}

// planMailSpent is the one resume rule for plan holds (Paul, #1086
// decision 6; Astra #1076 R1 and R2 finding 2): a plan hold, the day's or
// the hour's, may be lifted only while neither the day's allowance (at the
// day's pause point, twice the daily limit) nor the current UTC hour's
// (the hourly limit) is spent. Every resume path reaches it through
// resumeStaleCapPause: the hourly grace pass (resumePlanMail), the SES
// event path (enforceMailLimits) and `carlos email status`. With plans off
// or no limit set, nothing is spent.
func (s *Server) planMailSpent(ctx context.Context, acct string) (bool, error) {
	now := s.now()
	if s.cfg.PlanCatalog == nil {
		return false, nil
	}
	a, err := s.store.AccountBySqid(acct)
	if err != nil || a == nil {
		return false, err
	}
	l, err := s.EffectiveLimitsContext(ctx, a)
	if err != nil || l == nil {
		return false, err
	}
	if at := planMailPauseAt(l, s.planCeilings(ctx, a)); at > 0 {
		sent, err := s.store.AccountSends(ctx, acct, usage.DayOf(now))
		if err != nil || sent >= at {
			return err == nil, err
		}
	}
	if l.EmailPerHour > 0 {
		sent, err := s.store.AccountHourSends(ctx, acct, now)
		if err != nil || sent >= int64(l.EmailPerHour) {
			return err == nil, err
		}
	}
	return false, nil
}

// recordMailHourSend counts a Send event toward the account's hourly
// email limit (#1076). A failed write is logged and the ingest goes on: the
// day's counts and limits still run.
func (s *Server) recordMailHourSend(ctx context.Context, acct, app, evType string, at time.Time) {
	if evType != mail.EventSend {
		return
	}
	if err := s.store.RecordMailHourSend(ctx, acct, app, at); err != nil {
		log.Printf("console: ses events: recording an hourly send for %s/%s -> %v", acct, app, err)
	}
}

// resumePlanMail lifts plan and cap pauses from an earlier UTC day, and
// plan pauses from an earlier UTC hour (#1076), on every sender of the
// account. A paused sender sends nothing, so no SES event would ever resume
// it; the hourly grace pass does. An account whose day's sends are still at
// the day's pause is paused again for the day straight after. It also keeps
// every sender's daily cap at the plan's (convergeSenderCap), on a plan
// change and on each hourly pass.
func (s *Server) resumePlanMail(ctx context.Context, acct *Account) error {
	apps, err := s.store.AppsIn(acct.ID)
	if err != nil {
		return err
	}
	senderCap, source, err := s.senderCapFor(ctx, acct)
	if err != nil {
		return err
	}
	var errs []error
	for _, app := range apps {
		if err := s.resumePlanInstancesPause(ctx, acct, app); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", app, err))
		}
		// A sender that cannot be read costs the others nothing but the
		// lifting of their pauses: their caps still follow the plan.
		senders, listErr := mail.ReadableSenders(ctx, s.cfg.Releases, acct.Sqid, app)
		if listErr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", app, listErr))
		}
		for _, sn := range senders {
			if source == mail.GrantSourcePlan {
				if err := s.convergeSenderCap(ctx, acct, app, sn, senderCap, s.now()); err != nil {
					errs = append(errs, fmt.Errorf("%s/%s: daily cap: %w", app, sn.ID, err))
				}
			}
			if listErr != nil {
				continue
			}
			if _, _, err := s.resumeStaleCapPause(ctx, acct.Sqid, app, sn.ID, sn); err != nil {
				errs = append(errs, fmt.Errorf("%s/%s: %w", app, sn.ID, err))
			}
		}
	}
	if _, err := s.enforceAccountMail(ctx, acct.Sqid); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
