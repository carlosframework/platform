package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// Late-restore obligations (plans 6b, Risk R1).
//
// A restore is a free raise back to the period's paid quantity, sent well
// before the period end. Nothing documented bounds when the provider
// executes it, so one could first apply after the renewal and give the
// account free packs or seats for the new period. Every restore therefore
// writes a durable verification obligation in the same transaction as the
// operation, and every later observation of the subscription runs
// restoreCheckLocked until the obligation is clear or flagged. Detection
// writes nothing to the provider.

// The states of an obligation.
const (
	restoreOpen    = "open"    // not yet decided; checked at every observation
	restoreClear   = "clear"   // the restore applied in its own period, or never executed, or the renewal billed it
	restoreFlagged = "flagged" // the quantity is above what the renewal billed: restore_after_renewal is open
)

// restoreStallAfter is how long after the renewal (both in provider time) an
// obligation still open opens restore_check_stalled for an operator.
const restoreStallAfter = 7 * 24 * time.Hour

// restoreCheck is one obligation: the restore's operation, its period end
// (the renewal boundary), the price and quantity it restored, and once the
// period has moved, the renewal invoice's quantities by price as the
// baseline. Attempts and LastError record failed baseline reads; StalledAt
// is the provider time the stall was first reported.
type restoreCheck struct {
	OpID         string
	AccountID    int64
	Subscription string
	PeriodEnd    time.Time
	Price        string
	Target       int64
	State        string
	Baseline     map[string]int64 // nil until the renewal invoice was read
	Attempts     int
	LastError    string
	CreatedAt    time.Time
	CheckedAt    time.Time
	StalledAt    time.Time
}

const restoreCheckColumns = `op_id, account_id, subscription, period_end, price, target, state, baseline, attempts, last_error, created_at, checked_at, stalled_at`

func scanRestoreCheck(sc interface{ Scan(...any) error }) (*restoreCheck, error) {
	var c restoreCheck
	var baseline string
	var periodEnd, created, checked, stalled int64
	if err := sc.Scan(&c.OpID, &c.AccountID, &c.Subscription, &periodEnd, &c.Price, &c.Target, &c.State, &baseline, &c.Attempts, &c.LastError,
		&created, &checked, &stalled); err != nil {
		return nil, err
	}
	if baseline != "" {
		if err := json.Unmarshal([]byte(baseline), &c.Baseline); err != nil {
			return nil, err
		}
	}
	c.PeriodEnd, c.CreatedAt, c.CheckedAt, c.StalledAt = timeOrZero(periodEnd), timeOrZero(created), timeOrZero(checked), timeOrZero(stalled)
	return &c, nil
}

func (s *Store) restoreChecksWhere(where string, args ...any) ([]restoreCheck, error) {
	rows, err := s.db.Query(`SELECT `+restoreCheckColumns+` FROM billing_restore_checks WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []restoreCheck
	for rows.Next() {
		c, err := scanRestoreCheck(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// RestoreCheck is the restore operation's obligation, nil when it has none.
func (s *Store) RestoreCheck(opID string) (*restoreCheck, error) {
	c, err := scanRestoreCheck(s.db.QueryRow(`SELECT `+restoreCheckColumns+` FROM billing_restore_checks WHERE op_id = ?`, opID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// OpenRestoreChecks is every open obligation of the subscription, oldest
// first.
func (s *Store) OpenRestoreChecks(subscription string) ([]restoreCheck, error) {
	return s.restoreChecksWhere(`subscription = ? AND state = ? ORDER BY created_at, op_id`, subscription, restoreOpen)
}

// OpenRestoreChecksAll pages the open obligations across every
// subscription, oldest first, after (afterCreated, afterID): the pass
// selects open rows directly, so a renewal the console saved and then
// crashed on is still checked.
func (s *Store) OpenRestoreChecksAll(afterCreated time.Time, afterID string, limit int) ([]restoreCheck, error) {
	after := unixOrZero(afterCreated)
	return s.restoreChecksWhere(`state = ? AND (created_at > ? OR (created_at = ? AND op_id > ?)) ORDER BY created_at, op_id LIMIT ?`,
		restoreOpen, after, after, afterID, limit)
}

// PutRestoreCheck writes an obligation's progress: its baseline, attempts,
// last error and checked time, and its state, which here is only open or
// clear (flagging and stalling have their own transactions).
func (s *Store) PutRestoreCheck(c restoreCheck) error {
	if c.State != restoreOpen && c.State != restoreClear {
		return fmt.Errorf("billing: PutRestoreCheck writes open or clear, not %q", c.State)
	}
	baseline := ""
	if c.Baseline != nil {
		b, err := json.Marshal(c.Baseline)
		if err != nil {
			return err
		}
		baseline = string(b)
	}
	_, err := s.db.Exec(`UPDATE billing_restore_checks SET state = ?, baseline = ?, attempts = ?, last_error = ?, checked_at = ? WHERE op_id = ? AND state = ?`,
		c.State, baseline, c.Attempts, c.LastError, unixOrZero(c.CheckedAt), c.OpID, restoreOpen)
	return err
}

// FlagRestoreCheck sets the obligation flagged and opens restore_after_renewal
// for its account and subscription, in one transaction: if either write
// fails, neither commits and the obligation stays open for the next
// observation.
func (s *Store) FlagRestoreCheck(opID, detail string, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var accountID int64
	var subscription string
	err = tx.QueryRow(`UPDATE billing_restore_checks SET state = ?, checked_at = ? WHERE op_id = ? AND state = ? RETURNING account_id, subscription`,
		restoreFlagged, now.Unix(), opID, restoreOpen).Scan(&accountID, &subscription)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := s.openBillingProblemTx(tx, accountID, subscription, problemRestoreAfterRenewal, detail, now); err != nil {
		return err
	}
	return tx.Commit()
}

// StallRestoreCheck records when an open obligation was first found past its
// deadline (providerNow, a provider time, as stalled_at) and opens
// restore_check_stalled (opened at the console's now, as every problem is),
// in one transaction, leaving the obligation open so it is still retried. A
// stall already recorded does nothing more: the problem was opened with it,
// and an operator who closed it is not asked again.
func (s *Store) StallRestoreCheck(opID string, providerNow, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var accountID int64
	var subscription string
	var periodEnd int64
	err = tx.QueryRow(`UPDATE billing_restore_checks SET stalled_at = ? WHERE op_id = ? AND state = ? AND stalled_at = 0 RETURNING account_id, subscription, period_end`,
		providerNow.Unix(), opID, restoreOpen).Scan(&accountID, &subscription, &periodEnd)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	detail := fmt.Sprintf("restore %s has not been verified %s after the renewal of %s", opID,
		restoreStallAfter.String(), time.Unix(periodEnd, 0).UTC().Format(time.RFC3339))
	if _, err := s.openBillingProblemTx(tx, accountID, subscription, problemRestoreCheckStalled, detail, now); err != nil {
		return err
	}
	return tx.Commit()
}

// restoreCheckLocked runs every open obligation of the subscription against
// a fresh read of it (Risk R1):
//
//  1. the restore's operation terminal and proved in its own period
//     (applied with the obligation's period end), or proved never executed
//     (failed, abandoned): clear;
//  2. the read's period end still the obligation's: nothing yet, but the
//     stall deadline (step 5) still applies, so an obligation on a
//     subscription that ended at its period end does not stay open for ever;
//  3. no baseline stored: read the renewal invoice for the period starting
//     at the obligation's period end, once; a failure counts an attempt and
//     leaves the obligation open;
//  4. with a baseline: the item's quantity above it, not explained by an
//     applied operation first sent in the new period that started at or
//     below the baseline and reaches the quantity, is flagged, together
//     with its problem; otherwise a terminal operation clears, a live one
//     stays open;
//  5. an obligation still open past PeriodEnd + restoreStallAfter in provider
//     time (the recorder, else one probe) is stalled; with no provider time
//     the stall waits for the next observation.
//
// It writes nothing to the provider.
func (s *Server) restoreCheckLocked(h billingHold, ctx context.Context, acct *Account, sub *billing.Subscription, now time.Time) error {
	_, _ = h, acct
	open, err := s.store.OpenRestoreChecks(sub.ID)
	if err != nil || len(open) == 0 {
		return err
	}
	cfg := s.billing.cfg
	for _, c := range open {
		op, err := s.store.BillingOp(c.OpID)
		if err != nil {
			return err
		}
		if op == nil {
			return fmt.Errorf("billing: restore obligation %s has no operation", c.OpID)
		}
		terminal := opTerminal(op.State)
		if terminal && (op.State != opApplied || op.AppliedPeriodEnd.Equal(c.PeriodEnd)) {
			c.State, c.CheckedAt = restoreClear, now
			if err := s.store.PutRestoreCheck(c); err != nil {
				return err
			}
			continue
		}
		if sub.PeriodEnd.Equal(c.PeriodEnd) {
			if err := s.stallIfDue(ctx, c, now); err != nil {
				return err
			}
			continue
		}
		if c.Baseline == nil {
			inv, err := cfg.Provider.RenewalInvoice(ctx, sub.ID, c.PeriodEnd)
			c.CheckedAt = now
			if err != nil {
				c.Attempts++
				c.LastError = err.Error()
				if err := s.store.PutRestoreCheck(c); err != nil {
					return err
				}
				if err := s.stallIfDue(ctx, c, now); err != nil {
					return err
				}
				continue
			}
			c.Baseline = inv.ByPrice
			if c.Baseline == nil {
				c.Baseline = map[string]int64{}
			}
			if err := s.store.PutRestoreCheck(c); err != nil {
				return err
			}
		}
		var current int64
		itemID := c.Price
		for _, it := range sub.Items {
			if it.PriceID == c.Price {
				current += it.Quantity
				if it.ItemID != "" {
					itemID = it.ItemID
				}
			}
		}
		billed := c.Baseline[c.Price]
		if current > billed {
			explained, err := s.raiseExplained(sub.ID, c.Price, c.PeriodEnd, billed, current)
			if err != nil {
				return err
			}
			if !explained {
				if err := s.store.FlagRestoreCheck(c.OpID, fmt.Sprintf("item %s is at %d, the renewal billed %d", itemID, current, billed), now); err != nil {
					return err
				}
				log.Printf("console: billing: restore %s on %s first applied after the renewal: item %s is at %d, the renewal billed %d", c.OpID, sub.ID, itemID, current, billed)
				continue
			}
		}
		if terminal {
			c.State, c.CheckedAt = restoreClear, now
			if err := s.store.PutRestoreCheck(c); err != nil {
				return err
			}
			continue
		}
		c.CheckedAt = now
		if err := s.store.PutRestoreCheck(c); err != nil {
			return err
		}
		if err := s.stallIfDue(ctx, c, now); err != nil {
			return err
		}
	}
	return nil
}

// restoreStallsForMissing is restoreStallsForMissingLocked for a caller
// that does not hold the account's billing hold: a sync whose first lookup
// already found the subscription gone never reaches the locked read, so it
// takes the hold of the obligations' account here.
func (s *Server) restoreStallsForMissing(ctx context.Context, subscription string, now time.Time) error {
	open, err := s.store.OpenRestoreChecks(subscription)
	if err != nil || len(open) == 0 {
		return err
	}
	acct, err := s.store.AccountByID(open[0].AccountID)
	if err != nil || acct == nil {
		return err
	}
	h, release, err := s.holdBilling(acct)
	if err != nil {
		return nil // the exempt account: billing ignores it
	}
	defer release()
	return s.restoreStallsForMissingLocked(h, ctx, subscription, now)
}

// restoreStallsForMissingLocked is the stall deadline for the open
// obligations of a subscription the provider no longer has: nothing else
// can be decided about them, but R1's deadline is unconditional.
func (s *Server) restoreStallsForMissingLocked(h billingHold, ctx context.Context, subscription string, now time.Time) error {
	_ = h
	open, err := s.store.OpenRestoreChecks(subscription)
	if err != nil {
		return err
	}
	for _, c := range open {
		if err := s.stallIfDue(ctx, c, now); err != nil {
			return err
		}
	}
	return nil
}

// raiseExplained reports whether a quantity above the renewal's baseline is
// accounted for by an applied operation first sent in the new period with a
// recorded start at or below the baseline and a target that reaches the
// quantity. A charge built on top of a late-restored quantity starts above
// the baseline and explains nothing, so the late restore under it is still
// flagged; nor does an operation whose start is unknown (one written before
// starts were recorded), since nothing shows where it started.
func (s *Server) raiseExplained(subscription, price string, periodEnd time.Time, baseline, current int64) (bool, error) {
	ops, err := s.store.AppliedOpsSince(subscription, periodEnd)
	if err != nil {
		return false, err
	}
	for _, op := range ops {
		if q, ok := op.Target.Quantities[price]; ok && q >= current && op.StartQuantity != nil && *op.StartQuantity <= baseline {
			return true, nil
		}
	}
	return false, nil
}

// stallIfDue stalls an obligation still open once provider time is past its
// deadline. The decision needs provider time: the recorder's observation, or
// one probe; with none it waits for the next observation.
func (s *Server) stallIfDue(ctx context.Context, c restoreCheck, now time.Time) error {
	pnow, err := s.providerNow(ctx)
	if err != nil {
		log.Printf("console: billing: restore %s: no provider time for the stall deadline; decided at the next observation", c.OpID)
		return nil
	}
	if !pnow.After(c.PeriodEnd.Add(restoreStallAfter)) {
		return nil
	}
	return s.store.StallRestoreCheck(c.OpID, pnow, now)
}
