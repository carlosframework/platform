package console

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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

	// Plans 6b. operation_unresolved: a prepared request with no definite
	// outcome that can never be resent (Call 17). restore_after_renewal: a
	// restore first applied after the renewal that should have billed it
	// (Risk R1). restore_check_stalled: that verification still open seven
	// provider-time days after the renewal.
	problemOperationUnresolved = "operation_unresolved"
	problemRestoreAfterRenewal = "restore_after_renewal"
	problemRestoreCheckStalled = "restore_check_stalled"
)

// problemClosableWhileLive is a reason an operator closes while the
// subscription is live: these problems are about a live subscription, and
// closing them records what the operator did in the Dashboard. 6a's reasons
// are closed only once the subscription has ended there.
func problemClosableWhileLive(reason string) bool {
	switch reason {
	case problemOperationUnresolved, problemRestoreAfterRenewal, problemRestoreCheckStalled, problemSeatsUnpaid:
		return true
	}
	return false
}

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
	if err != nil {
		return err
	}
	if err := s.migrateBoxBilling(); err != nil {
		return err
	}
	return s.migrateBilling6b()
}

// migrateBilling6b adds plans 6b's billing state: team seats and provider
// facts on the billing row, the customer create's prepared request, and the
// Checkout intent, house, retirement and restore-check tables. The ALTERs
// are guarded like the store's ALTER list: a second start finds each column
// and carries on.
func (s *Store) migrateBilling6b() error {
	for _, col := range []string{
		`plan TEXT NOT NULL DEFAULT ''`,
		`seats INTEGER NOT NULL DEFAULT 0`,
		`paid_seats INTEGER NOT NULL DEFAULT 0`,
		`live INTEGER NOT NULL DEFAULT 0`,
		`collecting INTEGER NOT NULL DEFAULT 0`,
		`pending_update INTEGER NOT NULL DEFAULT 0`,
		`pending_expires INTEGER NOT NULL DEFAULT 0`,
		`seats_checked_at INTEGER NOT NULL DEFAULT 0`,
		`seat_drift_at INTEGER NOT NULL DEFAULT 0`,
		`seat_drift_members INTEGER NOT NULL DEFAULT 0`,
		`customer_attempt INTEGER NOT NULL DEFAULT 0`,
		`customer_prepared BLOB`,
		`customer_first_sent_at INTEGER NOT NULL DEFAULT 0`,
		// The billing dashboard: the subscription's yearly amount (-1
		// unknown) and when a subscription read last succeeded.
		`annual_amount INTEGER NOT NULL DEFAULT -1`,
		`facts_read_at INTEGER NOT NULL DEFAULT 0`,
		// The provider's neutral running facts (billing.Subscription):
		// counted as running and charging, and a renewal failing.
		`billable INTEGER NOT NULL DEFAULT 0`,
		`renewal_failing INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := s.db.Exec(`ALTER TABLE billing_accounts ADD COLUMN ` + col); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS billing_checkout_intents (
  account_id      INTEGER PRIMARY KEY,
  intent_id       TEXT NOT NULL UNIQUE,
  session         TEXT NOT NULL DEFAULT '',
  url             TEXT NOT NULL DEFAULT '',
  book            TEXT NOT NULL,
  plan            TEXT NOT NULL,
  currency        TEXT NOT NULL,
  seats           INTEGER NOT NULL DEFAULT 0,
  packs           TEXT NOT NULL DEFAULT '{}',
  prepared        BLOB NOT NULL,
  expire_prepared BLOB,
  state           TEXT NOT NULL,
  created_at      INTEGER NOT NULL,
  expires_at      INTEGER NOT NULL,
  first_sent_at   INTEGER NOT NULL DEFAULT 0,
  returned_at     INTEGER NOT NULL DEFAULT 0,
  resolved_at     INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS billing_checkout_intents_session ON billing_checkout_intents(session) WHERE session != '';
CREATE TABLE IF NOT EXISTS billing_house (
  account_id INTEGER PRIMARY KEY,
  set_by     TEXT NOT NULL,
  note       TEXT NOT NULL,
  set_at     INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS billing_retirements (
  account_id INTEGER PRIMARY KEY,
  started_by TEXT NOT NULL,
  started_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS billing_restore_checks (
  op_id        TEXT PRIMARY KEY,
  account_id   INTEGER NOT NULL,
  subscription TEXT NOT NULL,
  period_end   INTEGER NOT NULL,
  price        TEXT NOT NULL,
  target       INTEGER NOT NULL,
  state        TEXT NOT NULL,
  baseline     TEXT NOT NULL DEFAULT '',
  attempts     INTEGER NOT NULL DEFAULT 0,
  last_error   TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  checked_at   INTEGER NOT NULL DEFAULT 0
);`)
	if err != nil {
		return err
	}
	// The expiry's own first-send stamp (provider time, Invariant 9), for a
	// store created before the column existed.
	for _, col := range []string{
		`expire_first_sent_at INTEGER NOT NULL DEFAULT 0`,
		`create_indeterminate INTEGER NOT NULL DEFAULT 0`,
		`expire_indeterminate INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := s.db.Exec(`ALTER TABLE billing_checkout_intents ADD COLUMN ` + col); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	// Box checkouts have the same columns in a table of their own.
	if _, err := s.db.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS billing_box_checkout_intents (
  account_id           INTEGER PRIMARY KEY,
  intent_id            TEXT NOT NULL UNIQUE,
  session              TEXT NOT NULL DEFAULT '',
  url                  TEXT NOT NULL DEFAULT '',
  book                 TEXT NOT NULL,
  plan                 TEXT NOT NULL,
  currency             TEXT NOT NULL,
  packs                TEXT NOT NULL DEFAULT '{}',
  prepared             BLOB NOT NULL,
  expire_prepared      BLOB,
  state                TEXT NOT NULL,
  created_at           INTEGER NOT NULL,
  expires_at           INTEGER NOT NULL,
  first_sent_at        INTEGER NOT NULL DEFAULT 0,
  returned_at          INTEGER NOT NULL DEFAULT 0,
  resolved_at          INTEGER NOT NULL DEFAULT 0,
  expire_first_sent_at INTEGER NOT NULL DEFAULT 0,
  create_indeterminate INTEGER NOT NULL DEFAULT 0,
  expire_indeterminate INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS billing_box_checkout_intents_session ON billing_box_checkout_intents(session) WHERE session != '';`); err != nil {
		return err
	}
	return s.migrateBillingOperations()
}

// migrateBillingOperations adds plans 6b's operations table (one prepared
// request per row) and the stall mark on restore checks. The partial unique
// index is Invariant 7's "one outstanding operation per subscription": its
// state list is pinned to opOutstanding by TestOpOutstandingMatchesIndex.
func (s *Store) migrateBillingOperations() error {
	if _, err := s.db.Exec(`ALTER TABLE billing_restore_checks ADD COLUMN stalled_at INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS billing_operations (
  id                 TEXT PRIMARY KEY,
  account_id         INTEGER NOT NULL,
  subscription       TEXT NOT NULL,
  kind               TEXT NOT NULL,
  period_end         INTEGER NOT NULL,
  target             TEXT NOT NULL,
  prepared           BLOB NOT NULL,
  invite_token       TEXT NOT NULL DEFAULT '',
  authorised_by      TEXT NOT NULL DEFAULT '',
  state              TEXT NOT NULL,
  indeterminate      INTEGER NOT NULL DEFAULT 0,
  first_sent_at      INTEGER NOT NULL DEFAULT 0,
  last_sent_at       INTEGER NOT NULL DEFAULT 0,
  settled_at         INTEGER NOT NULL DEFAULT 0,
  applied_period_end INTEGER NOT NULL DEFAULT 0,
  created_at         INTEGER NOT NULL,
  start_quantity     INTEGER NOT NULL DEFAULT -1
);
CREATE UNIQUE INDEX IF NOT EXISTS billing_operations_outstanding ON billing_operations(subscription) WHERE state IN ('sending', 'unresolved', 'pending');
CREATE INDEX IF NOT EXISTS billing_operations_invite ON billing_operations(invite_token) WHERE invite_token != '';`)
	if err != nil {
		return err
	}
	// Additive, for a store created before the column existed: its rows'
	// starts were never recorded, so they take startUnknown (-1), which
	// explains no raise; 0 would read as a recorded new item.
	if _, err := s.db.Exec(`ALTER TABLE billing_operations ADD COLUMN start_quantity INTEGER NOT NULL DEFAULT -1`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	return s.migrateBillingMoney()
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

	// Plans 6b. Plan is the recognised plan of the subscription, "" when
	// none. (The seats, paid_seats, seats_checked_at, seat_drift_at and
	// seat_drift_members columns held a per-member plan's seats until
	// #1033; nothing reads or writes them now.)
	Plan string
	// The provider facts of the last read (billing.Subscription): Live is
	// settlement, Collecting an open invoice still being collected,
	// PendingUpdate a charged change waiting for payment until
	// PendingExpires.
	Live, Collecting, PendingUpdate bool
	PendingExpires                  time.Time
	// The customer create in flight: its attempt (each attempt has its own
	// idempotency key), its prepared request exactly as sent, and the
	// provider time stamped just before its first send (Invariant 9).
	CustomerAttempt     int
	CustomerPrepared    *billing.Prepared
	CustomerFirstSentAt time.Time

	// The billing dashboard. Annual is what the subscription will charge
	// for its next year, after discounts and before tax, in minor units of
	// Currency; -1 when unknown. FactsReadAt is when a subscription read
	// last succeeded and was saved: a write's answer, a failed read and a
	// read that opened a problem instead leave it.
	Annual      int64
	FactsReadAt time.Time
	// Billable and RenewalFailing are the last read's
	// billing.Subscription facts of the same names.
	Billable, RenewalFailing bool
}

// billingRenewing is a subscription the provider will charge again at its
// period end: live and not set to cancel. It reads the stored facts, never
// the entitlement state.
func billingRenewing(b *billingAccount) bool { return b.Live && !b.CancelAtPeriodEnd }

const billingAccountColumns = `b.account_id, b.customer, b.subscription, b.provider_status, b.state, b.book, b.currency,
 b.period_end, b.cancel_at_period_end, b.paid_packs, b.paid_period_end, b.synced_at,
 b.plan, b.live, b.collecting, b.pending_update, b.pending_expires,
 b.customer_attempt, b.customer_prepared, b.customer_first_sent_at,
 b.annual_amount, b.facts_read_at, b.billable, b.renewal_failing`

func scanBillingAccount(sc interface{ Scan(...any) error }) (*billingAccount, error) {
	var b billingAccount
	var state, packs string
	var periodEnd, paidEnd, synced, pendingExpires, firstSent, factsRead int64
	var cancel, live, collecting, pending, billable, failing int
	var prepared []byte
	if err := sc.Scan(&b.AccountID, &b.Customer, &b.Subscription, &b.ProviderStatus, &state, &b.Book, &b.Currency,
		&periodEnd, &cancel, &packs, &paidEnd, &synced,
		&b.Plan, &live, &collecting, &pending, &pendingExpires,
		&b.CustomerAttempt, &prepared, &firstSent,
		&b.Annual, &factsRead, &billable, &failing); err != nil {
		return nil, err
	}
	b.State = billing.State(state)
	b.PeriodEnd, b.PaidPeriodEnd, b.SyncedAt = timeOrZero(periodEnd), timeOrZero(paidEnd), timeOrZero(synced)
	b.CancelAtPeriodEnd = cancel != 0
	b.Live, b.Collecting, b.PendingUpdate = live != 0, collecting != 0, pending != 0
	b.PendingExpires = timeOrZero(pendingExpires)
	b.CustomerFirstSentAt, b.FactsReadAt = timeOrZero(firstSent), timeOrZero(factsRead)
	b.Billable, b.RenewalFailing = billable != 0, failing != 0
	if err := json.Unmarshal([]byte(packs), &b.PaidPacks); err != nil {
		return nil, err
	}
	if b.PaidPacks == nil {
		b.PaidPacks = map[string]int{}
	}
	var err error
	if b.CustomerPrepared, err = decodePrepared(prepared); err != nil {
		return nil, err
	}
	return &b, nil
}

// encodePrepared is a prepared request as stored: JSON, whose Body (bytes)
// is base64 and so round-trips exactly. nil is SQL NULL.
func encodePrepared(p *billing.Prepared) (any, error) {
	if p == nil {
		return nil, nil
	}
	return json.Marshal(p)
}

func decodePrepared(raw []byte) (*billing.Prepared, error) {
	if raw == nil {
		return nil, nil
	}
	var p billing.Prepared
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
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
// same customer preserves its binding time. An optional currency fixes an
// unset currency in the same write, including for an existing card customer.
// A different customer or fixed currency is refused.
func (s *Store) SetBillingCustomer(accountID int64, customer string, now time.Time, currency ...string) error {
	fix := ""
	if len(currency) > 0 {
		fix = currency[0]
	}
	if customer == "" {
		return errors.New("billing: empty customer")
	}
	res, err := s.db.Exec(`INSERT INTO billing_accounts (account_id, customer, synced_at, bound_at, currency) VALUES (?, ?, ?, ?, ?)
 ON CONFLICT(account_id) DO UPDATE SET customer = excluded.customer,
 bound_at = CASE WHEN billing_accounts.customer = '' THEN excluded.bound_at ELSE billing_accounts.bound_at END,
 currency = CASE WHEN billing_accounts.currency = '' THEN excluded.currency ELSE billing_accounts.currency END
 WHERE (billing_accounts.customer = '' OR billing_accounts.customer = excluded.customer)
 AND (excluded.currency = '' OR billing_accounts.currency = '' OR billing_accounts.currency = excluded.currency)`,
		accountID, customer, now.Unix(), now.Unix(), fix)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	var bound, fixed string
	if err := s.db.QueryRow(`SELECT customer, currency FROM billing_accounts WHERE account_id = ?`, accountID).Scan(&bound, &fixed); err != nil {
		return err
	}
	if bound != customer {
		return errors.New("billing: the account already has another customer")
	}
	if fix != "" && fixed != fix {
		return currencyFixedRefusal{Currency: fixed}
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
	prepared, err := encodePrepared(b.CustomerPrepared)
	if err != nil {
		return err
	}
	_, err = e.Exec(`INSERT INTO billing_accounts
 (account_id, subscription, provider_status, state, book, currency, period_end, cancel_at_period_end, paid_packs, paid_period_end, synced_at,
  plan, live, collecting, pending_update, pending_expires,
  customer_attempt, customer_prepared, customer_first_sent_at,
  annual_amount, facts_read_at, billable, renewal_failing)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(account_id) DO UPDATE SET subscription = excluded.subscription, provider_status = excluded.provider_status,
  state = excluded.state, book = excluded.book, currency = excluded.currency, period_end = excluded.period_end,
  cancel_at_period_end = excluded.cancel_at_period_end, paid_packs = excluded.paid_packs,
  paid_period_end = excluded.paid_period_end, synced_at = excluded.synced_at,
  plan = excluded.plan, live = excluded.live,
  collecting = excluded.collecting, pending_update = excluded.pending_update, pending_expires = excluded.pending_expires,
  customer_attempt = excluded.customer_attempt,
  customer_prepared = excluded.customer_prepared, customer_first_sent_at = excluded.customer_first_sent_at,
  annual_amount = excluded.annual_amount, facts_read_at = excluded.facts_read_at,
  billable = excluded.billable, renewal_failing = excluded.renewal_failing`,
		b.AccountID, b.Subscription, b.ProviderStatus, string(b.State), b.Book, b.Currency, unixOrZero(b.PeriodEnd),
		boolInt(b.CancelAtPeriodEnd), packs, unixOrZero(b.PaidPeriodEnd), unixOrZero(b.SyncedAt),
		b.Plan, boolInt(b.Live), boolInt(b.Collecting), boolInt(b.PendingUpdate), unixOrZero(b.PendingExpires),
		b.CustomerAttempt, prepared,
		unixOrZero(b.CustomerFirstSentAt), b.Annual, unixOrZero(b.FactsReadAt),
		boolInt(b.Billable), boolInt(b.RenewalFailing))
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
	return s.openBillingProblemTx(s.db, accountID, subscription, reason, detail, now)
}

// openBillingProblemTx is OpenBillingProblem's statement on a store handle or
// a transaction, so a problem opens in the same transaction as the state it
// reports (a flagged restore check, plans 6b). It is the one place a billing
// problem opens, so the one place the exempt ops account (planExempt) is
// refused one: for it nothing opens and the answer is (false, nil), from a
// webhook path outside the billing hold as from anywhere else.
func (s *Store) openBillingProblemTx(e sqlExecer, accountID int64, subscription, reason, detail string, now time.Time) (bool, error) {
	if s.planExempt(accountID) {
		return false, nil
	}
	res, err := e.Exec(`INSERT INTO billing_problems (account_id, subscription, reason, detail, opened_at)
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

// OpenSubscriptionProblem is whether the account has an open problem that
// names a subscription.
func (s *Store) OpenSubscriptionProblem(ctx context.Context, accountID int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_problems WHERE account_id = ? AND subscription != '' AND closed_at = 0`, accountID).Scan(&n)
	return n > 0, err
}

// BillingProblem is one problem, nil when there is none with that id.
func (s *Store) BillingProblem(id int64) (*billingProblem, error) {
	p, err := scanBillingProblem(s.db.QueryRow(`SELECT `+billingProblemColumns+` FROM billing_problems WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

// CloseBillingProblemsByReason closes every open problem of the account
// with reason, recording who closed them and their note, and reports how
// many it closed.
func (s *Store) CloseBillingProblemsByReason(accountID int64, reason, by, note string, now time.Time) (int, error) {
	res, err := s.db.Exec(`UPDATE billing_problems SET closed_at = ?, closed_by = ?, note = ?
 WHERE account_id = ? AND reason = ? AND closed_at = 0`, now.Unix(), by, note, accountID, reason)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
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

// The states of a Checkout intent. creating: the create is prepared and
// may have been sent; open: the provider has the session; then one of the
// terminal states, which are history (Invariant 6).
const (
	intentCreating  = "creating"
	intentOpen      = "open"
	intentCompleted = "completed"
	intentExpired   = "expired"
	intentAbandoned = "abandoned"
)

// checkoutIntent is an account's Checkout: what it asked to buy, the
// create exactly as prepared (and sent), the session the provider made and,
// once one is prepared, the session's expiry. ExpiresAt and FirstSentAt
// are provider times (Invariant 9). An account has at most one intent; a
// terminal one is replaced by the next.
type checkoutIntent struct {
	// Role is what it buys, "" for a plan. An account has at most one intent
	// for each role, in the role's own table (intentTable), and a box one
	// holds its places by size in Packs.
	Role                                                      string
	AccountID                                                 int64
	ID, Session, URL                                          string
	Book, Plan, Currency                                      string
	Packs                                                     map[string]int
	Prepared                                                  billing.Prepared  // the create, exactly as sent
	ExpirePrepared                                            *billing.Prepared // set when an expiry is prepared
	State                                                     string
	CreatedAt, ExpiresAt, FirstSentAt, ReturnedAt, ResolvedAt time.Time
	// ExpireFirstSentAt is the expiry's provider-time stamp, taken just
	// before its first send and written once, like FirstSentAt for the
	// create.
	ExpireFirstSentAt time.Time
	// CreateIndeterminate and ExpireIndeterminate record that the create or
	// the expiry got a cached 5xx (fact 5): written before any observation
	// is attempted, never cleared, so no later request resends it
	// (Invariant 8). Only an observation moves the intent on.
	CreateIndeterminate, ExpireIndeterminate bool
}

// intentTerminal is an intent nothing more will happen to: completed,
// expired or abandoned.
func intentTerminal(ci *checkoutIntent) bool {
	switch ci.State {
	case intentCompleted, intentExpired, intentAbandoned:
		return true
	}
	return false
}

// The seats column held a per-member plan's seats until #1033; it is no
// longer read or written.
const checkoutIntentColumns = `account_id, intent_id, session, url, book, plan, currency, packs, prepared, expire_prepared,
 state, created_at, expires_at, first_sent_at, returned_at, resolved_at, expire_first_sent_at,
 create_indeterminate, expire_indeterminate`

// intentTable is the table of a role's intents. They are apart so that a plan
// and boxes can each have a payment page open, and so that a console from
// before boxes were sold never takes a box purchase for a plan's.
func intentTable(role string) string {
	if role == billing.RoleBoxes {
		return "billing_box_checkout_intents"
	}
	return "billing_checkout_intents"
}

// intentRoles is every role intents are kept for.
var intentRoles = []string{"", billing.RoleBoxes}

func scanCheckoutIntent(role string, sc interface{ Scan(...any) error }) (*checkoutIntent, error) {
	ci := checkoutIntent{Role: role}
	var packs string
	var prepared, expire []byte
	var created, expires, firstSent, returned, resolved, expireSent int64
	var createIndeterminate, expireIndeterminate int
	if err := sc.Scan(&ci.AccountID, &ci.ID, &ci.Session, &ci.URL, &ci.Book, &ci.Plan, &ci.Currency, &packs,
		&prepared, &expire, &ci.State, &created, &expires, &firstSent, &returned, &resolved, &expireSent,
		&createIndeterminate, &expireIndeterminate); err != nil {
		return nil, err
	}
	ci.CreateIndeterminate, ci.ExpireIndeterminate = createIndeterminate != 0, expireIndeterminate != 0
	ci.ExpireFirstSentAt = timeOrZero(expireSent)
	if err := json.Unmarshal([]byte(packs), &ci.Packs); err != nil {
		return nil, err
	}
	if ci.Packs == nil {
		ci.Packs = map[string]int{}
	}
	if err := json.Unmarshal(prepared, &ci.Prepared); err != nil {
		return nil, err
	}
	var err error
	if ci.ExpirePrepared, err = decodePrepared(expire); err != nil {
		return nil, err
	}
	ci.CreatedAt, ci.ExpiresAt, ci.FirstSentAt = timeOrZero(created), timeOrZero(expires), timeOrZero(firstSent)
	ci.ReturnedAt, ci.ResolvedAt = timeOrZero(returned), timeOrZero(resolved)
	return &ci, nil
}

// PutCheckoutIntent writes the account's intent. The same intent is
// updated in place, but its prepared requests are never edited (Invariant
// 1): a create whose bytes differ, or an expiry other than the one already
// stored, is refused. So is a change to what it buys (book, plan,
// currency, seats, packs), to a first-send stamp already written, clearing
// an indeterminate mark (Invariant 8), and a terminal intent made
// non-terminal again: a terminal intent is history.
// Another intent replaces the account's only when the stored one is
// terminal, so an outstanding create is never lost.
func (s *Store) PutCheckoutIntent(ci checkoutIntent) error {
	if ci.ID == "" {
		return errors.New("billing: checkout intent without an id")
	}
	packs, err := canonicalPacks(ci.Packs)
	if err != nil {
		return err
	}
	prepared, err := json.Marshal(ci.Prepared)
	if err != nil {
		return err
	}
	expire, err := encodePrepared(ci.ExpirePrepared)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cur, err := scanCheckoutIntent(ci.Role, tx.QueryRow(`SELECT `+checkoutIntentColumns+` FROM `+intentTable(ci.Role)+` WHERE account_id = ?`, ci.AccountID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	case cur.ID != ci.ID:
		if !intentTerminal(cur) {
			return fmt.Errorf("billing: account %d's checkout intent %s is still %s", ci.AccountID, cur.ID, cur.State)
		}
	default:
		if !samePrepared(&cur.Prepared, &ci.Prepared) {
			return fmt.Errorf("billing: checkout intent %s: the prepared create cannot change", ci.ID)
		}
		if cur.ExpirePrepared != nil && !samePrepared(cur.ExpirePrepared, ci.ExpirePrepared) {
			return fmt.Errorf("billing: checkout intent %s: the prepared expiry cannot change", ci.ID)
		}
		curPacks, err := canonicalPacks(cur.Packs)
		if err != nil {
			return err
		}
		if cur.Book != ci.Book || cur.Plan != ci.Plan || cur.Currency != ci.Currency || curPacks != packs {
			return fmt.Errorf("billing: checkout intent %s: what it buys cannot change", ci.ID)
		}
		if !writeOnce(cur.FirstSentAt, ci.FirstSentAt) || !writeOnce(cur.ExpireFirstSentAt, ci.ExpireFirstSentAt) {
			return fmt.Errorf("billing: checkout intent %s: a first-send stamp is written once", ci.ID)
		}
		if (cur.CreateIndeterminate && !ci.CreateIndeterminate) || (cur.ExpireIndeterminate && !ci.ExpireIndeterminate) {
			return fmt.Errorf("billing: checkout intent %s: an indeterminate request stays indeterminate", ci.ID)
		}
		if intentTerminal(cur) && !intentTerminal(&ci) {
			return fmt.Errorf("billing: checkout intent %s is %s, which is final", ci.ID, cur.State)
		}
	}
	if _, err := tx.Exec(`INSERT INTO `+intentTable(ci.Role)+` (`+checkoutIntentColumns+`)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(account_id) DO UPDATE SET intent_id = excluded.intent_id, session = excluded.session, url = excluded.url,
  book = excluded.book, plan = excluded.plan, currency = excluded.currency, packs = excluded.packs,
  prepared = excluded.prepared, expire_prepared = excluded.expire_prepared, state = excluded.state,
  created_at = excluded.created_at, expires_at = excluded.expires_at, first_sent_at = excluded.first_sent_at,
  returned_at = excluded.returned_at, resolved_at = excluded.resolved_at, expire_first_sent_at = excluded.expire_first_sent_at,
  create_indeterminate = excluded.create_indeterminate, expire_indeterminate = excluded.expire_indeterminate`,
		ci.AccountID, ci.ID, ci.Session, ci.URL, ci.Book, ci.Plan, ci.Currency, packs, prepared, expire,
		ci.State, unixOrZero(ci.CreatedAt), unixOrZero(ci.ExpiresAt), unixOrZero(ci.FirstSentAt),
		unixOrZero(ci.ReturnedAt), unixOrZero(ci.ResolvedAt), unixOrZero(ci.ExpireFirstSentAt),
		boolInt(ci.CreateIndeterminate), boolInt(ci.ExpireIndeterminate)); err != nil {
		return err
	}
	return tx.Commit()
}

// writeOnce is a stamp stored to the second that next leaves as it is: none
// yet, or the same second.
func writeOnce(cur, next time.Time) bool {
	return cur.IsZero() || (!next.IsZero() && cur.Unix() == next.Unix())
}

// samePrepared is two prepared requests that send the same bytes.
func samePrepared(a, b *billing.Prepared) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Kind == b.Kind && a.Method == b.Method && a.Path == b.Path && a.Key == b.Key && bytes.Equal(a.Body, b.Body)
}

func (s *Store) checkoutIntentWhere(role, where string, arg any) (*checkoutIntent, error) {
	ci, err := scanCheckoutIntent(role, s.db.QueryRow(`SELECT `+checkoutIntentColumns+` FROM `+intentTable(role)+` WHERE `+where, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return ci, err
}

// CheckoutIntent is the account's intent for a plan, nil when it has none.
func (s *Store) CheckoutIntent(accountID int64) (*checkoutIntent, error) {
	return s.CheckoutIntentOf(accountID, "")
}

// CheckoutIntentOf is the account's intent for role, nil when it has none.
func (s *Store) CheckoutIntentOf(accountID int64, role string) (*checkoutIntent, error) {
	return s.checkoutIntentWhere(role, `account_id = ?`, accountID)
}

// CheckoutIntentBySession is the intent, of any role, whose session is session, nil
// when none is.
func (s *Store) CheckoutIntentBySession(session string) (*checkoutIntent, error) {
	if session == "" {
		return nil, nil
	}
	for _, role := range intentRoles {
		if ci, err := s.checkoutIntentWhere(role, `session = ?`, session); err != nil || ci != nil {
			return ci, err
		}
	}
	return nil, nil
}

// NonTerminalCheckoutIntents is up to limit plan intents still creating or
// open, oldest first: the pass's observation list.
func (s *Store) NonTerminalCheckoutIntents(limit int) ([]checkoutIntent, error) {
	return s.NonTerminalCheckoutIntentsAfter("", time.Time{}, 0, limit)
}

// NonTerminalCheckoutIntentsAfter pages NonTerminalCheckoutIntents by
// (created_at, account_id), for one role: up to limit intents after the given position.
func (s *Store) NonTerminalCheckoutIntentsAfter(role string, afterCreated time.Time, afterAccount int64, limit int) ([]checkoutIntent, error) {
	at := unixOrZero(afterCreated)
	rows, err := s.db.Query(`SELECT `+checkoutIntentColumns+` FROM `+intentTable(role)+`
 WHERE state IN (?, ?) AND (created_at > ? OR (created_at = ? AND account_id > ?))
 ORDER BY created_at, account_id LIMIT ?`, intentCreating, intentOpen, at, at, afterAccount, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []checkoutIntent
	for rows.Next() {
		ci, err := scanCheckoutIntent(role, rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *ci)
	}
	return out, rows.Err()
}

// SetBillingHouse marks the account as a house account (on), recording who
// set it and why, or clears the mark (off; clearing an unmarked account is
// not an error).
func (s *Store) SetBillingHouse(accountID int64, on bool, by, note string, now time.Time) error {
	if !on {
		_, err := s.db.Exec(`DELETE FROM billing_house WHERE account_id = ?`, accountID)
		return err
	}
	_, err := s.db.Exec(`INSERT INTO billing_house (account_id, set_by, note, set_at) VALUES (?, ?, ?, ?)
 ON CONFLICT(account_id) DO UPDATE SET set_by = excluded.set_by, note = excluded.note, set_at = excluded.set_at`,
		accountID, by, note, now.Unix())
	return err
}

// BillingHouse is whether the account is a house account.
func (s *Store) BillingHouse(accountID int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM billing_house WHERE account_id = ?`, accountID).Scan(&n)
	return n > 0, err
}

// retirementTTL is how long a retirement row holds. It is measured on the
// console's clock from the console-written started_at (Invariant 9's
// console-local timers), so a crash mid-deletion frees the account after
// an hour.
const retirementTTL = time.Hour

// BeginBillingRetirement marks the account as being deleted, restarting
// the clock of any mark already there. (The plan's BeginRetirement,
// EndRetirement and Retiring carry Billing in their names because the
// instance lifetimes code already has a Store.BeginRetirement.)
func (s *Store) BeginBillingRetirement(accountID int64, by string, now time.Time) error {
	_, err := s.db.Exec(`INSERT INTO billing_retirements (account_id, started_by, started_at) VALUES (?, ?, ?)
 ON CONFLICT(account_id) DO UPDATE SET started_by = excluded.started_by, started_at = excluded.started_at`,
		accountID, by, now.Unix())
	return err
}

// EndBillingRetirement clears the account's retirement mark, if any.
func (s *Store) EndBillingRetirement(accountID int64) error {
	_, err := s.db.Exec(`DELETE FROM billing_retirements WHERE account_id = ?`, accountID)
	return err
}

// BillingRetiring is whether the account is being deleted. A mark
// retirementTTL old or older is stale: it is cleared and the account is not
// retiring.
func (s *Store) BillingRetiring(accountID int64, now time.Time) (bool, error) {
	var started int64
	err := s.db.QueryRow(`SELECT started_at FROM billing_retirements WHERE account_id = ?`, accountID).Scan(&started)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if now.Before(time.Unix(started, 0).Add(retirementTTL)) {
		return true, nil
	}
	_, err = s.db.Exec(`DELETE FROM billing_retirements WHERE account_id = ? AND started_at = ?`, accountID, started)
	return false, err
}
