package console

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// migrateBillingMoney adds the billing dashboard's money record: one row
// per provider balance movement, the reconcile's cursor, and the daily
// euro reference rates (billingrates.go). Account deletion leaves payment
// rows alone: they are the money record. The daily ARR snapshot's tables
// follow (migrateBillingSnapshots, billingrevenue.go).
func (s *Store) migrateBillingMoney() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS billing_payments (
  movement_id      TEXT PRIMARY KEY,
  source_id        TEXT NOT NULL,
  kind             TEXT NOT NULL,
  reason           TEXT NOT NULL,
  account_id       INTEGER NOT NULL DEFAULT 0,
  customer         TEXT NOT NULL DEFAULT '',
  subscription     TEXT NOT NULL DEFAULT '',
  payment_intent   TEXT NOT NULL DEFAULT '',
  charge           TEXT NOT NULL DEFAULT '',
  amount           INTEGER NOT NULL,
  tax              INTEGER NOT NULL,
  currency         TEXT NOT NULL,
  settled          INTEGER NOT NULL,
  fee              INTEGER NOT NULL,
  settled_tax      INTEGER NOT NULL,
  settled_currency TEXT NOT NULL,
  detail           TEXT NOT NULL DEFAULT '',
  at               INTEGER NOT NULL,
  live             INTEGER NOT NULL,
  recorded_at      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS billing_payments_at ON billing_payments(at);
CREATE INDEX IF NOT EXISTS billing_payments_account_at ON billing_payments(account_id, at);
CREATE INDEX IF NOT EXISTS billing_payments_subscription ON billing_payments(subscription);
CREATE TABLE IF NOT EXISTS billing_payment_cursor (
  id           INTEGER PRIMARY KEY CHECK (id = 1),
  through      INTEGER NOT NULL,
  succeeded_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS billing_eur_rates (
  day        TEXT NOT NULL,
  currency   TEXT NOT NULL,
  per_eur    REAL NOT NULL,
  fetched_at INTEGER NOT NULL,
  PRIMARY KEY (day, currency)
);`)
	if err != nil {
		return err
	}
	return s.migrateBillingSnapshots()
}

// paymentRow is a recorded payment with what the console added: the
// account it matched (0: unmatched), a detail (a domain purchase's domain)
// and when it was recorded.
type paymentRow struct {
	billing.Payment
	AccountID  int64
	Detail     string
	RecordedAt time.Time
}

// sqlQueryer is a store handle or a transaction.
type sqlQueryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

// matchPayment finds a payment's account, first hit wins: its payment
// intent is a domain purchase's (the reason becomes domain, but for a
// reversal; the detail the domain; and a charge with no tax above the
// quoted price carries the difference as tax); its customer is an account's; its charge is a
// recorded charge row's (whose subscription it takes when it has none,
// even when that charge is itself unmatched). Unmatched leaves AccountID 0.
func matchPayment(q sqlQueryer, r *paymentRow) error {
	p := &r.Payment
	if p.PaymentIntent != "" {
		var account, amount int64
		var domain, currency string
		err := q.QueryRow(`SELECT account_id, domain, currency, amount FROM domain_purchases
 WHERE payment_intent = ? ORDER BY created_at, id LIMIT 1`, p.PaymentIntent).Scan(&account, &domain, &currency, &amount)
		switch {
		case err == nil:
			r.AccountID, r.Detail = account, domain
			// A reversal or a failed payment keeps its reason.
			if p.Reason != billing.ReasonReversed && p.Reason != billing.ReasonPaymentFailed {
				p.Reason = billing.ReasonDomain
			}
			// Only a charge's tax comes from the quoted price; refunds and
			// reversals take their charge's share (inheritRefundTax).
			isCharge := p.Kind == billing.PaymentSubscription || p.Kind == billing.PaymentOnceOff
			if isCharge && p.Tax == 0 && strings.EqualFold(currency, p.Currency) && p.Amount > amount {
				p.Tax = p.Amount - amount
				p.SettledTax = billing.SettledShare(p.Tax, p.Amount, p.Settled)
			}
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
	}
	if p.Customer != "" {
		var account int64
		err := q.QueryRow(`SELECT account_id FROM billing_accounts WHERE customer = ?`, p.Customer).Scan(&account)
		switch {
		case err == nil:
			r.AccountID = account
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
	}
	if p.Charge != "" {
		var account int64
		var subscription string
		err := q.QueryRow(`SELECT account_id, subscription FROM billing_payments
 WHERE source_id = ? AND kind IN ('subscription', 'once_off')
 ORDER BY at, movement_id LIMIT 1`, p.Charge).Scan(&account, &subscription)
		switch {
		case err == nil:
			r.AccountID = account
			if p.Subscription == "" {
				p.Subscription = subscription
			}
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
	}
	return nil
}

// inheritRefundTax gives a refund or reversal recorded with no tax the
// share of tax its charge carried, so a refund leaves the same share of tax
// as its charge: a domain charge's tax is derived on record, and the
// provider's refund of it arrives with none.
func inheritRefundTax(q sqlQueryer, p *billing.Payment) error {
	if p.Kind != billing.PaymentRefund || p.Tax != 0 || p.Charge == "" {
		return nil
	}
	var tax, amount int64
	err := q.QueryRow(`SELECT tax, amount FROM billing_payments
 WHERE source_id = ? AND kind IN ('subscription', 'once_off') ORDER BY at, movement_id LIMIT 1`, p.Charge).Scan(&tax, &amount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || tax == 0 {
		return err
	}
	p.Tax = billing.SettledShare(tax, amount, p.Amount)
	p.SettledTax = billing.SettledShare(p.Tax, p.Amount, p.Settled)
	return nil
}

// RecordPayment records one balance movement, once: in one transaction it
// matches the account, inherits a refund's tax, and inserts unless the
// movement is already recorded. True when a row was written; a movement
// recorded before keeps its first row.
func (s *Store) RecordPayment(p billing.Payment, now time.Time) (bool, error) {
	if p.Movement == "" {
		return false, errors.New("billing: a payment with no movement")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var seen bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM billing_payments WHERE movement_id = ?)`, p.Movement).Scan(&seen); err != nil || seen {
		return false, err
	}
	r := paymentRow{Payment: p}
	if err := matchPayment(tx, &r); err != nil {
		return false, err
	}
	if err := inheritRefundTax(tx, &r.Payment); err != nil {
		return false, err
	}
	res, err := tx.Exec(`INSERT INTO billing_payments (`+paymentColumns+`, recorded_at)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(movement_id) DO NOTHING`,
		r.Movement, r.Source, string(r.Kind), r.Reason, r.AccountID, r.Customer, r.Subscription, r.PaymentIntent, r.Charge,
		r.Amount, r.Tax, r.Currency, r.Settled, r.Fee, r.SettledTax, r.SettledCurrency, r.Detail,
		r.At.Unix(), r.LiveMode, now.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, tx.Commit()
}

// HasPayment reports whether a balance movement is recorded.
func (s *Store) HasPayment(movement string) (bool, error) {
	var ok bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM billing_payments WHERE movement_id = ?)`, movement).Scan(&ok)
	return ok, err
}

// RematchPayments runs the account match again for unmatched rows (a
// customer bound, or a charge recorded, after them), keeps whatever the
// match changed (an account, or a subscription learned from the charge
// even when the account stays unknown), and returns how many now have an
// account. Fees name no customer and stay unmatched.
func (s *Store) RematchPayments() (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT ` + paymentColumns + `, recorded_at FROM billing_payments
 WHERE account_id = 0 AND kind != 'fee' ORDER BY at, movement_id`)
	if err != nil {
		return 0, err
	}
	var unmatched []paymentRow
	for rows.Next() {
		r, err := scanPaymentRow(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		unmatched = append(unmatched, r)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	matched := 0
	for _, r := range unmatched {
		before := r
		if err := matchPayment(tx, &r); err != nil {
			return 0, err
		}
		// A row that stays unmatched may still have learned something (rule
		// 3: its charge's subscription): keep any change, count only rows
		// that gained an account.
		if r == before {
			continue
		}
		if _, err := tx.Exec(`UPDATE billing_payments SET account_id = ?, reason = ?, detail = ?, subscription = ?,
 tax = ?, settled_tax = ? WHERE movement_id = ? AND account_id = 0`,
			r.AccountID, r.Reason, r.Detail, r.Subscription, r.Tax, r.SettledTax, r.Movement); err != nil {
			return 0, err
		}
		if r.AccountID != 0 {
			matched++
		}
	}
	return matched, tx.Commit()
}

const paymentColumns = `movement_id, source_id, kind, reason, account_id, customer, subscription, payment_intent, charge,
 amount, tax, currency, settled, fee, settled_tax, settled_currency, detail, at, live`

func scanPaymentRow(sc interface{ Scan(...any) error }) (paymentRow, error) {
	var r paymentRow
	var kind string
	var at, recorded int64
	if err := sc.Scan(&r.Movement, &r.Source, &kind, &r.Reason, &r.AccountID, &r.Customer, &r.Subscription,
		&r.PaymentIntent, &r.Charge, &r.Amount, &r.Tax, &r.Currency, &r.Settled, &r.Fee, &r.SettledTax,
		&r.SettledCurrency, &r.Detail, &at, &r.LiveMode, &recorded); err != nil {
		return paymentRow{}, err
	}
	r.Kind = billing.PaymentKind(kind)
	r.At, r.RecordedAt = time.Unix(at, 0).UTC(), time.Unix(recorded, 0).UTC()
	return r, nil
}

// paymentFilter selects recorded payments. From and To bound at (From
// inclusive, To exclusive; zero is open). Kind "" is every kind but fee
// (the payment lists), "all" every row with fees (the money sums), a
// payment kind that kind, and "unmatched" rows with no account, fees
// excluded. AccountID 0 is every account; Limit 0 is no limit.
type paymentFilter struct {
	From, To      time.Time
	Kind          string
	AccountID     int64
	Offset, Limit int
}

// Payments lists recorded payments newest first (by at, then movement)
// and how many match the filter.
func (s *Store) Payments(f paymentFilter) ([]paymentRow, int, error) {
	var where []string
	var args []any
	switch f.Kind {
	case "":
		where = append(where, `kind != 'fee'`)
	case "all":
	case string(billing.PaymentSubscription), string(billing.PaymentOnceOff), string(billing.PaymentRefund), string(billing.PaymentFee):
		where, args = append(where, `kind = ?`), append(args, f.Kind)
	case "unmatched":
		where = append(where, `account_id = 0 AND kind != 'fee'`)
	default:
		return nil, 0, fmt.Errorf("billing: unknown payment kind %q", f.Kind)
	}
	if !f.From.IsZero() {
		where, args = append(where, `at >= ?`), append(args, f.From.Unix())
	}
	if !f.To.IsZero() {
		where, args = append(where, `at < ?`), append(args, f.To.Unix())
	}
	if f.AccountID != 0 {
		where, args = append(where, `account_id = ?`), append(args, f.AccountID)
	}
	cond := ""
	if len(where) > 0 {
		cond = ` WHERE ` + strings.Join(where, ` AND `)
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM billing_payments`+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := -1
	if f.Limit > 0 {
		limit = f.Limit
	}
	offset := max(f.Offset, 0)
	rows, err := s.db.Query(`SELECT `+paymentColumns+`, recorded_at FROM billing_payments`+cond+
		` ORDER BY at DESC, movement_id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []paymentRow
	for rows.Next() {
		r, err := scanPaymentRow(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// PaymentCursor is how far the payment reconcile has read; ok is false
// before its first read.
func (s *Store) PaymentCursor() (through time.Time, ok bool, err error) {
	var unix int64
	err = s.db.QueryRow(`SELECT through FROM billing_payment_cursor WHERE id = 1`).Scan(&unix)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && unix == 0) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return time.Unix(unix, 0).UTC(), true, nil
}

// SetPaymentCursor records how far the payment reconcile has read.
func (s *Store) SetPaymentCursor(through time.Time) error {
	_, err := s.db.Exec(`INSERT INTO billing_payment_cursor (id, through) VALUES (1, ?)
 ON CONFLICT(id) DO UPDATE SET through = excluded.through`, through.Unix())
	return err
}

// PaymentsReconciledAt is when the payment reconcile last succeeded; zero
// when it never has.
func (s *Store) PaymentsReconciledAt() (time.Time, error) {
	var unix int64
	err := s.db.QueryRow(`SELECT succeeded_at FROM billing_payment_cursor WHERE id = 1`).Scan(&unix)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && unix == 0) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(unix, 0).UTC(), nil
}

// SetPaymentsReconciled records a successful payment reconcile. Before
// any cursor the row's through is 0, which PaymentCursor reads as none.
func (s *Store) SetPaymentsReconciled(at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO billing_payment_cursor (id, through, succeeded_at) VALUES (1, 0, ?)
 ON CONFLICT(id) DO UPDATE SET succeeded_at = excluded.succeeded_at`, at.Unix())
	return err
}
