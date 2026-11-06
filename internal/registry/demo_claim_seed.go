package registry

// CompareSeedGate changes a fresh seed's gate and source together, only
// while the complete seed, owner and lifetime identity still matches.
func (r *Registry) CompareSeedGate(listed Route, source, gate string) error {
	if r.remote != nil {
		return errRemoteMethod
	}
	result, err := r.sql.Exec(`UPDATE routes SET seed_source=?, import_gate=? WHERE host=? AND kind='instance' AND kind <> 'forward' AND provisioned=1 AND account=? AND app=? AND incarnation=? AND serving_seq=? AND seed_source=? AND import_gate=? AND created_at=?`,
		source, gate, listed.Host, listed.Account, listed.App, listed.Incarnation, listed.ServingSeq, listed.SeedSource, listed.ImportGate, listed.CreatedAt)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrHostHeld
	}
	return nil
}

// CreateSeedRoute never takes over a row that appeared after provisioning
// listed the registry. The gate and seed are columns of the same insert.
func (r *Registry) CreateSeedRoute(next Route) error {
	if r.remote != nil {
		return errRemoteMethod
	}
	if next.Kind != "instance" || !next.Provisioned || next.SeedSource == "" {
		return ErrHostHeld
	}
	return r.upsert(next, " AND 0")
}

// DeleteSeedRoute binds deletion to the stopped seed's lifetime as well as
// its owner and seed column. A successor at the same hostname is untouched.
func (r *Registry) DeleteSeedRoute(listed Route) (bool, error) {
	if r.remote != nil {
		return false, errRemoteMethod
	}
	result, err := r.sql.Exec(`DELETE FROM routes WHERE host=? AND kind='instance' AND kind <> 'forward' AND provisioned=1 AND account=? AND app=? AND incarnation=? AND serving_seq=? AND seed_source=? AND import_gate=? AND created_at=?`,
		listed.Host, listed.Account, listed.App, listed.Incarnation, listed.ServingSeq, listed.SeedSource, listed.ImportGate, listed.CreatedAt)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
