package console

// The app policy, storage half (#328, #329). Once a revision is recorded the
// console's table is the authority for its content, as the door keys'
// database is (doorkeys_store.go): the door records the signed bytes before
// it writes them to the bucket, so a write whose reply is lost, or a bucket
// writer that puts an older record back, can never leave the console
// building on, or re-signing, content older than what it last signed.
//
// One row per app: the last recorded revision, its signed bytes, the bucket
// ETag the row last matched (synced_etag) and whether a publication of the
// recorded bytes is still unconfirmed (pending). Revisions only rise. A
// recorded revision is never recorded again, so a revision number never
// names two contents. The purge leaves the row, so a recreated app's first
// policy is above every record its predecessor had.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var (
	// errAppPolicyRevisionUsed is RecordAppPolicy's refusal of a revision at
	// or below the one already recorded.
	errAppPolicyRevisionUsed = errors.New("console: app policy revision already used")
	// errAppPolicyRevisionMoved is SyncedAppPolicy's and ResignAppPolicy's
	// refusal when the recorded revision is no longer the one named.
	errAppPolicyRevisionMoved = errors.New("console: app policy revision moved")
)

// migrateAppPolicy creates the revision table. Additive and idempotent,
// called from Store.migrate.
func (s *Store) migrateAppPolicy() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS app_policy_revisions (
  account_id  INTEGER NOT NULL,
  app         TEXT NOT NULL,
  revision    INTEGER NOT NULL,
  wire        BLOB NOT NULL,
  synced_etag TEXT NOT NULL DEFAULT '',
  pending     INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (account_id, app)
);`)
	return err
}

// AppPolicyRow is one app's recorded policy. SyncedETag is the bucket ETag
// the row last matched: the ETag this console's publication of Wire got
// back, or that of a bucket record it adopted; "" when no publication of
// this row is confirmed. Pending is true while signed bytes are recorded
// whose publication is not yet confirmed; false with SyncedETag "" is a
// confirmed absence.
type AppPolicyRow struct {
	AccountID  int64
	Sqid, App  string
	Revision   uint64
	Wire       []byte
	SyncedETag string
	Pending    bool
	// ProcessSizesTracked: the live app under this name has had a process
	// size set or adopted in its lifetime (#1743, ruling F2;
	// app_process_sizes_tracked). Read with the row, never cleared.
	ProcessSizesTracked bool
}

// appPolicyRevisionOK refuses a revision SQLite's signed INTEGER cannot hold,
// and revision 0, which no signed record carries.
func appPolicyRevisionOK(rev uint64) error {
	if rev == 0 || rev > 1<<63-1 {
		return fmt.Errorf("console: app policy revision %d out of range", rev)
	}
	return nil
}

// AppPolicyRecordContext is the app's row: the zero row (Revision 0) and a
// nil error when there is none. ProcessSizesTracked is read in the same
// statement, row or no row (a renamed app's new name has none yet): the
// live app's lifetime is marked (#1743, ruling F2). A read: it takes no app
// mutation.
func (s *Store) AppPolicyRecordContext(ctx context.Context, accountID int64, app string) (AppPolicyRow, error) {
	row := AppPolicyRow{AccountID: accountID, App: app}
	var rev sql.NullInt64
	var pending sql.NullInt64
	var sqid, etag sql.NullString
	var wire []byte
	err := s.db.QueryRowContext(ctx, `SELECT a.sqid, r.revision, r.wire, r.synced_etag, r.pending,
  EXISTS (SELECT 1 FROM apps p JOIN app_process_sizes_tracked t ON t.lifetime = p.lifetime
    WHERE p.account_id = k.account_id AND p.app = k.app AND p.deleted_at = 0 AND p.lifetime != '')
FROM (SELECT ? AS account_id, ? AS app) k
LEFT JOIN app_policy_revisions r ON r.account_id = k.account_id AND r.app = k.app
LEFT JOIN accounts a ON a.id = r.account_id`, accountID, app).Scan(&sqid, &rev, &wire, &etag, &pending, &row.ProcessSizesTracked)
	if err != nil {
		return AppPolicyRow{}, err
	}
	if !rev.Valid {
		return row, nil
	}
	row.Sqid, row.Revision, row.Wire, row.SyncedETag, row.Pending = sqid.String, uint64(rev.Int64), wire, etag.String, pending.Int64 != 0
	return row, nil
}

// AppPolicyRowsContext is every row whose publication was confirmed or is
// still pending, each with its account's sqid: the live policies as far as
// this console knows, without listing the bucket. A read.
func (s *Store) AppPolicyRowsContext(ctx context.Context) ([]AppPolicyRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.account_id, a.sqid, r.app, r.revision, r.wire, r.synced_etag, r.pending
FROM app_policy_revisions r JOIN accounts a ON a.id = r.account_id
WHERE r.synced_etag != '' OR r.pending = 1 ORDER BY a.sqid, r.app`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppPolicyRow
	for rows.Next() {
		var row AppPolicyRow
		var rev int64
		var pending int
		if err := rows.Scan(&row.AccountID, &row.Sqid, &row.App, &rev, &row.Wire, &row.SyncedETag, &pending); err != nil {
			return nil, err
		}
		row.Revision, row.Pending = uint64(rev), pending != 0
		out = append(out, row)
	}
	return out, rows.Err()
}

// RecordAppPolicy records rev and its signed bytes when rev is above the
// row's revision (inserting the row when there is none), else
// errAppPolicyRevisionUsed. It is both the counter bump and the content
// record. synced_etag is left as it was; pending is set.
func (s *Store) claimRawRecordAppPolicy(accountID int64, app string, rev uint64, wire []byte) error {
	if err := appPolicyRevisionOK(rev); err != nil {
		return err
	}
	res, err := s.db.Exec(`INSERT INTO app_policy_revisions (account_id, app, revision, wire, pending) VALUES (?, ?, ?, ?, 1)
ON CONFLICT (account_id, app) DO UPDATE SET revision = excluded.revision, wire = excluded.wire, pending = 1
WHERE app_policy_revisions.revision < excluded.revision`, accountID, app, int64(rev), wire)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return errAppPolicyRevisionUsed
	}
	return nil
}

// AdoptAppPolicy makes the bucket's verified record the row's content:
// revision = max(revision, rev), its bytes, its ETag, nothing pending,
// inserting the row when there is none. Revisions still only rise.
func (s *Store) claimRawAdoptAppPolicy(accountID int64, app string, rev uint64, wire []byte, etag string) error {
	if err := appPolicyRevisionOK(rev); err != nil {
		return err
	}
	return adoptAppPolicyQ(context.Background(), s.db, accountID, app, rev, wire, etag)
}

// adoptAppPolicyQ is AdoptAppPolicy's statement, on a handle or inside a
// transaction.
func adoptAppPolicyQ(ctx context.Context, ex psExecer, accountID int64, app string, rev uint64, wire []byte, etag string) error {
	_, err := ex.ExecContext(ctx, `INSERT INTO app_policy_revisions (account_id, app, revision, wire, synced_etag, pending) VALUES (?, ?, ?, ?, ?, 0)
ON CONFLICT (account_id, app) DO UPDATE SET revision = MAX(app_policy_revisions.revision, excluded.revision),
  wire = excluded.wire, synced_etag = excluded.synced_etag, pending = 0`, accountID, app, int64(rev), wire, etag)
	return err
}

// AdoptSizedAppPolicyContext is AdoptAppPolicy for a record that carries
// process sizes (#1743, ruling F2): in the same transaction it marks the
// live app's lifetime tracked, so from this adoption on its writes and
// re-signs keep the table the authority over those sizes. A record with
// none is adopted by AdoptAppPolicyContext, exactly as before.
func (s *Store) AdoptSizedAppPolicyContext(claimContext context.Context, accountID int64, app string, rev uint64, wire []byte, etag string, now time.Time) (claimResult0 error) {
	claimResult0 = s.withAutoAppSQL(claimContext, accountID, app, "sql.AdoptSizedAppPolicy", func(claimView *Store) error {
		claimResult0 = claimView.claimRawAdoptSizedAppPolicy(claimContext, accountID, app, rev, wire, etag, now)
		return claimResult0
	})
	return
}

func (s *Store) claimRawAdoptSizedAppPolicy(ctx context.Context, accountID int64, app string, rev uint64, wire []byte, etag string, now time.Time) error {
	if err := appPolicyRevisionOK(rev); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := adoptAppPolicyQ(ctx, tx, accountID, app, rev, wire, etag); err != nil {
		return err
	}
	if err := trackAppProcessSizesTx(ctx, tx, accountID, app, now); err != nil {
		return err
	}
	return tx.Commit()
}

// SyncedAppPolicy marks a publication of revision rev confirmed (etag the
// ETag it got back, or "" when a read found the object absent), else
// errAppPolicyRevisionMoved. It is the only write that clears pending for a
// recorded revision.
func (s *Store) claimRawSyncedAppPolicy(accountID int64, app string, rev uint64, etag string) error {
	if err := appPolicyRevisionOK(rev); err != nil {
		return err
	}
	return appPolicyUpdateAt(s.db.Exec(`UPDATE app_policy_revisions SET synced_etag = ?, pending = 0
WHERE account_id = ? AND app = ? AND revision = ?`, etag, accountID, app, int64(rev)))
}

// ResignAppPolicy replaces the recorded bytes of revision rev (the re-sign:
// the same content with a later signed_at) and marks them pending, else
// errAppPolicyRevisionMoved.
func (s *Store) claimRawResignAppPolicy(accountID int64, app string, rev uint64, wire []byte) error {
	if err := appPolicyRevisionOK(rev); err != nil {
		return err
	}
	return appPolicyUpdateAt(s.db.Exec(`UPDATE app_policy_revisions SET wire = ?, pending = 1
WHERE account_id = ? AND app = ? AND revision = ?`, wire, accountID, app, int64(rev)))
}

// appPolicyUpdateAt is errAppPolicyRevisionMoved for an UPDATE that matched
// no row at the named revision.
func appPolicyUpdateAt(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return errAppPolicyRevisionMoved
	}
	return nil
}

func (s *Store) RecordAppPolicyContext(claimContext context.Context, accountID int64, app string, rev uint64, wire []byte) (claimResult0 error) {
	claimResult0 = s.withAutoAppSQL(claimContext, accountID, app, "sql.RecordAppPolicy", func(claimView *Store) error {
		claimResult0 = claimView.claimRawRecordAppPolicy(accountID, app, rev, wire)
		return claimResult0
	})
	return
}
func (s *Store) AdoptAppPolicyContext(claimContext context.Context, accountID int64, app string, rev uint64, wire []byte, etag string) (claimResult0 error) {
	claimResult0 = s.withAutoAppSQL(claimContext, accountID, app, "sql.AdoptAppPolicy", func(claimView *Store) error {
		claimResult0 = claimView.claimRawAdoptAppPolicy(accountID, app, rev, wire, etag)
		return claimResult0
	})
	return
}
func (s *Store) SyncedAppPolicyContext(claimContext context.Context, accountID int64, app string, rev uint64, etag string) (claimResult0 error) {
	claimResult0 = s.withAutoAppSQL(claimContext, accountID, app, "sql.SyncedAppPolicy", func(claimView *Store) error {
		claimResult0 = claimView.claimRawSyncedAppPolicy(accountID, app, rev, etag)
		return claimResult0
	})
	return
}
func (s *Store) ResignAppPolicyContext(claimContext context.Context, accountID int64, app string, rev uint64, wire []byte) (claimResult0 error) {
	claimResult0 = s.withAutoAppSQL(claimContext, accountID, app, "sql.ResignAppPolicy", func(claimView *Store) error {
		claimResult0 = claimView.claimRawResignAppPolicy(accountID, app, rev, wire)
		return claimResult0
	})
	return
}
