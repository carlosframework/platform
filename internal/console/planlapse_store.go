package console

import (
	"context"
	"time"
)

// Plans 4d's own table, kept here so the feature is one file to read: one
// row per thing a lapse governs that an owner chose to keep or the grace
// pass turned off. thing_created ties a row to one incarnation, so a
// recreated thing of the same name is a new thing.
func (s *Store) migratePlanLapse() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS plan_lapse_items (
  account_id    INTEGER NOT NULL,
  app           TEXT NOT NULL,
  kind          TEXT NOT NULL,
  ref           TEXT NOT NULL,
  thing_created INTEGER NOT NULL,
  keep          INTEGER NOT NULL DEFAULT 0,
  disabled_at   INTEGER NOT NULL DEFAULT 0,
  updated_at    INTEGER NOT NULL,
  PRIMARY KEY (account_id, kind, ref)
);`)
	return err
}

// lapseItem is one plan_lapse_items row.
type lapseItem struct {
	AccountID    int64
	App          string    // the owning app (a domain's claim app)
	Kind         string    // lapseApp | lapseInstance | lapseSidecar | lapseDomain
	Ref          string    // the app name, or the host
	ThingCreated time.Time // the thing's own creation time: a recreated thing is a new thing
	Keep         bool
	DisabledAt   time.Time // zero = on
	UpdatedAt    time.Time
}

// LapseItems is every lapse item row for the account. It is
// LapseItemsContext for callers with no request to follow.
func (s *Store) LapseItems(accountID int64) ([]lapseItem, error) {
	return s.LapseItemsContext(context.Background(), accountID)
}

// LapseItemsContext is LapseItems under the caller's context.
func (s *Store) LapseItemsContext(ctx context.Context, accountID int64) ([]lapseItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT app, kind, ref, thing_created, keep, disabled_at, updated_at
 FROM plan_lapse_items WHERE account_id = ? ORDER BY kind, ref`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []lapseItem
	for rows.Next() {
		it := lapseItem{AccountID: accountID}
		var created, disabled, updated int64
		var keep int
		if err := rows.Scan(&it.App, &it.Kind, &it.Ref, &created, &keep, &disabled, &updated); err != nil {
			return nil, err
		}
		it.ThingCreated, it.DisabledAt, it.UpdatedAt = timeOrZero(created), timeOrZero(disabled), timeOrZero(updated)
		it.Keep = keep != 0
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) claimRawPutLapseItem(it lapseItem) error {
	keep := 0
	if it.Keep {
		keep = 1
	}
	_, err := s.db.Exec(`INSERT INTO plan_lapse_items
 (account_id, app, kind, ref, thing_created, keep, disabled_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(account_id, kind, ref) DO UPDATE SET app = excluded.app, thing_created = excluded.thing_created,
  keep = excluded.keep, disabled_at = excluded.disabled_at, updated_at = excluded.updated_at`,
		it.AccountID, it.App, it.Kind, it.Ref, unixOrZero(it.ThingCreated), keep, unixOrZero(it.DisabledAt), unixOrZero(it.UpdatedAt))
	return err
}

func (s *Store) claimRawDeleteLapseItem(accountID int64, app, kind, ref string) error {
	_, err := s.db.Exec(`DELETE FROM plan_lapse_items WHERE account_id = ? AND app = ? AND kind = ? AND ref = ?`,
		accountID, app, kind, ref)
	return err
}

// PutLapseItem upserts it on (account, kind, ref), admitted on its app.
func (s *Store) PutLapseItem(claimContext context.Context, it lapseItem) (claimResult0 error) {
	claimResult0 = s.withAutoAppSQL(claimContext, it.AccountID, it.App, "sql.PutLapseItem", func(claimView *Store) error {
		return claimView.claimRawPutLapseItem(it)
	})
	return
}

// DeleteLapseItem removes one lapse item row, admitted on its app.
func (s *Store) DeleteLapseItem(claimContext context.Context, accountID int64, app, kind, ref string) (claimResult0 error) {
	claimResult0 = s.withAutoAppSQL(claimContext, accountID, app, "sql.DeleteLapseItem", func(claimView *Store) error {
		return claimView.claimRawDeleteLapseItem(accountID, app, kind, ref)
	})
	return
}

// LiveAppsCreated is the account's running apps (runningThings' live set:
// live rows and rows being restored) with their creation times.
func (s *Store) LiveAppsCreated(accountID int64) (map[string]time.Time, error) {
	rows, err := s.db.Query(`SELECT app, created_at FROM apps WHERE account_id = ? AND (deleted_at = 0 OR restoring = 1)`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var app string
		var created int64
		if err := rows.Scan(&app, &created); err != nil {
			return nil, err
		}
		out[app] = time.Unix(created, 0).UTC()
	}
	return out, rows.Err()
}
