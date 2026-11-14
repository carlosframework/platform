package console

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// migrateAppHAPool adds the apps row's HA pool (G6 pool path): the pool an
// app created with "ha" was born into, "" for every other app. It is an
// ALTER after migrateAppsKey (Store.migrate calls it after migrateLinks),
// so the rebuild's enumerated column list never has to carry it: a
// pre-accounts database is rebuilt first and gains the column here.
func (s *Store) migrateAppHAPool() error {
	if _, err := s.db.Exec(`ALTER TABLE apps ADD COLUMN ha_pool TEXT NOT NULL DEFAULT ''`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	return nil
}

// CreateHAAppInRegion is CreateAppInRegion for an HA app: the pool goes in
// the SAME insert as the name, region and source, so there is no moment
// when the row exists without its pool.
func (s *Store) CreateHAAppInRegion(accountID int64, app, createdBy, region, source, haPool string, now time.Time) (created bool, err error) {
	return insertAppRow(s.db, newAppRow{AccountID: accountID, App: app, CreatedBy: createdBy, CreatedAt: now.Unix(),
		Region: region, RegionSource: source, HAPool: haPool})
}

// AppHAPool reads the live app's HA pool and its region (record
// vocabulary, "" is the home). No live row (none, or only a trashed one)
// reads "", "", nil.
func (s *Store) AppHAPool(ctx context.Context, accountID int64, app string) (pool, region string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT ha_pool, region FROM apps WHERE account_id = ? AND app = ? AND deleted_at = 0`,
		accountID, app).Scan(&pool, &region)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return pool, region, nil
}
