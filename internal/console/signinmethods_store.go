package console

import (
	"database/sql"
	"time"
)

type SignInMethod struct {
	ID                  int64
	Kind, Subject       string
	Address, Label      string
	AddedAt, LastUsedAt time.Time
}

func migrateSignInMethods(db sqlExecer) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS sign_in_methods (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  kind         TEXT NOT NULL,
  subject      TEXT NOT NULL,
  address      TEXT NOT NULL,
  label        TEXT NOT NULL DEFAULT '',
  vouched_email TEXT NOT NULL DEFAULT '',
  vouched_trusted INTEGER NOT NULL DEFAULT 0,
  added_at     INTEGER NOT NULL,
  last_used_at INTEGER NOT NULL DEFAULT 0,
  removed_at   INTEGER NOT NULL DEFAULT 0,
  UNIQUE(kind, subject)
);`,
		`CREATE INDEX IF NOT EXISTS sign_in_methods_address ON sign_in_methods (address);`,
		`INSERT INTO sign_in_methods (kind, subject, address, added_at)
SELECT CASE WHEN u.address IN (SELECT address FROM grants
                              UNION SELECT address FROM sessions WHERE method = 'keymail')
            THEN 'keymail' ELSE 'email' END,
       u.address, u.address, u.created_at
FROM users u
WHERE NOT EXISTS (SELECT 1 FROM sign_in_methods m WHERE m.address = u.address)
ON CONFLICT(kind, subject) DO NOTHING;`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

const signInMethodColumns = `id, kind, subject, address, label, added_at, last_used_at`

func scanSignInMethod(row interface{ Scan(...any) error }) (SignInMethod, error) {
	var m SignInMethod
	var added, used int64
	if err := row.Scan(&m.ID, &m.Kind, &m.Subject, &m.Address, &m.Label, &added, &used); err != nil {
		return SignInMethod{}, err
	}
	m.AddedAt = time.Unix(added, 0)
	if used != 0 {
		m.LastUsedAt = time.Unix(used, 0)
	}
	return m, nil
}

func lookupSignIn(q sqlQueryRower, kind, subject string) (SignInMethod, bool, error) {
	m, err := scanSignInMethod(q.QueryRow(`SELECT `+signInMethodColumns+`
FROM sign_in_methods WHERE kind = ? AND subject = ? AND removed_at = 0`, kind, subject))
	if err == sql.ErrNoRows {
		return SignInMethod{}, false, nil
	}
	return m, err == nil, err
}

func (s *Store) LookupSignIn(kind, subject string) (SignInMethod, bool, error) {
	return lookupSignIn(s.db, kind, subject)
}

func (s *Store) PersonWouldBeNew(kind, subject string) (bool, error) {
	var fresh bool
	err := s.db.QueryRow(`SELECT NOT EXISTS (
SELECT 1 FROM sign_in_methods WHERE kind = ? AND subject = ?
) AND NOT EXISTS (SELECT 1 FROM users WHERE address = ?)`, kind, subject, subject).Scan(&fresh)
	return fresh, err
}

func (s *Store) ResolveSignIn(kind, subject string, now time.Time) (SignInMethod, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return SignInMethod{}, false, err
	}
	defer tx.Rollback()
	m, found, err := lookupSignIn(tx, kind, subject)
	if err != nil {
		return SignInMethod{}, false, err
	}
	created := false
	if !found {
		res, err := tx.Exec(`INSERT INTO users (address, created_at) VALUES (?, ?)
ON CONFLICT(address) DO NOTHING`, subject, now.Unix())
		if err != nil {
			return SignInMethod{}, false, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return SignInMethod{}, false, err
		}
		created = n > 0
		if _, err := tx.Exec(`INSERT INTO sign_in_methods (kind, subject, address, added_at)
VALUES (?, ?, ?, ?) ON CONFLICT(kind, subject) DO NOTHING`, kind, subject, subject, now.Unix()); err != nil {
			return SignInMethod{}, false, err
		}
		m, found, err = lookupSignIn(tx, kind, subject)
		if err != nil {
			return SignInMethod{}, false, err
		}
		if !found {
			return SignInMethod{}, false, sql.ErrNoRows
		}
	}
	if _, err := tx.Exec(`UPDATE sign_in_methods SET last_used_at = ? WHERE id = ?`, now.Unix(), m.ID); err != nil {
		return SignInMethod{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return SignInMethod{}, false, err
	}
	m.LastUsedAt = time.Time{}
	if now.Unix() != 0 {
		m.LastUsedAt = time.Unix(now.Unix(), 0)
	}
	return m, created, nil
}

func (s *Store) SignInMethodsFor(address string) ([]SignInMethod, error) {
	rows, err := s.db.Query(`SELECT `+signInMethodColumns+`
FROM sign_in_methods WHERE address = ? AND removed_at = 0 ORDER BY added_at, id`, address)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var methods []SignInMethod
	for rows.Next() {
		m, err := scanSignInMethod(rows)
		if err != nil {
			return nil, err
		}
		methods = append(methods, m)
	}
	return methods, rows.Err()
}

func holdsAddressTx(q sqlQueryRower, person, address string) (bool, error) {
	if address == person {
		return true, nil
	}
	var holds bool
	err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM sign_in_methods
WHERE address = ? AND subject = ? AND kind IN ('email', 'keymail') AND removed_at = 0)`, person, address).Scan(&holds)
	return holds, err
}
