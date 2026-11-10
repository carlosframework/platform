package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

const (
	// billingMoneyWindow is the widest span one balance-movement list
	// reads.
	billingMoneyWindow = 31 * 24 * time.Hour
	// billingMoneyMinWindow is the narrowest: a list still too long for
	// MaxListPages at this width is an error, not a smaller window.
	billingMoneyMinWindow = time.Hour
	// billingMoneyOverlap is how far before the cursor each reconcile
	// starts, so a movement the provider lists late is still read.
	billingMoneyOverlap = time.Hour
)

// billingMoneyEpoch is where the backfill starts: before any provider
// account could have moved money (Ruling 25). The provider's account
// metadata says when it was connected, not when it began trading, so it
// is no lower bound; a fixed floor is, at the cost of one long, empty,
// one-time read (about 200 windows).
var billingMoneyEpoch = time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)

// billingMoneyPass is the money half of the billing worker's round, after
// the subscription sync: the payment reconcile, the euro rates, then
// today's ARR snapshot from both. With billing off or not ready it does
// nothing. Each part's failure is logged and fails the job, and never stops the
// next part or the subscription sync (the money reads never gate
// readiness).
func (s *Server) billingMoneyPass(ctx context.Context, now time.Time) {
	if s.billing == nil || !s.billing.ready.Load() {
		return
	}
	ctx = s.billingClock(ctx)
	s.billingSync.enter(billingStepPayments)
	if err := s.reconcilePayments(ctx, now); err != nil {
		log.Printf("console: billing money pass: payments: %v", err)
		jobFailed(ctx, fmt.Errorf("billing money pass: payments: %w", err))
	}
	s.billingSync.enter(billingStepRates)
	if err := s.billingRatesPass(ctx, now); err != nil {
		log.Printf("console: billing money pass: euro rates: %v", err)
		jobFailed(ctx, fmt.Errorf("billing money pass: euro rates: %w", err))
	}
	s.billingSync.enter(billingStepSnapshot)
	if err := s.billingSnapshotPass(ctx, now); err != nil {
		log.Printf("console: billing money pass: daily snapshot: %v", err)
		jobFailed(ctx, fmt.Errorf("billing money pass: daily snapshot: %w", err))
	}
}

// reconcilePayments records every balance movement from the cursor (less
// billingMoneyOverlap) to now, one window at a time; with no cursor it is
// the backfill, from billingMoneyEpoch. A window whose
// list is too long is halved and read again from the same start, down to
// billingMoneyMinWindow. Each charge, refund or refund failure not yet
// recorded has its charge read once (recordCharge records every movement
// of it, a payment failure among them); a fee is recorded from the
// movement; anything else is logged.
// A charge-kind movement still unrecorded after its charge's read (not
// found, not captured, or a read that lacks it) fails the window, unless
// its charge was skipped for being in the other mode. The cursor moves to a window's end only once all of the window is
// recorded, so it never passes a movement that was not. Only a run that
// reaches now with no error is a success (SetPaymentsReconciled).
func (s *Server) reconcilePayments(ctx context.Context, now time.Time) error {
	cfg := s.billing.cfg
	through, ok, err := s.store.PaymentCursor()
	if err != nil {
		return err
	}
	from := through.Add(-billingMoneyOverlap)
	if !ok {
		from = billingMoneyEpoch
	}
	window := billingMoneyWindow
	loggedTypes := map[string]bool{}
	for from.Before(now) {
		if err := ctx.Err(); err != nil {
			return err
		}
		to := from.Add(window)
		if to.After(now) {
			to = now
		}
		moves, err := cfg.Provider.MoneyMovements(ctx, from, to)
		if errors.Is(err, billing.ErrIncomplete) {
			// Half of what was read: a window cut short by now is
			// halved from its real width, not asked again unchanged.
			window = to.Sub(from) / 2
			if window < billingMoneyMinWindow {
				return fmt.Errorf("balance movements from %s: %w", from.Format(time.RFC3339), err)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("balance movements from %s: %w", from.Format(time.RFC3339), err)
		}
		var charges []string
		var pending []billing.Movement // charge-kind movements to be recorded by their charge's read
		inSet := map[string]bool{}
		for _, m := range moves {
			seen, err := s.store.HasPayment(m.ID)
			if err != nil {
				return err
			}
			if seen {
				continue
			}
			switch m.Kind {
			case billing.MovementCharge, billing.MovementRefund, billing.MovementRefundFailure, billing.MovementPaymentFailure:
				pending = append(pending, m)
				if !inSet[m.Charge] {
					inSet[m.Charge] = true
					charges = append(charges, m.Charge)
				}
			case billing.MovementFee:
				if _, err := s.store.RecordPayment(billing.FeePayment(m, cfg.LiveMode), now); err != nil {
					return fmt.Errorf("recording fee %s: %w", m.ID, err)
				}
			default:
				if !loggedTypes[m.Type] {
					loggedTypes[m.Type] = true
					log.Printf("console: billing money pass: balance movement %s is a %q, not a payment; not recorded", m.ID, m.Type)
				}
			}
		}
		otherMode := map[string]bool{}
		for _, ch := range charges {
			other, err := s.recordChargeMovements(ctx, ch, now)
			if err != nil {
				return fmt.Errorf("charge %s: %w", ch, err)
			}
			otherMode[ch] = other
		}
		// Every listed movement must now be recorded, but those of a charge
		// skipped for being in the other mode: a charge read that is not
		// found, not captured, or lacks a listed refund holds the cursor
		// here, and the next run reads the window again.
		for _, m := range pending {
			if otherMode[m.Charge] {
				continue
			}
			seen, err := s.store.HasPayment(m.ID)
			if err != nil {
				return err
			}
			if !seen {
				return fmt.Errorf("balance movement %s (%s of charge %s) is not in the charge's read; window from %s held",
					m.ID, m.Kind, m.Charge, from.Format(time.RFC3339))
			}
		}
		if err := s.store.SetPaymentCursor(to); err != nil {
			return err
		}
		from, window = to, billingMoneyWindow
	}
	if _, err := s.store.RematchPayments(); err != nil {
		return fmt.Errorf("rematching payments: %w", err)
	}
	return s.store.SetPaymentsReconciled(now)
}

// recordCharge reads a charge and records each balance movement it made:
// the charge first, then every refund debit and reversal, so a refund
// inherits the charge's account and tax share. A charge the provider does
// not have, or has not captured, records nothing; one in the other mode is
// logged and skipped. Recording is once per movement, so the webhook and
// the reconcile may both call it.
func (s *Server) recordCharge(ctx context.Context, charge string, now time.Time) error {
	_, err := s.recordChargeMovements(ctx, charge, now)
	return err
}

// recordChargeMovements is recordCharge, also saying whether the charge
// was skipped for being in the other mode (the reconcile excuses only
// those movements from being recorded).
func (s *Server) recordChargeMovements(ctx context.Context, charge string, now time.Time) (otherMode bool, err error) {
	cfg := s.billing.cfg
	rec, err := cfg.Provider.ChargePayments(ctx, charge)
	if errors.Is(err, billing.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !rec.Captured {
		return false, nil
	}
	if rec.Charge.LiveMode != cfg.LiveMode {
		log.Printf("console: billing money pass: charge %s is in the other mode; not recorded", charge)
		return true, nil
	}
	if _, err := s.store.RecordPayment(rec.Charge, now); err != nil {
		return false, err
	}
	for _, p := range rec.Refunds {
		if _, err := s.store.RecordPayment(p, now); err != nil {
			return false, err
		}
	}
	return false, nil
}
