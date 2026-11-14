package console

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// TestStoreAppHAPool: an HA create stores its pool in the same insert as
// its region and source; a plain create stores ""; a trashed row reads as
// no row; and the column is added after the apps-key rebuild, so a
// pre-accounts database gains it on open.
func TestStoreAppHAPool(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	st, err := Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	created, err := st.CreateHAAppInRegion(OpsAccountID, "shop", "a@x", "us", "chosen", "ha", now)
	if err != nil || !created {
		t.Fatalf("CreateHAAppInRegion = %v %v, want created", created, err)
	}
	if pool, region, err := st.AppHAPool(ctx, OpsAccountID, "shop"); err != nil || pool != "ha" || region != "us" {
		t.Fatalf("AppHAPool = %q %q %v, want ha us", pool, region, err)
	}
	if region, source, err := st.AppRegion(OpsAccountID, "shop"); err != nil || region != "us" || source != "chosen" {
		t.Fatalf("AppRegion = %q %q %v, want us chosen", region, source, err)
	}
	var lt string
	if err := st.db.QueryRow(`SELECT lifetime FROM apps WHERE account_id = ? AND app = 'shop'`, OpsAccountID).Scan(&lt); err != nil || lt == "" {
		t.Fatalf("lifetime = %q %v, want one minted", lt, err)
	}

	if created, err := st.CreateAppInRegion(OpsAccountID, "plain", "a@x", "uk", "chosen", now); err != nil || !created {
		t.Fatalf("CreateAppInRegion = %v %v", created, err)
	}
	if pool, region, err := st.AppHAPool(ctx, OpsAccountID, "plain"); err != nil || pool != "" || region != "uk" {
		t.Fatalf("plain AppHAPool = %q %q %v, want \"\" uk", pool, region, err)
	}

	if created, err := st.CreateHAAppInRegion(OpsAccountID, "shop", "b@x", "us", "chosen", "ha", now); err != nil || created {
		t.Fatalf("second CreateHAAppInRegion = %v %v, want not created", created, err)
	}

	if _, err := st.db.Exec(`UPDATE apps SET deleted_at = 1 WHERE app = 'shop'`); err != nil {
		t.Fatal(err)
	}
	if pool, region, err := st.AppHAPool(ctx, OpsAccountID, "shop"); err != nil || pool != "" || region != "" {
		t.Fatalf("trashed AppHAPool = %q %q %v, want \"\" \"\" nil", pool, region, err)
	}
	if pool, region, err := st.AppHAPool(ctx, OpsAccountID, "nosuch"); err != nil || pool != "" || region != "" {
		t.Fatalf("missing AppHAPool = %q %q %v, want \"\" \"\" nil", pool, region, err)
	}
}

// TestAppHAPoolColumnAfterTheAppsKeyRebuild: a pre-accounts database
// (PRIMARY KEY(app), the shape migrateAppsKey rebuilds) has ha_pool after
// Open, and a second Open is idempotent.
func TestAppHAPoolColumnAfterTheAppsKeyRebuild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE apps (
  app        TEXT PRIMARY KEY,
  account_id INTEGER NOT NULL DEFAULT 1,
  created_by TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  deleted_at INTEGER NOT NULL DEFAULT 0,
  placement  TEXT NOT NULL DEFAULT ''
);`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO apps (app, account_id, created_by, created_at) VALUES ('console', 1, 'paul@keymail.dev', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		if !appsHasColumn(t, st, "ha_pool") {
			t.Fatalf("open %d: apps has no ha_pool column", i)
		}
		if pool, region, err := st.AppHAPool(context.Background(), OpsAccountID, "console"); err != nil || pool != "" || region != "" {
			t.Fatalf("open %d: old row AppHAPool = %q %q %v, want \"\" \"\"", i, pool, region, err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func appsHasColumn(t *testing.T, st *Store, col string) bool {
	t.Helper()
	rows, err := st.db.Query(`PRAGMA table_info(apps)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid         int
			name, typ   string
			notnull, pk int
			dflt        sql.NullString
		)
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		if name == col {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return false
}
