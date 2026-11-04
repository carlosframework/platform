package provision

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// ErrFleetBoxMoved is SetRecordFleetBox's refusal: the record is no longer
// the one the caller decided about. Its region, its box label or its
// creation time differs from the caller's expectation, so the label the
// caller chose is not written.
var ErrFleetBoxMoved = errors.New("provision: the record changed since the fleet box was chosen")

// ErrFleetBoxImportInFlight is SetRecordFleetBox's refusal of a label change
// while the record's seed blocks a move (SeedSource.MoveBlock: an import not
// yet committed, or a --from seed not yet placed), the same test
// SetRecordRegion applies to a region change. The import journal and the
// gated row live on the box that swapped it, so the record keeps its box
// until the import commits; a caller skips the record and retries on a later
// pass. It wraps a *SeedMoveError that says why.
var ErrFleetBoxImportInFlight = errors.New("provision: the record has an import in flight")

// FleetBoxExpect is what a caller read before choosing a box: the record's
// Region and FleetBox as read ("" when unlabelled), and its CreatedAt, which
// tells a record apart from a later one created at the same host.
type FleetBoxExpect struct {
	Region, Label string
	CreatedAt     time.Time
}

// SetRecordFleetBox assigns the instance to the fleet box named label, at
// the time at (stored as RFC 3339 nanoseconds in UTC). The write happens only
// while the current record's Region, FleetBox and CreatedAt equal want; the
// check runs inside each attempt of the update, so a lost race that is
// retried is judged against the record the retry read. Otherwise it returns
// ErrFleetBoxMoved and writes nothing.
//
// A relabel from one non-empty label to a different non-empty label also sets
// FleetBoxMoved, which nothing here ever clears. The first labelling (from
// "") leaves it false.
//
// A label change, the first labelling included, is refused with
// ErrFleetBoxImportInFlight while the record's seed blocks a move, checked
// inside each attempt after the expectation. Writing the label it already
// has is not a change and is not refused, as SetRecordRegion does not refuse
// an unchanged region.
func SetRecordFleetBox(ctx context.Context, s release.Store, acct, app, host string, want FleetBoxExpect, label string, at time.Time) error {
	_, err := updateRecord(ctx, s, acct, app, host, func(rec *Record) error {
		if rec.Region != want.Region || rec.FleetBox != want.Label || !rec.CreatedAt.Equal(want.CreatedAt) {
			return ErrFleetBoxMoved
		}
		// The seed's move block, SetRecordRegion's test, asked of MoveBlock
		// directly: seedMoveRefusal's callers are the cross-region move
		// doors, which also refuse rootfs records (rootfsRefusalCallers),
		// and a relabel inside a fleet moves rootfs records by design.
		if rec.FleetBox != label {
			if rec.ReplicaAssignment != nil && !rec.ReplicaAssignment.Contains(label) {
				return ErrFleetBoxMoved
			}
			if err := replicaAssignmentMoveRefusal(rec); err != nil {
				return err
			}
			if b := rec.Seed.MoveBlock(); b != "" {
				return fmt.Errorf("%w: %w", ErrFleetBoxImportInFlight, &SeedMoveError{Block: b})
			}
		}
		if rec.FleetBox != "" && label != "" && rec.FleetBox != label {
			rec.FleetBoxMoved = true
		}
		rec.FleetBox = label
		rec.FleetBoxAt = at.UTC().Format(time.RFC3339Nano)
		return nil
	})
	return err
}
