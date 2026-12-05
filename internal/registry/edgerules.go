package registry

import (
	"context"
	"database/sql"
	"fmt"
	"hash"
	"time"
)

// app_edge_rules holds each app's edge rules, app-reserved request headers
// and private paths (#1689, spec 2026-12-04-edge-reserved-rules §3). The
// box's host pass copies an app's rules object from the bucket into its row,
// and the edge loads the table in Reload. A row means "this box has read
// this app's rules", and an empty rule set is a real row; a missing row
// means "not read yet", and the edge holds the app's routes pending.
//
// Rules is opaque to the registry: the host pass stores the validated JSON
// and the edge parses it (internal/edgerules). Unconfirmed marks an empty
// row a fleet box wrote because its hub's store door could not confirm the
// object was absent (§3, version skew).

// EdgeRulesRow is one app's row in app_edge_rules.
type EdgeRulesRow struct {
	Account, App string
	Rules        []byte
	Unconfirmed  bool
}

// migrateEdgeRules creates app_edge_rules, additive like migrateLinks.
// updated_at is the last write that changed the row; it is not hashed by
// Fingerprint or SnapshotFingerprint.
func (r *Registry) migrateEdgeRules(ctx context.Context) error {
	_, err := r.sql.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS app_edge_rules (account TEXT NOT NULL, app TEXT NOT NULL, rules BLOB NOT NULL, unconfirmed INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL, PRIMARY KEY(account, app))`)
	return err
}

// ListEdgeRules returns every app_edge_rules row, ordered by account then
// app. An empty table is an empty, non-nil list.
//
// It reads over a fresh connection, as List and Fingerprint do, never the
// long-lived pool: a pooled connection can serve a stale WAL snapshot of
// another process's commits (List's doc), and Reload, which loads these
// rows beside List's routes, must see the same state as the fingerprint
// Watch records for it.
func (r *Registry) ListEdgeRules() ([]EdgeRulesRow, error) {
	ctx := context.Background()
	if r.remote != nil {
		out, err := r.remote.call(ctx, remoteRequest{Method: "ListEdgeRules"}, nil)
		if err == nil && out.EdgeRules == nil {
			out.EdgeRules = []EdgeRulesRow{}
		}
		return out.EdgeRules, err
	}

	db := r.sql
	if !r.readOnly {
		fresh, err := sql.Open("sqlite", r.path)
		if err != nil {
			return nil, err
		}
		defer fresh.Close()
		// busy_timeout only: the DB is already WAL, and this connection only reads.
		if _, err := fresh.ExecContext(ctx, "PRAGMA busy_timeout=5000"); err != nil {
			return nil, err
		}
		db = fresh
	}
	rows, err := db.QueryContext(ctx, `SELECT account, app, rules, unconfirmed FROM app_edge_rules ORDER BY account, app`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EdgeRulesRow{}
	for rows.Next() {
		var row EdgeRulesRow
		if err := rows.Scan(&row.Account, &row.App, &row.Rules, &row.Unconfirmed); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// SetEdgeRules writes row as the app's row, inserting or replacing it. When
// the stored row already has the same Rules and Unconfirmed it writes
// nothing, so updated_at stays put and a pass that re-reads unchanged rules
// costs no write. An empty account or app is refused before anything is
// written. A nil Rules is stored as an empty value.
func (r *Registry) SetEdgeRules(ctx context.Context, row EdgeRulesRow) error {
	if row.Account == "" || row.App == "" {
		return fmt.Errorf("edge rules: empty account or app (%q/%q)", row.Account, row.App)
	}
	if r.remote != nil {
		_, err := r.remote.call(ctx, remoteRequest{Method: "SetEdgeRules", EdgeRules: row}, nil)
		return err
	}

	rules := row.Rules
	if rules == nil {
		rules = []byte{}
	}
	_, err := r.sql.ExecContext(ctx, `
INSERT INTO app_edge_rules (account, app, rules, unconfirmed, updated_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(account, app) DO UPDATE SET
  rules = excluded.rules, unconfirmed = excluded.unconfirmed, updated_at = excluded.updated_at
WHERE app_edge_rules.rules IS NOT excluded.rules OR app_edge_rules.unconfirmed IS NOT excluded.unconfirmed`,
		row.Account, row.App, rules, row.Unconfirmed, time.Now().Unix())
	return err
}

// DeleteEdgeRules removes the app's row. Deleting a row that is not there
// is not an error.
func (r *Registry) DeleteEdgeRules(ctx context.Context, account, app string) error {
	if r.remote != nil {
		_, err := r.remote.call(ctx, remoteRequest{Method: "DeleteEdgeRules", EdgeRules: EdgeRulesRow{Account: account, App: app}}, nil)
		return err
	}

	_, err := r.sql.ExecContext(ctx, `DELETE FROM app_edge_rules WHERE account = ? AND app = ?`, account, app)
	return err
}

// fingerprintEdgeRules hashes app_edge_rules into h for Fingerprint and
// SnapshotFingerprint: account, app, rules and unconfirmed, not updated_at.
// The section marker is written only when a row exists, so a registry with
// no rows digests exactly as it did before the table existed
// (TestFingerprintUnchangedWithoutEdgeRules), and the marker keeps a row's
// bytes from being read as another section's.
func fingerprintEdgeRules(ctx context.Context, db *sql.DB, h hash.Hash) error {
	rows, err := db.QueryContext(ctx, `SELECT account, app, rules, unconfirmed FROM app_edge_rules ORDER BY account, app`)
	if err != nil {
		return err
	}
	defer rows.Close()
	marked := false
	for rows.Next() {
		var account, app string
		var rules []byte
		var unconfirmed bool
		if err := rows.Scan(&account, &app, &rules, &unconfirmed); err != nil {
			return err
		}
		if !marked {
			fmt.Fprint(h, "\x1dapp_edge_rules\x1e")
			marked = true
		}
		fmt.Fprintf(h, "%q\x1f%q\x1f%x\x1f%t\x1e", account, app, rules, unconfirmed)
	}
	return rows.Err()
}

// dispatchRemoteEdgeRules is dispatchRemote's edge-rules methods, reached
// through its default case; any other method is errRemoteMethod.
func (r *Registry) dispatchRemoteEdgeRules(ctx context.Context, q remoteRequest, out *remoteResponse) (err error) {
	switch q.Method {
	case "ListEdgeRules":
		out.EdgeRules, err = r.ListEdgeRules()
	case "SetEdgeRules":
		err = r.SetEdgeRules(ctx, q.EdgeRules)
	case "DeleteEdgeRules":
		err = r.DeleteEdgeRules(ctx, q.EdgeRules.Account, q.EdgeRules.App)
	default:
		err = errRemoteMethod
	}
	return err
}
