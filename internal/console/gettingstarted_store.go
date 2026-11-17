package console

import (
	"context"
	"errors"
	"time"
)

// gsMark is one person's note on the Getting started checklist in one
// account.
type gsMark string

const (
	gsHidden      gsMark = "hidden"
	gsCompleted   gsMark = "completed"
	gsSecretsDone gsMark = "secrets:done"
	gsSecretsSkip gsMark = "secrets:skip"
	gsDomainDone  gsMark = "domain:done"
	gsDomainSkip  gsMark = "domain:skip"
)

// gsOpposite is the mark that done/skip replaces.
var gsOpposite = map[gsMark]gsMark{
	gsSecretsDone: gsSecretsSkip,
	gsSecretsSkip: gsSecretsDone,
	gsDomainDone:  gsDomainSkip,
	gsDomainSkip:  gsDomainDone,
}

func (s *Store) migrateGettingStarted() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS getting_started_marks (
  account_id INTEGER NOT NULL,
  address    TEXT NOT NULL,
  mark       TEXT NOT NULL,
  marked_at  INTEGER NOT NULL,
  PRIMARY KEY (account_id, address, mark)
);`)
	return err
}

// GettingStartedMarks is the set of marks address has set in the account.
func (s *Store) GettingStartedMarks(ctx context.Context, accountID int64, address string) (map[gsMark]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT mark FROM getting_started_marks WHERE account_id = ? AND address = ?`, accountID, address)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[gsMark]bool{}
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out[gsMark(m)] = true
	}
	return out, rows.Err()
}

// errGettingStartedCompleted: completed is never set unconditionally; see
// CompleteGettingStarted.
var errGettingStartedCompleted = errors.New("getting started: completed is written by CompleteGettingStarted")

// SetGettingStartedMark records m; repeating it is a no-op. Setting a done
// mark clears its skip mark, and the other way round, in one transaction.
// It refuses gsCompleted.
func (s *Store) SetGettingStartedMark(accountID int64, address string, m gsMark, now time.Time) error {
	if m == gsCompleted {
		return errGettingStartedCompleted
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if opp, ok := gsOpposite[m]; ok {
		if _, err := tx.Exec(`DELETE FROM getting_started_marks WHERE account_id = ? AND address = ? AND mark = ?`, accountID, address, string(opp)); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO getting_started_marks (account_id, address, mark, marked_at) VALUES (?, ?, ?, ?)
ON CONFLICT (account_id, address, mark) DO NOTHING`, accountID, address, string(m), now.Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// CompleteGettingStarted records completed for address in the account, but
// only while both manual steps are still satisfied in the database (secrets
// done or skipped, and domain done or skipped), checked in the same
// statement as the write. A page read that saw every step satisfied cannot
// then undo a Show pressed since: the reset deleted those marks, so the
// write finds nothing to stand on. ok reports whether completed is stored
// (already present counts).
func (s *Store) CompleteGettingStarted(ctx context.Context, accountID int64, address string, now time.Time) (ok bool, err error) {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO getting_started_marks (account_id, address, mark, marked_at)
SELECT ?, ?, ?, ?
WHERE EXISTS (SELECT 1 FROM getting_started_marks WHERE account_id = ? AND address = ? AND mark IN (?, ?))
  AND EXISTS (SELECT 1 FROM getting_started_marks WHERE account_id = ? AND address = ? AND mark IN (?, ?))
ON CONFLICT (account_id, address, mark) DO NOTHING`,
		accountID, address, string(gsCompleted), now.Unix(),
		accountID, address, string(gsSecretsDone), string(gsSecretsSkip),
		accountID, address, string(gsDomainDone), string(gsDomainSkip)); err != nil {
		return false, err
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM getting_started_marks WHERE account_id = ? AND address = ? AND mark = ?`,
		accountID, address, string(gsCompleted)).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// ResetGettingStarted deletes every mark address has in the account (Show).
func (s *Store) ResetGettingStarted(accountID int64, address string) error {
	_, err := s.db.Exec(`DELETE FROM getting_started_marks WHERE account_id = ? AND address = ?`, accountID, address)
	return err
}
