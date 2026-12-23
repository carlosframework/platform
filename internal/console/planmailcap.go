package console

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/plans"
)

// planSenderCap is one sender's daily cap under the account's limits: the
// count at which the whole account's mail is paused (planMailPauseAt), so
// one app can use the account's full allowance and its grace. A plan whose
// daily limit is no more than the default cap, or that sets none, keeps
// the default. Never above the plan's ceiling.
func planSenderCap(l *plans.Limits, ceilings plans.Limits) int {
	if l == nil || l.EmailPerDay <= TierCap("") {
		if c := ceilings.EmailPerDay; c > 0 {
			return min(c, TierCap(""))
		}
		return TierCap("")
	}
	return int(planMailPauseAt(l, ceilings))
}

// settlePlanCap puts one sender on the plan's cap for a door that is not
// holding the account's lapse lock. A plan change writes the plan and then
// converges every sender, so a door that worked from the old plan could
// write its cap last; reading the plan again after the write catches that.
// It returns the last cap it wrote, 0 for none, whatever failed after.
func (s *Server) settlePlanCap(ctx context.Context, acct *Account, app, id string) (int, error) {
	wrote := 0
	dailyCap, source, err := s.senderCapFor(ctx, acct)
	for attempt := 0; err == nil && attempt < 4; attempt++ {
		if source != mail.GrantSourcePlan {
			return wrote, nil
		}
		did, err := mail.SetPlanCap(ctx, s.claimMailStore(), acct.Sqid, app, id, dailyCap, time.Now())
		if err != nil {
			return wrote, err
		}
		if did {
			wrote = dailyCap
		}
		set := dailyCap
		if dailyCap, source, err = s.senderCapFor(ctx, acct); err != nil {
			return wrote, err
		} else if dailyCap == set {
			return wrote, nil
		}
	}
	if err != nil {
		return wrote, err
	}
	return wrote, errors.New("the plan kept changing; the hourly pass sets the cap")
}

// senderCapFor is the daily cap and grant source a sender of acct starts
// on: the plan's, or the default where no plan governs the account.
func (s *Server) senderCapFor(ctx context.Context, acct *Account) (int, string, error) {
	l, ceilings, err := s.limitsAndCeilings(ctx, acct)
	if err != nil {
		return 0, "", err
	}
	if l == nil {
		return TierCap(""), "tier:free", nil
	}
	return planSenderCap(l, ceilings), mail.GrantSourcePlan, nil
}

// convergeSenderCap brings one sender's cap to the plan's (dailyCap). It
// lifts nothing: a pause the old cap caused clears on the UTC day roll, or
// by an operator. An operator's cap stays.
func (s *Server) convergeSenderCap(ctx context.Context, acct *Account, app string, sn *mail.Sender, dailyCap int, now time.Time) error {
	if sn.Grant == nil || sn.Grant.Source == "operator" ||
		(sn.Grant.DailyCap == dailyCap && sn.Grant.Source == mail.GrantSourcePlan) {
		return nil
	}
	wrote, err := mail.SetPlanCap(ctx, s.claimMailStore(), acct.Sqid, app, sn.ID, dailyCap, now)
	if wrote {
		log.Printf("console: plan mail %s: %s/%s: daily cap %d -> %d", acct.Sqid, app, sn.ID, mailCapFor(sn.Grant), dailyCap)
	}
	return err
}
