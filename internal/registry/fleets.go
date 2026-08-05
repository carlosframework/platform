// fleets.go: customer fleets (2026-08-05-customer-fleets-design.md) — an
// account-owned group of remote boxes that dial this host over a channel
// identified by "<fleet>/<label>". Two tables: fleets (the account-owned
// record: which bucket it belongs to) and fleet_boxes (the boxes registered
// to it, each carrying a hashed bearer token). This package never sees a
// plaintext token — minting happens console-side, in a later task; here it
// is always TokenHash, the sha256 hex.
package registry

import (
	"database/sql"
	"fmt"
	"time"
)

// Fleet is one account-owned collection of remote boxes.
type Fleet struct {
	Name      string // ValidTunnelName
	Account   string // owning account identity, same domain as Route.Account
	Bucket    string // customer data bucket name
	CreatedAt int64
}

// FleetBox is one box registered to a Fleet. (Fleet, Label) is the channel
// identity a remote-host-agent dials in as ("<fleet>/<label>" — see
// FleetChannelAuth); TokenHash is the sha256 hex of its bearer token, never
// the plaintext.
type FleetBox struct {
	Fleet     string
	Label     string // ValidTunnelName; (Fleet, Label) is the channel identity
	TokenHash string // sha256 hex of the bearer token; never plaintext
	Status    string // "active" | "detached"
	AddedAt   int64
}

// migrateFleets creates the fleets and fleet_boxes tables — additive
// (CREATE TABLE IF NOT EXISTS), called from migrate() beside the routes DDL,
// so deploying this code over an existing registry is always safe.
func (r *Registry) migrateFleets() error {
	if _, err := r.sql.Exec(`
CREATE TABLE IF NOT EXISTS fleets (
  name       TEXT PRIMARY KEY,
  account    TEXT NOT NULL,
  bucket     TEXT NOT NULL,
  created_at INTEGER NOT NULL
);`); err != nil {
		return err
	}
	_, err := r.sql.Exec(`
CREATE TABLE IF NOT EXISTS fleet_boxes (
  fleet      TEXT NOT NULL,
  label      TEXT NOT NULL,
  token_hash TEXT NOT NULL,
  status     TEXT NOT NULL,
  added_at   INTEGER NOT NULL,
  PRIMARY KEY (fleet, label)
);`)
	return err
}

// freshFleetsConn opens a NEW connection over the same file — the List /
// Fingerprint pattern (registry.go:455): modernc/sqlite's long-lived pool can
// serve a stale WAL snapshot for another process's commit. Every read below
// that a later task polls cross-process (FleetChannelAuth, read by the edge
// after Fingerprint moves) or that a short-lived CLI process may run moments
// after a different process wrote (ListFleets, ListFleetBoxes) goes through
// this, not r.sql.
func (r *Registry) freshFleetsConn() (*sql.DB, error) {
	db, err := sql.Open("sqlite", r.path)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// UpsertFleet inserts or updates a fleet's account/bucket linkage by name.
func (r *Registry) UpsertFleet(f Fleet) error {
	if !ValidTunnelName(f.Name) {
		return fmt.Errorf("invalid fleet name %q", f.Name)
	}
	if f.CreatedAt == 0 {
		f.CreatedAt = time.Now().Unix()
	}
	_, err := r.sql.Exec(`
INSERT INTO fleets (name, account, bucket, created_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(name) DO UPDATE SET
  account = excluded.account, bucket = excluded.bucket`,
		f.Name, f.Account, f.Bucket, f.CreatedAt)
	return err
}

// GetFleet returns the fleet named name, or (nil, nil) if there is none.
func (r *Registry) GetFleet(name string) (*Fleet, error) {
	row := r.sql.QueryRow(`SELECT name, account, bucket, created_at FROM fleets WHERE name = ?`, name)
	var f Fleet
	err := row.Scan(&f.Name, &f.Account, &f.Bucket, &f.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// ListFleets returns every fleet, ordered by name, over a fresh connection.
func (r *Registry) ListFleets() ([]Fleet, error) {
	db, err := r.freshFleetsConn()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name, account, bucket, created_at FROM fleets ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Fleet
	for rows.Next() {
		var f Fleet
		if err := rows.Scan(&f.Name, &f.Account, &f.Bucket, &f.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// AddFleetBox registers a box to a fleet. It errors if (fleet, label)
// already names an ACTIVE box — the channel identity must stay unique while
// live. A label that exists but is DETACHED is reactivated in place with the
// incoming token/status/added_at, which is the path a re-provisioned box
// takes back onto its old name.
func (r *Registry) AddFleetBox(b FleetBox) error {
	if !ValidTunnelName(b.Fleet) {
		return fmt.Errorf("invalid fleet name %q", b.Fleet)
	}
	if !ValidTunnelName(b.Label) {
		return fmt.Errorf("invalid box label %q", b.Label)
	}
	if b.Status == "" {
		b.Status = "active"
	}
	if b.AddedAt == 0 {
		b.AddedAt = time.Now().Unix()
	}
	tx, err := r.sql.Begin()
	if err != nil {
		return err
	}
	var status string
	err = tx.QueryRow(`SELECT status FROM fleet_boxes WHERE fleet = ? AND label = ?`, b.Fleet, b.Label).Scan(&status)
	if err != nil && err != sql.ErrNoRows {
		tx.Rollback()
		return err
	}
	if err == nil && status == "active" {
		tx.Rollback()
		return fmt.Errorf("fleet %q already has an active box %q", b.Fleet, b.Label)
	}
	if _, err := tx.Exec(`
INSERT INTO fleet_boxes (fleet, label, token_hash, status, added_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(fleet, label) DO UPDATE SET
  token_hash = excluded.token_hash, status = excluded.status, added_at = excluded.added_at`,
		b.Fleet, b.Label, b.TokenHash, b.Status, b.AddedAt); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// SetFleetBoxToken rotates a box's stored token hash. Errors when no
// (fleet, label) row exists — a caller minting a fresh token against a box
// that no longer exists is a race worth reporting, not swallowing.
func (r *Registry) SetFleetBoxToken(fleet, label, tokenHash string) error {
	if !ValidTunnelName(fleet) {
		return fmt.Errorf("invalid fleet name %q", fleet)
	}
	if !ValidTunnelName(label) {
		return fmt.Errorf("invalid box label %q", label)
	}
	res, err := r.sql.Exec(`UPDATE fleet_boxes SET token_hash = ? WHERE fleet = ? AND label = ?`, tokenHash, fleet, label)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("no box %q/%q", fleet, label)
	}
	return nil
}

// SetFleetBoxStatus flips a box between "active" and "detached". Errors when
// no (fleet, label) row exists, same contract as SetFleetBoxToken.
func (r *Registry) SetFleetBoxStatus(fleet, label, status string) error {
	if !ValidTunnelName(fleet) {
		return fmt.Errorf("invalid fleet name %q", fleet)
	}
	if !ValidTunnelName(label) {
		return fmt.Errorf("invalid box label %q", label)
	}
	res, err := r.sql.Exec(`UPDATE fleet_boxes SET status = ? WHERE fleet = ? AND label = ?`, status, fleet, label)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("no box %q/%q", fleet, label)
	}
	return nil
}

// ListFleetBoxes returns every box registered to fleet, ordered by label,
// over a fresh connection (same rationale as ListFleets).
func (r *Registry) ListFleetBoxes(fleet string) ([]FleetBox, error) {
	db, err := r.freshFleetsConn()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT fleet, label, token_hash, status, added_at FROM fleet_boxes WHERE fleet = ? ORDER BY label`, fleet)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FleetBox
	for rows.Next() {
		var b FleetBox
		if err := rows.Scan(&b.Fleet, &b.Label, &b.TokenHash, &b.Status, &b.AddedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// FleetChannelAuth returns every ACTIVE box's token hash, keyed by its
// channel name "<fleet>/<label>" — the edge's auth table for an incoming
// remote-host-agent dial-in. Fresh connection: this is exactly the
// cross-process poll List/Fingerprint exist for (the edge holds a long-lived
// Registry handle and reloads this whenever Fingerprint moves).
func (r *Registry) FleetChannelAuth() (map[string]string, error) {
	db, err := r.freshFleetsConn()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT fleet, label, token_hash FROM fleet_boxes WHERE status = 'active'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var fleet, label, hash string
		if err := rows.Scan(&fleet, &label, &hash); err != nil {
			return nil, err
		}
		out[fleet+"/"+label] = hash
	}
	return out, rows.Err()
}
