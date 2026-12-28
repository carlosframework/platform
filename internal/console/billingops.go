package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// Billing operations (plans 6b, Invariants 1, 7, 8 and 9; Call 17).
//
// A subscription change is a billing_operations row holding one prepared
// request: the adapter's exact bytes and idempotency key, persisted before
// the first send and never edited. Finality comes from the provider, as an
// idempotent result or a positive read; never from elapsed time or a
// negative read. The only resend is the stored bytes under the same key,
// preceded by a read, and only while recoveryEligible says so.

// The states of an operation.
const (
	opSending    = "sending"    // written before the first send; seen under the hold only after a crash
	opUnresolved = "unresolved" // sent, no definite outcome yet
	opPending    = "pending"    // the provider holds the change as a pending update until it is paid
	opApplied    = "applied"    // the provider shows the target
	opFailed     = "failed"     // a definite refusal or decline; nothing applied
	opAbandoned  = "abandoned"  // a pending update expired, or an operator found it never executed
)

// opOutstanding is the one predicate deciding "outstanding" (Invariant 7):
// the partial unique index, admission, change refusal, revocation and the
// retirement gate all use it.
func opOutstanding(state string) bool {
	return state == opSending || state == opUnresolved || state == opPending
}

// opTerminal is an operation nothing more will happen to.
func opTerminal(state string) bool {
	return state == opApplied || state == opFailed || state == opAbandoned
}

// The kinds of operation.
const (
	opPack    = "pack"    // a pack quantity change (a charged raise or a free reduction)
	opPlan    = "plan"    // a plan upgrade
	opSeat    = "seat"    // a charged seat for one join; none since #1033, but an earlier one may still settle
	opRestore = "restore" // a free raise back to the period's paid quantity
	opRenewal = "renewal" // stop or resume renewal
	opBoxes   = "boxes"   // a charged raise of paid box places
)

// opTarget is what a read must show for the operation to have applied:
// each named price at its quantity (0: the item is gone), and, for a
// renewal operation, the cancel-at-period-end flag.
type opTarget struct {
	Quantities        map[string]int64 `json:"quantities,omitempty"`
	Renewal           bool             `json:"renewal,omitempty"`
	CancelAtPeriodEnd bool             `json:"cancel_at_period_end,omitempty"`
}

// targetMet is positive evidence: the read shows every part of the target.
// An empty target is never met.
func targetMet(t opTarget, sub *billing.Subscription) bool {
	if sub == nil || (len(t.Quantities) == 0 && !t.Renewal) {
		return false
	}
	for price, want := range t.Quantities {
		var have int64
		for _, it := range sub.Items {
			if it.PriceID == price {
				have += it.Quantity
			}
		}
		if have != want {
			return false
		}
	}
	if t.Renewal && sub.CancelAtPeriodEnd != t.CancelAtPeriodEnd {
		return false
	}
	return true
}

// billingOp is one operation. Prepared is exact and never edited. PeriodEnd
// is the subscription's period end when the request was prepared.
// FirstSentAt is provider time stamped immediately before the first send
// and written once; LastSentAt moves with each resend. AppliedPeriodEnd is
// the period end of the response or read that proved the target, which
// says whether a restore applied in its own period (Risk R1).
type billingOp struct {
	ID, Subscription, Kind             string
	AccountID                          int64
	PeriodEnd                          time.Time
	Target                             opTarget
	Prepared                           billing.Prepared
	InviteToken                        string // opSeat or opRestore for one join
	AuthorisedBy                       string // the invite token whose seat authorisation an opSeat consumes
	State                              string
	Indeterminate                      bool
	FirstSentAt, LastSentAt, SettledAt time.Time
	AppliedPeriodEnd                   time.Time
	CreatedAt                          time.Time
	// StartQuantity is the changed item's quantity before the change,
	// recorded when the request is prepared (knownStart(0) for a new item);
	// nil is unknown (startUnknown in the store, as for every operation
	// written before the column existed). A charge explains a quantity above
	// a renewal's baseline only with a recorded start at or below that
	// baseline (Risk R1); an unknown start never does, and sendOpLocked
	// refuses a quantity change without one (errStartUnknown).
	StartQuantity *int64
}

// startUnknown is the stored start_quantity of an operation whose start was
// never recorded: the column's default, never a real quantity.
const startUnknown = -1

// knownStart is a recorded start quantity.
func knownStart(q int64) *int64 { return &q }

// errStartUnknown refuses a quantity change prepared without the quantity it
// starts from.
var errStartUnknown = errors.New("billing: a quantity change must record the quantity it starts from")

// resendUntil is the end of the operation's resend window in provider time:
// the key lifetime from the first send, cut off before the period end.
func (op billingOp) resendUntil() time.Time {
	until := op.FirstSentAt.Add(resendLifetime)
	if !op.PeriodEnd.IsZero() && op.PeriodEnd.Add(-periodMargin).Before(until) {
		until = op.PeriodEnd.Add(-periodMargin)
	}
	return until
}

// ErrOpOutstanding refuses a second operation while one is outstanding on
// the subscription.
var ErrOpOutstanding = errors.New("billing: an operation is outstanding on the subscription")

const billingOpColumns = `id, account_id, subscription, kind, period_end, target, prepared, invite_token, authorised_by,
 state, indeterminate, first_sent_at, last_sent_at, settled_at, applied_period_end, created_at, start_quantity`

func scanBillingOp(sc interface{ Scan(...any) error }) (*billingOp, error) {
	var op billingOp
	var target, prepared []byte
	var periodEnd, firstSent, lastSent, settled, applied, created, start int64
	var indeterminate int
	if err := sc.Scan(&op.ID, &op.AccountID, &op.Subscription, &op.Kind, &periodEnd, &target, &prepared, &op.InviteToken, &op.AuthorisedBy,
		&op.State, &indeterminate, &firstSent, &lastSent, &settled, &applied, &created, &start); err != nil {
		return nil, err
	}
	if start != startUnknown {
		op.StartQuantity = knownStart(start)
	}
	if err := json.Unmarshal(target, &op.Target); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(prepared, &op.Prepared); err != nil {
		return nil, err
	}
	op.Indeterminate = indeterminate != 0
	op.PeriodEnd, op.FirstSentAt, op.LastSentAt = timeOrZero(periodEnd), timeOrZero(firstSent), timeOrZero(lastSent)
	op.SettledAt, op.AppliedPeriodEnd, op.CreatedAt = timeOrZero(settled), timeOrZero(applied), timeOrZero(created)
	return &op, nil
}

func (s *Store) billingOpWhere(where string, args ...any) (*billingOp, error) {
	op, err := scanBillingOp(s.db.QueryRow(`SELECT `+billingOpColumns+` FROM billing_operations WHERE `+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return op, err
}

func (s *Store) billingOpsWhere(where string, args ...any) ([]billingOp, error) {
	rows, err := s.db.Query(`SELECT `+billingOpColumns+` FROM billing_operations WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []billingOp
	for rows.Next() {
		op, err := scanBillingOp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *op)
	}
	return out, rows.Err()
}

// BeginBillingOp writes the operation in state sending, with its prepared
// request and its first-send stamp, before anything is sent. It refuses
// with ErrOpOutstanding while an outstanding operation holds the
// subscription (the partial unique index is the backstop). A restore also
// writes its verification obligation (Risk R1) in the same transaction.
func (s *Store) BeginBillingOp(op billingOp) error {
	if op.ID == "" || op.Subscription == "" || op.Prepared.Key == "" {
		return errors.New("billing: an operation needs an id, a subscription and a prepared request")
	}
	if op.State == "" {
		op.State = opSending
	}
	target, err := json.Marshal(op.Target)
	if err != nil {
		return err
	}
	prepared, err := json.Marshal(op.Prepared)
	if err != nil {
		return err
	}
	start := int64(startUnknown)
	if op.StartQuantity != nil {
		start = *op.StartQuantity
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM billing_operations WHERE subscription = ? AND state IN (?, ?, ?)`,
		op.Subscription, opSending, opUnresolved, opPending).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrOpOutstanding
	}
	if _, err := tx.Exec(`INSERT INTO billing_operations (`+billingOpColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		op.ID, op.AccountID, op.Subscription, op.Kind, unixOrZero(op.PeriodEnd), target, prepared, op.InviteToken, op.AuthorisedBy,
		op.State, boolInt(op.Indeterminate), unixOrZero(op.FirstSentAt), unixOrZero(op.LastSentAt), unixOrZero(op.SettledAt),
		unixOrZero(op.AppliedPeriodEnd), unixOrZero(op.CreatedAt), start); err != nil {
		return err
	}
	if op.Kind == opRestore {
		if len(op.Target.Quantities) != 1 {
			return errors.New("billing: a restore targets exactly one price")
		}
		for price, q := range op.Target.Quantities {
			if _, err := tx.Exec(`INSERT INTO billing_restore_checks (op_id, account_id, subscription, period_end, price, target, state, created_at)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, op.ID, op.AccountID, op.Subscription, unixOrZero(op.PeriodEnd), price, q, restoreOpen, unixOrZero(op.CreatedAt)); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// BillingOp is one operation, nil when there is none with that id.
func (s *Store) BillingOp(id string) (*billingOp, error) { return s.billingOpWhere(`id = ?`, id) }

// OutstandingOp is the subscription's outstanding operation (sending,
// unresolved or pending), nil when it has none.
func (s *Store) OutstandingOp(subscription string) (*billingOp, error) {
	return s.billingOpWhere(`subscription = ? AND state IN (?, ?, ?)`, subscription, opSending, opUnresolved, opPending)
}

// OutstandingBillingOps pages every outstanding operation by id after
// afterID: the pass's observation list.
func (s *Store) OutstandingBillingOps(afterID string, limit int) ([]billingOp, error) {
	return s.billingOpsWhere(`state IN (?, ?, ?) AND id > ? ORDER BY id LIMIT ?`, opSending, opUnresolved, opPending, afterID, limit)
}

// LatestOpForInvite is the newest operation made for the invite, nil when
// none was.
func (s *Store) LatestOpForInvite(token string) (*billingOp, error) {
	if token == "" {
		return nil, nil
	}
	return s.billingOpWhere(`invite_token = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`, token)
}

// AppliedOpsSince is every applied operation of the subscription first sent
// at or after since (provider time): what explains a quantity above a
// renewal's baseline.
func (s *Store) AppliedOpsSince(subscription string, since time.Time) ([]billingOp, error) {
	return s.billingOpsWhere(`subscription = ? AND state = ? AND first_sent_at >= ? ORDER BY first_sent_at, id`, subscription, opApplied, since.Unix())
}

// MarkOpApplied is the only route to applied. provedPeriodEnd is the period
// end of the response or read that showed the target. In one transaction it
// records the state, consumes the seat authorisation the operation carried
// (Invariant 2) and, when the proof is from the operation's own period,
// clears its restore obligation. An operation already terminal is left as it
// is, so reordered deliveries settle once.
func (s *Store) MarkOpApplied(opID string, provedPeriodEnd, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var authorisedBy string
	err = tx.QueryRow(`UPDATE billing_operations SET state = ?, indeterminate = 0, settled_at = ?, applied_period_end = ?
 WHERE id = ? AND state IN (?, ?, ?) RETURNING authorised_by`, opApplied, now.Unix(), unixOrZero(provedPeriodEnd), opID, opSending, opUnresolved, opPending).Scan(&authorisedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if authorisedBy != "" {
		if err := consumeSeatAuthorisationTx(tx, authorisedBy, now); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE billing_restore_checks SET state = ?, checked_at = ? WHERE op_id = ? AND state = ? AND period_end = ?`,
		restoreClear, now.Unix(), opID, restoreOpen, unixOrZero(provedPeriodEnd)); err != nil {
		return err
	}
	return tx.Commit()
}

// consumeSeatAuthorisationTx spends the invite's seat authorisation in the
// transaction that records the charge it authorised applied (Invariant 2:
// single use, atomic with applied). No operation has carried one since
// per-member plans went (#1033); an operation recorded before then may
// still settle after it. An invite since revoked has nothing left to spend.
func consumeSeatAuthorisationTx(tx *sql.Tx, token string, now time.Time) error {
	_, err := tx.Exec(`UPDATE invites SET seat_consumed_at = ? WHERE token = ? AND seat_plan != '' AND seat_consumed_at = 0`, now.Unix(), token)
	return err
}

// PutBillingOpState moves an outstanding operation to state (never applied:
// that is MarkOpApplied), recording whether the outcome is indeterminate
// and, for a terminal state, when it settled. A terminal operation is left
// as it is.
func (s *Store) PutBillingOpState(opID, state string, indeterminate bool, now time.Time) error {
	if state == opApplied {
		return errors.New("billing: applied is recorded only by MarkOpApplied")
	}
	settled := int64(0)
	if opTerminal(state) {
		settled = now.Unix()
	}
	_, err := s.db.Exec(`UPDATE billing_operations SET state = ?, indeterminate = ?, settled_at = ? WHERE id = ? AND state IN (?, ?, ?)`,
		state, boolInt(indeterminate), settled, opID, opSending, opUnresolved, opPending)
	return err
}

// AdoptOrphanedSending turns a sending row into unresolved: a sending row
// seen under the hold outlived the handler that wrote it (a crash), and is
// treated exactly as unresolved (Invariant 9).
func (s *Store) AdoptOrphanedSending(opID string, now time.Time) error {
	_ = now
	_, err := s.db.Exec(`UPDATE billing_operations SET state = ? WHERE id = ? AND state = ?`, opUnresolved, opID, opSending)
	return err
}

// NoteOpSent records a resend's provider time. FirstSentAt is never touched.
func (s *Store) NoteOpSent(opID string, providerNow time.Time) error {
	_, err := s.db.Exec(`UPDATE billing_operations SET last_sent_at = ? WHERE id = ?`, providerNow.Unix(), opID)
	return err
}

// quantityPlan splits a raise from current to target into a free restore
// (up to paidHighest, the period's highest paid quantity, Invariant 2) and a
// charged step beyond it. A reduction or no change plans nothing.
func quantityPlan(current, target, paidHighest int64) (restoreTo, chargeTo int64) {
	if target <= current {
		return 0, 0
	}
	if paidHighest > current {
		restoreTo = min(target, paidHighest)
	}
	if target > max(current, paidHighest) {
		chargeTo = target
	}
	return restoreTo, chargeTo
}

// resendState is what recoveryEligible looks at, for an operation, a
// customer create, a Checkout create or an expiry alike. FirstSent and
// ResendUntil are provider times; ResendUntil is the request's own cap
// (an operation's period margin, an intent's expiry), zero for none.
type resendState struct {
	State          string
	Indeterminate  bool
	FirstSent      time.Time
	ResendUntil    time.Time
	ContextCurrent bool // the invite is still pending, the period and subscription unchanged, the intent not expired
	Restore        bool
	PeriodEnd      time.Time
}

// The reasons recoveryEligible refuses.
const (
	ineligibleState         = "state"         // already settled or pending
	ineligibleIndeterminate = "indeterminate" // a cached 5xx: a resend replays it (fact 5)
	ineligibleClock         = "clock"         // no provider time
	ineligibleWindow        = "window"        // past the key lifetime or the request's own cap
	ineligibleMargin        = "margin"        // a restore inside the renewal margin
	ineligibleContext       = "context"       // the request's context has gone stale
)

// recoveryEligible is the one decision to resend (Invariant 8). All times
// are provider time. It is true only when the state is sending or
// unresolved, the outcome is not indeterminate, providerNow is inside both
// the key lifetime from the first send and the request's own cap, a
// restore keeps Invariant 4's margin, and the request's context is current.
func recoveryEligible(r resendState, providerNow time.Time) (bool, string) {
	if r.State != opSending && r.State != opUnresolved {
		return false, ineligibleState
	}
	if r.Indeterminate {
		return false, ineligibleIndeterminate
	}
	if providerNow.IsZero() {
		return false, ineligibleClock
	}
	if r.FirstSent.IsZero() || !providerNow.Before(r.FirstSent.Add(resendLifetime)) {
		return false, ineligibleWindow
	}
	if !r.ResendUntil.IsZero() && !providerNow.Before(r.ResendUntil) {
		return false, ineligibleWindow
	}
	if r.Restore && r.PeriodEnd.Sub(providerNow) <= restoreMargin {
		return false, ineligibleMargin
	}
	if !r.ContextCurrent {
		return false, ineligibleContext
	}
	return true, ""
}

// permanentlyIneligible is a refusal that no later moment undoes: the pass
// escalates exactly these (Invariant 8).
func permanentlyIneligible(reason string) bool {
	return reason == ineligibleIndeterminate || reason == ineligibleWindow || reason == ineligibleMargin
}

// opOutcome is what a send or a recovery recorded: the operation's new
// state, whether it is indeterminate, and whether the provider replayed a
// stored answer.
type opOutcome struct {
	State         string
	Indeterminate bool
	Replayed      bool
}

// retryableSend is an unknown delivery: no response, 409 in flight or 429
// (facts 2 to 4).
func retryableSend(err error) bool {
	return errors.Is(err, billing.ErrNoResponse) || errors.Is(err, billing.ErrInFlight) || errors.Is(err, billing.ErrNotExecuted)
}

// resendStateOf is the operation's resend state against a read of its
// subscription (nil when none was possible).
func (s *Server) resendStateOf(op *billingOp, sub *billing.Subscription, now time.Time) resendState {
	r := resendState{State: op.State, Indeterminate: op.Indeterminate, FirstSent: op.FirstSentAt, ResendUntil: op.resendUntil(),
		Restore: op.Kind == opRestore, PeriodEnd: op.PeriodEnd, ContextCurrent: true}
	if sub != nil && (!sub.Live || !sub.PeriodEnd.Equal(op.PeriodEnd)) {
		r.ContextCurrent = false
	}
	if op.InviteToken != "" {
		if _, pending := s.store.PendingInviteAddress(op.InviteToken, now); !pending {
			r.ContextCurrent = false
		}
	}
	return r
}

// settleFromRead records what a read of the subscription proves: the target
// visible is applied, a pending update is pending. Anything else proves
// nothing and records nothing.
func (s *Server) settleFromRead(op *billingOp, sub *billing.Subscription, now time.Time) (opOutcome, bool, error) {
	switch {
	case targetMet(op.Target, sub):
		if err := s.store.MarkOpApplied(op.ID, sub.PeriodEnd, now); err != nil {
			return opOutcome{}, false, err
		}
		op.State, op.AppliedPeriodEnd = opApplied, sub.PeriodEnd
		return opOutcome{State: opApplied}, true, nil
	case sub.PendingUpdate:
		if op.State != opPending {
			if err := s.store.PutBillingOpState(op.ID, opPending, false, now); err != nil {
				return opOutcome{}, false, err
			}
		}
		op.State = opPending
		return opOutcome{State: opPending}, true, nil
	}
	return opOutcome{}, false, nil
}

// recordSendOutcome records a send's answer (Call 17): success at the
// target is applied; success with a pending update is pending; a decline or
// refusal is failed; a cached 5xx is unresolved and indeterminate; an
// unknown delivery is unresolved; a reused key is a programming error,
// logged and left unresolved. An error outside every class (a crash) is
// returned at once with nothing recorded, so the row stays as it was.
func (s *Server) recordSendOutcome(op *billingOp, res billing.Result, err error, now time.Time) (opOutcome, *billing.Subscription, error) {
	put := func(state string, indeterminate bool) (opOutcome, *billing.Subscription, error) {
		if err := s.store.PutBillingOpState(op.ID, state, indeterminate, now); err != nil {
			return opOutcome{}, nil, err
		}
		op.State, op.Indeterminate = state, indeterminate
		return opOutcome{State: state, Indeterminate: indeterminate, Replayed: res.Replayed}, res.Subscription, nil
	}
	switch {
	case err == nil:
		sub := res.Subscription
		if sub != nil {
			out, settled, err := s.settleFromRead(op, sub, now)
			if err != nil {
				return opOutcome{}, nil, err
			}
			if settled {
				out.Replayed = res.Replayed
				return out, sub, nil
			}
		}
		log.Printf("console: billing: operation %s: a definite answer shows neither the target nor a pending update; left unresolved", op.ID)
		return put(opUnresolved, false)
	case errors.Is(err, billing.ErrPaymentFailed), errors.Is(err, billing.ErrRefused):
		return put(opFailed, false)
	case errors.Is(err, billing.ErrIndeterminate):
		return put(opUnresolved, true)
	case errors.Is(err, billing.ErrIdempotencyMismatch):
		log.Printf("console: billing: operation %s: %v (a programming error; left unresolved)", op.ID, err)
		return put(opUnresolved, false)
	case retryableSend(err):
		return put(opUnresolved, false)
	}
	return opOutcome{}, nil, err
}

// sendOpLocked writes the operation (sending, with its prepared request and
// FirstSentAt from the request's provider time) and sends it through
// sendPreparedLocked. While billing is not ready nothing is written or sent
// (errBillingNotReady). An unknown
// delivery is retried up to handlerRetries times, each after a backoff and a
// read of the subscription, which settles on positive evidence; the same
// bytes are resent only while recoveryEligible. The outcome is recorded as
// recordSendOutcome says. With no provider time nothing is written or sent
// and the request is refused with change.clock. A restore inside
// restoreMargin of the period end (Invariant 4) is refused the same way
// with errRestoreNearRenewal: the handlers check it first, and this is the
// backstop. A quantity change with no recorded start quantity is refused
// with errStartUnknown before anything else (Risk R1's evidence needs it);
// sendOpLocked is the only writer of an operation
// (TestBeginBillingOpOnlyFromSend), so no caller can skip that.
func (s *Server) sendOpLocked(h billingHold, ctx context.Context, op billingOp, now time.Time) (opOutcome, *billing.Subscription, error) {
	if err := s.requireBillingReady(); err != nil {
		return opOutcome{}, nil, err // before the row: nothing stored that cannot be sent
	}
	if len(op.Target.Quantities) > 0 && op.StartQuantity == nil {
		return opOutcome{}, nil, errStartUnknown
	}
	cfg := s.billing.cfg
	pnow, err := s.providerNow(ctx)
	if err != nil {
		return opOutcome{}, nil, errNoProviderTimeRefusal
	}
	if op.Kind == opRestore && op.PeriodEnd.Sub(pnow) <= restoreMargin {
		return opOutcome{}, nil, errRestoreNearRenewal
	}
	op.FirstSentAt, op.LastSentAt, op.State, op.Indeterminate, op.CreatedAt = pnow, pnow, opSending, false, now
	if err := s.store.BeginBillingOp(op); err != nil {
		return opOutcome{}, nil, err
	}
	for attempt := 0; ; attempt++ {
		res, err := s.sendPreparedLocked(h, ctx, op.Prepared)
		if !retryableSend(err) || attempt == handlerRetries {
			return s.recordSendOutcome(&op, res, err, now)
		}
		// Delivery unknown: wait, read, settle on what the read shows, and
		// otherwise resend the same bytes while that is allowed.
		s.waitBackoff(ctx, handlerBackoff(attempt+1))
		sub, err := cfg.Provider.Subscription(ctx, op.Subscription)
		if err != nil {
			log.Printf("console: billing: operation %s: read after an unknown delivery failed: %v; left unresolved", op.ID, err)
			return s.recordSendOutcome(&op, billing.Result{}, billing.ErrNoResponse, now)
		}
		if out, settled, err := s.settleFromRead(&op, sub, now); err != nil || settled {
			return out, sub, err
		}
		pnow, err := s.providerNow(ctx)
		if err != nil {
			return s.recordSendOutcome(&op, billing.Result{}, billing.ErrNoResponse, now)
		}
		if ok, reason := recoveryEligible(s.resendStateOf(&op, sub, now), pnow); !ok {
			log.Printf("console: billing: operation %s: not resent (%s); left unresolved", op.ID, reason)
			return s.recordSendOutcome(&op, billing.Result{}, billing.ErrNoResponse, now)
		}
		if err := s.store.NoteOpSent(op.ID, pnow); err != nil {
			return opOutcome{}, nil, err
		}
	}
}

// finishOpLocked is a user's request finishing an operation left sending or
// unresolved: an orphaned sending row is adopted as unresolved, the
// subscription is read and applied, the read settles on positive evidence,
// and otherwise the same bytes are sent once more while recoveryEligible
// and billing is ready (errBillingNotReady, with nothing sent, when not).
// It runs only inside an owner's or invitee's request (Invariant 5).
func (s *Server) finishOpLocked(h billingHold, ctx context.Context, acct *Account, op *billingOp, now time.Time) (opOutcome, error) {
	if op.State != opSending && op.State != opUnresolved {
		return opOutcome{State: op.State, Indeterminate: op.Indeterminate}, nil
	}
	cfg := s.billing.cfg
	if op.State == opSending {
		if err := s.store.AdoptOrphanedSending(op.ID, now); err != nil {
			return opOutcome{}, err
		}
		op.State = opUnresolved
	}
	sub, err := cfg.Provider.Subscription(ctx, op.Subscription)
	if errors.Is(err, billing.ErrNotFound) {
		if err := s.restoreStallsForMissingLocked(h, ctx, op.Subscription, now); err != nil {
			return opOutcome{}, err
		}
		return opOutcome{State: opUnresolved, Indeterminate: op.Indeterminate}, s.subscriptionMissing(ctx, op.Subscription, now)
	}
	if err != nil {
		return opOutcome{}, fmt.Errorf("billing: reading subscription %s: %w", op.Subscription, err)
	}
	prev, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return opOutcome{}, err
	}
	box, err := s.store.BoxBilling(ctx, acct.ID)
	if err != nil {
		return opOutcome{}, err
	}
	if prev != nil && prev.Customer == sub.Customer && (prev.Subscription == sub.ID || (box != nil && box.Subscription == sub.ID)) {
		if _, err := s.applyReadLocked(h, ctx, acct, prev, sub, now); err != nil {
			return opOutcome{}, err
		}
	}
	if err := s.settleOpsLocked(h, acct, sub, now); err != nil {
		return opOutcome{}, err
	}
	if err := s.restoreCheckLocked(h, ctx, acct, sub, now); err != nil {
		return opOutcome{}, err
	}
	cur, err := s.store.BillingOp(op.ID)
	if err != nil || cur == nil {
		return opOutcome{}, fmt.Errorf("billing: operation %s vanished: %w", op.ID, err)
	}
	*op = *cur
	// A charge for boxes is never sent again after the request that made it:
	// only the owner's own confirmation charges, so it settles by reads.
	if op.State != opUnresolved || op.Kind == opBoxes {
		return opOutcome{State: op.State, Indeterminate: op.Indeterminate}, nil
	}
	pnow, err := s.providerNow(ctx)
	if err != nil {
		log.Printf("console: billing: operation %s: no provider time; not resent", op.ID)
		return opOutcome{State: opUnresolved, Indeterminate: op.Indeterminate}, nil
	}
	if ok, reason := recoveryEligible(s.resendStateOf(op, sub, now), pnow); !ok {
		log.Printf("console: billing: operation %s: not resent (%s)", op.ID, reason)
		return opOutcome{State: opUnresolved, Indeterminate: op.Indeterminate}, nil
	}
	if err := s.requireBillingReady(); err != nil {
		return opOutcome{State: opUnresolved, Indeterminate: op.Indeterminate}, err
	}
	if err := s.store.NoteOpSent(op.ID, pnow); err != nil {
		return opOutcome{}, err
	}
	res, err := s.sendPreparedLocked(h, ctx, op.Prepared)
	out, _, err := s.recordSendOutcome(op, res, err, now)
	return out, err
}

// settleOpsLocked records what a fresh read of the subscription proves
// about its outstanding operation, using positive evidence only: an
// orphaned sending row is adopted as unresolved first; the target visible is
// applied; a pending update is pending; a pending operation whose pending
// update is gone with the target unmet is abandoned (fact 8). A negative
// read never abandons an unresolved operation.
func (s *Server) settleOpsLocked(h billingHold, acct *Account, sub *billing.Subscription, now time.Time) error {
	_, _ = h, acct
	op, err := s.store.OutstandingOp(sub.ID)
	if err != nil || op == nil {
		return err
	}
	if op.State == opSending {
		if err := s.store.AdoptOrphanedSending(op.ID, now); err != nil {
			return err
		}
		op.State = opUnresolved
		log.Printf("console: billing: operation %s was left sending by an earlier process; treated as unresolved", op.ID)
	}
	if _, settled, err := s.settleFromRead(op, sub, now); err != nil || settled {
		return err
	}
	if op.State == opPending {
		return s.store.PutBillingOpState(op.ID, opAbandoned, false, now)
	}
	return nil
}

// outcomeCopy is the billingCopy key a request's flash shows for an outcome.
func outcomeCopy(out opOutcome) (kind, key string) {
	switch out.State {
	case opApplied:
		return "ok", "change.done"
	case opPending:
		return "err", "change.pending"
	case opFailed:
		return "err", "change.declined"
	}
	return "err", "change.uncertain"
}

// confirmBillingLocked is Confirm now under the hold: the Checkout work
// first (a customer create or a session create left without an answer,
// confirmCheckoutLocked), then an operation left sending or unresolved on the
// account's subscription is finished (finishOpLocked), then the subscription
// is refreshed. It answers the flash's kind and copy key, "" for none.
func (s *Server) confirmBillingLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (kind, key string, err error) {
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return "", "", err
	}
	if kind, key, err = s.confirmCheckoutLocked(h, ctx, acct, b, now); err != nil {
		return kind, key, err
	}
	// The Checkout work may have bound a customer or synced a subscription.
	if b, err = s.store.BillingAccount(acct.ID); err != nil || b == nil || b.Subscription == "" {
		return kind, key, err
	}
	op, err := s.store.OutstandingOp(b.Subscription)
	if err != nil {
		return "", "", err
	}
	if op != nil && (op.State == opSending || op.State == opUnresolved) {
		out, err := s.finishOpLocked(h, ctx, acct, op, now)
		if err != nil {
			return "", "", err
		}
		kind, key = outcomeCopy(out)
	}
	if _, _, err := s.refreshLocked(h, ctx, acct, now); err != nil {
		return kind, key, err
	}
	return kind, key, nil
}

// handleBillingConfirm is POST /a/{sqid}/billing/confirm: an owner's
// Confirm now (Call 17). Billing off answers 404; an owner with CSRF gets
// the account's outstanding work finished under the hold, then a redirect
// to the billing page with what happened.
func (s *Server) handleBillingConfirm(w http.ResponseWriter, r *http.Request) {
	_, raw, acct, ok := s.billingOwner(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	back := "/a/" + url.PathEscape(acct.Sqid) + "/billing"
	if !s.billing.ready.Load() {
		s.setFlash(w, "err", billingCopy["change.failed"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	ctx := s.billingClock(r.Context())
	now := time.Now()
	h, release, err := s.holdBilling(acct)
	if err != nil {
		s.holdRefused(w, r, acct, err)
		return
	}
	kind, key, err := s.confirmBillingLocked(h, ctx, acct, now)
	release()
	if err != nil {
		log.Printf("console: billing confirm %s: %v", acct.Sqid, err)
		if key == "" {
			kind, key = "err", "change.failed"
		}
	}
	if key != "" {
		s.setFlash(w, kind, billingCopy[key])
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
