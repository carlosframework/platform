package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Process sizes, storage half (#1743, spec §6.2 and §6.8). Three tables:
//
//   - app_process_sizes is the wanted state: one row per (app lifetime,
//     process). The lifetime is the identity a purge ends and a rename or a
//     move keeps (apps.lifetime), so a recreated app of the same name starts
//     with none and a renamed app keeps its own. Only the process-size door
//     writes it, in the transaction that records the signed revision.
//   - app_process_size_publication is the publication state, one row per app
//     lifetime (processsizepub.go). No row is psStateNone. A row is written
//     only by compare-and-set on the state that was read.
//   - app_process_sizes_tracked is the marker (Paul's ruling F2,
//     2026-12-08): one row per app lifetime that has ever had a process
//     size set (the door) or adopted (a bucket record carrying one,
//     adoptAppPolicyTx). It is written in the transaction that first
//     writes a size, never cleared while the lifetime lives, and read with
//     the ordinary policy row (AppPolicyRecordContext), so an app without
//     it is untracked: its policy writes and re-signs read neither of the
//     two tables above, exactly as before #1743. No older console knows
//     the table, so none can clear it.
//   - console_obligations holds what the deployment owes whatever its apps
//     do next. One row is used, the process sizes' console floor: created in
//     the transaction of the first process size, confirmed once the floor
//     key is in the bucket, and never deleted. It has no lifetime and no
//     app, so clearing every size or purging the app leaves it. It also
//     keeps whether the door has told an operator of the confirmation
//     (announced_at), so the first-use notice is given once, whichever
//     call confirmed it.
//
// The first three follow the app row: every path that deletes one forgets
// the dead lifetime's rows in the same transaction (forgetDeadLifetimesTx),
// and the sweep is the backstop for a row an older console deleted. A purge
// or a recreated app (a new lifetime) therefore starts untracked.
//
// None of the four carries an app name or an account, and each is
// classified NonApp in claimSQLTables. A host-claim console refuses process
// sizes, so there it writes only the obligation.

// processSizesFloorObligation is the one row of console_obligations.
const processSizesFloorObligation = "process-sizes-floor"

var (
	// errProcessSizePublicationMoved is setProcessSizePublicationTx's
	// refusal: the stored state is no longer the one the caller read. The
	// caller rolls its transaction back, reads again and applies its event
	// to what it finds.
	errProcessSizePublicationMoved = errors.New("console: process size publication state moved")
	// errFloorObligationNone is ConfirmFloorObligation with no row to
	// confirm: no process size was ever set here.
	errFloorObligationNone = errors.New("console: no process sizes floor obligation to confirm")
)

// migrateProcessSizes creates the four tables. Additive and idempotent.
func (s *Store) migrateProcessSizes() error {
	// Migrations run at open, before any request: there is no caller's
	// context to pass on.
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS app_process_sizes (
  lifetime TEXT NOT NULL,
  process  TEXT NOT NULL,
  size     TEXT NOT NULL,
  set_at   INTEGER NOT NULL,
  set_by   TEXT NOT NULL,
  PRIMARY KEY (lifetime, process)
);`,
		// missing and removed are JSON arrays of strings, '' for none.
		// detected_at and confirmed_at are Unix seconds, 0 for none.
		`CREATE TABLE IF NOT EXISTS app_process_size_publication (
  lifetime     TEXT PRIMARY KEY,
  state        TEXT NOT NULL,
  revision     INTEGER NOT NULL DEFAULT 0,
  detected_at  INTEGER NOT NULL DEFAULT 0,
  confirmed_at INTEGER NOT NULL DEFAULT 0,
  missing      TEXT NOT NULL DEFAULT '',
  removed      TEXT NOT NULL DEFAULT '',
  absent       INTEGER NOT NULL DEFAULT 0
);`,
		`CREATE TABLE IF NOT EXISTS console_obligations (
  name         TEXT PRIMARY KEY,
  created_at   INTEGER NOT NULL,
  confirmed_at INTEGER NOT NULL DEFAULT 0
);`,
		// tracked_at is Unix seconds: when the lifetime was first tracked.
		`CREATE TABLE IF NOT EXISTS app_process_sizes_tracked (
  lifetime   TEXT PRIMARY KEY,
  tracked_at INTEGER NOT NULL
);`,
		// A lifetime that already has a wanted size or a publication state
		// (a database a build from before the marker wrote) is tracked.
		// Idempotent, and it only ever adds.
		`INSERT INTO app_process_sizes_tracked (lifetime, tracked_at)
SELECT DISTINCT lifetime, CAST(strftime('%s', 'now') AS INTEGER) FROM (
  SELECT lifetime FROM app_process_sizes UNION SELECT lifetime FROM app_process_size_publication)
WHERE lifetime != ''
ON CONFLICT (lifetime) DO NOTHING;`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	// Additive: when the door's first-use notice was given (0 for not yet).
	// A second start finds the column and carries on, as the ALTER list of
	// migrate does.
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE console_obligations ADD COLUMN announced_at INTEGER NOT NULL DEFAULT 0;`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	return nil
}

// ---- the wanted sizes -------------------------------------------------------

// AppProcessSizes is the lifetime of the app now under (accountID, app) and
// its process sizes by process name. An app that is trashed, or that does
// not exist, gives "" and nil: it has no sizes to publish. An app with no
// process size gives its lifetime and nil. A read.
func (s *Store) AppProcessSizes(ctx context.Context, accountID int64, app string) (lifetime string, sizes map[string]string, err error) {
	// One statement, so the lifetime and its rows are from one moment.
	rows, err := s.db.QueryContext(ctx, `SELECT apps.lifetime, p.process, p.size
FROM apps LEFT JOIN app_process_sizes p ON p.lifetime = apps.lifetime
WHERE apps.account_id = ? AND apps.app = ? AND apps.deleted_at = 0 AND apps.lifetime != ''`, accountID, app)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var process, size sql.NullString
		if err := rows.Scan(&lifetime, &process, &size); err != nil {
			return "", nil, err
		}
		if !process.Valid {
			continue
		}
		if sizes == nil {
			sizes = map[string]string{}
		}
		sizes[process.String] = size.String
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	return lifetime, sizes, nil
}

// appProcessSizesTx is the process sizes of lifetime as tx sees them, nil
// for none: for the door, which decides inside its transaction.
func appProcessSizesTx(ctx context.Context, tx *sql.Tx, lifetime string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT process, size FROM app_process_sizes WHERE lifetime = ?`, lifetime)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sizes map[string]string
	for rows.Next() {
		var process, size string
		if err := rows.Scan(&process, &size); err != nil {
			return nil, err
		}
		if sizes == nil {
			sizes = map[string]string{}
		}
		sizes[process] = size
	}
	return sizes, rows.Err()
}

// setAppProcessSizeTx sets, inside tx, the size of one process of the app
// lifetime; size "" deletes the row. A lifetime that names no app row is
// errAppLifetimeNone and writes nothing, so a write that raced a purge
// cannot leave a row behind. The caller has checked the process and the
// size: nothing here knows what a worker or a fleet size is.
func setAppProcessSizeTx(ctx context.Context, tx *sql.Tx, lifetime, process, size, by string, now time.Time) error {
	if lifetime == "" {
		return errAppLifetimeNone
	}
	if size == "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM app_process_sizes WHERE lifetime = ? AND process = ?`, lifetime, process)
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO app_process_sizes (lifetime, process, size, set_at, set_by)
SELECT ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM apps WHERE lifetime = ?)
ON CONFLICT (lifetime, process) DO UPDATE SET size = excluded.size, set_at = excluded.set_at, set_by = excluded.set_by`,
		lifetime, process, size, now.Unix(), by, lifetime)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errAppLifetimeNone
	}
	return nil
}

// ProcessSizeApps lists every app that has a process size, by its account's
// sqid, ordered. A trashed app is listed: its sizes come back with a
// restore, so they still count as in use. A read.
func (s *Store) ProcessSizeApps(ctx context.Context) ([]AppRef, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT accounts.sqid, apps.app
FROM apps JOIN accounts ON accounts.id = apps.account_id
WHERE EXISTS (SELECT 1 FROM app_process_sizes p WHERE p.lifetime = apps.lifetime)
ORDER BY accounts.sqid, apps.app`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppRef
	for rows.Next() {
		var r AppRef
		if err := rows.Scan(&r.Sqid, &r.App); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- the publication state --------------------------------------------------

// ProcessSizePublication is the publication state of the app lifetime; no
// row is the zero value, psStateNone. A read.
func (s *Store) ProcessSizePublication(ctx context.Context, lifetime string) (psPublication, error) {
	return processSizePublicationQ(ctx, s.db, lifetime)
}

// processSizePublicationTx is ProcessSizePublication inside tx.
func processSizePublicationTx(ctx context.Context, tx *sql.Tx, lifetime string) (psPublication, error) {
	return processSizePublicationQ(ctx, tx, lifetime)
}

func processSizePublicationQ(ctx context.Context, q rowQuerier, lifetime string) (psPublication, error) {
	var p psPublication
	var state, missing, removed string
	var rev, detected, confirmed int64
	var absent int
	err := q.QueryRowContext(ctx, `SELECT state, revision, detected_at, confirmed_at, missing, removed, absent
FROM app_process_size_publication WHERE lifetime = ?`, lifetime).Scan(&state, &rev, &detected, &confirmed, &missing, &removed, &absent)
	if errors.Is(err, sql.ErrNoRows) {
		return psPublication{}, nil
	}
	if err != nil {
		return psPublication{}, err
	}
	p.State = psState(state)
	// A stored state this build does not know is refused, not guessed at:
	// the transition function would leave it alone and nothing would say why.
	if !p.State.valid() || p.State == psStateNone || rev < 0 {
		return psPublication{}, fmt.Errorf("console: process size publication of lifetime %s: unknown state %q at revision %d", lifetime, state, rev)
	}
	p.Revision, p.Absent = uint64(rev), absent != 0
	p.DetectedAt, p.ConfirmedAt = psTime(detected), psTime(confirmed)
	if p.Missing, err = psList(missing); err != nil {
		return psPublication{}, fmt.Errorf("console: process size publication of lifetime %s: missing: %w", lifetime, err)
	}
	if p.Removed, err = psList(removed); err != nil {
		return psPublication{}, fmt.Errorf("console: process size publication of lifetime %s: removed: %w", lifetime, err)
	}
	return p, nil
}

// psTime is a stored Unix time; 0 is the zero time.
func psTime(unix int64) time.Time {
	if unix == 0 {
		return time.Time{}
	}
	return time.Unix(unix, 0)
}

// psUnix is the stored form of t: whole seconds, 0 for the zero time.
func psUnix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// psList decodes a stored list; the empty string is none.
func psList(stored string) ([]string, error) {
	if stored == "" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(stored), &out); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// psListText is the stored form of list.
func psListText(list []string) (string, error) {
	if len(list) == 0 {
		return "", nil
	}
	b, err := json.Marshal(list)
	return string(b), err
}

// psExecer is what a compare-and-set needs; a Store handle and a
// transaction both have it.
type psExecer interface {
	rowQuerier
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// compareAndSetProcessSizePublication writes next as the publication state
// of the app lifetime, only while the stored row is the one was names: the
// same state and revision, confirmed or not as was is, and the same
// detection time, lists and absent flag. Confirmed-or-not is what tells a
// confirmed removal from an unconfirmed one, which share a state and can
// share a revision. The evidence fields are compared because an observation
// of an open incident adds to the lists, and an observation of owed flips
// absent, without moving the state or the revision: a reader that was
// overtaken must not write its older evidence over the newer. They are
// compared in their stored form, so was is exact when it came from a read.
// Each case is one statement, so the comparison and the write are one step.
//
// It answers false, and writes nothing, when the stored state has moved.
// A lifetime that names no app row is errAppLifetimeNone: a write that
// raced a purge leaves no row behind.
func compareAndSetProcessSizePublication(ctx context.Context, ex psExecer, lifetime string, was, next psPublication) (bool, error) {
	if lifetime == "" {
		return false, errAppLifetimeNone
	}
	if !next.State.valid() {
		return false, fmt.Errorf("console: process size publication: unknown state %q", next.State)
	}
	if next.Revision > 1<<63-1 {
		return false, fmt.Errorf("console: process size publication: revision %d out of range", next.Revision)
	}
	missing, err := psListText(next.Missing)
	if err != nil {
		return false, err
	}
	removed, err := psListText(next.Removed)
	if err != nil {
		return false, err
	}
	wasMissing, err := psListText(was.Missing)
	if err != nil {
		return false, err
	}
	wasRemoved, err := psListText(was.Removed)
	if err != nil {
		return false, err
	}
	// The stored row was names, after "WHERE lifetime = ? AND".
	const isWas = `state = ? AND revision = ? AND (confirmed_at != 0) = ?
  AND detected_at = ? AND missing = ? AND removed = ? AND absent = ?`
	wasArgs := []any{lifetime, string(was.State), int64(was.Revision), boolInt(!was.ConfirmedAt.IsZero()),
		psUnix(was.DetectedAt), wasMissing, wasRemoved, boolInt(was.Absent)}
	var res sql.Result
	switch {
	case was.State == psStateNone && next.State == psStateNone:
		// Nothing to write: the swap holds while there is still no row.
		var n int
		if err := ex.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_process_size_publication WHERE lifetime = ?`, lifetime).Scan(&n); err != nil {
			return false, err
		}
		return n == 0, nil
	case was.State == psStateNone:
		res, err = ex.ExecContext(ctx, `INSERT INTO app_process_size_publication (lifetime, state, revision, detected_at, confirmed_at, missing, removed, absent)
SELECT ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM apps WHERE lifetime = ?)
ON CONFLICT (lifetime) DO NOTHING`,
			lifetime, string(next.State), int64(next.Revision), psUnix(next.DetectedAt), psUnix(next.ConfirmedAt), missing, removed, boolInt(next.Absent), lifetime)
	case next.State == psStateNone:
		res, err = ex.ExecContext(ctx, `DELETE FROM app_process_size_publication
WHERE lifetime = ? AND `+isWas, wasArgs...)
	default:
		res, err = ex.ExecContext(ctx, `UPDATE app_process_size_publication
SET state = ?, revision = ?, detected_at = ?, confirmed_at = ?, missing = ?, removed = ?, absent = ?
WHERE lifetime = ? AND `+isWas,
			append([]any{string(next.State), int64(next.Revision), psUnix(next.DetectedAt), psUnix(next.ConfirmedAt), missing, removed, boolInt(next.Absent)}, wasArgs...)...)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	if was.State == psStateNone {
		// The insert wrote nothing: a row is there already (the swap is
		// lost), or no app row names the lifetime.
		var live int
		if err := ex.QueryRowContext(ctx, `SELECT COUNT(*) FROM apps WHERE lifetime = ?`, lifetime).Scan(&live); err != nil {
			return false, err
		}
		if live == 0 {
			return false, errAppLifetimeNone
		}
	}
	return false, nil
}

// setProcessSizePublicationTx writes next as the publication state of the
// app lifetime inside tx: the transaction that also changes the record (the
// door's, and a repair's at a new revision). It is the same compare-and-set
// as every other write of the state (pre-flight ruling C9): was is the
// state the caller read before the transaction and applied its event to.
// When the stored state has moved it is errProcessSizePublicationMoved and
// the caller rolls the whole transaction back.
func setProcessSizePublicationTx(ctx context.Context, tx *sql.Tx, lifetime string, was, next psPublication) error {
	swapped, err := compareAndSetProcessSizePublication(ctx, tx, lifetime, was, next)
	if err != nil {
		return err
	}
	if !swapped {
		return errProcessSizePublicationMoved
	}
	return nil
}

// CompareAndSetProcessSizePublication writes next as the publication state
// of the app lifetime only while the stored state is still was: every write
// outside a record transaction goes through it (the policy GET, the re-sign
// and the confirmation of a publication). swapped false means another
// writer got there first and nothing was written: the caller reads the
// state again and applies its event to that.
func (s *Store) CompareAndSetProcessSizePublication(claimContext context.Context, lifetime string, was, next psPublication) (claimResult0 bool, claimResult1 error) {
	// The table is keyed by lifetime and names no app (NonApp in
	// claimSQLTables), so there is no app scope to admit.
	claimResult1 = s.withAutoAppSQL(claimContext, 0, "", "sql.CompareAndSetProcessSizePublication", func(claimView *Store) error {
		claimResult0, claimResult1 = claimView.claimRawCompareAndSetProcessSizePublication(claimContext, lifetime, was, next)
		return claimResult1
	})
	return
}

func (s *Store) claimRawCompareAndSetProcessSizePublication(ctx context.Context, lifetime string, was, next psPublication) (bool, error) {
	return compareAndSetProcessSizePublication(ctx, s.db, lifetime, was, next)
}

// AppProcessSizePublication is one live app's publication state, by its
// account's sqid.
type AppProcessSizePublication struct {
	Sqid, App   string
	Publication psPublication
}

// ProcessSizePublications lists the publication state of every live app
// that has one stored and is not published, ordered by account and app: the
// states an operator is shown (psPublication.view). A deployment with no
// process size has no row, so this is one empty local read. A read.
func (s *Store) ProcessSizePublications(ctx context.Context) ([]AppProcessSizePublication, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT accounts.sqid, apps.app, apps.lifetime
FROM app_process_size_publication p
JOIN apps ON apps.lifetime = p.lifetime AND apps.deleted_at = 0
JOIN accounts ON accounts.id = apps.account_id
WHERE p.state != ?
ORDER BY accounts.sqid, apps.app`, string(psStatePublished))
	if err != nil {
		return nil, err
	}
	var out []AppProcessSizePublication
	var lifetimes []string
	for rows.Next() {
		var r AppProcessSizePublication
		var lifetime string
		if err := rows.Scan(&r.Sqid, &r.App, &lifetime); err != nil {
			rows.Close()
			return nil, err
		}
		out, lifetimes = append(out, r), append(lifetimes, lifetime)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	// Closed before the per-app reads: the store has one connection.
	rows.Close()
	for i, lifetime := range lifetimes {
		if out[i].Publication, err = s.ProcessSizePublication(ctx, lifetime); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// forgetDeadProcessSizesTx removes, inside tx, the process sizes, the
// publication state and the tracked marker of every app lifetime that no
// longer names an app row. It is forgetDeadLifetimesTx's share for these
// tables, and it never touches console_obligations.
func forgetDeadProcessSizesTx(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		`DELETE FROM app_process_sizes
WHERE NOT EXISTS (SELECT 1 FROM apps WHERE apps.lifetime = app_process_sizes.lifetime)`,
		`DELETE FROM app_process_size_publication
WHERE NOT EXISTS (SELECT 1 FROM apps WHERE apps.lifetime = app_process_size_publication.lifetime)`,
		`DELETE FROM app_process_sizes_tracked
WHERE NOT EXISTS (SELECT 1 FROM apps WHERE apps.lifetime = app_process_sizes_tracked.lifetime)`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// ---- the tracked marker -----------------------------------------------------

// trackProcessSizesTx marks, inside tx, the app lifetime as tracked (ruling
// F2): it writes only the first time, and a lifetime that names no app row
// is left untracked, so a write that raced a purge leaves no marker.
func trackProcessSizesTx(ctx context.Context, tx *sql.Tx, lifetime string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO app_process_sizes_tracked (lifetime, tracked_at)
SELECT ?, ? WHERE ? != '' AND EXISTS (SELECT 1 FROM apps WHERE lifetime = ?)
ON CONFLICT (lifetime) DO NOTHING`, lifetime, now.Unix(), lifetime, lifetime)
	return err
}

// trackAppProcessSizesTx is trackProcessSizesTx for the live app under
// (accountID, app), for a writer that holds no lifetime (an adoption).
func trackAppProcessSizesTx(ctx context.Context, tx *sql.Tx, accountID int64, app string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO app_process_sizes_tracked (lifetime, tracked_at)
SELECT lifetime, ? FROM apps WHERE account_id = ? AND app = ? AND deleted_at = 0 AND lifetime != ''
ON CONFLICT (lifetime) DO NOTHING`, now.Unix(), accountID, app)
	return err
}

// AppLifetimeTracked is AppLifetime with the lifetime's marker, in one
// read: for the policy GET, which must know whether to read the size
// tables before it reads the bucket (processSizeSeenBefore).
func (s *Store) AppLifetimeTracked(ctx context.Context, accountID int64, app string) (lifetime string, trashed, tracked bool, err error) {
	var deletedAt int64
	err = s.db.QueryRowContext(ctx, `SELECT a.lifetime, a.deleted_at,
  EXISTS (SELECT 1 FROM app_process_sizes_tracked t WHERE t.lifetime = a.lifetime AND a.lifetime != '')
FROM apps a WHERE a.account_id = ? AND a.app = ?`, accountID, app).Scan(&lifetime, &deletedAt, &tracked)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && lifetime == "") {
		return "", false, false, errAppLifetimeNone
	}
	if err != nil {
		return "", false, false, err
	}
	return lifetime, deletedAt != 0, tracked, nil
}

// ---- the first-use obligation -----------------------------------------------

// ensureFloorObligationTx records, inside tx, that this deployment owes the
// process sizes' console floor (spec §6.8). The door calls it in the
// transaction of every setting, and it writes only the first time: an
// existing row, confirmed or not, is left as it is.
func ensureFloorObligationTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO console_obligations (name, created_at) VALUES (?, ?)
ON CONFLICT (name) DO NOTHING`, processSizesFloorObligation, now.Unix())
	return err
}

// FloorObligation reports whether the deployment owes the console floor
// (exists) and whether the floor key is known to be in the bucket
// (confirmed). A read.
func (s *Store) FloorObligation(ctx context.Context) (exists, confirmed bool, err error) {
	var at int64
	err = s.db.QueryRowContext(ctx, `SELECT confirmed_at FROM console_obligations WHERE name = ?`, processSizesFloorObligation).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, at != 0, nil
}

// ConfirmFloorObligation marks the obligation met: the floor key is in the
// bucket. confirmedNow is true for the one call that changed the row, so of
// two callers that both found it unconfirmed exactly one is told it was
// first. Repeating it changes nothing, reports false, and the first
// confirmation's time stays. With no obligation it is
// errFloorObligationNone.
func (s *Store) ConfirmFloorObligation(claimContext context.Context, now time.Time) (claimResult0 bool, claimResult1 error) {
	// The row is the deployment's and names no app (NonApp in
	// claimSQLTables), so there is no app scope to admit.
	claimResult1 = s.withAutoAppSQL(claimContext, 0, "", "sql.ConfirmFloorObligation", func(claimView *Store) error {
		claimResult0, claimResult1 = claimView.claimRawConfirmFloorObligation(claimContext, now)
		return claimResult1
	})
	return
}

func (s *Store) claimRawConfirmFloorObligation(ctx context.Context, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE console_obligations SET confirmed_at = ?
WHERE name = ? AND confirmed_at = 0`, now.Unix(), processSizesFloorObligation)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	// Nothing changed: the row is already confirmed, or there is none. It
	// is never deleted, so this second read cannot see it go.
	exists, _, err := s.FloorObligation(ctx)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, errFloorObligationNone
	}
	return false, nil
}

// AnnounceFloorObligation marks the confirmed obligation as told to an
// operator: the process-size door calls it for each reply it is about to
// answer 200. announcedNow is true for the one call that changed the row,
// so the first-use notice is given on the first success after the
// confirmation, whichever call confirmed it (the door, or the re-sign
// pass), and never again. With no obligation, or one not yet confirmed, it
// changes nothing and reports false.
func (s *Store) AnnounceFloorObligation(claimContext context.Context, now time.Time) (claimResult0 bool, claimResult1 error) {
	// The row is the deployment's and names no app (NonApp in
	// claimSQLTables), so there is no app scope to admit.
	claimResult1 = s.withAutoAppSQL(claimContext, 0, "", "sql.AnnounceFloorObligation", func(claimView *Store) error {
		claimResult0, claimResult1 = claimView.claimRawAnnounceFloorObligation(claimContext, now)
		return claimResult1
	})
	return
}

func (s *Store) claimRawAnnounceFloorObligation(ctx context.Context, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE console_obligations SET announced_at = ?
WHERE name = ? AND confirmed_at != 0 AND announced_at = 0`, now.Unix(), processSizesFloorObligation)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ---- the record transactions ------------------------------------------------

// policyAuditEvent is the audit row of a policy change: the fields
// auditRequired persists (Store.RecordEvent). The process-size door and a
// repair insert theirs in the transaction that makes the change
// (insertAuditTx), so a write that fails leaves no row.
type policyAuditEvent struct {
	AccountID                    int64
	App, Address, Action, Detail string
	At                           time.Time
}

// insertAuditTx appends ev to the audit log inside tx: the row
// Store.RecordEvent writes.
func insertAuditTx(ctx context.Context, tx *sql.Tx, ev policyAuditEvent) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit
  (account_id, app, address, action, target_type, target, message, detail, created_at)
VALUES (?, ?, ?, ?, '', '', '', ?, ?)`, ev.AccountID, ev.App, ev.Address, ev.Action, ev.Detail, ev.At.Unix())
	return err
}

// recordAppPolicyTx is Store.RecordAppPolicy inside tx: rev and its signed
// bytes when rev is above the row's revision, else errAppPolicyRevisionUsed.
func recordAppPolicyTx(ctx context.Context, tx *sql.Tx, accountID int64, app string, rev uint64, wire []byte) error {
	if err := appPolicyRevisionOK(rev); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO app_policy_revisions (account_id, app, revision, wire, pending) VALUES (?, ?, ?, ?, 1)
ON CONFLICT (account_id, app) DO UPDATE SET revision = excluded.revision, wire = excluded.wire, pending = 1
WHERE app_policy_revisions.revision < excluded.revision`, accountID, app, int64(rev), wire)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errAppPolicyRevisionUsed
	}
	return nil
}

// RecordPolicyWithProcessSize is the process-size door's one transaction
// (spec §6.2): the wanted row (size "" deletes it), the audit row, the
// first-use obligation when setting, the publication state, and the
// recorded revision as RecordAppPolicy writes it. It commits all of them or
// none. The state is written by compare-and-set on was, the state the
// caller read from the store and applied its events to (pre-flight ruling
// C9): errProcessSizePublicationMoved means it moved, and nothing was
// written. The revision is recorded last, so a revision another writer took
// (errAppPolicyRevisionUsed) rolls back everything before it. before is
// the audit rows inserted ahead of audit in the same transaction: the sizes
// the revision removes because the policy it builds on carried them and the
// table did not (PZ-38), and the wanted sizes it puts back because that
// policy lacked them (PZ-28).
func (s *Store) RecordPolicyWithProcessSize(claimContext context.Context, accountID int64, app string, rev uint64, wire []byte,
	lifetime, process, size, by string, was, pub psPublication, audit policyAuditEvent, before []policyAuditEvent, now time.Time) (claimResult0 error) {
	audits := append(append([]policyAuditEvent{}, before...), audit)
	claimResult0 = s.withAutoAppSQL(claimContext, accountID, app, "sql.RecordPolicyWithProcessSize", func(claimView *Store) error {
		claimResult0 = claimView.claimRawRecordPolicy(claimContext, accountID, app, rev, wire, lifetime, was, pub, audits,
			func(tx *sql.Tx) error {
				if err := setAppProcessSizeTx(claimContext, tx, lifetime, process, size, by, now); err != nil {
					return err
				}
				if size == "" {
					return nil
				}
				return ensureFloorObligationTx(claimContext, tx, now)
			})
		return claimResult0
	})
	return
}

// RecordPolicyAndPublication is RecordPolicyWithProcessSize without a
// change of the table: the recorded revision and the publication state,
// with audit when it is not nil, in one transaction. A policy PUT of an app
// with a process size or a publication state uses it with no audit (its own
// is written before it signs, auditRequired); a repair uses it with its
// audit row.
func (s *Store) RecordPolicyAndPublication(claimContext context.Context, accountID int64, app string, rev uint64, wire []byte,
	lifetime string, was, pub psPublication, audit *policyAuditEvent) (claimResult0 error) {
	var audits []policyAuditEvent
	if audit != nil {
		audits = []policyAuditEvent{*audit}
	}
	claimResult0 = s.withAutoAppSQL(claimContext, accountID, app, "sql.RecordPolicyAndPublication", func(claimView *Store) error {
		claimResult0 = claimView.claimRawRecordPolicy(claimContext, accountID, app, rev, wire, lifetime, was, pub, audits, nil)
		return claimResult0
	})
	return
}

// claimRawRecordPolicy is the transaction both record writers run: table
// (the wanted row and the obligation, nil for none), the tracked marker,
// the audit row, the publication state, then the revision.
func (s *Store) claimRawRecordPolicy(ctx context.Context, accountID int64, app string, rev uint64, wire []byte,
	lifetime string, was, pub psPublication, audits []policyAuditEvent, table func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if table != nil {
		if err := table(tx); err != nil {
			return err
		}
	}
	// Every tracked recording marks the lifetime (ruling F2): the door's
	// first set, and a write or repair of a policy that carried a size the
	// marker did not yet know (a record an older writer adopted).
	if err := trackProcessSizesTx(ctx, tx, lifetime, time.Now()); err != nil {
		return err
	}
	for _, audit := range audits {
		if err := insertAuditTx(ctx, tx, audit); err != nil {
			return err
		}
	}
	if err := setProcessSizePublicationTx(ctx, tx, lifetime, was, pub); err != nil {
		return err
	}
	if err := recordAppPolicyTx(ctx, tx, accountID, app, rev, wire); err != nil {
		return err
	}
	return tx.Commit()
}
