package host

import (
	"context"

	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// newBoxJudge is the box's lifetime judge (self-serve moves plan 1, Task 6),
// built once per process from the host-claim switch and handed to every
// consumer of instance records on the box: the reconcile pass, the moves
// worker and its offline view, the runs worker, the steering loop,
// retention, the status tick, the seed callback and root's proof and
// restart readers. A claims-off box gets a judge: every record it acts on
// is observed, the record then its host incarnation slot, and every pass
// context carries it (provision.WithLifetimes), so record updates refuse a
// record its slot no longer vouches for and record writes are sequenced. A
// claims-on box gets nil: it reads no slot and behaves exactly as before.
func newBoxJudge(getenv func(string) string) *provision.LifetimeJudge {
	if hostwrite.Enabled(getenv) {
		return nil
	}
	return provision.NewLifetimeJudge()
}

// judgedRecord is provision.GetRecord under j: a record its host incarnation
// slot no longer vouches for, or a tombstone, reads as os.ErrNotExist; a
// lifetime that cannot be judged is an error. A nil j is provision.GetRecord
// exactly.
func judgedRecord(ctx context.Context, s release.Store, j *provision.LifetimeJudge, acct, app, host string) (*provision.Record, error) {
	rec, _, err := provision.ReadRecordJudged(ctx, s, j, acct, app, host)
	return rec, err
}
