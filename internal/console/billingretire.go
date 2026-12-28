package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// The retirement gate (plans 6b, Task 13): what account deletion asks of
// billing before the account goes.
//
// An account is deleted only when nothing at the provider can still charge
// it or change under it: no operation outstanding, no Checkout that is not
// history, and every live subscription set to end at its period end with
// nothing being collected. The account is marked retiring
// (BeginBillingRetirement) under the billing hold before the gate runs, and
// every purchase, change, renewal, join, invite and seat reduction refuses
// while it is, so nothing new can start between the gate and the deletion.

// The gate's refusals. delete.renewing carries the period end
// (retireRenewingRefusal).
var (
	errDeletePending    = billingRefusal{Key: "delete.pending"}
	errDeleteCheckout   = billingRefusal{Key: "delete.checkout"}
	errDeleteUnverified = billingRefusal{Key: "delete.unverified"}
	errDeleteCollecting = billingRefusal{Key: "delete.collecting"}
	errDeleteRetry      = billingRefusal{Key: "delete.retry"}
	errDeleteBoxes      = billingRefusal{Key: "delete.boxes"}
)

// retireRenewingRefusal is delete.renewing: a live subscription renews at
// PeriodEnd.
type retireRenewingRefusal struct{ PeriodEnd time.Time }

func (r retireRenewingRefusal) Error() string { return "billing: refused: delete.renewing" }

// retireRefusalText is the settings page's flash for an error the gate
// returns: a refusal's copy, else delete.unverified (the caller logs).
func retireRefusalText(err error) string {
	var renewing retireRenewingRefusal
	if errors.As(err, &renewing) {
		return fmt.Sprintf(billingCopy["delete.renewing"], billingDate(renewing.PeriodEnd))
	}
	var ref billingRefusal
	if errors.As(err, &ref) {
		if text, ok := billingCopy[ref.Key]; ok {
			return text
		}
	}
	return billingCopy["delete.unverified"]
}

// OutstandingOpsForAccount is every operation of the account still
// sending, unresolved or pending, on any subscription it records.
func (s *Store) OutstandingOpsForAccount(accountID int64) ([]billingOp, error) {
	return s.billingOpsWhere(`account_id = ? AND state IN (?, ?, ?) ORDER BY id`, accountID, opSending, opUnresolved, opPending)
}

// retireGateLocked decides, under the hold, whether the account may be
// deleted. While billing is not ready it makes no request, and refuses
// (delete.unverified) an account with billing state (hasBillingState). The order is load-bearing: the only provider writes
// are steps 1 and 2, and step 3 always runs after them, so what is judged is
// what those writes left.
//
//  1. Outstanding work is finished: every operation left sending or
//     unresolved gets finishOpLocked (a read, and at most one resend of its
//     stored bytes), a pending one a sync of its subscription. Any still
//     outstanding refuses (delete.pending), so an account is never deleted
//     with an operation nobody could close.
//  2. A Checkout that is not history is resolved: a creating one has its
//     create finished, an open one is read and then expired
//     (replaceIntentLocked). Still not history refuses (delete.checkout).
//     The plan's and the boxes' are both resolved.
//     A buyer who paid first leaves a completed intent, whose subscription
//     step 3 judges.
//  3. Every live subscription of the customer, from an exhaustive list
//     (delete.unverified when it cannot be had), is synced, then must be set
//     to end at its period end (delete.renewing) with nothing being
//     collected and no change waiting for payment (delete.collecting). A box
//     subscription must have ended (delete.boxes).
func (s *Server) retireGateLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) error {
	// Not ready: the gate can neither finish work at the provider nor trust
	// what it would judge. An account with billing state to act on or judge
	// is refused with no request; one with none has nothing at the provider
	// and deletes as it would with billing off.
	if err := s.requireBillingReady(); err != nil {
		state, err := s.hasBillingState(acct)
		if err != nil {
			return err
		}
		if state {
			return errDeleteUnverified
		}
		return nil
	}
	// 1. Outstanding work.
	ops, err := s.store.OutstandingOpsForAccount(acct.ID)
	if err != nil {
		return err
	}
	for i := range ops {
		op := &ops[i]
		if op.State == opPending {
			err = s.syncSubscriptionLocked(h, ctx, acct, op.Subscription, now)
		} else {
			_, err = s.finishOpLocked(h, ctx, acct, op, now)
		}
		if err != nil {
			log.Printf("console: billing retire %s: finishing operation %s: %v", acct.Sqid, op.ID, err)
		}
	}
	if left, err := s.store.OutstandingOpsForAccount(acct.ID); err != nil {
		return err
	} else if len(left) > 0 {
		return errDeletePending
	}

	// 2. A Checkout that is not history.
	for _, role := range intentRoles {
		ci, err := s.store.CheckoutIntentOf(acct.ID, role)
		if err != nil {
			return err
		}
		if ci != nil && !intentTerminal(ci) {
			if ci.State == intentOpen {
				// One session read first: it may already be over, and its Date
				// is the expiry's provider time.
				err = s.observeIntentLocked(h, ctx, acct, ci, now)
			}
			if err == nil && !intentTerminal(ci) {
				err = s.replaceIntentLocked(h, ctx, acct, ci, now)
			}
			if err != nil {
				log.Printf("console: billing retire %s: resolving intent %s: %v", acct.Sqid, ci.ID, err)
			}
			if !intentTerminal(ci) {
				return errDeleteCheckout
			}
		}
	}

	// 3. Every live subscription, judged last.
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return err
	}
	if b == nil || b.Customer == "" {
		return nil // no customer: nothing at the provider can renew
	}
	if s.boxPlacesNeeded() {
		// A box checkout a restored database has forgotten can still be
		// paid. Listed before the subscriptions, so one paid in between is
		// seen as a subscription.
		if err := s.refuseOpenBoxSessionLocked(h, ctx, b.Customer); errors.Is(err, errBoxesOpen) {
			return errDeleteCheckout
		} else if err != nil {
			return errDeleteUnverified
		}
	}
	ids, err := s.billing.cfg.Provider.LiveSubscriptions(ctx, b.Customer)
	if err != nil {
		log.Printf("console: billing retire %s: listing subscriptions: %v", acct.Sqid, err)
		return errDeleteUnverified
	}
	for _, id := range ids {
		sub, kind, err := s.syncSubscriptionReadLocked(h, ctx, acct, id, now)
		if err != nil || sub == nil {
			log.Printf("console: billing retire %s: syncing %s: %v", acct.Sqid, id, err)
			return errDeleteUnverified
		}
		if !sub.Live {
			continue
		}
		if kind == billing.SubBoxes || sub.Role == billing.RoleBoxes {
			return errDeleteBoxes
		}
		if !sub.CancelAtPeriodEnd {
			return retireRenewingRefusal{PeriodEnd: sub.PeriodEnd}
		}
		if sub.Collecting || sub.PendingUpdate {
			return errDeleteCollecting
		}
	}
	return nil
}

// hasBillingState is whether the account has anything the retirement gate
// would act on or judge at the provider: a bound customer or a customer
// create attempt, a recorded subscription, a Checkout intent that is not
// history, or an outstanding operation.
func (s *Server) hasBillingState(acct *Account) (bool, error) {
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return false, err
	}
	if b != nil && (b.Customer != "" || b.CustomerPrepared != nil || b.Subscription != "") {
		return true, nil
	}
	for _, role := range intentRoles {
		ci, err := s.store.CheckoutIntentOf(acct.ID, role)
		if err != nil {
			return false, err
		}
		if ci != nil && !intentTerminal(ci) {
			return true, nil
		}
	}
	ops, err := s.store.OutstandingOpsForAccount(acct.ID)
	if err != nil {
		return false, err
	}
	return len(ops) > 0, nil
}

// retireForDeletion is account deletion's billing step, after the owner,
// CSRF and name checks; it stands in for the step-up gate. On true the
// caller holds the account's billing hold, the account is retiring and the
// gate has passed, and it must call release after DeleteAccount. On false
// it has written the response.
//
// With a fresh sign-in proof, one hold covers the retirement mark, the gate
// and the deletion. Without one, the gate runs first under the mark (so a
// refusal never costs a sign-in), the hold is released, and the request is
// stashed for the step-up; the account stays retiring until the replay, or
// until the mark goes stale. A step-up that cannot start parks nothing, so
// the mark is cleared at once. The replay (resume, marked on its context by
// the server) needs the mark its first run set to still hold: if it has
// ended (a refused attempt, a failed step-up, staleness), the replay is
// refused before the gate and nothing is deleted. It then runs the gate
// again.
func (s *Server) retireForDeletion(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account) (release func(), ok bool) {
	settings := "/a/" + acct.Sqid + "/settings"
	refuse := func(err error) {
		var renewing retireRenewingRefusal
		var ref billingRefusal
		if !errors.As(err, &renewing) && !errors.As(err, &ref) {
			log.Printf("console: billing retire %s: %v", acct.Sqid, err)
		}
		s.setFlash(w, "err", retireRefusalText(err))
		http.Redirect(w, r, settings, http.StatusSeeOther)
	}
	ctx := s.billingClock(r.Context())
	fresh := s.store.FreshStepUp(raw, addr, time.Now(), StepUpWindow)
	// Without a fresh proof this request is parked for a step-up after the
	// retirement gate below, which can expire an open checkout. A form too
	// large to park is refused first, so that refusal changes nothing.
	if !fresh && !s.pendingFormFits(w, r) {
		return nil, false
	}
	now := time.Now()
	h, release, err := s.holdBilling(acct)
	if err != nil {
		refuse(err)
		return nil, false
	}
	// A replay needs the mark its first run set, whatever its proof's age:
	// checked under the hold before anything else, so a replay whose proof
	// expired on the way never marks the account again or asks for another
	// step-up.
	if stepUpReplay(r) {
		if retiring, err := s.store.BillingRetiring(acct.ID, now); err != nil || !retiring {
			release()
			if err == nil {
				err = errDeleteRetry
			}
			refuse(err)
			return nil, false
		}
	}
	if fresh {
		if err := s.retireLocked(h, ctx, acct, addr, stepUpReplay(r), now); err != nil {
			release()
			refuse(err)
			return nil, false
		}
		return release, true
	}
	if err := s.store.BeginBillingRetirement(acct.ID, addr, now); err != nil {
		release()
		refuse(err)
		return nil, false
	}
	if err := s.retireGateLocked(h, ctx, acct, now); err != nil {
		s.endRetirement(acct)
		release()
		refuse(err)
		return nil, false
	}
	release()
	fresh, suspended := s.stepUpGate(w, r, addr, raw)
	if !fresh {
		if !suspended {
			// Nothing is pending: the account must not stay retiring.
			if _, rel, err := s.holdBilling(acct); err == nil {
				s.endRetirement(acct)
				rel()
			}
		}
		return nil, false
	}
	// A proof that became fresh meanwhile: the mark this request set must
	// still hold, as for a replay.
	if h, release, err = s.holdBilling(acct); err != nil {
		refuse(err)
		return nil, false
	}
	if err := s.retireLocked(h, ctx, acct, addr, true, time.Now()); err != nil {
		release()
		refuse(err)
		return nil, false
	}
	return release, true
}

// retireLocked is the gate with a fresh sign-in proof. A replay (replay
// true) needs the retirement mark to still hold, else errDeleteRetry before
// any provider request; a first request marks the account itself. Then the
// gate runs; a refusal clears the mark.
func (s *Server) retireLocked(h billingHold, ctx context.Context, acct *Account, addr string, replay bool, now time.Time) error {
	retiring, err := s.store.BillingRetiring(acct.ID, now)
	if err != nil {
		return err
	}
	if replay && !retiring {
		return errDeleteRetry
	}
	if !retiring {
		if err := s.store.BeginBillingRetirement(acct.ID, addr, now); err != nil {
			return err
		}
	}
	if err := s.retireGateLocked(h, ctx, acct, now); err != nil {
		s.endRetirement(acct)
		return err
	}
	return nil
}

// endRetirement clears the account's retirement mark after a refused or
// failed deletion, so the account can be changed again at once.
func (s *Server) endRetirement(acct *Account) {
	if err := s.store.EndBillingRetirement(acct.ID); err != nil {
		log.Printf("console: billing retire %s: clearing the mark: %v", acct.Sqid, err)
	}
}
