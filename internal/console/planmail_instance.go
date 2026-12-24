package console

// The account plan pause over a per-instance app (instance senders design,
// decision 16 (a)): one write on the app sender, InstancesPause, which the
// mailer reads for every instance sender of the app. The plan pause does not
// enumerate instance senders, so an unreadable one can never escape it.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
)

// planPausePerInstanceApp reads the app sender first. For a per-instance
// app it holds every instance with the plan pause of this kind, reports
// handled (so the caller skips the app's sender enumeration), and audits a
// write. The hold is written only when, as read inside the CAS, there is
// none or there is the hour's and this is the day's: a day's, manual or
// rate hold is never replaced (Task 4 review P1-1, P1-2). For any other app
// it reports not handled and writes nothing.
func (s *Server) planPausePerInstanceApp(ctx context.Context, acct *Account, app, kind, audit string, now time.Time) (bool, error) {
	sn, _, err := mail.GetSender(ctx, s.cfg.Releases, acct.Sqid, app, mail.SenderAppID)
	if err != nil {
		return false, err
	}
	if sn == nil || !sn.PerInstance {
		return false, nil
	}
	wrote := false
	cond := func(cur *mailwire.Pause) bool {
		wrote = s.planHoldCurrent(kind, now) &&
			(cur == nil || (cur.Kind == mail.PauseKindPlanHour && kind == mail.PauseKindPlan))
		return wrote
	}
	if _, err := mail.SetInstancesPauseIf(ctx, s.claimMailStore(), acct.Sqid, app, &mailwire.Pause{Kind: kind, At: now}, cond); err != nil {
		return true, err
	}
	if wrote {
		s.audit(acct, app, "ses", "mail.paused", fmt.Sprintf("%s (every instance): %s", app, audit))
	}
	return true, nil
}

// resumePlanInstancesPause lifts a per-instance app's plan hold under the
// same rule as every other plan hold: the hold is from an earlier UTC day
// (or hour, for the hourly hold) and planMailSpent says the allowance is
// free. The clear re-asks, inside the CAS, that the hold is still exactly
// the one judged stale, so a hold written meanwhile survives. A manual or
// rate hold never lifts here.
func (s *Server) resumePlanInstancesPause(ctx context.Context, acct *Account, app string) error {
	sn, _, err := mail.GetSender(ctx, s.cfg.Releases, acct.Sqid, app, mail.SenderAppID)
	if err != nil || sn == nil || !sn.PerInstance || sn.InstancesPause == nil {
		return err
	}
	seen := *sn.InstancesPause
	stale := func(pz *mailwire.Pause) bool {
		now := s.now()
		return pz != nil &&
			((pz.Kind == mail.PauseKindPlan && pz.At.UTC().Format("2006-01-02") < now.UTC().Format("2006-01-02")) ||
				(pz.Kind == mail.PauseKindPlanHour && mailHour(pz.At) < mailHour(now)))
	}
	if !stale(&seen) {
		return nil
	}
	// Asked under the app lock, as resumeStaleCapPause does.
	var spentErr error
	cleared := false
	if _, err := mail.SetInstancesPauseIf(ctx, s.claimMailStore(), acct.Sqid, app, nil, func(cur *mailwire.Pause) bool {
		cleared = cur != nil && cur.Kind == seen.Kind && cur.At.Equal(seen.At) && stale(cur)
		if cleared {
			var spent bool
			spent, spentErr = s.planMailSpent(ctx, acct.Sqid)
			cleared = spentErr == nil && !spent
		}
		return cleared
	}); err != nil || spentErr != nil {
		return errors.Join(err, spentErr)
	}
	if cleared {
		s.audit(acct, app, "ses", "mail.resumed", fmt.Sprintf("%s (every instance): plan hold lifted", app))
	}
	return nil
}
