package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"
)

// Accounts, credits and the seen revision (§8.1, §8.8, §7).
//
// An account's currency is fixed by its first write, EnsureAccountCurrency
// or ApplyCredit, and nothing changes it afterwards (R14). Each credit
// entry is applied exactly once, by id: one transaction inserts the id and
// adds the signed amount, and an id already present is never applied
// again. An entry in another currency than its account's is recorded as
// refused, so it is never retried either. Nothing is computed from totals.

var (
	// ErrCurrencyMismatch is EnsureAccountCurrency on an account already
	// fixed to another currency, always wrapped with the detail. Plan 2's
	// fold reads it as an outcome, not a failure (R14).
	ErrCurrencyMismatch = errors.New("inference store: account currency is fixed")
	// ErrRevisionRollback is RecordRevision below the highest revision
	// already seen (§7: a rollback is refused across a restart).
	ErrRevisionRollback = errors.New("inference store: authority revision lower than seen")
)

// RefusedCurrency is the refused reason of an entry whose currency is not
// its account's.
const RefusedCurrency = "currency"

// Currencies are the currencies an account may hold: the price book's
// (§8.1). validCurrency is the check; this list is for callers to read.
var Currencies = []string{"usd", "eur", "gbp"}

// validCurrency is the one currency check. It does not read Currencies, so
// a caller changing that slice cannot widen what the store accepts.
func validCurrency(c string) bool {
	switch c {
	case "usd", "eur", "gbp":
		return true
	}
	return false
}

// creditIDRe is an entry id: 128 random bits as 32 lower-case hex (§8.8).
var creditIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// CreditEntry is one operator credit from the signed authority object. A
// correction or refund is a negative Amount. At is the entry's own time
// (the console's), stored as credits_applied.applied_at, so the
// heartbeat's 90-day window is the console's window.
type CreditEntry struct {
	ID, Account, Currency string
	Amount                Micro
	At                    time.Time
}

// errUnchanged is returned by a write's function when the call changes
// nothing: the transaction rolls back, so a replay is not a commit (no
// fsync, no write_seq bump). It never leaves this file.
var errUnchanged = errors.New("unchanged")

// writeUnlessUnchanged is write for a call that may find nothing to do.
func (s *Store) writeUnlessUnchanged(ctx context.Context, op string, fn func(*sql.Tx) error) error {
	err := s.write(ctx, op, fn)
	if errors.Is(err, errUnchanged) {
		return nil
	}
	return err
}

func checkAccount(account, currency string) error {
	if account == "" {
		return errors.New("inference store: empty account")
	}
	if !validCurrency(currency) {
		return errors.New("inference store: currency is not usd, eur or gbp")
	}
	return nil
}

// accountCurrency reads an account's currency and balance inside tx.
func accountCurrency(ctx context.Context, tx *sql.Tx, account string) (cur string, bal int64, ok bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT currency, balance FROM accounts WHERE account = ?`, account).Scan(&cur, &bal)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	return cur, bal, err == nil, err
}

// EnsureAccountCurrency fixes account's currency, creating the account
// with a zero balance when it is absent. The same currency again is nil.
// Another currency returns a wrapped ErrCurrencyMismatch and changes
// nothing (R14). It is gated: ErrRestorePending while the flag is set.
func (s *Store) EnsureAccountCurrency(ctx context.Context, account, currency string) error {
	if err := checkAccount(account, currency); err != nil {
		return err
	}
	return s.writeUnlessUnchanged(ctx, "ensure account currency", func(tx *sql.Tx) error {
		cur, _, ok, err := accountCurrency(ctx, tx, account)
		switch {
		case err != nil:
			return fmt.Errorf("inference store: ensure account currency: %w", err)
		case !ok:
			_, err := tx.ExecContext(ctx, `INSERT INTO accounts (account, currency, balance) VALUES (?, ?, 0)`, account, currency)
			if err != nil {
				return fmt.Errorf("inference store: ensure account currency: %w", err)
			}
			return nil
		case cur != currency:
			return fmt.Errorf("%w: account %s is in %s, not %s", ErrCurrencyMismatch, account, cur, currency)
		}
		return errUnchanged
	})
}

// ApplyCredit applies e exactly once, by e.ID, in one transaction (§8.8):
//   - an id already present returns (false, its stored refused reason, nil):
//     "" for an applied entry, RefusedCurrency for a refused one;
//   - an absent account is created in e.Currency;
//   - an account in another currency records the id refused with
//     RefusedCurrency, leaves the balance, and returns (false,
//     RefusedCurrency, nil), on this call and on every replay (R14);
//   - otherwise the id is recorded and the signed amount added: (true, "", nil).
//
// A malformed entry (an id that is not 32 lower-case hex, a currency not in
// Currencies, an empty account, |Amount| over MaxAmount, a time that is not
// Unix nanoseconds) is an error and records nothing. It is gated:
// ErrRestorePending while the flag is set, replays included (R2, R6).
func (s *Store) ApplyCredit(ctx context.Context, e CreditEntry) (applied bool, refused string, err error) {
	if err := checkCredit(e); err != nil {
		return false, "", err
	}
	at := e.At.UnixNano()
	err = s.writeUnlessUnchanged(ctx, "apply credit", func(tx *sql.Tx) error {
		applied, refused = false, ""
		var stored string
		err := tx.QueryRowContext(ctx, `SELECT refused FROM credits_applied WHERE id = ?`, e.ID).Scan(&stored)
		switch {
		case err == nil:
			refused = stored
			return errUnchanged
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("inference store: apply credit: %w", err)
		}
		cur, bal, ok, err := accountCurrency(ctx, tx, e.Account)
		if err != nil {
			return fmt.Errorf("inference store: apply credit: %w", err)
		}
		if !ok {
			cur = e.Currency
			if _, err := tx.ExecContext(ctx, `INSERT INTO accounts (account, currency, balance) VALUES (?, ?, 0)`,
				e.Account, cur); err != nil {
				return fmt.Errorf("inference store: apply credit: %w", err)
			}
		}
		reason := ""
		if cur != e.Currency {
			reason = RefusedCurrency
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO credits_applied (id, account, currency, amount, applied_at, refused)
			VALUES (?, ?, ?, ?, ?, ?)`, e.ID, e.Account, e.Currency, int64(e.Amount), at, reason); err != nil {
			return fmt.Errorf("inference store: apply credit: %w", err)
		}
		if reason != "" {
			refused = reason
			return nil
		}
		// After the id's insert, in its transaction: a balance that cannot
		// take the amount fails both.
		if (e.Amount > 0 && bal > math.MaxInt64-int64(e.Amount)) || (e.Amount < 0 && bal < math.MinInt64-int64(e.Amount)) {
			return errors.New("inference store: apply credit: the balance would overflow")
		}
		res, err := tx.ExecContext(ctx, `UPDATE accounts SET balance = balance + ? WHERE account = ?`, int64(e.Amount), e.Account)
		if err != nil {
			return fmt.Errorf("inference store: apply credit: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("inference store: apply credit: %w", err)
		}
		if n != 1 {
			return fmt.Errorf("inference store: apply credit: %d account rows updated, want 1", n)
		}
		applied = true
		return nil
	})
	if err != nil {
		return false, "", err
	}
	return applied, refused, nil
}

// checkCredit refuses a malformed entry before anything is written. The
// values are not echoed: the id is the only identifying field and a
// malformed one is noise.
func checkCredit(e CreditEntry) error {
	if !creditIDRe.MatchString(e.ID) {
		return errors.New("inference store: credit id is not 32 lower-case hex")
	}
	if err := checkAccount(e.Account, e.Currency); err != nil {
		return err
	}
	if e.Amount > MaxAmount || e.Amount < -MaxAmount {
		return fmt.Errorf("%w: credit over the maximum", ErrAmount)
	}
	// A time outside int64 Unix nanoseconds (the zero time among them)
	// does not survive the round trip.
	if !time.Unix(0, e.At.UnixNano()).Equal(e.At) {
		return errors.New("inference store: credit time out of range")
	}
	return nil
}

// Currency is account's currency, and false when the account is absent.
func (s *Store) Currency(ctx context.Context, account string) (string, bool, error) {
	var cur string
	err := s.db.QueryRowContext(ctx, `SELECT currency FROM accounts WHERE account = ?`, account).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("inference store: currency: %w", err)
	}
	return cur, true, nil
}

// Available is account's currency and its balance less the sum of its open
// holds, read in one statement; false when the account is absent. It may
// be negative (a correction below zero).
func (s *Store) Available(ctx context.Context, account string) (Balance, bool, error) {
	var cur string
	var bal, held int64
	err := s.db.QueryRowContext(ctx, `SELECT currency, balance,
		(SELECT COALESCE(SUM(amount), 0) FROM holds WHERE account = accounts.account)
		FROM accounts WHERE account = ?`, account).Scan(&cur, &bal, &held)
	if errors.Is(err, sql.ErrNoRows) {
		return Balance{}, false, nil
	}
	if err != nil {
		return Balance{}, false, fmt.Errorf("inference store: available: %w", err)
	}
	if held < 0 || bal < math.MinInt64+held {
		return Balance{}, false, errors.New("inference store: available: out of range")
	}
	return Balance{Currency: cur, Available: Micro(bal - held)}, true, nil
}

// SeenRevision is the highest authority revision recorded (0 for none).
func (s *Store) SeenRevision(ctx context.Context) (uint64, error) {
	var rev int64
	if err := s.db.QueryRowContext(ctx, `SELECT revision FROM seen WHERE id = 1`).Scan(&rev); err != nil {
		return 0, fmt.Errorf("inference store: seen revision: %w", err)
	}
	if rev < 0 {
		return 0, fmt.Errorf("inference store: seen revision %d is negative", rev)
	}
	return uint64(rev), nil
}

// RecordRevision persists rev as the highest seen. A lower revision is a
// wrapped ErrRevisionRollback and changes nothing; the same revision again
// is nil. It is gated: ErrRestorePending while the flag is set (R2, R7).
func (s *Store) RecordRevision(ctx context.Context, rev uint64) error {
	if rev > math.MaxInt64 {
		return errors.New("inference store: record revision: revision out of range")
	}
	return s.writeUnlessUnchanged(ctx, "record revision", func(tx *sql.Tx) error {
		var seen int64
		if err := tx.QueryRowContext(ctx, `SELECT revision FROM seen WHERE id = 1`).Scan(&seen); err != nil {
			return fmt.Errorf("inference store: record revision: %w", err)
		}
		switch {
		case int64(rev) < seen:
			return fmt.Errorf("%w: revision %d, seen %d", ErrRevisionRollback, rev, seen)
		case int64(rev) == seen:
			return errUnchanged
		}
		if _, err := tx.ExecContext(ctx, `UPDATE seen SET revision = ? WHERE id = 1`, int64(rev)); err != nil {
			return fmt.Errorf("inference store: record revision: %w", err)
		}
		return nil
	})
}

// creditWindow is how far back the heartbeat lists credit ids (§7.2).
const creditWindow = 90 * 24 * time.Hour

// atHoldWindow is the heartbeat's at-hold settlement window (§7.2).
const atHoldWindow = 24 * time.Hour

// The facts' queries over grants and settlements, which are never pruned;
// TestHotQueriesUseIndexes holds each to an index.
const (
	// qOpenGrantsByAccount counts open grants per account. INDEXED BY:
	// left alone, the planner walks grants_open in account order to skip a
	// sort, and that index holds every grant that expired unrevoked;
	// grants_deadline's range holds only those still open.
	qOpenGrantsByAccount = `SELECT account, count(*) FROM grants INDEXED BY grants_deadline
		WHERE revoked_at IS NULL AND deadline > ? GROUP BY account`
	// qChargedByReasonSince counts charged settlements per reason since a
	// time (settlements_settled).
	qChargedByReasonSince = `SELECT reason, count(*) FROM settlements WHERE charge > 0 AND settled_at > ?
		GROUP BY reason`
	// qLastSettlement is the newest settled_at (settlements_settled).
	qLastSettlement = `SELECT MAX(settled_at) FROM settlements`
)

// HeartbeatFacts are the gateway-only facts §7.2's heartbeat carries, by
// account. Display only: never an input to money.
type HeartbeatFacts struct {
	// Balances is every account's currency and available balance (balance
	// less its open holds).
	Balances map[string]Balance
	// CreditsApplied and CreditsRefused list, by account, the ids applied
	// or refused whose entry time is within the last 90 days, sorted. An
	// account with none is absent.
	CreditsApplied, CreditsRefused map[string][]string
	// OpenGrants counts, by account, grants not revoked whose deadline is
	// after now. An account with none is absent.
	OpenGrants map[string]int
	// AtHoldSettlements24h counts settlements in the last 24 hours with an
	// AtHold reason and a charge above zero (§8.4: a vendor dropping usage
	// objects shows up here). Release reasons never count.
	AtHoldSettlements24h int
}

// RestoreFacts are what `carlos inference restore confirm` shows of a
// restored database (§5.1): its last settlement time (zero for none),
// every account's balance as HeartbeatFacts computes it, every applied
// credit id of all time by account, sorted (refused ids excluded, as in
// HeartbeatFacts.CreditsApplied), and the seen revision.
type RestoreFacts struct {
	LastSettlementAt time.Time
	Balances         map[string]Balance
	CreditsApplied   map[string][]string
	SeenRevision     uint64
}

// HeartbeatFacts reads the heartbeat's facts at now. It is a read and is
// not gated, so a restore-pending gateway still reports. The parts are
// separate statements, not one snapshot: the heartbeat is display only.
func (s *Store) HeartbeatFacts(ctx context.Context, now time.Time) (HeartbeatFacts, error) {
	n, ok1 := nanos(now)
	creditCut, ok2 := nanos(now.Add(-creditWindow))
	holdCut, ok3 := nanos(now.Add(-atHoldWindow))
	if !ok1 || !ok2 || !ok3 {
		return HeartbeatFacts{}, errors.New("inference store: heartbeat facts: time out of range")
	}
	f := HeartbeatFacts{OpenGrants: map[string]int{}}
	var err error
	if f.Balances, err = s.balances(ctx); err != nil {
		return HeartbeatFacts{}, fmt.Errorf("inference store: heartbeat facts: %w", err)
	}
	if f.CreditsApplied, err = s.creditIDs(ctx, `refused = '' AND applied_at >= ?`, creditCut); err != nil {
		return HeartbeatFacts{}, fmt.Errorf("inference store: heartbeat facts: %w", err)
	}
	if f.CreditsRefused, err = s.creditIDs(ctx, `refused != '' AND applied_at >= ?`, creditCut); err != nil {
		return HeartbeatFacts{}, fmt.Errorf("inference store: heartbeat facts: %w", err)
	}
	if err := s.eachRow(ctx, qOpenGrantsByAccount, []any{n}, func(rows *sql.Rows) error {
		var account string
		var c int
		if err := rows.Scan(&account, &c); err != nil {
			return err
		}
		f.OpenGrants[account] = c
		return nil
	}); err != nil {
		return HeartbeatFacts{}, fmt.Errorf("inference store: heartbeat facts: %w", err)
	}
	// Counted by reason here, through AtHold, so the at-hold set has one
	// definition.
	if err := s.eachRow(ctx, qChargedByReasonSince, []any{holdCut}, func(rows *sql.Rows) error {
		var reason string
		var c int
		if err := rows.Scan(&reason, &c); err != nil {
			return err
		}
		if AtHold(reason) {
			f.AtHoldSettlements24h += c
		}
		return nil
	}); err != nil {
		return HeartbeatFacts{}, fmt.Errorf("inference store: heartbeat facts: %w", err)
	}
	return f, nil
}

// RestoreFacts reads a database's restore evidence. It is a read and is
// not gated: it is read while the database is restore-pending, when no
// gated write can change it.
func (s *Store) RestoreFacts(ctx context.Context) (RestoreFacts, error) {
	var f RestoreFacts
	var last sql.NullInt64
	if err := s.db.QueryRowContext(ctx, qLastSettlement).Scan(&last); err != nil {
		return RestoreFacts{}, fmt.Errorf("inference store: restore facts: %w", err)
	}
	if last.Valid {
		f.LastSettlementAt = fromNanos(last.Int64)
	}
	var err error
	if f.Balances, err = s.balances(ctx); err != nil {
		return RestoreFacts{}, fmt.Errorf("inference store: restore facts: %w", err)
	}
	if f.CreditsApplied, err = s.creditIDs(ctx, `refused = ''`); err != nil {
		return RestoreFacts{}, fmt.Errorf("inference store: restore facts: %w", err)
	}
	if f.SeenRevision, err = s.SeenRevision(ctx); err != nil {
		return RestoreFacts{}, fmt.Errorf("inference store: restore facts: %w", err)
	}
	return f, nil
}

// balances is every account's Balance, as Available computes one, in one
// statement.
func (s *Store) balances(ctx context.Context) (map[string]Balance, error) {
	out := map[string]Balance{}
	err := s.eachRow(ctx, `SELECT account, currency, balance,
		(SELECT COALESCE(SUM(amount), 0) FROM holds WHERE account = accounts.account)
		FROM accounts`, nil, func(rows *sql.Rows) error {
		var account, cur string
		var bal, held int64
		if err := rows.Scan(&account, &cur, &bal, &held); err != nil {
			return err
		}
		avail, ok := sub(bal, held)
		if held < 0 || !ok {
			return fmt.Errorf("account %s available out of range", account)
		}
		out[account] = Balance{Currency: cur, Available: Micro(avail)}
		return nil
	})
	return out, err
}

// creditIDs is the credits_applied ids matching where, by account, each
// list sorted. where is one of this file's fixed strings.
func (s *Store) creditIDs(ctx context.Context, where string, args ...any) (map[string][]string, error) {
	out := map[string][]string{}
	err := s.eachRow(ctx, `SELECT account, id FROM credits_applied WHERE `+where+` ORDER BY account, id`, args,
		func(rows *sql.Rows) error {
			var account, id string
			if err := rows.Scan(&account, &id); err != nil {
				return err
			}
			out[account] = append(out[account], id)
			return nil
		})
	return out, err
}

// eachRow runs a read query on s.db and calls fn for each row.
func (s *Store) eachRow(ctx context.Context, q string, args []any, fn func(*sql.Rows) error) error {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
