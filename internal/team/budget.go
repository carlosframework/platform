package team

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ledgerSum totals the reservations matching where: open rows at their
// reserved maximum, settled rows at their settled usage, released rows at
// nothing. Charged is the sum both limits are checked against.
func ledgerSum(ctx context.Context, tx *sql.Tx, where string, args ...any) (LedgerSummary, error) {
	rows, err := tx.QueryContext(ctx, `SELECT state, r_calls, r_input, r_output, r_cost, s_calls, s_input, s_output, s_cost FROM reservations WHERE `+where, args...)
	if err != nil {
		return LedgerSummary{}, fail(CodeInvalid, "ledger: %v", err)
	}
	defer rows.Close()
	var sum LedgerSummary
	for rows.Next() {
		var state string
		var r, st Usage
		if err := rows.Scan(&state, &r.Calls, &r.InputTokens, &r.OutputTokens, &r.CostMicros, &st.Calls, &st.InputTokens, &st.OutputTokens, &st.CostMicros); err != nil {
			return sum, fail(CodeInvalid, "ledger: %v", err)
		}
		switch ReservationState(state) {
		case ReservationOpen:
			if sum.Reserved, err = sum.Reserved.add(r); err != nil {
				return sum, err
			}
		case ReservationSettled, ReservationSettledAudited:
			if sum.Spent, err = sum.Spent.add(st); err != nil {
				return sum, err
			}
		case ReservationReleased:
		default:
			return sum, fail(CodeUnknownKind, "reservation state %q", state)
		}
	}
	if err := rows.Err(); err != nil {
		return sum, fail(CodeInvalid, "ledger: %v", err)
	}
	sum.Charged, err = sum.Reserved.add(sum.Spent)
	return sum, err
}

// checkBudget verifies that adding want keeps the job, each ancestor and
// the account within their limits. Every job in the chain is checked
// against its own policy; the account uses its fixed policy.
func checkBudget(ctx context.Context, tx *sql.Tx, j jobRow, want Usage) error {
	chain := []jobRow{j}
	for cur := j; cur.Parent != 0; {
		p, err := loadJob(ctx, tx, Scope{Account: cur.Account, Job: cur.Parent})
		if err != nil {
			return err
		}
		chain = append(chain, p)
		cur = p
	}
	for _, c := range chain {
		sum, err := ledgerSum(ctx, tx, `job_id IN (SELECT id FROM jobs WHERE id=? OR parent=?)`, int64(c.ID), int64(c.ID))
		if err != nil {
			return err
		}
		total, err := sum.Charged.add(want)
		if err != nil {
			return err
		}
		if !total.within(c.Policy.Job) {
			return fail(CodeBudget, "job %d: charged %+v plus %+v exceeds %+v", c.ID, sum.Charged, want, c.Policy.Job)
		}
	}
	sum, err := ledgerSum(ctx, tx, `account=?`, string(j.Account))
	if err != nil {
		return err
	}
	total, err := sum.Charged.add(want)
	if err != nil {
		return err
	}
	account, err := accountPolicy(ctx, tx, j.Account)
	if err != nil {
		return err
	}
	if !total.within(account.Account) {
		return fail(CodeBudget, "account %s: charged %+v plus %+v exceeds %+v", j.Account, sum.Charged, want, account.Account)
	}
	return nil
}

// reserve prices and records a reservation for an action inside tx, after
// the per-reservation, job chain and account checks. Nothing is written
// when any check fails.
func reserve(ctx context.Context, tx *sql.Tx, j jobRow, step StepID, attempt AttemptID, op Operation, want Usage, now time.Time) (ReservationID, Usage, error) {
	if err := want.validate(); err != nil {
		return 0, want, err
	}
	account, err := accountPolicy(ctx, tx, j.Account)
	if err != nil {
		return 0, want, err
	}
	priced, err := account.price(op, want)
	if err != nil {
		return 0, want, err
	}
	if priced.Calls != 1 {
		return 0, want, fail(CodeInvalid, "a reservation covers exactly one call")
	}
	if !priced.within(account.reserveLimits(op)) {
		return 0, want, fail(CodeBudget, "reservation %+v exceeds per-call %+v", priced, account.reserveLimits(op))
	}
	if err := checkBudget(ctx, tx, j, priced); err != nil {
		return 0, want, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO reservations(account, job_id, step_id, attempt_id, action_id, r_calls, r_input, r_output, r_cost,
		s_calls, s_input, s_output, s_cost, state, receipt_id, settled_by, created_at, settled_at)
		VALUES (?,?,?,?,0,?,?,?,?,0,0,0,0,'open','','',?,'')`,
		string(j.Account), int64(j.ID), int64(step), int64(attempt), priced.Calls, priced.InputTokens, priced.OutputTokens, priced.CostMicros, ts(now))
	if err != nil {
		return 0, want, fail(CodeInvalid, "reserve: %v", err)
	}
	id, _ := res.LastInsertId()
	return ReservationID(id), priced, nil
}

// settle closes an open reservation at measured usage. A receipt without
// usage leaves it open (unknown usage keeps its reservation). The same
// receipt id with the same usage is idempotent; a different receipt or
// different usage for a settled row is ErrReceiptConflict. Settlement is
// accepted whatever the attempt or job state: late usage is still usage.
func settle(ctx context.Context, tx *sql.Tx, id ReservationID, rc Receipt, now time.Time) error {
	r, err := loadReservation(ctx, tx, id)
	if err != nil {
		return err
	}
	switch r.State {
	case ReservationOpen:
		if rc.Usage == nil {
			return nil
		}
		u := *rc.Usage
		if err := u.validate(); err != nil {
			return err
		}
		if u.Calls == 0 {
			u.Calls = 1
		}
		_, err := tx.ExecContext(ctx, `UPDATE reservations SET s_calls=?, s_input=?, s_output=?, s_cost=?, state='settled', receipt_id=?, settled_by=?, settled_at=? WHERE id=? AND state='open'`,
			u.Calls, u.InputTokens, u.OutputTokens, u.CostMicros, rc.ID, "adapter:"+rc.Provider, ts(now), int64(id))
		if err != nil {
			return fail(CodeInvalid, "settle: %v", err)
		}
		return nil
	case ReservationSettled:
		if rc.Usage == nil {
			return nil
		}
		u := *rc.Usage
		if u.Calls == 0 {
			u.Calls = 1
		}
		if r.ReceiptID == rc.ID && r.Settled == u {
			return nil
		}
		return fail(CodeReceiptConflict, "reservation %d settled by receipt %q, got %q", id, r.ReceiptID, rc.ID)
	case ReservationSettledAudited:
		return fail(CodeReceiptConflict, "reservation %d settled by audit (%s)", id, r.SettledBy)
	case ReservationReleased:
		return fail(CodeState, "reservation %d released", id)
	}
	return fail(CodeUnknownKind, "reservation state %q", r.State)
}

func loadReservation(ctx context.Context, tx *sql.Tx, id ReservationID) (Reservation, error) {
	var r Reservation
	var state, created, settled string
	err := tx.QueryRowContext(ctx, `SELECT id, account, job_id, step_id, attempt_id, action_id, r_calls, r_input, r_output, r_cost, s_calls, s_input, s_output, s_cost, state, receipt_id, settled_by, created_at, settled_at FROM reservations WHERE id=?`, int64(id)).
		Scan(&r.ID, &r.Account, &r.Job, &r.Step, &r.Attempt, &r.Action, &r.Reserved.Calls, &r.Reserved.InputTokens, &r.Reserved.OutputTokens, &r.Reserved.CostMicros,
			&r.Settled.Calls, &r.Settled.InputTokens, &r.Settled.OutputTokens, &r.Settled.CostMicros, &state, &r.ReceiptID, &r.SettledBy, &created, &settled)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fail(CodeScope, "reservation %d", id)
	}
	if err != nil {
		return r, fail(CodeInvalid, "reservation: %v", err)
	}
	r.State = ReservationState(state)
	if !r.State.Valid() {
		return r, fail(CodeUnknownKind, "reservation %d state %q", id, state)
	}
	r.CreatedAt, r.SettledAt = parseTS(created), parseTS(settled)
	return r, nil
}

// SettleAudited is the restricted operator settlement for a reservation
// whose usage cannot be reconciled. It charges the reserved maximum, never
// less, and refuses rows that are not open: it cannot reset spend.
func (s *Store) SettleAudited(ctx context.Context, scope Scope, id ReservationID, operator, note string) (Reservation, error) {
	if operator == "" || note == "" {
		return Reservation{}, fail(CodeInvalid, "audited settlement needs an operator and a note")
	}
	var out Reservation
	err := s.tx(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now()
		if _, err := loadJob(ctx, tx, scope); err != nil {
			return err
		}
		r, err := loadReservation(ctx, tx, id)
		if err != nil {
			return err
		}
		if r.Job != scope.Job {
			return fail(CodeScope, "reservation %d", id)
		}
		if r.State != ReservationOpen {
			return fail(CodeState, "reservation %d is %s", id, r.State)
		}
		var inflight int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM actions WHERE reservation_id=? AND state='dispatching'`, int64(id)).Scan(&inflight); err != nil {
			return fail(CodeInvalid, "actions: %v", err)
		}
		if inflight > 0 {
			return fail(CodeState, "reservation %d backs a dispatching action", id)
		}
		_, err = tx.ExecContext(ctx, `UPDATE reservations SET s_calls=r_calls, s_input=r_input, s_output=r_output, s_cost=r_cost, state='settled_audited', settled_by=?, settled_at=? WHERE id=? AND state='open'`,
			"operator:"+operator, ts(now), int64(id))
		if err != nil {
			return fail(CodeInvalid, "audited settle: %v", err)
		}
		if err := appendEvent(ctx, tx, scope, "ledger.settled_audited", operator, map[string]any{"reservation": id, "note": note, "charged": r.Reserved}, now); err != nil {
			return err
		}
		out, err = loadReservation(ctx, tx, id)
		return err
	})
	return out, err
}

// Ledger summarises the job's reservations (its own and its children's).
func (s *Store) Ledger(ctx context.Context, scope Scope) (LedgerSummary, error) {
	var sum LedgerSummary
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := loadJob(ctx, tx, scope); err != nil {
			return err
		}
		var err error
		sum, err = ledgerSum(ctx, tx, `job_id IN (SELECT id FROM jobs WHERE id=? OR parent=?)`, int64(scope.Job), int64(scope.Job))
		return err
	})
	return sum, err
}

// AccountLedger summarises every reservation of the account.
func (s *Store) AccountLedger(ctx context.Context, account AccountID) (LedgerSummary, error) {
	if account == "" {
		return LedgerSummary{}, fail(CodeScope, "empty account")
	}
	var sum LedgerSummary
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		sum, err = ledgerSum(ctx, tx, `account=?`, string(account))
		return err
	})
	return sum, err
}

// Reservations lists the job's ledger rows.
func (s *Store) Reservations(ctx context.Context, scope Scope) ([]Reservation, error) {
	var out []Reservation
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := loadJob(ctx, tx, scope); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id FROM reservations WHERE job_id=? ORDER BY id`, int64(scope.Job))
		if err != nil {
			return fail(CodeInvalid, "reservations: %v", err)
		}
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return fail(CodeInvalid, "reservations: %v", err)
			}
			ids = append(ids, id)
		}
		rows.Close()
		for _, id := range ids {
			r, err := loadReservation(ctx, tx, ReservationID(id))
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return nil
	})
	return out, err
}
