package console

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Per-app alert storage (app alerts addendum §3.2, §5): the copy listings
// the copy unhealthy rule keeps between passes, and the per-app rule
// settings. Both tables are made in migrateAlerts. Both are keyed by the
// account's sqid, as routes and the hub's copy keys name accounts.

// errAlertAppUnknown is a per-app setting for an app that is not live in
// the account named: the account or the app does not exist, or the app is
// trashed, purged or unlinked.
var errAlertAppUnknown = errors.New("alerts: no such app in this account")

// copyID is one app copy: the instance host of an app of an account,
// running on a box of a fleet ("" for the shared fleet).
type copyID struct{ Account, App, Host, Fleet, Box string }

// copyListing is the hub that last listed a copy, with the incarnation it
// listed and the hub's sample time. A zero SampledAt is an undated (legacy)
// sighting.
type copyListing struct {
	ID               copyID
	Incarnation, Hub string
	SampledAt        time.Time
}

// appRuleSetting is one app's setting for a rule in a scope. A nil
// Threshold keeps the scope's threshold and only sets Enabled.
type appRuleSetting struct {
	Enabled   bool
	Threshold *float64
}

// copySampledAt and copySampledTime convert a listing's sample time to and
// from its column: Unix nanoseconds, so the omission test (a report sampled
// after the listing) is exact, and 0 for an unknown time.
func copySampledAt(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func copySampledTime(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

// CopyListings reads every copy listing.
func (s *Store) CopyListings(ctx context.Context) (map[copyID]copyListing, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account, app, host, fleet, box, incarnation, hub, sampled_at FROM alert_copy_listings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[copyID]copyListing{}
	for rows.Next() {
		var l copyListing
		var at int64
		if err := rows.Scan(&l.ID.Account, &l.ID.App, &l.ID.Host, &l.ID.Fleet, &l.ID.Box, &l.Incarnation, &l.Hub, &at); err != nil {
			return nil, err
		}
		l.SampledAt = copySampledTime(at)
		out[l.ID] = l
	}
	return out, rows.Err()
}

// upsertCopyListings writes ls inside tx (the engine step's commit), each
// replacing the copy's row if it has one.
func upsertCopyListings(ctx context.Context, tx *sql.Tx, ls []copyListing) error {
	for _, l := range ls {
		if _, err := tx.ExecContext(ctx, `INSERT INTO alert_copy_listings (account, app, host, fleet, box, incarnation, hub, sampled_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (account, app, host, fleet, box) DO UPDATE SET incarnation = excluded.incarnation, hub = excluded.hub, sampled_at = excluded.sampled_at`,
			l.ID.Account, l.ID.App, l.ID.Host, l.ID.Fleet, l.ID.Box, l.Incarnation, l.Hub, copySampledAt(l.SampledAt)); err != nil {
			return err
		}
	}
	return nil
}

// deleteCopyListings removes the listings of ids inside tx (the engine
// step's commit). A copy with no listing is not an error.
func deleteCopyListings(ctx context.Context, tx *sql.Tx, ids []copyID) error {
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM alert_copy_listings WHERE account = ? AND app = ? AND host = ? AND fleet = ? AND box = ?`,
			id.Account, id.App, id.Host, id.Fleet, id.Box); err != nil {
			return err
		}
	}
	return nil
}

// AppRuleSettings reads every app's setting for rule in scope, keyed by
// {account sqid, app}. An app with no row has the scope's setting.
func (s *Store) AppRuleSettings(ctx context.Context, scope, rule string) (map[[2]string]appRuleSetting, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account, app, enabled, threshold FROM alert_app_rules WHERE scope = ? AND rule = ?`, scope, rule)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[2]string]appRuleSetting{}
	for rows.Next() {
		var sqid, app string
		var st appRuleSetting
		var th sql.NullFloat64
		if err := rows.Scan(&sqid, &app, &st.Enabled, &th); err != nil {
			return nil, err
		}
		if th.Valid {
			st.Threshold = &th.Float64
		}
		out[[2]string{sqid, app}] = st
	}
	return out, rows.Err()
}

// SetAppRuleForLiveApp writes app's setting for rule in scope. The account
// is resolved, the app checked live in it and the row written in one
// transaction (ruling P2-B), so a purge or unlink either commits first and
// the write is refused (errAlertAppUnknown), or commits after and deletes
// the row with the app (forgetAppAlertRulesTx).
func (s *Store) SetAppRuleForLiveApp(ctx context.Context, scope, accountSqid, app, rule string, st appRuleSetting) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var live int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM apps p JOIN accounts a ON a.id = p.account_id
WHERE a.sqid = ? AND a.deleted_at = 0 AND p.app = ? AND p.deleted_at = 0`, accountSqid, app).Scan(&live); err != nil {
		return err
	}
	if live == 0 {
		return errAlertAppUnknown
	}
	var th sql.NullFloat64
	if st.Threshold != nil {
		th = sql.NullFloat64{Float64: *st.Threshold, Valid: true}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO alert_app_rules (scope, account, app, rule, enabled, threshold) VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (scope, account, app, rule) DO UPDATE SET enabled = excluded.enabled, threshold = excluded.threshold`,
		scope, accountSqid, app, rule, st.Enabled, th); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteAppRule removes app's setting for rule in scope, so the scope's
// setting applies again. A missing row is not an error.
func (s *Store) DeleteAppRule(ctx context.Context, scope, accountSqid, app, rule string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM alert_app_rules WHERE scope = ? AND account = ? AND app = ? AND rule = ?`,
		scope, accountSqid, app, rule)
	return err
}

// LiveApps is every {account sqid, app} whose app is live: not purged,
// unlinked or trashed, in an account that is not reaped. One query, read
// once per pass.
func (s *Store) LiveApps(ctx context.Context) (map[[2]string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.sqid, p.app FROM apps p JOIN accounts a ON a.id = p.account_id
WHERE p.deleted_at = 0 AND a.deleted_at = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[2]string]bool{}
	for rows.Next() {
		var sqid, app string
		if err := rows.Scan(&sqid, &app); err != nil {
			return nil, err
		}
		out[[2]string{sqid, app}] = true
	}
	return out, rows.Err()
}

// forgetAppAlertRulesTx deletes, inside tx, app's per-app alert settings in
// every scope, so a later app of the name starts with none (addendum §4.3
// step 5). Every path that deletes one app's row calls it in the same
// transaction, a rename for both names, and a move for the name it frees
// in the source account. ReapAccount does not: a reaped
// account's sqid is never reused, and LiveApps leaves its apps out. Copy
// listings are left: copySignal removes them, and the admission check
// keeps a removed app out.
func forgetAppAlertRulesTx(ctx context.Context, tx *sql.Tx, accountSqid, app string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM alert_app_rules WHERE account = ? AND app = ?`, accountSqid, app)
	return err
}
