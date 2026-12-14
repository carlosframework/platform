package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Membership and plans. Every plan is flat (#1033): how many people an
// account has never changes its limits or its bill. The one thing a plan
// says about people is max_members, the cap a plan may set (Free's 3), and
// invites and joins are admitted against it under the account's member
// lock (checkMemberCap), so two at once cannot both fit under it.
//
// Lock order: member, then billing, then lapse, then the store.

// sqlQueryRower is a store handle or a transaction, for reads.
type sqlQueryRower interface {
	QueryRow(query string, args ...any) *sql.Row
}

// MemberCount is the account's people for its plan's cap: its owners and
// members. Pending invites and service credentials never count.
func (s *Store) MemberCount(accountID int64) (int, error) {
	return memberCountOn(s.db, accountID)
}

func memberCountOn(q sqlQueryRower, accountID int64) (int, error) {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM memberships WHERE account_id = ? AND role IN (?, ?)`,
		accountID, RoleOwner, RoleMember).Scan(&n)
	return n, err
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

// MembershipTransition runs write, a membership change, in one
// transaction and commits it. A write error rolls it back and comes back
// unchanged. (Until #1033 a team plan's limits followed its member count,
// and this also republished them; no plan's do now.)
func (s *Store) MembershipTransition(write func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// membershipTransition is every membership change in the console. Callers
// hold the account's member lock.
func (s *Server) membershipTransition(_ context.Context, _ *Account, _ time.Time, write func(tx *sql.Tx) error) error {
	return s.store.MembershipTransition(write)
}

// checkMemberCap refuses adding more people to an account whose plan caps
// them (max_members, Call 14) when they would pass the cap. Sponsored rows,
// plans with no cap, the exempt account and consoles with no catalog pass.
// Callers hold the account's member lock.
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
	if !ok || p.MaxMembers <= 0 {
		return nil
	}
	n, err := s.store.MemberCount(acct.ID)
	if err != nil {
		return err
	}
	if n+adding > p.MaxMembers {
		return &planCapError{msg: capMessage("cli.cap.members", p.MaxMembers), browser: capMessage("browser.cap.members", p.MaxMembers)}
	}
	return nil
}

// admitOutcome is what an accept came to.
type admitOutcome int

const (
	admitJoined  admitOutcome = iota // a member now
	admitRefused                     // the invite is gone or the cap is reached
)

// errAdmitRead is an accept that could not read what it needed.
var errAdmitRead = errors.New("console: accept: read failed")

// admitMember is one accept of an invite (Invariant 2), under the account's
// member lock: the invite, the membership and the member cap are checked
// again there, then the join is written. The error accompanies the
// outcome: with admitRefused, a planCapError, nil for an invite that is
// gone, or what to log. addr is the session's person; the membership and
// the cap use that person even when the invite names another address they
// hold.
func (s *Server) admitMember(ctx context.Context, acct *Account, token, addr string, now time.Time) (admitOutcome, error) {
	defer s.lockMembers(acct.Sqid)()
	inv, err := s.store.PendingInviteFor(token, addr, now)
	if err != nil || inv.AccountID != acct.ID {
		return admitRefused, nil
	}
	role, err := s.store.Role(acct.ID, addr)
	if err != nil {
		return admitRefused, fmt.Errorf("%w: role: %w", errAdmitRead, err)
	}
	if role == "" {
		// Already a member spends the invite and adds nobody.
		if err := s.checkMemberCap(acct, 1); err != nil {
			if isPlanCap(err) {
				return admitRefused, err
			}
			return admitRefused, fmt.Errorf("%w: member cap: %w", errAdmitRead, err)
		}
	}
	if err := s.membershipTransition(ctx, acct, now, func(tx *sql.Tx) error {
		_, err := acceptInviteTx(tx, token, addr, now)
		return err
	}); err != nil {
		return admitRefused, err
	}
	return admitJoined, nil
}
