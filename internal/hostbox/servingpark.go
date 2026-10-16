package hostbox

import "context"

// RootSessionLaunches reads launch history for retirement decisions. A remote
// agent journal view cannot establish root authority to discard a database.
func (j *LaunchJournal) RootSessionLaunches(ctx context.Context, host, incarnation string, stamp, session uint64, box, enrollment string) ([]LaunchInventory, error) {
	if j == nil || j.remote != nil || j.db == nil {
		return nil, ErrUnsupported
	}
	return j.SessionLaunches(ctx, host, incarnation, stamp, session, box, enrollment)
}
