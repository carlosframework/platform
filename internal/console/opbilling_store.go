package console

import (
	"strings"
	"time"
)

// The billing overview's two reads beyond Plan 1's records (billing
// dashboard plan 2, Task 4): the sign-up funnel and each account's nearest
// cap.

// opSQLBillingFunnel counts live accounts, those with a live app, and those
// active in the window: a member seen (users.last_seen) or signed in
// (sessions.created_at) since ?1, or a deploy (an audit row of
// deployActions) on the account since ?1.
const opSQLBillingFunnel = `SELECT COUNT(*),
 COALESCE(SUM(EXISTS(SELECT 1 FROM apps p WHERE p.account_id = a.id AND p.deleted_at = 0)), 0),
 COALESCE(SUM(
  EXISTS(SELECT 1 FROM memberships m JOIN users u ON u.address = m.address WHERE m.account_id = a.id AND u.last_seen >= ?1)
  OR EXISTS(SELECT 1 FROM memberships m JOIN sessions s ON s.address = m.address WHERE m.account_id = a.id AND s.created_at >= ?1)
  OR EXISTS(SELECT 1 FROM audit d WHERE d.account_id = a.id AND d.created_at >= ?1 AND d.action IN (?2, ?3))
 ), 0)
FROM accounts a WHERE a.deleted_at = 0`

// BillingFunnel is the overview's sign-up funnel at now: live accounts,
// those with a live app, and those active in the last 30 days (a member
// seen or signed in, or a deploy on the account).
func (s *Store) BillingFunnel(now time.Time) (signedUp, withApp, active30 int, err error) {
	since := now.Add(-30 * 24 * time.Hour).Unix()
	err = s.db.QueryRow(opSQLBillingFunnel, since, deployActions[0], deployActions[1]).Scan(&signedUp, &withApp, &active30)
	return signedUp, withApp, active30, err
}

// NearestCaps is, per account, the cap closest to its limit at now. The
// contract: only the five labelled caps (usageCaps, the caps the usage
// summary names and that have approved labels); only rows of the current
// period (Period == capPeriod(cap, now), as the usage summary counts them);
// among rows with cap_limit > 0, the highest used / cap_limit; ties go to
// the cap first in usageCaps. An account with no such row is absent.
func (s *Store) NearestCaps(now time.Time) (map[int64]capState, error) {
	caps := make([]string, len(usageCaps))
	args := make([]any, len(usageCaps))
	for i, c := range usageCaps {
		caps[i], args[i] = "?", string(c)
	}
	rows, err := s.db.Query(`SELECT account_id, cap, period, level, used, cap_limit, updated_at FROM plan_cap_state
 WHERE cap_limit > 0 AND cap IN (`+strings.Join(caps, ", ")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rank := map[capID]int{}
	for i, c := range usageCaps {
		rank[c] = i
	}
	out := map[int64]capState{}
	for rows.Next() {
		var st capState
		var updated int64
		if err := rows.Scan(&st.AccountID, &st.Cap, &st.Period, &st.Level, &st.Used, &st.Limit, &updated); err != nil {
			return nil, err
		}
		st.UpdatedAt = timeOrZero(updated)
		if st.Period != capPeriod(st.Cap, now) {
			continue
		}
		cur, ok := out[st.AccountID]
		if !ok || capNearer(st, cur, rank) {
			out[st.AccountID] = st
		}
	}
	return out, rows.Err()
}

// capNearer is whether a is closer to its limit than b: a higher used /
// limit, then the cap earlier in rank. Both limits are positive; the
// ratios are compared as floats, since a byte count times a byte limit
// overflows int64.
func capNearer(a, b capState, rank map[capID]int) bool {
	x, y := capRatio(a), capRatio(b)
	if x != y {
		return x > y
	}
	return rank[a.Cap] < rank[b.Cap]
}

// capRatio is st's used / limit; its limit is positive.
func capRatio(st capState) float64 { return float64(st.Used) / float64(st.Limit) }
