package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// boxBilling is what the console last read about the subscription an account
// pays for its managed boxes on. The Billing page and the operators' checks
// read it. Creating a box or buying a place never does: both read the
// provider again (readBoxesLocked), as this row may be an hour old, or from
// before a restore.
type boxBilling struct {
	AccountID                    int64
	Subscription, ProviderStatus string
	Currency                     string
	// Places is the boxes paid for by size, empty when the subscription is
	// no longer one the console knows.
	Places map[string]int
	// Earlier is the sizes paid for at a price no longer sold.
	Earlier []string
	// PeriodPaid, Live, Collecting, PendingUpdate and CancelAtPeriodEnd are
	// the billing.Subscription facts of the same names.
	PeriodPaid, Live, Collecting     bool
	PendingUpdate, CancelAtPeriodEnd bool
	// Unfinished is a purchase whose first payment hasn't gone through.
	Unfinished                       bool
	PeriodStart, PeriodEnd, SyncedAt time.Time
	// EndedAt is when nobody paid for the boxes any more, zero while someone
	// does (lapseStart).
	EndedAt time.Time
}

// ended is whether nobody pays for the boxes any more.
func (b *boxBilling) ended() bool { return b != nil && !b.EndedAt.IsZero() }

// lapsed is whether st, a capUnpaidBoxes row, is about boxes nobody pays for
// now: not ones paid for since the grace pass wrote it, nor an earlier lapse.
// Everything that tells someone about a lapse asks this first.
func (b *boxBilling) lapsed(st capState) bool {
	return b.ended() && st.Level.over() && !st.FirstOver.Before(b.EndedAt)
}

// lapseStart is the EndedAt a read of sub makes, prev being the row so far.
// It starts when the subscription is over, or when the provider gives up
// collecting a renewal, which leaves it Live. Only a paid month ends it: a
// replacement whose first payment hasn't gone through leaves the 7 days
// running.
func lapseStart(prev *boxBilling, sub *billing.Subscription, now time.Time) time.Time {
	over := !sub.Live || sub.State == billing.StateEnded
	switch {
	case prev.ended() && (over || !sub.PeriodPaid):
		return prev.EndedAt
	case over:
		return now
	}
	return time.Time{}
}

// granted is the places that allow a box now: none unless the month is paid.
func (b *boxBilling) granted() map[string]int {
	if b == nil || !b.PeriodPaid {
		return nil
	}
	return b.Places
}

// retrying is whether a renewal hasn't been paid and may still be.
func (b *boxBilling) retrying() bool {
	return b != nil && b.Live && !b.PeriodPaid && !b.Unfinished && !b.ended()
}

func (s *Store) migrateBoxBilling() error {
	_, err := s.db.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS billing_boxes (
  account_id           INTEGER PRIMARY KEY,
  subscription         TEXT NOT NULL,
  provider_status      TEXT NOT NULL,
  currency             TEXT NOT NULL,
  places               TEXT NOT NULL,
  period_paid          INTEGER NOT NULL,
  live                 INTEGER NOT NULL,
  collecting           INTEGER NOT NULL,
  pending_update       INTEGER NOT NULL,
  cancel_at_period_end INTEGER NOT NULL,
  period_start         INTEGER NOT NULL,
  period_end           INTEGER NOT NULL,
  synced_at            INTEGER NOT NULL,
  earlier              TEXT NOT NULL DEFAULT '[]',
  ended_at             INTEGER NOT NULL DEFAULT 0,
  unfinished           INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS billing_boxes_subscription ON billing_boxes(subscription);`)
	return err
}

const boxBillingColumns = `b.account_id, b.subscription, b.provider_status, b.currency, b.places, b.period_paid, b.live, b.collecting,
 b.pending_update, b.cancel_at_period_end, b.period_start, b.period_end, b.synced_at, b.earlier, b.ended_at, b.unfinished`

func scanBoxBilling(sc interface{ Scan(...any) error }) (*boxBilling, error) {
	var b boxBilling
	var places, earlier string
	var start, end, synced, ended int64
	if err := sc.Scan(&b.AccountID, &b.Subscription, &b.ProviderStatus, &b.Currency, &places, &b.PeriodPaid, &b.Live, &b.Collecting,
		&b.PendingUpdate, &b.CancelAtPeriodEnd, &start, &end, &synced, &earlier, &ended, &b.Unfinished); err != nil {
		return nil, err
	}
	b.PeriodStart, b.PeriodEnd, b.SyncedAt = timeOrZero(start), timeOrZero(end), timeOrZero(synced)
	b.EndedAt = timeOrZero(ended)
	return &b, errors.Join(json.Unmarshal([]byte(places), &b.Places), json.Unmarshal([]byte(earlier), &b.Earlier))
}

func (s *Store) boxBillingWhere(ctx context.Context, where string, arg any) (*boxBilling, error) {
	b, err := scanBoxBilling(s.db.QueryRowContext(ctx, `SELECT `+boxBillingColumns+` FROM billing_boxes b WHERE `+where, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

// BoxBilling is the account's box subscription as last read, nil when the
// console has never seen one.
func (s *Store) BoxBilling(ctx context.Context, accountID int64) (*boxBilling, error) {
	return s.boxBillingWhere(ctx, `b.account_id = ?`, accountID)
}

// BoxBillingBySubscription is the row that records subscription, nil for none.
func (s *Store) BoxBillingBySubscription(ctx context.Context, subscription string) (*boxBilling, error) {
	return s.boxBillingWhere(ctx, `b.subscription = ?`, subscription)
}

// PutBoxBilling writes the account's row.
func (s *Store) PutBoxBilling(ctx context.Context, b boxBilling) error {
	if b.Subscription == "" {
		return errors.New("billing: a box row without a subscription")
	}
	places := b.Places
	if places == nil {
		places = map[string]int{}
	}
	raw, err := json.Marshal(places)
	if err != nil {
		return err
	}
	earlier, err := json.Marshal(append([]string{}, b.Earlier...))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO billing_boxes (account_id, subscription, provider_status, currency, places, period_paid, live, collecting,
 pending_update, cancel_at_period_end, period_start, period_end, synced_at, earlier, ended_at, unfinished) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(account_id) DO UPDATE SET subscription = excluded.subscription, provider_status = excluded.provider_status,
  currency = excluded.currency, places = excluded.places, period_paid = excluded.period_paid, live = excluded.live,
  collecting = excluded.collecting, pending_update = excluded.pending_update, cancel_at_period_end = excluded.cancel_at_period_end,
  period_start = excluded.period_start, period_end = excluded.period_end, synced_at = excluded.synced_at, earlier = excluded.earlier,
  ended_at = excluded.ended_at, unfinished = excluded.unfinished`,
		b.AccountID, b.Subscription, b.ProviderStatus, b.Currency, string(raw), boolInt(b.PeriodPaid), boolInt(b.Live), boolInt(b.Collecting),
		boolInt(b.PendingUpdate), boolInt(b.CancelAtPeriodEnd), unixOrZero(b.PeriodStart), unixOrZero(b.PeriodEnd), unixOrZero(b.SyncedAt), string(earlier),
		unixOrZero(b.EndedAt), boolInt(b.Unfinished))
	return err
}

// EndMissingBoxBilling records at now that the provider has no such
// subscription, unless the row was read in that second or later, or records
// another one by now. ended is whether it did, known whether the row is about
// subscription at all. It is one statement, so it needs no billing hold.
func (s *Store) EndMissingBoxBilling(ctx context.Context, subscription string, now time.Time) (ended, known bool, err error) {
	at := now.Unix()
	r, err := s.db.ExecContext(ctx, `UPDATE billing_boxes SET provider_status = 'missing', live = 0, period_paid = 0, collecting = 0,
 pending_update = 0, unfinished = 0, synced_at = ?, ended_at = CASE WHEN ended_at = 0 THEN ? ELSE ended_at END
 WHERE subscription = ? AND live = 1 AND synced_at < ?`, at, at, subscription, at)
	if err != nil {
		return false, false, err
	}
	if n, err := r.RowsAffected(); err != nil || n > 0 {
		return n > 0, n > 0, err
	}
	b, err := s.BoxBillingBySubscription(ctx, subscription)
	return false, b != nil, err
}

// LiveBoxBilling pages, in account order after afterAccountID, the live
// accounts whose box subscription the provider may still charge: the hourly
// sync's second work list.
func (s *Store) LiveBoxBilling(ctx context.Context, afterAccountID int64, limit int) ([]boxBilling, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+boxBillingColumns+` FROM billing_boxes b JOIN accounts a ON a.id = b.account_id
 WHERE a.deleted_at = 0 AND b.live = 1 AND b.account_id > ? ORDER BY b.account_id LIMIT ?`, afterAccountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []boxBilling
	for rows.Next() {
		b, err := scanBoxBilling(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// boxFacts is the row a read of a box subscription makes.
func boxFacts(accountID int64, sub *billing.Subscription, places map[string]int, now time.Time) boxBilling {
	return boxBilling{AccountID: accountID, Subscription: sub.ID, ProviderStatus: sub.ProviderStatus, Currency: sub.Currency,
		Places: places, PeriodPaid: sub.PeriodPaid, Live: sub.Live, Collecting: sub.Collecting, PendingUpdate: sub.PendingUpdate,
		CancelAtPeriodEnd: sub.CancelAtPeriodEnd, PeriodStart: sub.PeriodStart, PeriodEnd: sub.PeriodEnd, SyncedAt: now,
		Unfinished: sub.State == billing.StatePending}
}
