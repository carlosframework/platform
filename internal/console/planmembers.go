package console

import (
	"context"
	"database/sql"
	"time"

	"github.com/carlosframework/platform/internal/plans"
)

// Seats and membership (plans 6b). A team plan's pooled limits follow its
// member count: the paid seats billing wrote on the plan row, or, while
// that is 0, the members counted now. So every membership change goes
// through the plan transition (membershipTransition), under the account's
// member lock, and invites and joins are admitted inside that lock against
// the plan's max_members (checkMemberCap).
//
// Lock order: member, then billing, then lapse, then the store.

// sqlQueryRower is a store handle or a transaction, for reads.
type sqlQueryRower interface {
	QueryRow(query string, args ...any) *sql.Row
}

// MemberCount is who the account is billed and limited for: its owners
// and members. Pending invites and service credentials never count.
func (s *Store) MemberCount(accountID int64) (int, error) {
	return memberCountOn(s.db, accountID)
}

func memberCountOn(q sqlQueryRower, accountID int64) (int, error) {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM memberships WHERE account_id = ? AND role IN (?, ?)`,
		accountID, RoleOwner, RoleMember).Scan(&n)
	return n, err
}

// planMembers is the member count a plan row is limited at: on a team
// plan, its seats when billing wrote some, else the members counted now. A
// nil row is the default plan. Any other plan, or no catalog, is 0 without
// a count (teamMembers): Effective ignores it there.
func (s *Server) planMembers(row *AccountPlanRow, accountID int64) (int, error) {
	cat := s.cfg.PlanCatalog
	if cat == nil {
		return 0, nil
	}
	plan, seats := cat.DefaultPlan, 0
	if row != nil {
		plan, seats = row.Plan, row.Seats
	}
	return teamMembers(cat, plan, seats, func() (int, error) { return s.store.MemberCount(accountID) })
}

// lockMembers takes the account's member lock and returns its release.
// Every invite, join, revoke and removal runs under it, so a count and the
// write it admits cannot be split by another membership change.
//
// LOCK ORDER: member, then billing (holdBilling), then lapse
// (lapseLock), then the store. Never the other way round.
func (s *Server) lockMembers(sqid string) func() {
	lockEvent("member", sqid, lockWaiting)
	unlock := s.memberLocks.lock(sqid)
	lockEvent("member", sqid, lockHeld)
	return func() {
		lockEvent("member", sqid, lockReleased)
		unlock()
	}
}

// liveTeam is row's team block when row is a live-counted team row (a
// team plan with no seats written), else nil.
func liveTeam(cat *plans.Catalog, row *AccountPlanRow) *plans.Team {
	if cat == nil || row == nil || row.Seats > 0 {
		return nil
	}
	p, ok := cat.Plans[row.Plan]
	if !ok {
		return nil
	}
	return p.Team
}

// membershipFell reports whether a membership change from before to after
// members is a fall that starts a lapse: the row is a live-counted team
// row, not sponsored, and paidFall (the rule plan changes use too) holds
// for its own assignment at the two counts.
func membershipFell(cat *plans.Catalog, row *AccountPlanRow, before, after int) bool {
	if liveTeam(cat, row) == nil || planRowSponsored(row) {
		return false
	}
	return paidFall(cat, row.Plan, row.Packs, before, row.Plan, row.Packs, after)
}

// MembershipTransition runs write, a membership change, in one
// transaction with what it does to the plan row old (the caller's read):
// it counts the members before and after, and on a live-counted team row
// whose billed count changed it bumps the revision, so the limits record
// is republished; on a fall (membershipFell) it also marks the lapse and
// clears the lapse caps' grace clocks, as a plan change does. changed
// reports the bump. With no catalog it is just write, committed. A write
// error rolls everything back and comes back unchanged.
func (s *Store) MembershipTransition(accountID int64, cat *plans.Catalog, old *AccountPlanRow,
	write func(tx *sql.Tx) error, now time.Time) (changed bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	team := liveTeam(cat, old)
	var before int
	if team != nil {
		if before, err = memberCountOn(tx, accountID); err != nil {
			return false, err
		}
	}
	if err := write(tx); err != nil {
		return false, err
	}
	if team != nil {
		after, err := memberCountOn(tx, accountID)
		if err != nil {
			return false, err
		}
		if team.Billed(before) != team.Billed(after) {
			if _, err := tx.Exec(`UPDATE account_plans SET revision = revision + 1, updated_at = ? WHERE account_id = ?`,
				now.Unix(), accountID); err != nil {
				return false, err
			}
			changed = true
			if membershipFell(cat, old, before, after) {
				if _, err := tx.Exec(markLapseSQL, now.Unix(), accountID); err != nil {
					return false, err
				}
				for _, c := range lapseCaps {
					if _, err := tx.Exec(deleteCapStateSQL, accountID, string(c)); err != nil {
						return false, err
					}
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return changed, nil
}

// membershipTransition is every membership change in the console: write
// inside Store.MembershipTransition, wrapped in the plan transition
// (transitionAccountPlan), so a change that moves a team's limits
// re-converges the account and publishes its record at once (the limits
// pass retries a failed publication). Callers hold the account's member
// lock. Without a catalog, or for the exempt account (planExempt), it is
// just the membership write.
func (s *Server) membershipTransition(ctx context.Context, acct *Account, now time.Time, write func(tx *sql.Tx) error) error {
	cat := s.cfg.PlanCatalog
	if cat == nil || s.store.planExempt(acct.ID) {
		_, err := s.store.MembershipTransition(acct.ID, nil, nil, write, now)
		return err
	}
	return s.transitionAccountPlan(ctx, acct, now, func(old *AccountPlanRow) (bool, error) {
		return s.store.MembershipTransition(acct.ID, cat, old, write, now)
	})
}

// checkMemberCap refuses adding more people to an account whose plan caps
// its members (max_members, Call 14) when they would pass the cap. Team
// plans, sponsored rows, plans with no cap, the exempt account and consoles
// with no catalog pass. Callers hold the account's member lock.
func (s *Server) checkMemberCap(acct *Account, adding int) error {
	cat := s.cfg.PlanCatalog
	if cat == nil || s.store.planExempt(acct.ID) {
		return nil
	}
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil {
		return err
	}
	plan := cat.DefaultPlan
	if row != nil {
		if planRowSponsored(row) {
			return nil
		}
		plan = row.Plan
	}
	p, ok := cat.Plans[plan]
	if !ok || p.Team != nil || p.MaxMembers <= 0 {
		return nil
	}
	n, err := s.store.MemberCount(acct.ID)
	if err != nil {
		return err
	}
	if n+adding > p.MaxMembers {
		return &planCapError{capMessage("cli.cap.members", p.MaxMembers), capMessage("browser.cap.members", p.MaxMembers)}
	}
	return nil
}
