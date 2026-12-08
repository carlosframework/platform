package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

// Holds and settlements (§8.3-§8.6).
//
// A hold is a request's worst case, taken in one transaction that checks,
// in §8.3's order, that the grant is unrevoked, that the account's
// available balance covers it and that the grant's remaining cap covers
// it. A settlement replaces the hold, first wins by request id: one
// transaction records the settlement, deletes the hold, debits the
// account and adds to the grant's spent. Nothing is ever charged twice and
// no hold is ever dropped without a settlement row.

// Hold is one request's hold, as OpenHold records it.
type Hold struct {
	RequestID, Account, App, Grant, Alias, Vendor, VendorModel, Currency string // Grant "" for an app key
	Amount                                                               Micro
	EstInputTokens, MaxOutputTokens                                      int64
	Price                                                                PriceSnapshot
	OpenedAt, ExpiresAt                                                  time.Time
}

// The refusal codes of OpenHold, in the order it checks them.
const (
	refusalGrantRevoked        = "grant_revoked"
	refusalInsufficientBalance = "insufficient_balance"
	refusalSpendCapReached     = "spend_cap_reached"
)

// Refusal is OpenHold declining a hold: Code is insufficient_balance,
// spend_cap_reached or grant_revoked. Remaining is the account's available
// balance (insufficient_balance) or the grant's cap less spent and held
// (spend_cap_reached), in Currency; either may be negative, since a
// settlement may overdraw (§8.3). For grant_revoked both are zero values.
// Callers match it with errors.As.
type Refusal struct {
	Code      string
	Remaining Micro
	Currency  string
}

func (r *Refusal) Error() string {
	return "inference store: hold refused: " + r.Code
}

// The settlement reasons (§8.4-§8.6). usage charges the vendor's figures;
// the AtHold reasons charge the hold; the release reasons charge 0. exit
// is the one reason Settle resolves itself, and exit_release is only ever
// its result, refused as an input: see Settle.
const (
	ReasonUsage          = "usage"
	ReasonNoUsage        = "no_usage"
	ReasonRestart        = "restart"
	ReasonSweep          = "sweep"
	ReasonMaxStream      = "max_stream"
	ReasonIdle           = "idle"
	ReasonExit           = "exit"
	ReasonVendorError    = "vendor_error"
	ReasonVendorRefused  = "vendor_refused"
	ReasonRestartRelease = "restart_release"
	ReasonSweepRelease   = "sweep_release"
	ReasonExitRelease    = "exit_release"
)

// AtHold reports whether reason charges the full hold.
func AtHold(reason string) bool {
	switch reason {
	case ReasonNoUsage, ReasonRestart, ReasonSweep, ReasonMaxStream, ReasonIdle, ReasonExit, ReasonVendorError:
		return true
	}
	return false
}

// releases reports whether reason charges nothing.
func releases(reason string) bool {
	switch reason {
	case ReasonVendorRefused, ReasonRestartRelease, ReasonSweepRelease, ReasonExitRelease:
		return true
	}
	return false
}

// Outcome is how a request ended. Usage is set with ReasonUsage and only
// then.
type Outcome struct {
	RequestID, VendorRequestID, Reason string
	Usage                              *Usage
	At                                 time.Time
}

// Settlement is one settlements row, every column. Usage holds the token
// columns (zero for every reason but usage). FirstByteAt is zero when the
// request never reached its first byte.
type Settlement struct {
	RequestID, Account, App, Grant, Alias, Vendor, VendorModel, VendorRequestID, Currency string // Grant "" for an app key
	Usage                                                                                 Usage
	EstInputTokens, MaxOutputTokens                                                       int64
	Price                                                                                 PriceSnapshot
	Hold, Charge, VendorCostUSD                                                           Micro
	Reason                                                                                string
	OpenedAt, FirstByteAt, SettledAt                                                      time.Time
}

// ErrNoHold is Settle or MarkFirstByte for a request with no open hold
// (and, for Settle, no settlement).
var ErrNoHold = errors.New("inference store: no open hold for request")

// OpenHoldRow is one open hold as recovery and the sweeper see it.
type OpenHoldRow struct {
	RequestID string
	FirstByte bool
	ExpiresAt time.Time
}

// nanos is t as stored: INTEGER Unix nanoseconds. ok is false for a time
// that does not round-trip (the zero time among them).
func nanos(t time.Time) (int64, bool) {
	n := t.UnixNano()
	return n, time.Unix(0, n).Equal(t)
}

func fromNanos(n int64) time.Time { return time.Unix(0, n).UTC() }

// checkHold refuses a malformed hold before anything is written.
func checkHold(h Hold) error {
	switch {
	case h.RequestID == "" || h.Account == "" || h.App == "" || h.Alias == "" ||
		h.Vendor == "" || h.VendorModel == "" || h.Price.Version == "" || h.Price.VendorVersion == "":
		return errors.New("inference store: open hold: an identifying field is empty")
	case !validCurrency(h.Currency):
		return errors.New("inference store: open hold: currency is not usd, eur or gbp")
	case h.Amount < 0 || h.EstInputTokens < 0 || h.MaxOutputTokens < 0:
		return errors.New("inference store: open hold: negative amount or tokens")
	}
	p := h.Price
	if p.Input < 0 || p.CachedInput < 0 || p.Output < 0 || p.VendorInput < 0 || p.VendorCachedInput < 0 || p.VendorOutput < 0 {
		return errors.New("inference store: open hold: negative price")
	}
	opened, ok1 := nanos(h.OpenedAt)
	expires, ok2 := nanos(h.ExpiresAt)
	if !ok1 || !ok2 || expires < opened {
		return errors.New("inference store: open hold: times out of range")
	}
	// Settling at the hold charges the estimate at vendor prices; if that
	// cannot be computed the hold could never settle, so refuse it now.
	if _, _, err := Charge(p, Usage{Input: h.EstInputTokens, Output: h.MaxOutputTokens}); err != nil {
		return fmt.Errorf("inference store: open hold: %w", err)
	}
	return nil
}

// OpenHold records h in one transaction, in §8.3's order: with a grant,
// the grant must be unrevoked (else grant_revoked); the account's balance
// less its open holds must be at least h.Amount (else
// insufficient_balance with that available amount; an account with no row
// is refused with 0); with a grant, its cap less spent less its open holds
// must be at least h.Amount (else spend_cap_reached with that remainder).
// A refusal is a *Refusal; nothing is written. A request id already held
// or settled, a hold in another currency than its account's, or a grant
// of another account or app is an error. It is gated: ErrRestorePending
// while the flag is set.
func (s *Store) OpenHold(ctx context.Context, h Hold) error {
	if err := checkHold(h); err != nil {
		return err
	}
	opened, _ := nanos(h.OpenedAt)
	expires, _ := nanos(h.ExpiresAt)
	return s.write(ctx, "open hold", func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM holds WHERE request_id = ?)
			+ (SELECT count(*) FROM settlements WHERE request_id = ?)`, h.RequestID, h.RequestID).Scan(&n); err != nil {
			return fmt.Errorf("inference store: open hold: %w", err)
		}
		if n != 0 {
			return errors.New("inference store: open hold: request id already held or settled")
		}
		var gcap, gspent, gheld int64
		if h.Grant != "" {
			var account, app string
			var revoked sql.NullInt64
			err := tx.QueryRowContext(ctx, `SELECT account, app, revoked_at, cap, spent,
				(SELECT COALESCE(SUM(amount), 0) FROM holds WHERE grant_id = grants.id)
				FROM grants WHERE id = ?`, h.Grant).Scan(&account, &app, &revoked, &gcap, &gspent, &gheld)
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("inference store: open hold: no such grant")
			}
			if err != nil {
				return fmt.Errorf("inference store: open hold: %w", err)
			}
			if account != h.Account || app != h.App {
				return errors.New("inference store: open hold: the grant is another app's")
			}
			if revoked.Valid {
				return &Refusal{Code: refusalGrantRevoked}
			}
		}
		var cur string
		var bal, held int64
		err := tx.QueryRowContext(ctx, `SELECT currency, balance,
			(SELECT COALESCE(SUM(amount), 0) FROM holds WHERE account = accounts.account)
			FROM accounts WHERE account = ?`, h.Account).Scan(&cur, &bal, &held)
		if errors.Is(err, sql.ErrNoRows) {
			return &Refusal{Code: refusalInsufficientBalance, Remaining: 0, Currency: h.Currency}
		}
		if err != nil {
			return fmt.Errorf("inference store: open hold: %w", err)
		}
		if cur != h.Currency {
			return fmt.Errorf("%w: open hold in %s on an account in %s", ErrCurrencyMismatch, h.Currency, cur)
		}
		available, ok := sub(bal, held)
		if !ok {
			return errors.New("inference store: open hold: available out of range")
		}
		if available < int64(h.Amount) {
			return &Refusal{Code: refusalInsufficientBalance, Remaining: Micro(available), Currency: cur}
		}
		if h.Grant != "" {
			remaining, ok := sub(gcap, gspent)
			if ok {
				remaining, ok = sub(remaining, gheld)
			}
			if !ok {
				return errors.New("inference store: open hold: grant remainder out of range")
			}
			if remaining < int64(h.Amount) {
				return &Refusal{Code: refusalSpendCapReached, Remaining: Micro(remaining), Currency: cur}
			}
		}
		var grant any
		if h.Grant != "" {
			grant = h.Grant
		}
		p := h.Price
		if _, err := tx.ExecContext(ctx, `INSERT INTO holds (request_id, account, app, grant_id, alias, vendor,
			vendor_model, currency, amount, est_input_tokens, max_output_tokens, price_version, price_input,
			price_cached_input, price_output, vendor_prices_version, vendor_input, vendor_cached_input,
			vendor_output, opened_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			h.RequestID, h.Account, h.App, grant, h.Alias, h.Vendor, h.VendorModel, h.Currency, int64(h.Amount),
			h.EstInputTokens, h.MaxOutputTokens, p.Version, int64(p.Input), int64(p.CachedInput), int64(p.Output),
			p.VendorVersion, int64(p.VendorInput), int64(p.VendorCachedInput), int64(p.VendorOutput),
			opened, expires); err != nil {
			return fmt.Errorf("inference store: open hold: %w", err)
		}
		return nil
	})
}

// sub is a - b, and false when it overflows int64.
func sub(a, b int64) (int64, bool) {
	if (b > 0 && a < math.MinInt64+b) || (b < 0 && a > math.MaxInt64+b) {
		return 0, false
	}
	return a - b, true
}

// MarkFirstByte records that requestID's vendor answered 2xx, at at,
// before any byte is relayed (plan reading 2). A hold already marked keeps
// its first time and commits nothing. No open hold is ErrNoHold. It is
// gated: ErrRestorePending while the flag is set.
func (s *Store) MarkFirstByte(ctx context.Context, requestID string, at time.Time) error {
	n, ok := nanos(at)
	if !ok {
		return errors.New("inference store: mark first byte: time out of range")
	}
	return s.writeUnlessUnchanged(ctx, "mark first byte", func(tx *sql.Tx) error {
		var fb int64
		err := tx.QueryRowContext(ctx, `SELECT first_byte FROM holds WHERE request_id = ?`, requestID).Scan(&fb)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNoHold
		case err != nil:
			return fmt.Errorf("inference store: mark first byte: %w", err)
		case fb != 0:
			return errUnchanged
		}
		if _, err := tx.ExecContext(ctx, `UPDATE holds SET first_byte = 1, first_byte_at = ? WHERE request_id = ?`,
			n, requestID); err != nil {
			return fmt.Errorf("inference store: mark first byte: %w", err)
		}
		return nil
	})
}

// checkOutcome refuses a malformed outcome before anything is written.
func checkOutcome(o Outcome) error {
	switch {
	case o.RequestID == "":
		return errors.New("inference store: settle: empty request id")
	case o.Reason == ReasonExitRelease:
		// Settle's own result for exit before the first byte, never an
		// input: submitted, it could release a hold past its first byte.
		return errors.New("inference store: settle: exit_release is derived from exit, not submitted")
	case o.Reason == ReasonUsage:
		if o.Usage == nil {
			return errors.New("inference store: settle: usage without a usage object")
		}
		u := *o.Usage
		if u.Input < 0 || u.CachedInput < 0 || u.Output < 0 || u.Reasoning < 0 {
			return errors.New("inference store: settle: negative token count")
		}
	case AtHold(o.Reason) || releases(o.Reason):
		if o.Usage != nil {
			return fmt.Errorf("inference store: settle: a usage object with reason %s", o.Reason)
		}
	default:
		return errors.New("inference store: settle: unknown reason")
	}
	if _, ok := nanos(o.At); !ok {
		return errors.New("inference store: settle: time out of range")
	}
	return nil
}

// settlementCols is every settlements column, in Settlement's scan order.
const settlementCols = `request_id, account, app, COALESCE(grant_id, ''), alias, vendor, vendor_model,
	vendor_request_id, currency, input_tokens, cached_input_tokens, output_tokens, reasoning_tokens,
	est_input_tokens, max_output_tokens, price_version, price_input, price_cached_input, price_output,
	vendor_prices_version, vendor_input, vendor_cached_input, vendor_output, hold, charge,
	vendor_cost_usd, reason, opened_at, first_byte_at, settled_at`

// readSettlement reads requestID's settlement; false when there is none.
func readSettlement(ctx context.Context, q queryer, requestID string) (Settlement, bool, error) {
	var st Settlement
	var input, cachedInput, output, vInput, vCachedInput, vOutput, hold, charge, vendorCost, opened, settled int64
	var firstByte sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT `+settlementCols+` FROM settlements WHERE request_id = ?`, requestID).Scan(
		&st.RequestID, &st.Account, &st.App, &st.Grant, &st.Alias, &st.Vendor, &st.VendorModel,
		&st.VendorRequestID, &st.Currency, &st.Usage.Input, &st.Usage.CachedInput, &st.Usage.Output,
		&st.Usage.Reasoning, &st.EstInputTokens, &st.MaxOutputTokens, &st.Price.Version, &input,
		&cachedInput, &output, &st.Price.VendorVersion, &vInput, &vCachedInput, &vOutput, &hold, &charge,
		&vendorCost, &st.Reason, &opened, &firstByte, &settled)
	if errors.Is(err, sql.ErrNoRows) {
		return Settlement{}, false, nil
	}
	if err != nil {
		return Settlement{}, false, err
	}
	st.Price.Input, st.Price.CachedInput, st.Price.Output = Micro(input), Micro(cachedInput), Micro(output)
	st.Price.VendorInput, st.Price.VendorCachedInput, st.Price.VendorOutput = Micro(vInput), Micro(vCachedInput), Micro(vOutput)
	st.Hold, st.Charge, st.VendorCostUSD = Micro(hold), Micro(charge), Micro(vendorCost)
	st.OpenedAt, st.SettledAt = fromNanos(opened), fromNanos(settled)
	if firstByte.Valid {
		st.FirstByteAt = fromNanos(firstByte.Int64)
	}
	return st, true, nil
}

// readHold reads requestID's open hold as the start of its settlement:
// every column the hold carries, nothing the outcome decides. false when
// there is none.
func readHold(ctx context.Context, tx *sql.Tx, requestID string) (Settlement, bool, error) {
	var st Settlement
	var input, cachedInput, output, vInput, vCachedInput, vOutput, amount, opened int64
	var firstByte sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT request_id, account, app, COALESCE(grant_id, ''), alias, vendor,
		vendor_model, currency, amount, est_input_tokens, max_output_tokens, price_version, price_input,
		price_cached_input, price_output, vendor_prices_version, vendor_input, vendor_cached_input,
		vendor_output, opened_at, first_byte_at
		FROM holds WHERE request_id = ?`, requestID).Scan(
		&st.RequestID, &st.Account, &st.App, &st.Grant, &st.Alias, &st.Vendor, &st.VendorModel, &st.Currency,
		&amount, &st.EstInputTokens, &st.MaxOutputTokens, &st.Price.Version, &input, &cachedInput, &output,
		&st.Price.VendorVersion, &vInput, &vCachedInput, &vOutput, &opened, &firstByte)
	if errors.Is(err, sql.ErrNoRows) {
		return Settlement{}, false, nil
	}
	if err != nil {
		return Settlement{}, false, err
	}
	st.Price.Input, st.Price.CachedInput, st.Price.Output = Micro(input), Micro(cachedInput), Micro(output)
	st.Price.VendorInput, st.Price.VendorCachedInput, st.Price.VendorOutput = Micro(vInput), Micro(vCachedInput), Micro(vOutput)
	st.Hold = Micro(amount)
	st.OpenedAt = fromNanos(opened)
	if firstByte.Valid {
		st.FirstByteAt = fromNanos(firstByte.Int64)
	}
	return st, true, nil
}

// price is st's charge and vendor cost for its reason: Charge on the
// vendor's usage for usage; for an AtHold reason, the hold, no tokens,
// and the vendor cost of the estimate at vendor prices; for a release,
// nothing. F12: usage is the vendor's figures, uncapped by the hold.
func (st *Settlement) price(u *Usage) error {
	switch {
	case st.Reason == ReasonUsage:
		charge, vendorUSD, err := Charge(st.Price, *u)
		if err != nil {
			return err
		}
		st.Usage, st.Charge, st.VendorCostUSD = *u, charge, vendorUSD
	case AtHold(st.Reason):
		_, vendorUSD, err := Charge(st.Price, Usage{Input: st.EstInputTokens, Output: st.MaxOutputTokens})
		if err != nil {
			return err
		}
		st.Usage, st.Charge, st.VendorCostUSD = Usage{}, st.Hold, vendorUSD
	default: // a release: checkOutcome admits nothing else
		st.Usage, st.Charge, st.VendorCostUSD = Usage{}, 0, 0
	}
	return nil
}

// Settle settles o.RequestID's hold, first wins, in one transaction:
//   - a settlement already recorded for the request returns (it, false,
//     nil) and changes nothing, so a sweep and a late handler cannot both
//     charge (§8.4);
//   - no hold is ErrNoHold;
//   - otherwise the charge is Charge on the vendor's usage for usage
//     (uncapped: it may exceed the hold, §8.3), the hold amount for an
//     AtHold reason (tokens recorded 0, vendor cost the estimate at vendor
//     prices), and 0 for a release; the settlement is inserted, the hold
//     deleted, the charge subtracted from the account's balance (which may
//     go below zero) and added to the grant's spent. It returns (the new
//     row, true, nil).
//
// exit, the gateway stopping its own read (Drain, or the server's lifetime
// ending), is resolved against the hold in the same transaction (F25, §8.5,
// Paul 2026-12-08): past the first byte it is exit at the hold; before it,
// exit_release at 0, the operator absorbing the vendor's prefill, since a
// client cannot trigger an exit. Deciding here, not in the gateway, keeps it
// exact against a MarkFirstByte racing the exit: nothing is relayed until
// that commits (reading 2), and once the hold is settled it cannot.
//
// A malformed outcome (an unknown reason, usage without a usage object or
// a usage object with another reason, negative tokens, a time out of
// range) is an error and writes nothing. It is gated: ErrRestorePending
// while the flag is set, replays included.
func (s *Store) Settle(ctx context.Context, o Outcome) (Settlement, bool, error) {
	if err := checkOutcome(o); err != nil {
		return Settlement{}, false, err
	}
	settledAt, _ := nanos(o.At)
	var out Settlement
	var fresh bool
	err := s.writeUnlessUnchanged(ctx, "settle", func(tx *sql.Tx) error {
		out, fresh = Settlement{}, false
		prior, ok, err := readSettlement(ctx, tx, o.RequestID)
		if err != nil {
			return fmt.Errorf("inference store: settle: %w", err)
		}
		if ok {
			out = prior
			return errUnchanged
		}
		st, ok, err := readHold(ctx, tx, o.RequestID)
		if err != nil {
			return fmt.Errorf("inference store: settle: %w", err)
		}
		if !ok {
			return ErrNoHold
		}
		st.VendorRequestID, st.Reason, st.SettledAt = o.VendorRequestID, o.Reason, fromNanos(settledAt)
		if st.Reason == ReasonExit && st.FirstByteAt.IsZero() {
			st.Reason = ReasonExitRelease
		}
		if err := st.price(o.Usage); err != nil {
			return fmt.Errorf("inference store: settle: %w", err)
		}
		if err := insertSettlement(ctx, tx, st, settledAt); err != nil {
			return fmt.Errorf("inference store: settle: %w", err)
		}
		if err := execOne(ctx, tx, `DELETE FROM holds WHERE request_id = ?`, st.RequestID); err != nil {
			return fmt.Errorf("inference store: settle: delete hold: %w", err)
		}
		if err := debit(ctx, tx, st); err != nil {
			return fmt.Errorf("inference store: settle: %w", err)
		}
		out, fresh = st, true
		return nil
	})
	if err != nil {
		return Settlement{}, false, err
	}
	return out, fresh, nil
}

func insertSettlement(ctx context.Context, tx *sql.Tx, st Settlement, settledAt int64) error {
	var grant, firstByte any
	if st.Grant != "" {
		grant = st.Grant
	}
	if !st.FirstByteAt.IsZero() {
		firstByte = st.FirstByteAt.UnixNano()
	}
	p := st.Price
	_, err := tx.ExecContext(ctx, `INSERT INTO settlements (request_id, account, app, grant_id, alias, vendor,
		vendor_model, vendor_request_id, currency, input_tokens, cached_input_tokens, output_tokens,
		reasoning_tokens, est_input_tokens, max_output_tokens, price_version, price_input,
		price_cached_input, price_output, vendor_prices_version, vendor_input, vendor_cached_input,
		vendor_output, hold, charge, vendor_cost_usd, reason, opened_at, first_byte_at, settled_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		st.RequestID, st.Account, st.App, grant, st.Alias, st.Vendor, st.VendorModel, st.VendorRequestID,
		st.Currency, st.Usage.Input, st.Usage.CachedInput, st.Usage.Output, st.Usage.Reasoning,
		st.EstInputTokens, st.MaxOutputTokens, p.Version, int64(p.Input), int64(p.CachedInput),
		int64(p.Output), p.VendorVersion, int64(p.VendorInput), int64(p.VendorCachedInput),
		int64(p.VendorOutput), int64(st.Hold), int64(st.Charge), int64(st.VendorCostUSD), st.Reason,
		st.OpenedAt.UnixNano(), firstByte, settledAt)
	return err
}

// debit subtracts st's charge from its account's balance, in the hold's
// currency, and adds it to its grant's spent. Each must touch exactly one
// row and neither may overflow.
func debit(ctx context.Context, tx *sql.Tx, st Settlement) error {
	charge := int64(st.Charge)
	var bal int64
	err := tx.QueryRowContext(ctx, `SELECT balance FROM accounts WHERE account = ? AND currency = ?`,
		st.Account, st.Currency).Scan(&bal)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("no account in the hold's currency")
	}
	if err != nil {
		return err
	}
	if _, ok := sub(bal, charge); !ok {
		return errors.New("the balance would overflow")
	}
	if err := execOne(ctx, tx, `UPDATE accounts SET balance = balance - ? WHERE account = ?`, charge, st.Account); err != nil {
		return fmt.Errorf("debit account: %w", err)
	}
	if st.Grant == "" {
		return nil
	}
	var spent int64
	if err := tx.QueryRowContext(ctx, `SELECT spent FROM grants WHERE id = ?`, st.Grant).Scan(&spent); err != nil {
		return fmt.Errorf("grant spent: %w", err)
	}
	if spent > math.MaxInt64-charge {
		return errors.New("the grant's spent would overflow")
	}
	if err := execOne(ctx, tx, `UPDATE grants SET spent = spent + ? WHERE id = ?`, charge, st.Grant); err != nil {
		return fmt.Errorf("grant spent: %w", err)
	}
	return nil
}

// execOne runs q, which must change exactly one row.
func execOne(ctx context.Context, tx *sql.Tx, q string, args ...any) error {
	res, err := tx.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%d rows changed, want 1", n)
	}
	return nil
}

// OpenHolds is every open hold, by request id. Recovery settles each
// (plan, "Readiness"): restart with a first byte, restart_release without.
func (s *Store) OpenHolds(ctx context.Context) ([]OpenHoldRow, error) {
	return s.holdRows(ctx, "open holds", `SELECT request_id, first_byte, expires_at FROM holds ORDER BY request_id`)
}

// RequestState reports, in one read, whether requestID has an open hold
// and whether it has a settlement. It is a read, so not gated. The server
// uses it to confirm Settle's ErrNoHold before it gives anything up: only
// a request with neither row has nothing left to settle.
func (s *Store) RequestState(ctx context.Context, requestID string) (held, settled bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM holds WHERE request_id = ?),
		EXISTS (SELECT 1 FROM settlements WHERE request_id = ?)`, requestID, requestID).Scan(&held, &settled)
	if err != nil {
		return false, false, fmt.Errorf("inference store: request state: %w", err)
	}
	return held, settled, nil
}

// ExpiredHolds is every open hold whose expires_at is before now, by
// request id: a hold at exactly expires_at has not expired.
func (s *Store) ExpiredHolds(ctx context.Context, now time.Time) ([]OpenHoldRow, error) {
	n, ok := nanos(now)
	if !ok {
		return nil, errors.New("inference store: expired holds: time out of range")
	}
	return s.holdRows(ctx, "expired holds",
		`SELECT request_id, first_byte, expires_at FROM holds WHERE expires_at < ? ORDER BY request_id`, n)
}

func (s *Store) holdRows(ctx context.Context, op, q string, args ...any) ([]OpenHoldRow, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("inference store: %s: %w", op, err)
	}
	defer rows.Close()
	var out []OpenHoldRow
	for rows.Next() {
		var r OpenHoldRow
		var fb, exp int64
		if err := rows.Scan(&r.RequestID, &fb, &exp); err != nil {
			return nil, fmt.Errorf("inference store: %s: %w", op, err)
		}
		r.FirstByte, r.ExpiresAt = fb != 0, fromNanos(exp)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("inference store: %s: %w", op, err)
	}
	return out, nil
}
