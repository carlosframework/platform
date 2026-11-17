package console

import (
	"context"
	"time"
)

// Plans 4a's own table, kept here so the feature is one file to read.
func (s *Store) migratePlanGrace() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS plan_cap_state (
  account_id  INTEGER NOT NULL,
  cap         TEXT NOT NULL,
  period      TEXT NOT NULL DEFAULT '',
  level       TEXT NOT NULL,
  used        INTEGER NOT NULL,
  cap_limit   INTEGER NOT NULL,
  first_over  INTEGER NOT NULL DEFAULT 0,
  grace_ends  INTEGER NOT NULL DEFAULT 0,
  warned_at   INTEGER NOT NULL DEFAULT 0,
  reminded_at INTEGER NOT NULL DEFAULT 0,
  notice_at   INTEGER NOT NULL DEFAULT 0,
  updated_at  INTEGER NOT NULL,
  PRIMARY KEY (account_id, cap)
);`)
	return err
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func timeOrZero(sec int64) time.Time {
	if sec == 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

// CapStates is every cap row for the account, in capOrder. It is
// CapStatesContext for callers with no request to follow.
func (s *Store) CapStates(accountID int64) ([]capState, error) {
	return s.CapStatesContext(context.Background(), accountID)
}

// CapStatesContext is CapStates under the caller's context: the plan banner
// on every account page reads it.
func (s *Store) CapStatesContext(ctx context.Context, accountID int64) ([]capState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT cap, period, level, used, cap_limit, first_over, grace_ends,
 warned_at, reminded_at, notice_at, updated_at FROM plan_cap_state WHERE account_id = ?`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byCap := map[capID]capState{}
	for rows.Next() {
		st := capState{AccountID: accountID}
		var first, grace, warned, reminded, notice, updated int64
		if err := rows.Scan(&st.Cap, &st.Period, &st.Level, &st.Used, &st.Limit, &first, &grace,
			&warned, &reminded, &notice, &updated); err != nil {
			return nil, err
		}
		st.FirstOver, st.GraceEnds, st.WarnedAt = timeOrZero(first), timeOrZero(grace), timeOrZero(warned)
		st.RemindedAt, st.NoticeAt, st.UpdatedAt = timeOrZero(reminded), timeOrZero(notice), timeOrZero(updated)
		byCap[st.Cap] = st
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []capState
	for _, c := range capOrder {
		if st, ok := byCap[c]; ok {
			out = append(out, st)
		}
	}
	return out, nil
}

// PutCapState writes the row for (s.AccountID, s.Cap), replacing any, except
// that notice already recorded for the same episode (same period, same
// first over) is kept: a page view or CLI request may record notice
// between the pass's read and this write (Astra plans-4a finding 1).
func (s *Store) PutCapState(st capState) error {
	_, err := s.db.Exec(`INSERT INTO plan_cap_state (account_id, cap, period, level, used, cap_limit,
 first_over, grace_ends, warned_at, reminded_at, notice_at, updated_at)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(account_id, cap) DO UPDATE SET period = excluded.period, level = excluded.level,
 used = excluded.used, cap_limit = excluded.cap_limit, first_over = excluded.first_over,
 grace_ends = excluded.grace_ends, warned_at = excluded.warned_at, reminded_at = excluded.reminded_at,
 notice_at = CASE
   WHEN plan_cap_state.period = excluded.period AND plan_cap_state.first_over = excluded.first_over
     AND excluded.first_over <> 0 AND plan_cap_state.notice_at <> 0
     AND (excluded.notice_at = 0 OR plan_cap_state.notice_at < excluded.notice_at)
   THEN plan_cap_state.notice_at ELSE excluded.notice_at END,
 updated_at = excluded.updated_at`,
		st.AccountID, string(st.Cap), st.Period, string(st.Level), st.Used, st.Limit,
		unixOrZero(st.FirstOver), unixOrZero(st.GraceEnds), unixOrZero(st.WarnedAt),
		unixOrZero(st.RemindedAt), unixOrZero(st.NoticeAt), unixOrZero(st.UpdatedAt))
	return err
}

// DeleteCapState drops the account's row for a cap it no longer has.
func (s *Store) DeleteCapState(accountID int64, c capID) error {
	_, err := s.db.Exec(deleteCapStateSQL, accountID, string(c))
	return err
}

// deleteCapStateSQL is DeleteCapState's statement, shared with billing's
// transaction (SaveBillingSync) for the lapse caps' grace reset.
const deleteCapStateSQL = `DELETE FROM plan_cap_state WHERE account_id = ? AND cap = ?`

// RecordCapNotice records that an owner received notice, at `at`, of the
// caps in seen: the rows as the owner was shown them. Notice counts only
// for the episode shown (same period and first over, Astra plans-4a
// finding 2), only once the cap was over and not before it went over
// (spec §6), and the first such notice is kept.
func (s *Store) RecordCapNotice(ctx context.Context, accountID int64, seen []capState, at time.Time) error {
	for _, st := range seen {
		if !st.Level.over() || st.FirstOver.IsZero() || at.Before(st.FirstOver) {
			continue
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE plan_cap_state SET notice_at = ? WHERE account_id = ? AND cap = ?
 AND period = ? AND first_over = ? AND level IN ('over', 'ceiling') AND notice_at = 0`,
			at.Unix(), accountID, string(st.Cap), st.Period, st.FirstOver.Unix()); err != nil {
			return err
		}
	}
	return nil
}
