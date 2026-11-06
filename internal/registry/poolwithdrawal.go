package registry

import (
	"context"
	"database/sql"
	"errors"
)

func (rt Route) PoolWithdrawalSupported() bool {
	if !rt.Provisioned || rt.Platform || rt.Canary || rt.IsDemo() || rt.ClaimOwnership != (ClaimOwnership{}) || rt.IsForward() || rt.Stateless || rt.Replica || rt.ReplicaRevision != 0 || rt.ReplicaIncarnation != "" || rt.FleetBoxes != "" || rt.Copies != 0 || rt.HoldOp != "" || rt.ImportGate != "" || rt.SeedSource != "" || rt.Tunnel != "" || rt.Unit != "" || rt.Backing != "" || rt.Account == "" || rt.App == "" || rt.Status != "ready" {
		return false
	}
	return rt.Kind == "static" || ((rt.Kind == "instance" || rt.IsSidecar()) && rt.Hibernate)
}

func (r *Registry) DeleteWithdrawnRoute(ctx context.Context, expected Route) (bool, error) {
	if r.remote != nil {
		return false, errRemoteMethod
	}
	if !expected.PoolWithdrawalSupported() {
		return false, nil
	}
	tx, err := r.sql.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	current, err := scanRoute(tx.QueryRowContext(ctx, `SELECT `+routeCols+` FROM routes WHERE host=?`, expected.Host).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	expected.WakeIncarnation = ""
	if current != expected || current.NextDue != 0 {
		return false, nil
	}
	var protected bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM timers WHERE host=?) OR EXISTS(SELECT 1 FROM import_journal WHERE host=?)`, expected.Host, expected.Host).Scan(&protected)
	if err != nil || protected {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM routes WHERE host=? AND kind <> 'forward'`, expected.Host); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
