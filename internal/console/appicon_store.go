package console

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

// Where an app's icon came from. One set by hand wins over one found.
const (
	iconSet   = "set"
	iconFound = "found"
)

// AppIcon is an app's stored icon, without its picture. An app without one
// has only its Lifetime and the last look for it.
type AppIcon struct {
	Lifetime string // the app row's
	Source   string // iconSet or iconFound
	Hash     string // names the picture in its URL
	At       time.Time
	looked   iconLooked
}

// migrateAppIcons creates the icons table. It is keyed by the app row's
// lifetime, like app_stars: a rename and the Trash keep the icon, and a
// purged app's name taken again does not inherit it (forgetDeadLifetimesTx).
func (s *Store) migrateAppIcons() error {
	_, err := s.db.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS app_icons (
  lifetime TEXT NOT NULL,
  source   TEXT NOT NULL,
  png      BLOB NOT NULL,
  hash     TEXT NOT NULL,
  at       INTEGER NOT NULL,
  PRIMARY KEY (lifetime, source)
);`)
	return err
}

// SetAppIcon stores png, which appicon.Normalize wrote, as the icon from
// source of the account's app with this lifetime. An app that is trashed,
// gone or another account's now is errAppLifetimeNone.
func (s *Store) SetAppIcon(ctx context.Context, accountID int64, lifetime, source string, png []byte, now time.Time) error {
	return putAppIcon(ctx, s.db, accountID, lifetime, source, png, now)
}

func putAppIcon(ctx context.Context, db execer, accountID int64, lifetime, source string, png []byte, now time.Time) error {
	sum := sha256.Sum256(png)
	res, err := db.ExecContext(ctx, `INSERT INTO app_icons (lifetime, source, png, hash, at)
SELECT lifetime, ?, ?, ?, ? FROM apps WHERE account_id = ? AND lifetime = ? AND lifetime != '' AND deleted_at = 0
ON CONFLICT (lifetime, source) DO UPDATE SET png = excluded.png, hash = excluded.hash, at = excluded.at`,
		source, png, hex.EncodeToString(sum[:8]), now.Unix(), accountID, lifetime)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, errAppLifetimeNone)
	}
	return nil
}

// RemoveAppIcon forgets the icon from source of the account's live app with
// this lifetime, and reports whether there was one.
func (s *Store) RemoveAppIcon(ctx context.Context, accountID int64, lifetime, source string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM app_icons WHERE source = ? AND lifetime =
(SELECT lifetime FROM apps WHERE account_id = ? AND lifetime = ? AND deleted_at = 0)`, source, accountID, lifetime)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// appNameNow is what the account's live app with this lifetime is called,
// "" when the account has none.
func (s *Store) appNameNow(ctx context.Context, accountID int64, lifetime string) (app string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT app FROM apps WHERE account_id = ? AND lifetime = ? AND lifetime != '' AND deleted_at = 0`,
		accountID, lifetime).Scan(&app)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return app, err
}

// AppIconsIn is the icon each live app of the account shows, by app name, and
// the last look for one.
func (s *Store) AppIconsIn(ctx context.Context, accountID int64) (map[string]AppIcon, error) {
	return s.appIcons(ctx, `a.account_id = ?`, accountID)
}

// AppIconOf is the icon the live app shows, the zero AppIcon for none.
func (s *Store) AppIconOf(ctx context.Context, accountID int64, app string) (AppIcon, error) {
	icons, err := s.appIcons(ctx, `a.account_id = ? AND a.app = ?`, accountID, app)
	return icons[app], err
}

func (s *Store) appIcons(ctx context.Context, where string, args ...any) (map[string]AppIcon, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.app, a.lifetime, COALESCE(i.source, ''), COALESCE(i.hash, ''), COALESCE(i.at, 0),
COALESCE(l.version, ''), COALESCE(l.tries, 0), COALESCE(l.at, 0), COALESCE(l.found_version, '')
FROM apps a LEFT JOIN app_icons i ON i.lifetime = a.lifetime LEFT JOIN app_icon_looks l ON l.lifetime = a.lifetime
WHERE a.deleted_at = 0 AND `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]AppIcon{}
	for rows.Next() {
		var app string
		var i AppIcon
		var at, looked int64
		if err := rows.Scan(&app, &i.Lifetime, &i.Source, &i.Hash, &at, &i.looked.version, &i.looked.tries, &looked, &i.looked.foundVersion); err != nil {
			return nil, err
		}
		i.At, i.looked.at = time.Unix(at, 0).UTC(), time.Unix(looked, 0)
		if out[app].Source != iconSet {
			out[app] = i
		}
	}
	return out, rows.Err()
}

// AppIconPNG is the live app's stored picture named hash, nil for none.
func (s *Store) AppIconPNG(ctx context.Context, accountID int64, app, hash string) ([]byte, error) {
	var png []byte
	err := s.db.QueryRowContext(ctx, `SELECT i.png FROM apps a JOIN app_icons i ON i.lifetime = a.lifetime
WHERE a.account_id = ? AND a.app = ? AND a.deleted_at = 0 AND i.hash = ?`, accountID, app, hash).Scan(&png)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return png, err
}
