package registry

import "context"

// DeleteIfUnchanged deletes listed.Host's route only while the stored row
// still has the identity the caller listed it with: its kind, account and
// app (the owner), whether a record provisioned it, its import gate and
// seed column, its creation time, its channel, and whether the platform made
// it, as a canary or not. It reports whether a row was
// deleted.
//
// It is for a pass that decides from a route list read earlier and
// deletes by host. Between the list and the delete, another writer can
// put a different row at the host: an import's rollback restoring the
// original route, owned by someone else, is the case it was written for.
// A plain Delete would remove that row, and the operator grants it
// carries. Here the check and the delete are one statement, so a row that
// changed identity is never removed on the strength of the old one.
// A host the import journal holds is passed over in the statement too, however
// like the listed row its row is (#2117).
//
// A forward row is the forward phase's to retire (DeleteForward): a listed
// forward row is refused with ErrForwardRow, and the statement never matches
// one (fleet public routes spec §4.2).
func (r *Registry) DeleteIfUnchanged(listed Route) (bool, error) {
	if listed.IsForward() {
		return false, ErrForwardRow
	}
	if r.remote != nil {
		return false, errRemoteMethod
	}
	res, err := r.sql.Exec(`DELETE FROM routes WHERE host = ? AND kind = ? AND kind <> 'forward' AND account = ? AND app = ?
  AND provisioned = ? AND import_gate = ? AND seed_source = ? AND created_at = ?
  AND channel = ? AND platform = ? AND canary = ?
  AND NOT EXISTS (SELECT 1 FROM import_journal WHERE import_journal.host = routes.host)`,
		listed.Host, listed.Kind, listed.Account, listed.App, b2iDB(listed.Provisioned),
		listed.ImportGate, listed.SeedSource, listed.CreatedAt,
		listed.Channel, b2iDB(listed.Platform), b2iDB(listed.Canary))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetAccountIfUnchanged gives listed.Host's route an account only while the
// stored row is still the same app's, in the same account, as the caller
// listed it, and still made from an instance record or not, as listed. It
// reports whether the row was written. It is DeleteIfUnchanged's rule for the
// domains pass's one account write: that pass decides from a list read
// earlier, and the host may be another app's by the time it writes.
// That pass writes no account to a host without saying which row it read.
//
// A host in the import journal keeps its account, also when its row is just as
// listed: the import finds its record, its build and its settings by it
// (#2117), and a rollback puts the original row back whole. The UPDATE itself
// passes such a host over, and the answer is ErrImportUnderway.
func (r *Registry) SetAccountIfUnchanged(ctx context.Context, listed Route, account string) (bool, error) {
	if listed.IsForward() {
		return false, ErrForwardRow
	}
	if r.remote != nil {
		return false, errRemoteMethod
	}
	res, err := r.sql.ExecContext(ctx, `UPDATE routes SET account = ? WHERE host = ? AND app = ? AND account = ? AND provisioned = ? AND kind <> 'forward'
  AND NOT EXISTS (SELECT 1 FROM import_journal WHERE import_journal.host = routes.host)`,
		account, listed.Host, listed.App, listed.Account, b2iDB(listed.Provisioned))
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return n > 0, err
	}
	return false, noImportAt(ctx, r.sql, listed.Host)
}
