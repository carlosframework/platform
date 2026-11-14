package provision

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/registry"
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

// The first label's refusals (fleet record labels spec §5). Each is
// SetRecordFirstFleetBox's answer when the record it read, on any attempt,
// is no longer one a first label may be written to.
var (
	// ErrFleetBoxNotFirst: the record already carries a label. The writer
	// answers the record as read with it, so the caller can name the label
	// that won.
	ErrFleetBoxNotFirst = errors.New("provision: the record is already tied to a box")
	// ErrFleetBoxAssigned: the record has a replica assignment; placement
	// chooses its boxes.
	ErrFleetBoxAssigned = errors.New("provision: the record has a replica assignment")
	// ErrFleetBoxMoveInFlight: the record has a move journal (Move).
	ErrFleetBoxMoveInFlight = errors.New("provision: the record has a move in flight")
	// ErrFleetBoxCoordinated: an unexpired replica coordinator names a box
	// other than the one being written.
	ErrFleetBoxCoordinated = errors.New("provision: another box coordinates the record")
)

// FleetBoxCoordinatedError is SetRecordFirstFleetBox's ErrFleetBoxCoordinated
// with the box the record's live coordinator named when it was refused, so
// the caller can name it (M2 review P2). errors.Is(err,
// ErrFleetBoxCoordinated) holds for it.
type FleetBoxCoordinatedError struct {
	Box string
}

func (e *FleetBoxCoordinatedError) Error() string {
	return ErrFleetBoxCoordinated.Error() + ": " + e.Box
}

func (e *FleetBoxCoordinatedError) Unwrap() error { return ErrFleetBoxCoordinated }

// firstLabelBeforeWrite, when set, runs in SetRecordFirstFleetBox's
// mutation after the record it read passed every check and before the
// write's CAS (tests only: an interleaving seam). Nil in production.
var firstLabelBeforeWrite func(host string)

// SetRecordFirstFleetBox writes the first label of an unlabelled
// fleet-placed record (fleet record labels spec §5, R2): FleetBox is label,
// FleetBoxAt is at (RFC 3339 nanoseconds, UTC) and FleetBoxMoved is true,
// so the named box restores the record's last saved copy and never starts
// it empty. It shares updateRecord, which keeps the protected-field checks,
// and every check below runs inside each attempt, CAS retries included, so
// a retry is judged against the record the retry read. It refuses, writing
// nothing, unless:
//
//   - label is a valid box label;
//   - the record is not retired, and its Region and CreatedAt equal want's,
//     and want.Label is "" (otherwise ErrFleetBoxMoved);
//   - FleetBox is "" (ErrFleetBoxNotFirst, answered with the record read,
//     whose FleetBox names the label that won);
//   - ReplicaAssignment is nil (ErrFleetBoxAssigned);
//   - Move is nil (ErrFleetBoxMoveInFlight);
//   - the seed does not block a move (ErrFleetBoxImportInFlight, wrapping a
//     *SeedMoveError);
//   - no unexpired Coordinator names another box (ErrFleetBoxCoordinated,
//     as a *FleetBoxCoordinatedError naming that box). A coordinator with
//     no expiry counts as unexpired.
//
// It answers the record as written.
func SetRecordFirstFleetBox(ctx context.Context, s release.Store, acct, app, host string, want FleetBoxExpect, label string, at time.Time) (*Record, error) {
	var current *Record
	rec, err := updateRecord(ctx, s, acct, app, host, func(rec *Record) error {
		if !registry.ValidTunnelName(label) {
			return fmt.Errorf("provision: invalid box label %q", label)
		}
		if rec.Retired || want.Label != "" || rec.Region != want.Region || !rec.CreatedAt.Equal(want.CreatedAt) {
			return ErrFleetBoxMoved
		}
		if rec.FleetBox != "" {
			c := *rec
			current = &c
			return ErrFleetBoxNotFirst
		}
		if rec.ReplicaAssignment != nil {
			return ErrFleetBoxAssigned
		}
		if rec.Move != nil {
			return ErrFleetBoxMoveInFlight
		}
		if b := rec.Seed.MoveBlock(); b != "" {
			return fmt.Errorf("%w: %w", ErrFleetBoxImportInFlight, &SeedMoveError{Block: b})
		}
		if c := rec.Coordinator; c != nil && c.Box != label && (c.ExpiresAt.IsZero() || time.Now().Before(c.ExpiresAt)) {
			return &FleetBoxCoordinatedError{Box: c.Box}
		}
		rec.FleetBox = label
		rec.FleetBoxAt = at.UTC().Format(time.RFC3339Nano)
		rec.FleetBoxMoved = true
		if firstLabelBeforeWrite != nil {
			firstLabelBeforeWrite(host)
		}
		return nil
	})
	if errors.Is(err, ErrFleetBoxNotFirst) {
		return current, err
	}
	return rec, err
}
