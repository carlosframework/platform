package console

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/plans"
)

// Team seats (plans 6b, Calls 6, 11 to 13; Invariants 2, 4 and 7).
//
// A team plan's subscription carries one plan item whose quantity is the
// billed seats. Paid capacity is decided at admission, every time, under the
// account's member lock and then its billing hold (lock order: member, then
// billing):
//
//   - a join uses capacity already paid for first: a seat the plan item
//     already has is free and writes nothing; a seat paid for earlier in the
//     period but since reduced is a free restore (ProrateNone), kept away from
//     the renewal (Invariant 4); only beyond the period's paid seats is a seat
//     charged (ProrateNow), and only when the invite carries an unconsumed
//     seat authorisation that still matches the subscription;
//   - a join never reduces anything;
//   - an applied charge is a credit for the next admission: its authorisation
//     is consumed in the transaction that records the charge applied
//     (Store.MarkOpApplied), whatever happens to the membership write after;
//   - a removal and the owner's Match seats reduce the plan item to the
//     members billed (ProrateNone: it takes effect at renewal, Call 12);
//   - the hourly pass only observes: drift (a quantity above the members
//     billed) and seats_unpaid (more members than paid seats).
//
// A seat authorisation is what the owner agreed to when inviting someone who
// will need a new paid seat (the confirm page with a local estimate, then a
// fresh sign-in proof): the plan, book, currency and per-seat price at the
// time. It is single use.

// seatRecheck is how often the pass reconsiders an open seats_unpaid
// problem: a console-local timer from seats_checked_at (Invariant 9).
const seatRecheck = 24 * time.Hour

// seatAuthorisation is an invite's agreement to pay for one new seat.
// ConsumedAt is zero until the charge it authorised applied.
type seatAuthorisation struct {
	Plan, Book, Currency string
	PriceMinor           int64
	By                   string
	At, ConsumedAt       time.Time
}

// SetInviteSeatAuthorisation records a on the invite. An invite already
// carrying an authorisation keeps its own (single use: it is never renewed in
// place).
func (s *Store) SetInviteSeatAuthorisation(token string, a seatAuthorisation) error {
	if token == "" || a.Plan == "" || a.Book == "" || a.Currency == "" {
		return errors.New("billing: a seat authorisation needs an invite, a plan, a book and a currency")
	}
	res, err := s.db.Exec(`UPDATE invites SET seat_plan = ?, seat_book = ?, seat_currency = ?, seat_price_minor = ?,
 seat_authorised_by = ?, seat_authorised_at = ?, seat_consumed_at = 0 WHERE token = ? AND seat_plan = ''`,
		a.Plan, a.Book, a.Currency, a.PriceMinor, a.By, unixOrZero(a.At), token)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	return fmt.Errorf("billing: invite has no room for a seat authorisation")
}

// InviteSeatAuthorisation is the invite's seat authorisation, nil when it
// carries none (or the invite is gone).
func (s *Store) InviteSeatAuthorisation(token string) (*seatAuthorisation, error) {
	var a seatAuthorisation
	var at, consumed int64
	err := s.db.QueryRow(`SELECT seat_plan, seat_book, seat_currency, seat_price_minor, seat_authorised_by, seat_authorised_at, seat_consumed_at
 FROM invites WHERE token = ?`, token).Scan(&a.Plan, &a.Book, &a.Currency, &a.PriceMinor, &a.By, &at, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if a.Plan == "" {
		return nil, nil
	}
	a.At, a.ConsumedAt = timeOrZero(at), timeOrZero(consumed)
	return &a, nil
}

// seatCovered is an authorisation that covers a new seat on the account's
// subscription now: unconsumed, for the same plan, book and currency, with a
// recorded price the console can verify (Calls 6 and 11): the authorised
// book is the configured one, which prices the plan at no more than the
// owner agreed. An authorisation with no recorded price, or on a book the
// console does not hold, never covers a charge: an unverifiable ceiling is
// no consent.
func seatCovered(a *seatAuthorisation, row *billingAccount, book *plans.PriceBook) bool {
	if a == nil || row == nil || book == nil || !a.ConsumedAt.IsZero() || a.PriceMinor <= 0 {
		return false
	}
	if a.Plan != row.Plan || a.Book != row.Book || a.Currency != row.Currency || a.Book != book.Version {
		return false
	}
	price, ok := book.PlanPrice(a.Plan, a.Currency)
	return ok && price > 0 && price <= a.PriceMinor
}

// consumeSeatAuthorisationTx spends the invite's seat authorisation in the
// transaction that records the charge it authorised applied (Invariant 2:
// single use, atomic with applied). An invite since revoked has nothing left
// to spend.
func consumeSeatAuthorisationTx(tx *sql.Tx, token string, now time.Time) error {
	_, err := tx.Exec(`UPDATE invites SET seat_consumed_at = ? WHERE token = ? AND seat_plan != '' AND seat_consumed_at = 0`, now.Unix(), token)
	return err
}

// PutSeatObservation records what a seat check saw on the account's billing
// row: the drift mark (zero for none) with the members it counted, and when
// seats_unpaid was last decided. Callers hold the account's billing hold,
// since every sync writes these columns back from the row it read (Task 6).
func (s *Store) PutSeatObservation(accountID int64, driftAt time.Time, driftMembers int, checkedAt time.Time) error {
	_, err := s.db.Exec(`UPDATE billing_accounts SET seat_drift_at = ?, seat_drift_members = ?, seats_checked_at = ? WHERE account_id = ?`,
		unixOrZero(driftAt), driftMembers, unixOrZero(checkedAt), accountID)
	return err
}

// billingTeam is the account's team block when billing is configured and the
// account's plan row is a team plan billing owns, else nil: only such an
// account's membership is billed. The exempt account's never is.
func (s *Server) billingTeam(acct *Account) (*plans.Team, error) {
	cat := s.cfg.PlanCatalog
	if s.billing == nil || cat == nil || s.store.planExempt(acct.ID) {
		return nil, nil
	}
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil || row == nil || row.Source != PlanSourceBilling {
		return nil, err
	}
	p, ok := cat.Plans[row.Plan]
	if !ok {
		return nil, nil
	}
	return p.Team, nil
}

// sendSeatOpLocked prepares one change of the plan item to qty, its
// proration timestamp the request's provider time, and sends it through
// sendOpLocked. invite is the join it is for ("" for a reduction) and
// authorisedBy the invite whose seat authorisation a charge consumes ("" for
// a restore or a reduction). The start quantity is the item's, from the read
// the change was computed from (ruling a).
func (s *Server) sendSeatOpLocked(h billingHold, ctx context.Context, acct *Account, sub *billing.Subscription, kind string,
	item billing.Item, qty int64, proration billing.Proration, invite, authorisedBy string, now time.Time) (opOutcome, *billing.Subscription, error) {
	pnow, err := s.providerNow(ctx)
	if err != nil {
		return opOutcome{}, nil, errNoProviderTimeRefusal
	}
	id := newOpID()
	p, err := s.billing.cfg.Provider.PrepareChange(billing.ChangeRequest{Subscription: sub.ID,
		Items:     []billing.ItemChange{{ItemID: item.ItemID, Quantity: qty}},
		Proration: proration, ProrationDate: pnow, IdempotencyKey: "op:" + id})
	if err != nil {
		return opOutcome{}, nil, err
	}
	op := billingOp{ID: id, AccountID: acct.ID, Subscription: sub.ID, Kind: kind, PeriodEnd: sub.PeriodEnd,
		Target: opTarget{Quantities: map[string]int64{item.PriceID: qty}}, Prepared: p,
		InviteToken: invite, AuthorisedBy: authorisedBy, StartQuantity: knownStart(item.Quantity)}
	return s.sendOpLocked(h, ctx, op, now)
}

// ---- admission ---------------------------------------------------------------

// admitOutcome is what an accept came to.
type admitOutcome int

const (
	admitJoined       admitOutcome = iota // a member now
	admitWaitPayment                      // this invite's seat is waiting for payment, or was declined
	admitNeedsConsent                     // a new paid seat the invite does not cover
	admitOutstanding                      // another change is outstanding on the subscription, or a problem is open
	admitUncertain                        // the seat's payment has no definite outcome yet, or the read failed
	admitNearRenewal                      // a restore would be needed inside the renewal margin
	admitRefused                          // the invite is gone, the cap is reached, or the account is retiring
)

// errAdmitRead is an accept that could not read what it needed.
var errAdmitRead = errors.New("console: accept: read failed")

// admitMember is one accept of an invite (Invariant 2), under the account's
// member lock: the invite, the membership and the member cap are checked
// again there; an account that is not a billing team joins through the
// membership transition; a billing team's join is admitted under the billing
// hold (admitSeatLocked). The error accompanies the outcome: a refusal's
// reason (a billingRefusal or a planCapError) with admitRefused, otherwise
// what to log. addr is the session's person; membership and seat counts use
// that person even when the invite names another address they hold.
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
	join := func() error {
		return s.membershipTransition(ctx, acct, now, func(tx *sql.Tx) error {
			_, err := acceptInviteTx(tx, token, addr, now)
			return err
		})
	}
	if role != "" {
		// Already a member: the invite is spent and no seat is involved.
		if err := join(); err != nil {
			return admitRefused, err
		}
		return admitJoined, nil
	}
	if err := s.checkMemberCap(acct, 1); err != nil {
		if isPlanCap(err) {
			return admitRefused, err
		}
		return admitRefused, fmt.Errorf("%w: member cap: %w", errAdmitRead, err)
	}
	team, err := s.billingTeam(acct)
	if err != nil {
		return admitRefused, fmt.Errorf("%w: plan: %w", errAdmitRead, err)
	}
	if team == nil {
		if err := join(); err != nil {
			return admitRefused, err
		}
		return admitJoined, nil
	}
	ctx = s.billingClock(ctx)
	h, release, err := s.holdBilling(acct)
	if err != nil {
		return admitRefused, err
	}
	defer release()
	return s.admitSeatLocked(h, ctx, acct, token, now, join)
}

// admitSeatLocked is a billing team's join under the hold. In order: refused
// while retiring; the subscription's outstanding operation is finished (a
// pending one refreshed); still outstanding is admitWaitPayment for this
// invite's pending or declined seat, admitUncertain for this invite's seat
// with no answer yet, and admitOutstanding for anything else; then the
// allowance read, and capacity from seatJoinTarget: need is the billed
// seats with one more member, cur the plan item's quantity, paid the
// period's paid seats.
//
//   - need <= cur: free, no write (a seat an earlier charge left, even inside
//     the renewal margin);
//   - members already billed above max(cur, paid) (an operator's add):
//     seats_unpaid opens and admitNeedsConsent, nothing charged (Call 11);
//   - cur < need <= paid: a restore to need, only outside the margin;
//   - need > paid: covered by the invite's authorisation or admitNeedsConsent;
//     then a restore to paid if paid > cur (margin rules), and the charge to
//     need only after a definite restore applied in the same period.
//
// No write while billing is not ready: sendOpLocked refuses it, which is
// admitUncertain (a free join still goes through).
//
// An open problem refuses before anything is prepared. After a send the
// membership is written, then the subscription refreshed; then the seat
// observation runs on members+1, never reducing.
func (s *Server) admitSeatLocked(h billingHold, ctx context.Context, acct *Account, token string, now time.Time, join func() error) (admitOutcome, error) {
	if retiring, err := s.store.BillingRetiring(acct.ID, now); err != nil {
		return admitUncertain, err
	} else if retiring {
		return admitRefused, errBillingRetiring
	}
	if out, err := s.finishSeatOpsLocked(h, ctx, acct, token, now); err != nil || out != admitJoined {
		if err != nil {
			return admitUncertain, err
		}
		return out, nil
	}
	b, sub, purchase, err := s.allowanceLocked(h, ctx, acct, now)
	if err != nil {
		return admitUncertain, err
	}
	cfg, cat := s.billing.cfg, s.cfg.PlanCatalog
	team := cat.Plans[purchase.Plan].Team
	item, ok := billing.FindItem(sub, cfg.Prices, billing.KindPlan, purchase.Plan)
	if team == nil || !ok {
		return admitUncertain, errAllowanceMismatch
	}
	members, err := s.store.MemberCount(acct.ID)
	if err != nil {
		return admitUncertain, err
	}
	cur, paid := item.Quantity, int64(b.PaidSeats)
	restoreTo, chargeTo, err := seatJoinTarget(team, members, cur, paid)
	if errors.Is(err, errSeatsUncovered) {
		// Members nobody paid for are already here (an operator's add, Call
		// 11): this invite's consent covers one seat, not theirs. Nothing is
		// charged; the owners see seats_unpaid now, not at the next pass.
		if err := s.openBillingProblem(acct.ID, acct.Sqid, b.Subscription, problemSeatsUnpaid,
			fmt.Sprintf("%d members, %d paid seats", members, b.PaidSeats), now); err != nil {
			return admitUncertain, err
		}
		return admitNeedsConsent, nil
	}
	if err != nil {
		return admitUncertain, err
	}
	if restoreTo == 0 && chargeTo == 0 {
		if err := join(); err != nil {
			return admitUncertain, err
		}
		return admitJoined, s.observeSeatsLocked(h, acct, members+1, false, now)
	}
	if chargeTo > 0 {
		a, err := s.store.InviteSeatAuthorisation(token)
		if err != nil {
			return admitUncertain, err
		}
		if !seatCovered(a, b, cfg.Book) {
			return admitNeedsConsent, nil
		}
	}
	if restoreTo > 0 {
		pnow, err := s.providerNow(ctx)
		if err != nil {
			return admitUncertain, errNoProviderTimeRefusal
		}
		if sub.PeriodEnd.Sub(pnow) <= restoreMargin {
			return admitNearRenewal, nil
		}
	}
	if err := s.refuseOnProblemLocked(h, acct); err != nil {
		return admitOutstanding, err
	}

	if restoreTo > 0 {
		out, rsub, err := s.sendSeatOpLocked(h, ctx, acct, sub, opRestore, item, restoreTo, billing.ProrateNone, token, "", now)
		if err != nil {
			return seatSendRefusal(err), err
		}
		if out.State != opApplied || rsub == nil || !rsub.PeriodEnd.Equal(sub.PeriodEnd) {
			s.settleSeatsLocked(h, ctx, acct, now)
			return admitUncertain, nil
		}
		if chargeTo == 0 {
			return s.joinAfterSendLocked(h, ctx, acct, members, now, join)
		}
		it, ok := itemOfPrice(rsub, item.PriceID)
		if !ok {
			s.settleSeatsLocked(h, ctx, acct, now)
			return admitUncertain, nil
		}
		item, sub = it, rsub
	}
	out, _, err := s.sendSeatOpLocked(h, ctx, acct, sub, opSeat, item, chargeTo, billing.ProrateNow, token, token, now)
	if err != nil {
		return seatSendRefusal(err), err
	}
	switch out.State {
	case opApplied:
		return s.joinAfterSendLocked(h, ctx, acct, members, now, join)
	case opPending, opFailed:
		s.settleSeatsLocked(h, ctx, acct, now)
		return admitWaitPayment, nil
	}
	s.settleSeatsLocked(h, ctx, acct, now)
	return admitUncertain, nil
}

// errSeatsUncovered is a join whose members before it are already billed
// above the seats paid for: one invite's consent cannot cover them.
var errSeatsUncovered = errors.New("console: seats: members before the join exceed the paid seats")

// seatJoinTarget is the one decision of what a join changes on the plan
// item (Invariant 2, Call 11; plans 6b branch review), given members before
// the join, cur the item's quantity and paid the period's paid seats. A join
// that needs no seat beyond cur plans nothing. When the members before the
// join are already billed above max(cur, paid), it refuses with
// errSeatsUncovered and plans nothing: a seat authorisation is consent to
// one seat, never to members nobody paid for. Otherwise it is quantityPlan's
// restore and charge to the billed seats with one more member, so a charge
// raises the paid seats by at most one over max(cur, paid)
// (TestSeatJoinTargetChargesAtMostOneCoveredSeat).
func seatJoinTarget(team *plans.Team, members int, cur, paid int64) (restoreTo, chargeTo int64, err error) {
	need := int64(team.Billed(members + 1))
	if need <= cur {
		return 0, 0, nil
	}
	if int64(team.Billed(members)) > max(cur, paid) {
		return 0, 0, errSeatsUncovered
	}
	restoreTo, chargeTo = quantityPlan(cur, need, paid)
	return restoreTo, chargeTo, nil
}

// finishSeatOpsLocked finishes the operation outstanding on the account's
// subscription, if any, and answers admitJoined when nothing is outstanding
// afterwards (admission goes on), or the outcome that refuses it. A failed
// read is admitUncertain with its error, never admitJoined, which goes on
// only after a clean read.
func (s *Server) finishSeatOpsLocked(h billingHold, ctx context.Context, acct *Account, token string, now time.Time) (admitOutcome, error) {
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return admitUncertain, err
	}
	if b == nil || b.Subscription == "" {
		return admitJoined, nil
	}
	op, err := s.store.OutstandingOp(b.Subscription)
	if err != nil {
		return admitUncertain, err
	}
	if op == nil {
		return admitJoined, nil
	}
	if op.State == opPending {
		_, _, err = s.refreshLocked(h, ctx, acct, now)
	} else {
		_, err = s.finishOpLocked(h, ctx, acct, op, now)
	}
	if err != nil {
		return admitUncertain, err
	}
	if op, err = s.store.OutstandingOp(b.Subscription); err != nil {
		return admitUncertain, err
	}
	switch {
	case op == nil:
		return admitJoined, nil
	case op.InviteToken == token && op.State == opPending:
		return admitWaitPayment, nil
	case op.InviteToken == token:
		return admitUncertain, nil
	}
	return admitOutstanding, nil
}

// seatSendRefusal is the outcome for an error sendOpLocked returned before
// anything was sent.
func seatSendRefusal(err error) admitOutcome {
	switch {
	case errors.Is(err, errRestoreNearRenewal):
		return admitNearRenewal
	case errors.Is(err, ErrOpOutstanding):
		return admitOutstanding
	}
	return admitUncertain
}

// joinAfterSendLocked writes the membership a definite seat paid for, then
// refreshes the subscription and observes the seats at members+1.
func (s *Server) joinAfterSendLocked(h billingHold, ctx context.Context, acct *Account, members int, now time.Time, join func() error) (admitOutcome, error) {
	if err := join(); err != nil {
		// The seat stays paid for: a credit for the next admission.
		s.settleSeatsLocked(h, ctx, acct, now)
		return admitUncertain, err
	}
	s.settleSeatsLocked(h, ctx, acct, now)
	return admitJoined, s.observeSeatsLocked(h, acct, members+1, false, now)
}

// settleSeatsLocked refreshes the subscription after a seat send, so the
// stored row shows what the provider holds. A failed refresh only defers
// that to the next read: the outcome is recorded.
func (s *Server) settleSeatsLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) {
	if _, _, err := s.refreshLocked(h, ctx, acct, now); err != nil {
		log.Printf("console: billing seats %s: refresh after the send: %v", acct.Sqid, err)
	}
}

// ---- observation, reduction and the seats_unpaid close ----------------------

// observeSeatsLocked records what the stored billing row says about the
// account's seats at members, with no provider request and no reduction:
// drift when the plan item's quantity is above the members billed, and
// seats_unpaid opened when the members billed exceed the period's paid seats
// and closed when they no longer do. daily is the pass: an open seats_unpaid
// is reconsidered at most every seatRecheck (from seats_checked_at).
func (s *Server) observeSeatsLocked(h billingHold, acct *Account, members int, daily bool, now time.Time) error {
	_ = h
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil || b == nil || !b.Live || b.State != billing.StatePaid {
		return err
	}
	p, ok := s.cfg.PlanCatalog.Plans[b.Plan]
	if !ok || p.Team == nil {
		return nil
	}
	billed := p.Team.Billed(members)
	driftAt, driftMembers := time.Time{}, 0
	if b.Seats > billed {
		driftAt, driftMembers = b.SeatDriftAt, members
		if driftAt.IsZero() {
			driftAt = now
		}
	}
	reasons, err := s.store.OpenBillingProblemReasons(acct.ID)
	if err != nil {
		return err
	}
	open := slices.Contains(reasons, problemSeatsUnpaid)
	checked := b.SeatsCheckedAt
	if !daily || !open || now.Sub(checked) >= seatRecheck {
		checked = now
		switch {
		case billed > b.PaidSeats:
			if err := s.openBillingProblem(acct.ID, acct.Sqid, b.Subscription, problemSeatsUnpaid,
				fmt.Sprintf("%d members, %d paid seats", members, b.PaidSeats), now); err != nil {
				return err
			}
		case open:
			if _, err := s.store.CloseBillingProblemsByReason(acct.ID, problemSeatsUnpaid, planBilling,
				fmt.Sprintf("%d members, %d paid seats", members, b.PaidSeats), now); err != nil {
				return err
			}
		}
	}
	return s.store.PutSeatObservation(acct.ID, driftAt, driftMembers, checked)
}

// reconcileSeatsLocked matches the plan item to members, for a removal and
// the owner's Match seats: refused while retiring; the outstanding operation
// finished (still outstanding refuses); the allowance read; then, when the
// item's quantity is above the members billed, one ProrateNone reduction
// (Call 12: it takes effect at renewal; the period's paid seats stay), and
// the refresh after it; then the seat observation. It answers the
// reduction's outcome, with a zero State when nothing was sent.
func (s *Server) reconcileSeatsLocked(h billingHold, ctx context.Context, acct *Account, members int, now time.Time) (opOutcome, error) {
	if retiring, err := s.store.BillingRetiring(acct.ID, now); err != nil {
		return opOutcome{}, err
	} else if retiring {
		return opOutcome{}, errBillingRetiring
	}
	if err := s.finishOutstandingLocked(h, ctx, acct, now); err != nil {
		return opOutcome{}, err
	}
	_, sub, purchase, err := s.allowanceLocked(h, ctx, acct, now)
	if err != nil {
		return opOutcome{}, err
	}
	team := s.cfg.PlanCatalog.Plans[purchase.Plan].Team
	if team == nil {
		return opOutcome{}, nil
	}
	item, ok := billing.FindItem(sub, s.billing.cfg.Prices, billing.KindPlan, purchase.Plan)
	if !ok {
		return opOutcome{}, errAllowanceMismatch
	}
	var out opOutcome
	if want := int64(team.Billed(members)); item.Quantity > want {
		if err := s.refuseOnProblemLocked(h, acct); err != nil {
			return opOutcome{}, err
		}
		if out, _, err = s.sendSeatOpLocked(h, ctx, acct, sub, opSeat, item, want, billing.ProrateNone, "", "", now); err != nil {
			return opOutcome{}, err
		}
		s.settleSeatsLocked(h, ctx, acct, now)
	}
	return out, s.observeSeatsLocked(h, acct, members, false, now)
}

// closeSeatsUnpaidLocked is the seats_unpaid close under the hold: a fresh
// read of the subscription, then the account's open seats_unpaid problems
// close only when the members billed are within the period's paid seats.
// It answers whether they closed.
func (s *Server) closeSeatsUnpaidLocked(h billingHold, ctx context.Context, acct *Account, by, note string, now time.Time) (bool, error) {
	b, _, err := s.refreshLocked(h, ctx, acct, now)
	if err != nil {
		return false, err
	}
	members, err := s.store.MemberCount(acct.ID)
	if err != nil {
		return false, err
	}
	if b != nil {
		if p, ok := s.cfg.PlanCatalog.Plans[b.Plan]; ok && p.Team != nil && p.Team.Billed(members) > b.PaidSeats {
			return false, nil
		}
	}
	_, err = s.store.CloseBillingProblemsByReason(acct.ID, problemSeatsUnpaid, by, note, now)
	return err == nil, err
}

// observeSeats is the pass's seat observation for one account, after its
// sync: under the hold, the stored row against the members counted now.
// Reads and local writes only.
func (s *Server) observeSeats(accountID int64, now time.Time) {
	acct, err := s.store.AccountByID(accountID)
	if err != nil || acct == nil {
		return
	}
	h, release, err := s.holdBilling(acct)
	if err != nil {
		return // the exempt account: billing ignores it
	}
	defer release()
	members, err := s.store.MemberCount(acct.ID)
	if err == nil {
		err = s.observeSeatsLocked(h, acct, members, true, now)
	}
	if err != nil {
		log.Printf("console: billing seats pass: account %d: %v", accountID, err)
	}
}

// ---- the invite's seat step -----------------------------------------------

// seatQuote is the invite confirm page's estimate for a new paid seat.
type seatQuote struct {
	To, Currency string
	Estimate     int64
	Known        bool
}

// inviteSeatLocked is the billing step of an invite on a billing team (Calls
// 6 and 11), under the member lock and the hold: refused while retiring;
// the allowance read; with
// the members, the pending invites and this one billed above the plan
// item's quantity and the period's paid seats, the invite needs a new paid
// seat. Unconfirmed, that is a quote; confirmed (after a fresh sign-in
// proof), the seat authorisation to record: the subscription's plan, book,
// currency and per-seat price now. No seat needed is neither. A new paid
// seat while billing is not ready is refused (notice.not_ready): neither a
// quote nor an authorisation.
func (s *Server) inviteSeatLocked(h billingHold, ctx context.Context, acct *Account, pending int, to, by string, confirmed bool, now time.Time) (*seatQuote, *seatAuthorisation, error) {
	if retiring, err := s.store.BillingRetiring(acct.ID, now); err != nil {
		return nil, nil, err
	} else if retiring {
		return nil, nil, errBillingRetiring
	}
	b, sub, purchase, err := s.allowanceLocked(h, ctx, acct, now)
	if err != nil {
		return nil, nil, err
	}
	cfg := s.billing.cfg
	team := s.cfg.PlanCatalog.Plans[purchase.Plan].Team
	item, ok := billing.FindItem(sub, cfg.Prices, billing.KindPlan, purchase.Plan)
	if team == nil || !ok {
		return nil, nil, errAllowanceMismatch
	}
	members, err := s.store.MemberCount(acct.ID)
	if err != nil {
		return nil, nil, err
	}
	if int64(team.Billed(members+pending+1)) <= max(item.Quantity, int64(b.PaidSeats)) {
		return nil, nil, nil
	}
	// The quote and the authorisation name the configured price, which only
	// a passed readiness check has matched with the provider's.
	if err := s.requireBillingReady(); err != nil {
		return nil, nil, err
	}
	if err := s.refuseOnProblemLocked(h, acct); err != nil {
		return nil, nil, err
	}
	// Consent needs the per-seat price it agrees to (Calls 6 and 11). The
	// console holds only the configured book's amounts, so a subscription on
	// another book records none and the invite is refused (change.book).
	price, known := s.configuredPrice(purchase.Book, billing.KindPlan, purchase.Plan, sub.Currency)
	if !known || price <= 0 {
		return nil, nil, errChangeBook
	}
	if !confirmed {
		q := &seatQuote{To: to, Currency: sub.Currency}
		if pnow, err := s.providerNow(ctx); err == nil {
			q.Estimate, q.Known = prorateEstimate(price, 1, pnow, sub.PeriodEnd), true
		}
		return q, nil, nil
	}
	return nil, &seatAuthorisation{Plan: purchase.Plan, Book: purchase.Book, Currency: sub.Currency, PriceMinor: price, By: by, At: now}, nil
}

// renderInviteConfirm is the invite's confirm page for a new paid seat: the
// estimate, and a form posting the same invite with confirmed=1.
func (s *Server) renderInviteConfirm(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, q seatQuote) {
	line := billingCopy["change.no_estimate"]
	if q.Known {
		line = fmt.Sprintf(billingCopy["seats.invite_line"], q.To, plans.FormatMinor(q.Currency, q.Estimate))
	}
	p := s.accountPage(w, r, addr, raw, acct, RoleOwner)
	p.Title = billingCopy["confirm.title"]
	p.AppName = acct.Name
	p.ActiveNav = "team"
	p.mobileParentSection("team")
	p.Confirm = &ConfirmView{
		Title:     billingCopy["confirm.title"],
		Lines:     []string{line},
		Action:    "/a/" + acct.Sqid + "/invite",
		Fields:    [][2]string{{"csrf", raw}, {"address", q.To}},
		Button:    billingCopy["confirm.button"],
		CancelURL: "/a/" + acct.Sqid + "/team",
	}
	s.render(w, http.StatusOK, "confirm_action", p)
}

// ---- Match seats -------------------------------------------------------------

// handleBillingSeats is POST /a/{sqid}/billing/seats: an owner's Match seats
// to members. Billing off answers 404, a member the owner gate's 404, no
// CSRF 403. A reduction charges nothing, so no sign-in proof (Call 6). Under
// the member lock and the hold, the plan item is reduced to the members
// billed (reconcileSeatsLocked); the flash is the reduction's outcome.
func (s *Server) handleBillingSeats(w http.ResponseWriter, r *http.Request) {
	_, raw, acct, ok := s.billingOwner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.billingCSRFRefused(w, r)
		return
	}
	back := billingPagePath(acct.Sqid)
	if !s.billing.ready.Load() {
		s.setFlash(w, "err", billingCopy["change.failed"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	ctx := s.billingClock(r.Context())
	now := time.Now()
	unlock := s.lockMembers(acct.Sqid)
	h, release, err := s.holdBilling(acct)
	if err != nil {
		unlock()
		s.holdRefused(w, r, acct, err)
		return
	}
	members, err := s.store.MemberCount(acct.ID)
	var out opOutcome
	if err == nil {
		out, err = s.reconcileSeatsLocked(h, ctx, acct, members, now)
	}
	release()
	unlock()
	switch {
	case err != nil:
		s.setFlash(w, "err", changeText(acct.Sqid, err))
	case out.State != "":
		kind, key := outcomeCopy(out)
		s.setFlash(w, kind, billingCopy[key])
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// admitText is the accept page's message for an outcome other than joined
// or refused.
func admitText(out admitOutcome) string {
	switch out {
	case admitWaitPayment:
		return billingCopy["seats.join_wait"]
	case admitNeedsConsent:
		return billingCopy["seats.join_consent"]
	case admitOutstanding:
		return billingCopy["seats.join_busy"]
	case admitNearRenewal:
		return billingCopy["seats.join_near_renewal"]
	}
	return billingCopy["seats.join_uncertain"]
}
