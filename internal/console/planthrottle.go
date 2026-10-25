package console

import (
	"context"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/plans"
)

// bandwidthThrottleDue: the month's bandwidth has reached twice the limit,
// table 4.2's hard ceiling, "then throttled", which does not wait for
// notice (Paul, 2026-10-25).
func bandwidthThrottleDue(st capState, now time.Time) bool {
	return st.Period == capPeriod(capBandwidth, now) && st.Level == levelCeiling
}

// awakeThrottleDue: the month's awake hours have reached twice the limit
// and an owner has had notice for 72 hours. Awake hours have no hard
// ceiling, so the notice rule holds (Paul, 2026-10-25).
func awakeThrottleDue(st capState, now time.Time) bool {
	return st.Period == capPeriod(capAwakeHours, now) && st.Level == levelCeiling &&
		!st.NoticeAt.IsZero() && !st.NoticeAt.After(now.Add(-72*time.Hour))
}

// convergeThrottle sets the account's throttle from this pass's rows
// (plans 4c). Per cap: measured decides from the predicate; not offered by
// the plan means no throttle; offered but unmeasured keeps what is stored
// (unknown is not over), unless the stored throttle has already expired.
func (s *Server) convergeThrottle(ctx context.Context, acct *Account, states map[capID]capState, measured, offered map[capID]bool, now time.Time) error {
	if s.cfg.PlanCatalog == nil {
		return nil
	}
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil || row == nil {
		return err
	}
	var bw, aw bool
	if row.Throttle.Active(now) {
		bw, aw = row.Throttle.Bandwidth, row.Throttle.Awake
	}
	decide := func(c capID, cur bool, due func(capState, time.Time) bool) bool {
		switch {
		case measured[c]:
			return due(states[c], now)
		case !offered[c]:
			return false
		}
		return cur
	}
	bw = decide(capBandwidth, bw, bandwidthThrottleDue)
	aw = decide(capAwakeHours, aw, awakeThrottleDue)
	var next *plans.Throttle
	if bw || aw {
		next = &plans.Throttle{Bandwidth: bw, Awake: aw, Until: graceEnd(capBandwidth, now)}
	}
	changed, err := s.store.SetAccountThrottle(acct.ID, next, now)
	if err != nil || !changed {
		return err
	}
	if next == nil {
		s.audit(acct, "", "plan", "plan.unthrottled", "plan: the account is no longer slowed down")
		return nil
	}
	s.audit(acct, "", "plan", "plan.throttled", fmt.Sprintf("plan: slowed down until %s (bandwidth %v, awake hours %v)",
		next.Until.Format("2 January 2006"), bw, aw))
	return nil
}
