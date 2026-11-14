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
func (s *Server) enforceAccountMail(ctx context.Context, acct string, now time.Time) (bool, error) {
	if s.cfg.PlanCatalog == nil {
		return false, nil
	}
	a, err := s.store.AccountBySqid(acct)
	if err != nil || a == nil {
		return false, err
	}
	l, err := s.EffectiveLimits(a)
	if err != nil || l == nil {
		return false, err
	}
	at := planMailPauseAt(l, s.cfg.PlanCatalog.Ceilings)
	if at == 0 {
		return false, nil
	}
	sent, err := s.store.AccountSends(ctx, acct, usage.DayOf(now))
	if err != nil || sent < at {
		return false, err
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
	// pause is read through mail.EffectivePause (decision 8).
	eligible := func(cur *mail.Sender) bool {
		return mail.CanSend(cur) && mail.EffectivePause(cur) == nil && !cur.PerInstance
	}
	for _, app := range apps {
		senders, err := mail.ListSenders(ctx, s.cfg.Releases, acct, app)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", app, err))
			continue
		}
		for _, sn := range senders {
			if !mail.CanSend(sn) || mail.EffectivePause(sn) != nil {
				continue
			}
			if sn.PerInstance {
				log.Printf("console: plan mail %s: %s/%s is per-instance; left to its own cap", acct, app, sn.ID)
				continue
			}
			if _, err := mail.SetSenderPausedIf(ctx, s.claimMailStore(), s.cfg.MailProvisioner, acct, app, sn.ID, true, mail.PauseKindPlan, now, eligible); err != nil {
				if !errors.Is(err, mail.ErrNotEligible) {
					errs = append(errs, fmt.Errorf("%s/%s: %w", app, sn.ID, err))
				}
				continue
			}
			paused = true
			s.audit(a, app, "ses", "mail.paused", fmt.Sprintf("%s: plan: %d of %d emails today, paused at twice the limit until the UTC day rolls",
				mailAuditSubject(app, sn.ID), sent, l.EmailPerDay))
		}
	}
	return paused, errors.Join(errs...)
}

// resumePlanMail lifts plan and cap pauses from an earlier UTC day on every
// sender of the account. A paused sender sends nothing, so no SES event
// would ever resume it; the hourly grace pass does.
func (s *Server) resumePlanMail(ctx context.Context, acct *Account, now time.Time) error {
	apps, err := s.store.AppsIn(acct.ID)
	if err != nil {
		return err
	}
	var errs []error
	for _, app := range apps {
		senders, err := mail.ListSenders(ctx, s.cfg.Releases, acct.Sqid, app)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", app, err))
			continue
		}
		for _, sn := range senders {
			if _, _, err := s.resumeStaleCapPause(ctx, acct.Sqid, app, sn.ID, sn, now); err != nil {
				errs = append(errs, fmt.Errorf("%s/%s: %w", app, sn.ID, err))
			}
		}
	}
	return errors.Join(errs...)
}
