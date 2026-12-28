package registry

// DeleteIfUnchanged deletes listed.Host's route only while the stored row
// still has the identity the caller listed it with: its kind, account and
// app (the owner), whether it is the platform's, a canary's and on which
// channel, whether a record provisioned it, its import gate and seed
// column, and its creation time. It reports whether a row was deleted.
// Those are the fields a caller decides by: an Upsert over the row keeps
// its creation time, so that alone doesn't show that it changed.
//
// It is for a pass that decides from a route list read earlier and
// deletes by host. Between the list and the delete, another writer can
// put a different row at the host: an import's rollback restoring the
// original route, owned by someone else, is the case it was written for.
// A plain Delete would remove that row, and the operator grants it
// carries. Here the check and the delete are one statement, so a row that
// changed identity is never removed on the strength of the old one. Nor is
// one the import journal holds, whatever it looks like (#2117): the journal
// restores over the row, or keeps the one it restored, until it lets go.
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
  AND platform = ? AND canary = ? AND channel = ? AND provisioned = ? AND import_gate = ? AND seed_source = ? AND created_at = ?
  AND NOT EXISTS (SELECT 1 FROM import_journal WHERE import_journal.host = routes.host)`,
		listed.Host, listed.Kind, listed.Account, listed.App,
		b2iDB(listed.Platform), b2iDB(listed.Canary), listed.Channel, b2iDB(listed.Provisioned),
		listed.ImportGate, listed.SeedSource, listed.CreatedAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
