package console

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// ErrPriceBookEdited refuses a price book whose content changed under a
// version this console has already started with. Approval, like any edit,
// is a new version (spec §3).
var ErrPriceBookEdited = errors.New("price book changed without a new version")

func (s *Store) migrateBilling() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS billing_price_books (
  version    TEXT PRIMARY KEY,
  digest     TEXT NOT NULL,
  status     TEXT NOT NULL,
  first_seen INTEGER NOT NULL
);`)
	if err != nil {
		return err
	}
	return s.migrateBillingAccounts()
}

// NotePriceBook records a book version's digest the first time the console
// starts with it, and refuses the same version with another digest. A
// changed status is a changed digest, so a draft approved in place is
// refused too.
func (s *Store) NotePriceBook(version, digest, status string, now time.Time) error {
	if _, err := s.db.Exec(`INSERT INTO billing_price_books (version, digest, status, first_seen)
 VALUES (?, ?, ?, ?) ON CONFLICT(version) DO NOTHING`, version, digest, status, now.Unix()); err != nil {
		return err
	}
	var stored string
	err := s.db.QueryRow(`SELECT digest FROM billing_price_books WHERE version = ?`, version).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("price book row vanished")
	}
	if err != nil {
		return err
	}
	if stored != digest {
		return ErrPriceBookEdited
	}
	return nil
}

// The reasons a billing problem is opened for (plans 6a Calls 1 to 3, 11).
const (
	problemUnknownCustomer     = "unknown_customer"
	problemAccountMismatch     = "account_mismatch"
	problemModeMismatch        = "mode_mismatch"
	problemSecondSubscription  = "second_subscription"
	problemUnrecognised        = "unrecognised"
	problemNotBillingOwned     = "not_billing_owned"
	problemSubscriptionMissing = "subscription_missing"
	problemDiscoveryFailing    = "discovery_failing"
)

func (s *Store) migrateBillingAccounts() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS billing_accounts (
  account_id           INTEGER PRIMARY KEY,
  customer             TEXT NOT NULL DEFAULT '',
  subscription         TEXT NOT NULL DEFAULT '',
  provider_status      TEXT NOT NULL DEFAULT '',
  state                TEXT NOT NULL DEFAULT '',
  book                 TEXT NOT NULL DEFAULT '',
  currency             TEXT NOT NULL DEFAULT '',
  period_end           INTEGER NOT NULL DEFAULT 0,
  cancel_at_period_end INTEGER NOT NULL DEFAULT 0,
  paid_packs           TEXT NOT NULL DEFAULT '{}',
  paid_period_end      INTEGER NOT NULL DEFAULT 0,
  synced_at            INTEGER NOT NULL DEFAULT 0,
  bound_at             INTEGER NOT NULL DEFAULT 0,
  discover_retry       INTEGER NOT NULL DEFAULT 0,
  discover_failures    INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS billing_accounts_customer ON billing_accounts(customer) WHERE customer != '';
CREATE UNIQUE INDEX IF NOT EXISTS billing_accounts_subscription ON billing_accounts(subscription) WHERE subscription != '';
CREATE TABLE IF NOT EXISTS billing_problems (
  id           INTEGER PRIMARY KEY,
  account_id   INTEGER NOT NULL,
  subscription TEXT NOT NULL,
  reason       TEXT NOT NULL,
  detail       TEXT NOT NULL,
  opened_at    INTEGER NOT NULL,
  closed_at    INTEGER NOT NULL DEFAULT 0,
  closed_by    TEXT NOT NULL DEFAULT '',
  note         TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS billing_problems_open ON billing_problems(account_id, subscription, reason) WHERE closed_at = 0;`)
	return err
}

// billingAccount is one account's billing state.
type billingAccount struct {
	AccountID         int64
	Customer          string
	Subscription      string
	ProviderStatus    string
	State             billing.State // "" before any subscription
	Book, Currency    string
	PeriodEnd         time.Time
	CancelAtPeriodEnd bool
	PaidPacks         map[string]int // highest quantity per pack paid for in the period ending PaidPeriodEnd
	PaidPeriodEnd     time.Time
	SyncedAt          time.Time
}

const billingAccountColumns = `b.account_id, b.customer, b.subscription, b.provider_status, b.state, b.book, b.currency,
 b.period_end, b.cancel_at_period_end, b.paid_packs, b.paid_period_end, b.synced_at`

func scanBillingAccount(sc interface{ Scan(...any) error }) (*billingAccount, error) {
	var b billingAccount
	var state, packs string
	var periodEnd, paidEnd, synced int64
	var cancel int
	if err := sc.Scan(&b.AccountID, &b.Customer, &b.Subscription, &b.ProviderStatus, &state, &b.Book, &b.Currency,
		&periodEnd, &cancel, &packs, &paidEnd, &synced); err != nil {
		return nil, err
	}
	b.State = billing.State(state)
	b.PeriodEnd, b.PaidPeriodEnd, b.SyncedAt = timeOrZero(periodEnd), timeOrZero(paidEnd), timeOrZero(synced)
	b.CancelAtPeriodEnd = cancel != 0
	if err := json.Unmarshal([]byte(packs), &b.PaidPacks); err != nil {
		return nil, err
	}
	if b.PaidPacks == nil {
		b.PaidPacks = map[string]int{}
	}
	return &b, nil
}

func (s *Store) billingAccountWhere(where string, arg any) (*billingAccount, error) {
	b, err := scanBillingAccount(s.db.QueryRow(`SELECT `+billingAccountColumns+` FROM billing_accounts b WHERE `+where, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

// BillingAccount is the account's billing row, nil when it has none.
func (s *Store) BillingAccount(accountID int64) (*billingAccount, error) {
	return s.billingAccountWhere(`b.account_id = ?`, accountID)
}

// BillingAccountByCustomer is the row bound to a provider customer, nil
// when none is.
func (s *Store) BillingAccountByCustomer(customer string) (*billingAccount, error) {
	if customer == "" {
		return nil, nil
	}
	return s.billingAccountWhere(`b.customer = ?`, customer)
}

// SetBillingCustomer binds the account's provider customer. Binding the
// same customer again is a no-op; a customer bound to another account, or
// a second customer for this one, is an error.
func (s *Store) SetBillingCustomer(accountID int64, customer string, now time.Time) error {
	if customer == "" {
		return errors.New("billing: empty customer")
	}
	res, err := s.db.Exec(`INSERT INTO billing_accounts (account_id, customer, synced_at, bound_at) VALUES (?, ?, ?, ?)
 ON CONFLICT(account_id) DO UPDATE SET customer = excluded.customer, bound_at = excluded.bound_at WHERE billing_accounts.customer = ''`,
		accountID, customer, now.Unix(), now.Unix())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	var bound string
	if err := s.db.QueryRow(`SELECT customer FROM billing_accounts WHERE account_id = ?`, accountID).Scan(&bound); err != nil {
		return err
	}
	if bound != customer {
		return errors.New("billing: the account already has another customer")
	}
	return nil
}

// PutBillingState writes every column of the account's billing row but the
// customer, creating the row if needed.
func (s *Store) PutBillingState(b billingAccount) error {
	return putBillingState(s.db, b)
}

// sqlExecer is a store handle or a transaction.
type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func putBillingState(e sqlExecer, b billingAccount) error {
	packs, err := canonicalPacks(b.PaidPacks)
	if err != nil {
		return err
	}
	cancel := 0
	if b.CancelAtPeriodEnd {
		cancel = 1
	}
	_, err = e.Exec(`INSERT INTO billing_accounts
 (account_id, subscription, provider_status, state, book, currency, period_end, cancel_at_period_end, paid_packs, paid_period_end, synced_at)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(account_id) DO UPDATE SET subscription = excluded.subscription, provider_status = excluded.provider_status,
  state = excluded.state, book = excluded.book, currency = excluded.currency, period_end = excluded.period_end,
  cancel_at_period_end = excluded.cancel_at_period_end, paid_packs = excluded.paid_packs,
  paid_period_end = excluded.paid_period_end, synced_at = excluded.synced_at`,
		b.AccountID, b.Subscription, b.ProviderStatus, string(b.State), b.Book, b.Currency, unixOrZero(b.PeriodEnd),
		cancel, packs, unixOrZero(b.PaidPeriodEnd), unixOrZero(b.SyncedAt))
	return err
}

// LiveBillingAccounts pages, in account order after afterAccountID, the
// live accounts whose subscription is paid or pending: the hourly sync's
// work list.
func (s *Store) LiveBillingAccounts(afterAccountID int64, limit int) ([]billingAccount, error) {
	rows, err := s.db.Query(`SELECT `+billingAccountColumns+` FROM billing_accounts b JOIN accounts a ON a.id = b.account_id
 WHERE a.deleted_at = 0 AND b.account_id > ? AND b.subscription != '' AND b.state IN (?, ?)
 ORDER BY b.account_id LIMIT ?`, afterAccountID, string(billing.StatePaid), string(billing.StatePending), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []billingAccount
	for rows.Next() {
		b, err := scanBillingAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// billingProblem is one billing problem for an operator.
type billingProblem struct {
	ID, AccountID        int64
	Subscription, Reason string
	Detail               string
	OpenedAt, ClosedAt   time.Time
	ClosedBy, Note       string
}

const billingProblemColumns = `id, account_id, subscription, reason, detail, opened_at, closed_at, closed_by, note`

func scanBillingProblem(sc interface{ Scan(...any) error }) (*billingProblem, error) {
	var p billingProblem
	var opened, closed int64
	if err := sc.Scan(&p.ID, &p.AccountID, &p.Subscription, &p.Reason, &p.Detail, &opened, &closed, &p.ClosedBy, &p.Note); err != nil {
		return nil, err
	}
	p.OpenedAt, p.ClosedAt = timeOrZero(opened), timeOrZero(closed)
	return &p, nil
}

// OpenBillingProblem opens a problem unless one is already open for the
// same account, subscription and reason, and reports whether it opened one.
func (s *Store) OpenBillingProblem(accountID int64, subscription, reason, detail string, now time.Time) (bool, error) {
	res, err := s.db.Exec(`INSERT INTO billing_problems (account_id, subscription, reason, detail, opened_at)
 VALUES (?, ?, ?, ?, ?) ON CONFLICT(account_id, subscription, reason) WHERE closed_at = 0 DO NOTHING`,
		accountID, subscription, reason, detail, now.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// BillingProblems lists problems newest first, open ones only unless
// includeClosed.
func (s *Store) BillingProblems(includeClosed bool) ([]billingProblem, error) {
	q := `SELECT ` + billingProblemColumns + ` FROM billing_problems`
	if !includeClosed {
		q += ` WHERE closed_at = 0`
	}
	rows, err := s.db.Query(q + ` ORDER BY opened_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []billingProblem
	for rows.Next() {
		p, err := scanBillingProblem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// BillingProblem is one problem, nil when there is none with that id.
func (s *Store) BillingProblem(id int64) (*billingProblem, error) {
	p, err := scanBillingProblem(s.db.QueryRow(`SELECT `+billingProblemColumns+` FROM billing_problems WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

// errBillingProblemClosed refuses closing a problem twice.
var errBillingProblemClosed = errors.New("billing problem already closed")

// CloseBillingProblem closes an open problem with who closed it and their
// note. An already closed or unknown problem is an error.
func (s *Store) CloseBillingProblem(id int64, by, note string, now time.Time) error {
	res, err := s.db.Exec(`UPDATE billing_problems SET closed_at = ?, closed_by = ?, note = ? WHERE id = ? AND closed_at = 0`,
		now.Unix(), by, note, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	return errBillingProblemClosed
}

// SaveBillingSync commits one sync's outcome in one transaction: the
// billing row (when next is not nil), billing's guarded plan change (when
// plan is not nil) and, when that change was written and markLapse is
// set, the lapse mark and resetCaps' grace clocks, as applyAccountPlan
// does (Plan 4d). A failure leaves all of it as it was, so an account whose
// plan write failed keeps its old billing state and stays on the hourly
// pass until the change lands (Astra finding 2), and a fall is never
// recorded without its lapse (finding 5). A deleted account writes nothing
// and is not an error. Callers go through Server.applyBillingPlan, which
// holds the account's lapse lock.
func (s *Store) SaveBillingSync(next *billingAccount, accountID int64, plan *planChange, markLapse bool, resetCaps []capID, now time.Time) (written, owned bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback()
	if next != nil {
		if err := putBillingState(tx, *next); err != nil {
			return false, false, err
		}
	}
	if plan != nil {
		written, owned, err = setBillingPlanTx(tx, accountID, plan.Plan, plan.Packs, plan.Reason, now)
		if errors.Is(err, ErrAccountGone) {
			return false, false, nil
		}
		if err != nil {
			return false, false, err
		}
		if written && markLapse {
			if _, err := tx.Exec(markLapseSQL, now.Unix(), accountID); err != nil {
				return false, false, err
			}
			for _, c := range resetCaps {
				if _, err := tx.Exec(deleteCapStateSQL, accountID, string(c)); err != nil {
					return false, false, err
				}
			}
		}
	}
	return written, owned, tx.Commit()
}

// BillingAccountBySubscription is the row whose recorded subscription is
// id, nil when none.
func (s *Store) BillingAccountBySubscription(id string) (*billingAccount, error) {
	if id == "" {
		return nil, nil
	}
	return s.billingAccountWhere(`b.subscription = ?`, id)
}

// DiscoverableBillingAccounts pages, in account order after afterAccountID,
// the live accounts with a bound customer and either no subscription
// recorded and bound at or after boundAfter, or outstanding discovery work
// (SetBillingDiscoveryRetry): the pass asks the provider about these, so a
// first purchase whose every event was missed is still found.
func (s *Store) DiscoverableBillingAccounts(boundAfter time.Time, afterAccountID int64, limit int) ([]billingAccount, error) {
	rows, err := s.db.Query(`SELECT `+billingAccountColumns+` FROM billing_accounts b JOIN accounts a ON a.id = b.account_id
 WHERE a.deleted_at = 0 AND b.account_id > ? AND b.customer != ''
  AND ((b.subscription = '' AND b.bound_at >= ?) OR b.discover_retry = 1)
 ORDER BY b.account_id LIMIT ?`, afterAccountID, boundAfter.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []billingAccount
	for rows.Next() {
		b, err := scanBillingAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// ResolveBillingProblem closes the open problem for (account, subscription,
// reason), if there is one, as resolved by billing with note: what a sync
// does when the provider has a subscription a missing-subscription problem
// said it lacked.
func (s *Store) ResolveBillingProblem(accountID int64, subscription, reason, note string, now time.Time) error {
	_, err := s.db.Exec(`UPDATE billing_problems SET closed_at = ?, closed_by = ?, note = ?
 WHERE account_id = ? AND subscription = ? AND reason = ? AND closed_at = 0`,
		now.Unix(), planBilling, note, accountID, subscription, reason)
	return err
}

// MarkBillingDiscovery records, before discovery syncs any of the
// account's candidate subscriptions, that its discovery has outstanding
// work (Astra round 3): a candidate that commits and a pass that stops
// before finishing still leave the account on the discovery list,
// whatever subscription it records and however long ago it was bound.
func (s *Store) MarkBillingDiscovery(accountID int64) error {
	_, err := s.db.Exec(`UPDATE billing_accounts SET discover_retry = 1 WHERE account_id = ?`, accountID)
	return err
}

// EndBillingDiscovery records the outcome of one discovery pass over the
// account. Success clears the marker and the failure count and resolves the
// account's open discovery_failing problem in one transaction (Astra round
// 4), so a failed resolve keeps the marker and the next pass finishes the
// job. A failure keeps the marker and returns the number of consecutive
// failed passes.
func (s *Store) EndBillingDiscovery(accountID int64, failed bool, now time.Time) (int, error) {
	if !failed {
		tx, err := s.db.Begin()
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`UPDATE billing_accounts SET discover_retry = 0, discover_failures = 0 WHERE account_id = ?`, accountID); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`UPDATE billing_problems SET closed_at = ?, closed_by = ?, note = ?
 WHERE account_id = ? AND subscription = '' AND reason = ? AND closed_at = 0`,
			now.Unix(), planBilling, "discovery succeeded", accountID, problemDiscoveryFailing); err != nil {
			return 0, err
		}
		return 0, tx.Commit()
	}
	var n int
	err := s.db.QueryRow(`UPDATE billing_accounts SET discover_failures = discover_failures + 1 WHERE account_id = ?
 RETURNING discover_failures`, accountID).Scan(&n)
	return n, err
}
