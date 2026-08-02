// Package console is the platform console behind
// https://platform.carlosframework.com: sign up / sign in with Keymail, see
// your apps and their live platform state. Slice 1 is strictly READ-ONLY
// against platform state — the console reads the registry and the release
// bucket, and mutates nothing but its own little SQLite.
package console

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	// SessionTTL is how long a console session cookie stays valid.
	SessionTTL = 30 * 24 * time.Hour
	// ConfirmationTTL bounds a returning-sign-in confirmation link.
	ConfirmationTTL = 15 * time.Minute
)

// Store is the console's own SQLite: who exists, who owns what, who is
// signed in, and the console's Keymail credentials. Platform state (routes,
// channels) is never in here — that is read live from the registry and the
// deployment bucket.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the console DB at path.
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// One writer at a time keeps WAL happy.
	db.SetMaxOpenConns(1)
	// busy_timeout FIRST: journal_mode=WAL takes a lock, and with no timeout
	// set yet a concurrent opener fails immediately with SQLITE_BUSY.
	for _, p := range []string{
		"PRAGMA busy_timeout=5000",
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
	} {
		if _, err := db.Exec(p); err != nil {
			db.Close()
			return nil, err
		}
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the underlying database handle.
func (s *Store) Close() error { return s.db.Close() }

// migrate is additive-only (CREATE TABLE IF NOT EXISTS); future columns go
// in the ALTER list, whose "duplicate column" error is swallowed so the list
// stays idempotent.
func (s *Store) migrate() error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS owners (
  address    TEXT NOT NULL,
  app        TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  UNIQUE(address, app)
);`,
		`CREATE TABLE IF NOT EXISTS sessions (
  token_hash    TEXT PRIMARY KEY,
  address       TEXT NOT NULL,
  keymail_token TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  expires_at    INTEGER NOT NULL
);`,
		`CREATE TABLE IF NOT EXISTS users (
  address    TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL
);`,
		`CREATE TABLE IF NOT EXISTS grants (
  address    TEXT PRIMARY KEY,
  token      TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);`,
		`CREATE TABLE IF NOT EXISTS confirmations (
  token_hash TEXT PRIMARY KEY,
  address    TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);`,
		`CREATE TABLE IF NOT EXISTS keys (
  name       TEXT PRIMARY KEY,
  pkcs8      TEXT NOT NULL,
  created_at INTEGER NOT NULL
);`,
		`CREATE TABLE IF NOT EXISTS apps (
  app        TEXT PRIMARY KEY,
  created_by TEXT NOT NULL,
  created_at INTEGER NOT NULL
);`,
		`CREATE TABLE IF NOT EXISTS audit (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  app        TEXT NOT NULL,
  address    TEXT NOT NULL,
  action     TEXT NOT NULL,
  detail     TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	// Additive column changes land here, forgiving "duplicate column" so
	// re-running is always safe.
	for _, stmt := range []string{
		`ALTER TABLE users ADD COLUMN operator INTEGER NOT NULL DEFAULT 0;`,
	} {
		if _, err := s.db.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return nil
}

// ---- owners -----------------------------------------------------------------

// Grant makes address an owner of app (idempotent).
func (s *Store) Grant(address, app string) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO owners (address, app, created_at) VALUES (?, ?, ?)`,
		address, app, time.Now().Unix())
	return err
}

// Revoke removes address's ownership of app.
func (s *Store) Revoke(address, app string) error {
	_, err := s.db.Exec(`DELETE FROM owners WHERE address = ? AND app = ?`, address, app)
	return err
}

// AppsFor returns the apps address owns, sorted.
func (s *Store) AppsFor(address string) ([]string, error) {
	rows, err := s.db.Query(`SELECT app FROM owners WHERE address = ? ORDER BY app`, address)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Owners returns every grant, keyed by owner address, apps sorted.
func (s *Store) Owners() (map[string][]string, error) {
	rows, err := s.db.Query(`SELECT address, app FROM owners ORDER BY address, app`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var addr, app string
		if err := rows.Scan(&addr, &app); err != nil {
			return nil, err
		}
		out[addr] = append(out[addr], app)
	}
	return out, rows.Err()
}

// ---- apps (claim-once names) ------------------------------------------------

// CreateApp claims an app name, once. created is false when the name was
// already claimed — the caller treats that exactly like every other "taken".
func (s *Store) CreateApp(app, createdBy string, now time.Time) (created bool, err error) {
	res, err := s.db.Exec(`INSERT INTO apps (app, created_by, created_at) VALUES (?, ?, ?)
ON CONFLICT(app) DO NOTHING`, app, createdBy, now.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// HasApp reports whether an app name is claimed in the apps table.
func (s *Store) HasApp(app string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM apps WHERE app = ?`, app).Scan(&n)
	return n > 0, err
}

// HasOwners reports whether ANY owner exists for app — CLI-granted apps
// predate the apps table and must stay claim-proof.
func (s *Store) HasOwners(app string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM owners WHERE app = ?`, app).Scan(&n)
	return n > 0, err
}

// ---- users ------------------------------------------------------------------

// EnsureUser records address as a console user if it isn't one yet. created
// reports whether this call was the sign-up.
func (s *Store) EnsureUser(address string, now time.Time) (created bool, err error) {
	res, err := s.db.Exec(`INSERT INTO users (address, created_at) VALUES (?, ?)
ON CONFLICT(address) DO NOTHING`, address, now.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetOperator flips address's fleet-operator bit — box-side only, exactly
// like an app grant: it works whether or not address has ever signed in,
// upserting a users row if none exists yet (leaving created_at at "now" for
// a brand-new row, untouched for an existing one).
func (s *Store) SetOperator(address string, on bool) error {
	v := 0
	if on {
		v = 1
	}
	_, err := s.db.Exec(`INSERT INTO users (address, created_at, operator) VALUES (?, ?, ?)
ON CONFLICT(address) DO UPDATE SET operator = excluded.operator`, address, time.Now().Unix(), v)
	return err
}

// IsOperator reports whether address holds the fleet-operator bit. An
// address with no users row (never signed in) is not an operator.
func (s *Store) IsOperator(address string) (bool, error) {
	var v int
	err := s.db.QueryRow(`SELECT operator FROM users WHERE address = ?`, address).Scan(&v)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return v != 0, nil
}

// ---- grants (the console's Keymail access tokens) ---------------------------

// SetGrantToken stores the Keymail access token the user's OAuth approval
// minted for the console — the instrument of future confirmation-link
// sign-ins. Server-side only; it never reaches a browser.
func (s *Store) SetGrantToken(address, token string, now time.Time) error {
	_, err := s.db.Exec(`INSERT INTO grants (address, token, created_at, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(address) DO UPDATE SET token = excluded.token, updated_at = excluded.updated_at`,
		address, token, now.Unix(), now.Unix())
	return err
}

// GrantToken returns the stored Keymail token for address, "" when none.
func (s *Store) GrantToken(address string) (string, error) {
	var tok string
	err := s.db.QueryRow(`SELECT token FROM grants WHERE address = ?`, address).Scan(&tok)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return tok, err
}

// ---- sessions ---------------------------------------------------------------

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// CreateSession mints a console session for address, returning the raw
// token the cookie carries. Only the sha256 of it is stored.
func (s *Store) CreateSession(address, keymailToken string, now time.Time) (string, error) {
	raw, err := randomToken()
	if err != nil {
		return "", err
	}
	_, err = s.db.Exec(`INSERT INTO sessions (token_hash, address, keymail_token, created_at, expires_at)
VALUES (?, ?, ?, ?, ?)`,
		hashToken(raw), address, keymailToken, now.Unix(), now.Add(SessionTTL).Unix())
	if err != nil {
		return "", err
	}
	return raw, nil
}

// SessionAddress resolves a raw session token to its address; ok is false
// for unknown or expired tokens.
func (s *Store) SessionAddress(rawToken string, now time.Time) (string, bool) {
	var addr string
	var exp int64
	err := s.db.QueryRow(`SELECT address, expires_at FROM sessions WHERE token_hash = ?`,
		hashToken(rawToken)).Scan(&addr, &exp)
	if err != nil || now.Unix() > exp {
		return "", false
	}
	return addr, true
}

// DeleteSession removes a session by its raw token.
func (s *Store) DeleteSession(rawToken string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(rawToken))
	return err
}

// PurgeExpired drops expired sessions and confirmation tokens.
func (s *Store) PurgeExpired(now time.Time) error {
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, now.Unix()); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM confirmations WHERE expires_at < ?`, now.Unix())
	return err
}

// ---- confirmations (returning sign-in links) --------------------------------

// CreateConfirmation mints a single-use sign-in confirmation token for
// address (15 min TTL), returning the raw token for the emailed link. Only
// its hash is stored.
func (s *Store) CreateConfirmation(address string, now time.Time) (string, error) {
	raw, err := randomToken()
	if err != nil {
		return "", err
	}
	_, err = s.db.Exec(`INSERT INTO confirmations (token_hash, address, created_at, expires_at)
VALUES (?, ?, ?, ?)`,
		hashToken(raw), address, now.Unix(), now.Add(ConfirmationTTL).Unix())
	if err != nil {
		return "", err
	}
	return raw, nil
}

// TakeConfirmation consumes a confirmation token: the row is deleted before
// the expiry verdict (burn-then-check, keymail takeOAuthCode manners), so a
// token can never be retried into validity.
func (s *Store) TakeConfirmation(rawToken string, now time.Time) (string, bool) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", false
	}
	defer tx.Rollback()
	var addr string
	var exp int64
	err = tx.QueryRow(`SELECT address, expires_at FROM confirmations WHERE token_hash = ?`,
		hashToken(rawToken)).Scan(&addr, &exp)
	if err != nil {
		return "", false
	}
	if _, err := tx.Exec(`DELETE FROM confirmations WHERE token_hash = ?`, hashToken(rawToken)); err != nil {
		return "", false
	}
	if err := tx.Commit(); err != nil {
		return "", false
	}
	if now.Unix() > exp {
		return "", false
	}
	return addr, true
}

// ---- audit (recent activity) ------------------------------------------------

// Event is one audit row: something an owner did to an app through the
// console. The audit is the console's own record of its own mutations —
// platform state stays in the registry and the bucket, and promotions made
// with the CLI never appear here.
type Event struct {
	App, Address, Action, Detail string
	CreatedAt                    time.Time
}

// RecordEvent appends one audit row. Callers treat it as best-effort:
// losing an audit line must never fail the action it records.
func (s *Store) RecordEvent(app, address, action, detail string, now time.Time) error {
	_, err := s.db.Exec(`INSERT INTO audit (app, address, action, detail, created_at)
VALUES (?, ?, ?, ?, ?)`, app, address, action, detail, now.Unix())
	return err
}

// Events returns app's audit rows, newest first, capped at limit.
func (s *Store) Events(app string, limit int) ([]Event, error) {
	rows, err := s.db.Query(`SELECT app, address, action, detail, created_at
FROM audit WHERE app = ? ORDER BY id DESC LIMIT ?`, app, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var ts int64
		if err := rows.Scan(&e.App, &e.Address, &e.Action, &e.Detail, &ts); err != nil {
			return nil, err
		}
		e.CreatedAt = time.Unix(ts, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- keys -------------------------------------------------------------------

// SigningKey returns the console's long-lived envelope-signing key (ECDSA
// P-256 — the curve keymail's app API pins in a grant), generating and
// persisting it on first use.
func (s *Store) SigningKey() (*ecdsa.PrivateKey, error) {
	load := func() (*ecdsa.PrivateKey, error) {
		var b64 string
		if err := s.db.QueryRow(`SELECT pkcs8 FROM keys WHERE name = 'keymail-sign'`).Scan(&b64); err != nil {
			return nil, err
		}
		der, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, fmt.Errorf("console: stored signing key: %v", err)
		}
		key, err := x509.ParsePKCS8PrivateKey(der)
		if err != nil {
			return nil, fmt.Errorf("console: stored signing key: %v", err)
		}
		ec, ok := key.(*ecdsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("console: stored signing key is not ECDSA")
		}
		return ec, nil
	}
	if k, err := load(); err == nil {
		return k, nil
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	// INSERT OR IGNORE + re-load: if a racing opener won, everyone converges
	// on the row that stuck.
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO keys (name, pkcs8, created_at) VALUES ('keymail-sign', ?, ?)`,
		base64.StdEncoding.EncodeToString(der), time.Now().Unix()); err != nil {
		return nil, err
	}
	return load()
}
