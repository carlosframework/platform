package hostbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"

	"github.com/carlosframework/platform/internal/hostguard"
)

type StopInventoryDB struct{ db *sql.DB }

func OpenStopInventoryDB(path string) (*StopInventoryDB, error) {
	if !filepath.IsAbs(path) {
		return nil, ErrTypedInventory
	}
	if err := checkJournalPath(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL", "PRAGMA synchronous=FULL", "CREATE TABLE IF NOT EXISTS stop_inventory(host TEXT NOT NULL,incarnation TEXT NOT NULL,stamp INTEGER NOT NULL,body BLOB NOT NULL,PRIMARY KEY(host,incarnation,stamp))"} {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &StopInventoryDB{db}, nil
}
func (d *StopInventoryDB) Close() error { return d.db.Close() }
func (d *StopInventoryDB) WriteStopInventory(ctx context.Context, in StopInventory) error {
	if !component(in.Host) || in.Incarnation == "" || in.InstallationStamp == 0 || in.Box == "" || in.Enrollment == "" || in.DirectoryRevision == "" || (len(in.Entries) == 0 && !in.Complete) {
		return ErrTypedInventory
	}
	for _, a := range in.Entries {
		if !component(a.ArtifactID) || !component(a.ManagedRoot) || !filepath.IsLocal(a.RelativePath) || a.Ownership == "" || (a.Materialization != "intended" && a.Materialization != "materialized") {
			return ErrTypedInventory
		}
	}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	_, err = d.db.ExecContext(ctx, "INSERT INTO stop_inventory(host,incarnation,stamp,body) VALUES(?,?,?,?) ON CONFLICT(host,incarnation,stamp) DO UPDATE SET body=excluded.body", in.Host, in.Incarnation, in.InstallationStamp, b)
	return err
}
func (d *StopInventoryDB) ReadStopInventory(ctx context.Context, host string) (StopInventory, error) {
	var b []byte
	err := d.db.QueryRowContext(ctx, "SELECT body FROM stop_inventory WHERE host=? ORDER BY stamp DESC LIMIT 1", host).Scan(&b)
	if err != nil {
		return StopInventory{}, err
	}
	var in StopInventory
	err = json.Unmarshal(b, &in)
	return in, err
}
func (d *StopInventoryDB) ReadExactStopInventory(ctx context.Context, t hostguard.FenceTarget) (StopInventory, error) {
	var b []byte
	err := d.db.QueryRowContext(ctx, "SELECT body FROM stop_inventory WHERE host=? AND incarnation=? AND stamp=?", t.Host, t.Incarnation, t.Stamp).Scan(&b)
	if err != nil {
		return StopInventory{}, err
	}
	var in StopInventory
	err = json.Unmarshal(b, &in)
	return in, err
}

func (d *StopInventoryDB) ReadInstallation(ctx context.Context, host, incarnation string, stamp uint64) (StopInventory, error) {
	return d.ReadExactStopInventory(ctx, hostguard.FenceTarget{Host: host, Incarnation: incarnation, Stamp: stamp})
}
