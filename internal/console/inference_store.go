package console

// Platform inference, the console's tables (spec §6.1). The console is the
// authority for which apps may call the inference gateway, which models it
// offers at what price, and which credits each account has been given; the
// bucket only ever holds a signed projection of these rows (Task 4's
// publisher). Nothing here reads the bucket.
//
// Money rules kept in this file (spec §8.1, §8.8):
//
//   - an account's inference currency is its own fact,
//     inference_accounts.currency, fixed by the account's first credit in
//     that credit's transaction and never changed afterwards;
//   - billing_accounts is read only by the caller, before the transaction,
//     for the first credit's default, and never written here: the billing
//     currency and the inference currency are each fixed by their own first
//     write, and neither path touches the other;
//   - every credit is one entry with a 128-bit random id; a correction is a
//     negative entry; amounts are non-zero with |amount| at most
//     inferencestore.MaxAmount, so no sum the gateway folds nears int64;
//   - no credit is written while the console is behind the bucket
//     (inference_publish.behind_since != 0): only recover clears that.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	inferencestore "github.com/carlosframework/platform/internal/inference/store"
)

// The phases of an inference_apps row's last operation (Task 5). A row is
// "done" once the object the console last published carries it as it is.
const (
	inferencePhaseConfig  = "config"
	inferencePhasePublish = "publish"
	inferencePhaseDone    = "done"
)

// inferenceVendorCurrency is the inference_prices currency of an alias's
// vendor cost, in USD (spec §7: VendorUSD).
const inferenceVendorCurrency = "vendor"

var (
	// errInferenceBehind: the bucket carries a newer authority object than
	// this console recorded (a restored console.db). Nothing but recover
	// signs or credits until an operator runs it (spec §6.3 step 2).
	errInferenceBehind = errors.New("console: inference is behind the bucket until an operator runs recover")
	// errInferenceCurrencyNeeded: an account's first credit named no
	// currency and the account has no billing currency to default to.
	errInferenceCurrencyNeeded = errors.New("console: the account has no inference or billing currency; name one")
	// errInferenceCurrencyFixed: a credit named a currency other than the
	// one the account's first credit fixed. Wrapped in inferenceCurrencyError.
	errInferenceCurrencyFixed = errors.New("console: the account's inference currency is already fixed")
	// errInferenceCurrencyUnoffered: a currency other than usd, eur or gbp.
	// Wrapped in inferenceCurrencyError.
	errInferenceCurrencyUnoffered = errors.New("console: currency not offered for inference")
	// errInferenceAmountZero and errInferenceAmountTooLarge are the credit
	// bounds: non-zero, |amount| <= inferencestore.MaxAmount.
	errInferenceAmountZero     = errors.New("console: an inference credit must not be zero")
	errInferenceAmountTooLarge = errors.New("console: an inference credit is beyond one million units")
	// errInferenceCreditShape is a credit row no caller should build: an id
	// that is not 32 lowercase hex, or no account.
	errInferenceCreditShape = errors.New("console: malformed inference credit")
)

// inferenceCurrencyError carries the currency a refusal names, for the
// door's approved text: the account's fixed currency for
// errInferenceCurrencyFixed, the refused code for errInferenceCurrencyUnoffered.
type inferenceCurrencyError struct {
	err      error
	Currency string
}

func (e *inferenceCurrencyError) Error() string { return fmt.Sprintf("%v: %q", e.err, e.Currency) }
func (e *inferenceCurrencyError) Unwrap() error { return e.err }

// inferenceCurrencyOffered is the price book's currencies (spec §8.1);
// authority.Sign refuses any other in accounts, credits and sell prices.
func inferenceCurrencyOffered(c string) bool { return c == "usd" || c == "eur" || c == "gbp" }

// migrateInference creates the six inference tables and the one
// inference_publish row. Additive and idempotent, called from
// migrateFeatures.
//
// Times are Unix seconds, except inference_credits.created_at, which is
// Unix nanoseconds so it round-trips exactly into authority.Credit.At and
// back (preflight F21): use inferenceCreditStamp and inferenceCreditAt.
func (s *Store) migrateInference() error {
	ctx := context.Background()
	for _, stmt := range []string{
		// One row per app lifetime (apps.lifetime), so an app purged and
		// recreated under the same name never inherits a credential.
		// credentials is JSON: [{generation,hash,issued_at,retire_after}].
		`CREATE TABLE IF NOT EXISTS inference_apps (
  lifetime         TEXT PRIMARY KEY CHECK (lifetime <> ''),
  account_id       INTEGER NOT NULL,
  app              TEXT NOT NULL,
  enabled          INTEGER NOT NULL DEFAULT 0,
  incarnation      TEXT NOT NULL DEFAULT '',
  credentials      TEXT NOT NULL DEFAULT '[]',
  op               INTEGER NOT NULL DEFAULT 0,
  phase            TEXT NOT NULL DEFAULT 'done' CHECK (phase IN ('config', 'publish', 'done')),
  issued_digest    TEXT NOT NULL DEFAULT '',
  sealed_to        TEXT NOT NULL DEFAULT '',
  resume_error     TEXT NOT NULL DEFAULT '',
  enabled_at       INTEGER NOT NULL DEFAULT 0,
  disabled_at      INTEGER NOT NULL DEFAULT 0,
  drifted_at       INTEGER NOT NULL DEFAULT 0,
  resume_failed_at INTEGER NOT NULL DEFAULT 0
);`,
		`CREATE INDEX IF NOT EXISTS inference_apps_account_app ON inference_apps (account_id, app);`,
		`CREATE TABLE IF NOT EXISTS inference_aliases (
  name               TEXT PRIMARY KEY,
  vendor             TEXT NOT NULL,
  model              TEXT NOT NULL,
  input_cap          INTEGER NOT NULL,
  max_tokens_default INTEGER NOT NULL,
  max_tokens_cap     INTEGER NOT NULL,
  reasoning          INTEGER NOT NULL DEFAULT 0,
  reasoning_efforts  TEXT NOT NULL DEFAULT '[]',
  reasoning_in_cap   INTEGER NOT NULL DEFAULT 0,
  updated_at         INTEGER NOT NULL DEFAULT 0,
  updated_by         TEXT NOT NULL DEFAULT ''
);`,
		// Micro-units per 1M tokens. currency 'vendor' is the USD cost.
		`CREATE TABLE IF NOT EXISTS inference_prices (
  alias        TEXT NOT NULL,
  currency     TEXT NOT NULL CHECK (currency IN ('vendor', 'usd', 'eur', 'gbp')),
  input        INTEGER NOT NULL,
  cached_input INTEGER NOT NULL,
  output       INTEGER NOT NULL,
  version      INTEGER NOT NULL DEFAULT 0,
  updated_at   INTEGER NOT NULL DEFAULT 0,
  updated_by   TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (alias, currency)
);`,
		// Every entry the console ever wrote; the signed object carries the
		// last 90 days. imported_from is the object revision recover
		// imported the entry from, 0 for one written here.
		`CREATE TABLE IF NOT EXISTS inference_credits (
  id            TEXT PRIMARY KEY CHECK (length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
  account_sqid  TEXT NOT NULL CHECK (account_sqid <> ''),
  amount        INTEGER NOT NULL CHECK (amount <> 0 AND amount BETWEEN -1000000000000 AND 1000000000000),
  currency      TEXT NOT NULL CHECK (currency IN ('usd', 'eur', 'gbp')),
  operator      TEXT NOT NULL DEFAULT '',
  note          TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  imported_from INTEGER NOT NULL DEFAULT 0
);`,
		`CREATE INDEX IF NOT EXISTS inference_credits_created ON inference_credits (created_at, id);`,
		`CREATE INDEX IF NOT EXISTS inference_credits_account ON inference_credits (account_sqid, created_at);`,
		// The inference currency, its own fact (spec §8.1): set by the
		// account's first credit, never changed.
		`CREATE TABLE IF NOT EXISTS inference_accounts (
  account_sqid TEXT PRIMARY KEY CHECK (account_sqid <> ''),
  currency     TEXT NOT NULL CHECK (currency IN ('usd', 'eur', 'gbp')),
  fixed_at     INTEGER NOT NULL DEFAULT 0
);`,
		// One row. content_hash is the last attempt's; published_hash the
		// last object a fenced Put wrote; publish_due the publication
		// obligation, > 0 while owed (Task 4). unsignable_reason is Sign's
		// error text for unsignable_hash (preflight F5). published_revision
		// is the revision of the last successful fenced Put, beside its
		// published_hash and published_at; revision is the last attempt's
		// (Task 8 r1).
		`CREATE TABLE IF NOT EXISTS inference_publish (
  id                INTEGER PRIMARY KEY CHECK (id = 1),
  revision          INTEGER NOT NULL DEFAULT 0,
  content_hash      TEXT NOT NULL DEFAULT '',
  holding           TEXT NOT NULL DEFAULT '',
  published_hash    TEXT NOT NULL DEFAULT '',
  published_at      INTEGER NOT NULL DEFAULT 0,
  published_revision INTEGER NOT NULL DEFAULT 0,
  behind_since      INTEGER NOT NULL DEFAULT 0,
  behind_seen_at    INTEGER NOT NULL DEFAULT 0,
  recovered_at      INTEGER NOT NULL DEFAULT 0,
  price_version     INTEGER NOT NULL DEFAULT 0,
  publish_due       INTEGER NOT NULL DEFAULT 0,
  unsignable_hash   TEXT NOT NULL DEFAULT '',
  unsignable_at     INTEGER NOT NULL DEFAULT 0,
  unsignable_reason TEXT NOT NULL DEFAULT ''
);`,
		`INSERT OR IGNORE INTO inference_publish (id) VALUES (1);`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate inference: %w", err)
		}
	}
	// A database made before published_revision existed gains it here.
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE inference_publish ADD COLUMN published_revision INTEGER NOT NULL DEFAULT 0`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		return fmt.Errorf("migrate inference: %w", err)
	}
	return nil
}

// inferenceCredential is one app key as the console holds it: its
// generation and the hex SHA-256 of its secret, never the secret.
// RetireAfter is 0 for a key with no retirement set.
type inferenceCredential struct {
	Generation  string `json:"generation"`
	Hash        string `json:"hash"`
	IssuedAt    int64  `json:"issued_at"`
	RetireAfter int64  `json:"retire_after"`
}

// inferenceAppRow is one inference_apps row. Sqid is the account's, read
// through accounts; "" when the account row is gone.
type inferenceAppRow struct {
	Lifetime    string
	AccountID   int64
	Sqid, App   string
	Enabled     bool
	Incarnation string
	Credentials []inferenceCredential

	Op                               int64
	Phase, IssuedDigest, SealedTo    string
	ResumeError                      string
	EnabledAt, DisabledAt, DriftedAt int64
	ResumeFailedAt                   int64
}

// inferencePublishState is the one inference_publish row.
type inferencePublishState struct {
	// Revision is the last attempt's; PublishedRevision the last
	// successful fenced Put's (0 for none), with PublishedHash and
	// PublishedAt.
	Revision, PublishedRevision            uint64
	ContentHash, Holding, PublishedHash    string
	UnsignableHash, UnsignableReason       string
	PublishedAt, BehindSince, BehindSeenAt int64
	RecoveredAt, PriceVersion, PublishDue  int64
	UnsignableAt                           int64
}

// inferenceAppSelect reads inference_apps rows (alias ia) with the
// account's sqid; scanInferenceApp reads one.
const inferenceAppSelect = `SELECT ia.lifetime, ia.account_id, COALESCE(acc.sqid, ''), ia.app, ia.enabled,
  ia.incarnation, ia.credentials, ia.op, ia.phase, ia.issued_digest, ia.sealed_to, ia.resume_error,
  ia.enabled_at, ia.disabled_at, ia.drifted_at, ia.resume_failed_at
FROM inference_apps ia LEFT JOIN accounts acc ON acc.id = ia.account_id`

// scanInferenceApp reads one row of inferenceAppSelect (rowScanner is
// legal_store.go's).
func scanInferenceApp(r rowScanner) (inferenceAppRow, error) {
	var row inferenceAppRow
	var enabled int64
	var creds string
	if err := r.Scan(&row.Lifetime, &row.AccountID, &row.Sqid, &row.App, &enabled,
		&row.Incarnation, &creds, &row.Op, &row.Phase, &row.IssuedDigest, &row.SealedTo, &row.ResumeError,
		&row.EnabledAt, &row.DisabledAt, &row.DriftedAt, &row.ResumeFailedAt); err != nil {
		return row, err
	}
	row.Enabled = enabled != 0
	if err := json.Unmarshal([]byte(creds), &row.Credentials); err != nil {
		return row, fmt.Errorf("inference_apps %s: credentials: %w", row.Lifetime, err)
	}
	return row, nil
}

func (s *Store) inferenceAppsWhere(ctx context.Context, where string, args ...any) ([]inferenceAppRow, error) {
	rows, err := s.db.QueryContext(ctx, inferenceAppSelect+` WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []inferenceAppRow
	for rows.Next() {
		row, err := scanInferenceApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// inferenceAppByName reads the live app's lifetime (apps.deleted_at = 0)
// and the inference_apps row keyed by it. The row is matched on the
// lifetime alone, so a row whose account or name no longer agrees with
// the apps row (a rename that slipped past Task 2) is still returned, and
// the caller sees the disagreement in AccountID and App. No live app is
// (nil, "", nil); a live app with no row is (nil, lifetime, nil).
func (s *Store) inferenceAppByName(ctx context.Context, accountID int64, app string) (*inferenceAppRow, string, error) {
	var lifetime string
	err := s.db.QueryRowContext(ctx, `SELECT lifetime FROM apps WHERE account_id = ? AND app = ? AND deleted_at = 0`,
		accountID, app).Scan(&lifetime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	row, err := scanInferenceApp(s.db.QueryRowContext(ctx, inferenceAppSelect+` WHERE ia.lifetime = ?`, lifetime))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, lifetime, nil
	}
	if err != nil {
		return nil, "", err
	}
	return &row, lifetime, nil
}

// inferenceAppsNotDone is every row whose last operation has not finished
// (phase config or publish), enabled or not, oldest operation first by
// lifetime order. Task 5's resume decides which to retry now.
func (s *Store) inferenceAppsNotDone(ctx context.Context) ([]inferenceAppRow, error) {
	return s.inferenceAppsWhere(ctx, `ia.phase <> 'done' ORDER BY ia.lifetime`)
}

// inferenceEnabledApps is every enabled row, live app or not; the
// projection's own join (Task 4) decides what is signed.
func (s *Store) inferenceEnabledApps(ctx context.Context) ([]inferenceAppRow, error) {
	return s.inferenceAppsWhere(ctx, `ia.enabled = 1 ORDER BY COALESCE(acc.sqid, ''), ia.app, ia.lifetime`)
}

// inferencePublishStateContext reads the one inference_publish row.
func (s *Store) inferencePublishStateContext(ctx context.Context) (inferencePublishState, error) {
	return readInferencePublishState(s.db.QueryRowContext(ctx, inferencePublishSelect))
}

// inferencePublishStateTx is inferencePublishStateContext inside tx.
func inferencePublishStateTx(ctx context.Context, tx *sql.Tx) (inferencePublishState, error) {
	return readInferencePublishState(tx.QueryRowContext(ctx, inferencePublishSelect))
}

const inferencePublishSelect = `SELECT revision, content_hash, holding, published_hash, unsignable_hash, unsignable_reason,
  published_at, behind_since, behind_seen_at, recovered_at, price_version, publish_due, unsignable_at, published_revision
FROM inference_publish WHERE id = 1`

func readInferencePublishState(r rowScanner) (inferencePublishState, error) {
	var p inferencePublishState
	var rev, pubRev int64
	err := r.Scan(&rev, &p.ContentHash, &p.Holding, &p.PublishedHash, &p.UnsignableHash, &p.UnsignableReason,
		&p.PublishedAt, &p.BehindSince, &p.BehindSeenAt, &p.RecoveredAt, &p.PriceVersion, &p.PublishDue, &p.UnsignableAt, &pubRev)
	if err != nil {
		return p, fmt.Errorf("inference_publish: %w", err)
	}
	if rev < 0 || pubRev < 0 {
		return p, fmt.Errorf("inference_publish: negative revision %d or published revision %d", rev, pubRev)
	}
	p.Revision, p.PublishedRevision = uint64(rev), uint64(pubRev)
	return p, nil
}

// inferenceDeleteOrphansContext deletes every inference_apps row whose
// lifetime names no apps row at all: an app removed by a path that skipped
// forgetAppTx and ReapAccount (Task 2). A trashed app's row (deleted_at
// != 0) is kept, so a restore brings the app back with its key; the
// projection never signs it meanwhile.
func (s *Store) inferenceDeleteOrphansContext(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM inference_apps
WHERE NOT EXISTS (SELECT 1 FROM apps a WHERE a.lifetime = inference_apps.lifetime)`)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// inferenceCreditIn is an operator's credit as the door read it. Currency
// is the requested one, "" when the operator named none. Amount is in
// micro-units of the account's inference currency.
type inferenceCreditIn struct {
	AccountSqid string
	Amount      inferencestore.Micro
	Currency    string
	Operator    string
	Note        string
}

// inferenceCredit is one inference_credits row.
type inferenceCredit struct {
	ID           string
	AccountSqid  string
	Amount       inferencestore.Micro
	Currency     string
	Operator     string
	Note         string
	CreatedAt    time.Time
	ImportedFrom uint64
}

// inferenceCreditStamp is created_at for t: Unix nanoseconds, so the
// signed authority.Credit.At (inferenceCreditAt) carries exactly the time
// the row holds, and recover imports it back unchanged (preflight F21).
func inferenceCreditStamp(t time.Time) int64 { return t.UnixNano() }

// inferenceCreditAt is the time a created_at value names, in UTC.
func inferenceCreditAt(stamp int64) time.Time { return time.Unix(0, stamp).UTC() }

// newInferenceCreditID is a fresh credit id: 16 bytes from crypto/rand as
// 32 lowercase hex. A restored console's new credits cannot collide with
// entries it lost (spec §8.8).
func newInferenceCreditID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func validInferenceCreditID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// checkInferenceAmount is the credit bounds: non-zero, |m| at most one
// million units, so no sum of entries nears int64.
func checkInferenceAmount(m inferencestore.Micro) error {
	switch {
	case m == 0:
		return errInferenceAmountZero
	case m > inferencestore.MaxAmount || m < -inferencestore.MaxAmount:
		return errInferenceAmountTooLarge
	}
	return nil
}

// insertInferenceCreditRowTx writes one credit row exactly as given, after
// the shape checks the table's CHECKs also hold: a well-formed id, an
// account, an amount within bounds and an offered currency. It applies no
// currency rule and no behind check; insertInferenceCreditTx is the
// operator's path, and recover (Task 7) imports through this directly.
func insertInferenceCreditRowTx(ctx context.Context, tx *sql.Tx, c inferenceCredit) error {
	if !validInferenceCreditID(c.ID) || c.AccountSqid == "" || c.CreatedAt.IsZero() {
		return errInferenceCreditShape
	}
	if err := checkInferenceAmount(c.Amount); err != nil {
		return err
	}
	if !inferenceCurrencyOffered(c.Currency) {
		return &inferenceCurrencyError{err: errInferenceCurrencyUnoffered, Currency: c.Currency}
	}
	if c.ImportedFrom > 1<<63-1 {
		return errInferenceCreditShape
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO inference_credits (id, account_sqid, amount, currency, operator, note, created_at, imported_from)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, c.AccountSqid, int64(c.Amount), c.Currency, c.Operator, c.Note,
		inferenceCreditStamp(c.CreatedAt), int64(c.ImportedFrom))
	return err
}

// insertInferenceCreditTx applies the inference currency rule (spec §8.1)
// and writes one operator credit, all inside tx, which the caller commits.
//
//   - behind_since != 0 is errInferenceBehind.
//   - The account's inference currency, if set, is the credit's; a
//     requested currency that differs is errInferenceCurrencyFixed.
//   - If unset, the currency is the requested one, else billingCurrency
//     (read by the caller from billing_accounts before tx), else
//     errInferenceCurrencyNeeded; it must be offered; the inference_accounts
//     row is inserted, fixing it, before the credit.
//
// It never reads or writes billing_accounts. A refusal writes nothing.
func insertInferenceCreditTx(ctx context.Context, tx *sql.Tx, c inferenceCreditIn, billingCurrency string, now time.Time) (inferenceCredit, error) {
	if c.AccountSqid == "" {
		return inferenceCredit{}, errInferenceCreditShape
	}
	if err := checkInferenceAmount(c.Amount); err != nil {
		return inferenceCredit{}, err
	}
	if c.Currency != "" && !inferenceCurrencyOffered(c.Currency) {
		return inferenceCredit{}, &inferenceCurrencyError{err: errInferenceCurrencyUnoffered, Currency: c.Currency}
	}
	var behind int64
	if err := tx.QueryRowContext(ctx, `SELECT behind_since FROM inference_publish WHERE id = 1`).Scan(&behind); err != nil {
		return inferenceCredit{}, fmt.Errorf("inference_publish: %w", err)
	}
	if behind != 0 {
		return inferenceCredit{}, errInferenceBehind
	}

	var fixed string
	err := tx.QueryRowContext(ctx, `SELECT currency FROM inference_accounts WHERE account_sqid = ?`, c.AccountSqid).Scan(&fixed)
	switch {
	case err == nil:
		if c.Currency != "" && c.Currency != fixed {
			return inferenceCredit{}, &inferenceCurrencyError{err: errInferenceCurrencyFixed, Currency: fixed}
		}
	case errors.Is(err, sql.ErrNoRows):
		fixed = c.Currency
		if fixed == "" {
			fixed = billingCurrency
		}
		if fixed == "" {
			return inferenceCredit{}, errInferenceCurrencyNeeded
		}
		if !inferenceCurrencyOffered(fixed) {
			return inferenceCredit{}, &inferenceCurrencyError{err: errInferenceCurrencyUnoffered, Currency: fixed}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO inference_accounts (account_sqid, currency, fixed_at) VALUES (?, ?, ?)`,
			c.AccountSqid, fixed, now.Unix()); err != nil {
			return inferenceCredit{}, err
		}
	default:
		return inferenceCredit{}, err
	}

	id, err := newInferenceCreditID()
	if err != nil {
		return inferenceCredit{}, err
	}
	out := inferenceCredit{ID: id, AccountSqid: c.AccountSqid, Amount: c.Amount, Currency: fixed,
		Operator: c.Operator, Note: c.Note, CreatedAt: inferenceCreditAt(inferenceCreditStamp(now))}
	if err := insertInferenceCreditRowTx(ctx, tx, out); err != nil {
		return inferenceCredit{}, err
	}
	return out, nil
}
