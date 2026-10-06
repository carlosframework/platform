package registry

import (
	"database/sql"
	"errors"
)

var ErrTimerChanged = errors.New("registry: timer registration changed")

// UpsertTimerRegistration compares the captured registration and returns the
// resulting registration in the same transaction. Empty means absent at read.
func (r *Registry) UpsertTimerRegistration(t Timer, expected string) (*Timer, error) {
	tx, err := r.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	old, err := scanTimer(tx.QueryRow(`SELECT `+timerCols+` FROM timers WHERE host=? AND name=?`, t.Host, t.Name))
	if errors.Is(err, sql.ErrNoRows) {
		if expected != "" {
			return nil, ErrTimerChanged
		}
	} else if err != nil {
		return nil, err
	} else {
		if old.Kind != t.Kind {
			return nil, ErrTimerKind
		}
		if expected == "" || old.Registration != expected {
			return nil, ErrTimerChanged
		}
	}
	const rearm = `(timers.spec != excluded.spec OR timers.path != excluded.path OR excluded.next_at != 0)`
	row, err := scanTimer(tx.QueryRow(`INSERT INTO timers (`+timerCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,lower(hex(randomblob(16))))
ON CONFLICT(host, name) DO UPDATE SET
 spec=excluded.spec, path=excluded.path,
 next_at=CASE WHEN `+rearm+` THEN excluded.next_at ELSE timers.next_at END,
 due_at=CASE WHEN `+rearm+` THEN excluded.due_at ELSE timers.due_at END,
 attempts=CASE WHEN `+rearm+` THEN 0 ELSE timers.attempts END,
 registration=CASE WHEN `+rearm+` THEN excluded.registration ELSE timers.registration END
WHERE timers.kind=excluded.kind AND timers.registration=?
RETURNING `+timerCols,
		t.Host, t.Name, t.Kind, t.Spec, t.Path, t.NextAt, t.LastAt, t.LastStatus, t.LastMs, t.Attempts, t.CreatedAt, t.DueAt, expected))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTimerChanged
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &row, nil
}

func (r *Registry) SetTimerStatusRegistration(host, name, registration, status string) error {
	if registration == "" {
		return ErrTimerChanged
	}
	res, err := r.sql.Exec(`UPDATE timers SET last_status=? WHERE host=? AND name=? AND registration=?`, status, host, name, registration)
	return timerRegistrationResult(res, err)
}

func (r *Registry) FireTimerNowRegistration(host, name, registration string, now int64) error {
	if registration == "" {
		return ErrTimerChanged
	}
	res, err := r.sql.Exec(`UPDATE timers SET next_at=?, due_at=?, attempts=0, registration=lower(hex(randomblob(16))) WHERE host=? AND name=? AND registration=?`, now, now, host, name, registration)
	return timerRegistrationResult(res, err)
}

func timerRegistrationResult(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrTimerChanged
	}
	return err
}
