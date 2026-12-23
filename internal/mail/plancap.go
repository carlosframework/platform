package mail

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// GrantSourcePlan marks a daily cap that came from the account's plan. The
// console rewrites it whenever the plan's limits change. An operator's cap
// (source "operator") is never rewritten.
const GrantSourcePlan = "plan"

// SetPlanCap sets one sender's daily cap from the account's plan, leaving
// its domains, addresses and pause as they are. It reports whether it wrote.
// A sender that is absent, being removed, not granted yet, or on an
// operator's cap is left alone; each is decided on the record the write
// replaces, so an operator's cap set meanwhile wins.
func SetPlanCap(ctx context.Context, s release.Store, acct, app, id string, dailyCap int, now time.Time) (bool, error) {
	if dailyCap <= 0 {
		return false, fmt.Errorf("mail: daily cap %d: must be positive", dailyCap)
	}
	unlock, err := lockMailAppContext(ctx, acct, app)
	if err != nil {
		return false, err
	}
	defer unlock()
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedSetPlanCap(ctx, s, acct, app, id, dailyCap, now)
	}
	var wrote bool
	err = WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}}, func(ctx context.Context) error {
			var err error
			wrote, err = claimUnserializedSetPlanCap(ctx, s, acct, app, id, dailyCap, now)
			return err
		})
	})
	return wrote, err
}

func claimUnserializedSetPlanCap(ctx context.Context, s release.Store, acct, app, id string, dailyCap int, now time.Time) (bool, error) {
	for attempt := 0; attempt < 8; attempt++ {
		sn, etag, err := GetSender(ctx, s, acct, app, id)
		if err != nil {
			return false, err
		}
		if sn == nil || sn.Removing != nil || sn.Grant == nil || sn.Grant.Source == "operator" ||
			(sn.Grant.DailyCap == dailyCap && sn.Grant.Source == GrantSourcePlan) {
			return false, nil
		}
		sn.Grant.DailyCap, sn.Grant.Source = dailyCap, GrantSourcePlan
		sn.Grant.At, sn.Grant.By = now, GrantSourcePlan
		if _, err := claimUnserializedPutSender(ctx, s, acct, app, sn, etag); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				continue
			}
			return false, err
		}
		return true, nil
	}
	return false, fmt.Errorf("mail: %s/%s/%s: sender kept changing: %w", acct, app, id, release.ErrCASConflict)
}
