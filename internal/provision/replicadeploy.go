package provision

import (
	"context"
	"math"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// SetRecordReplicaRelease persists one-copy release evidence through the judged
// record CAS. Every retry checks the lifetime, current term and pinned build.
func SetRecordReplicaRelease(ctx context.Context, s release.Store, id replicas.Identity, expectedRevision uint64, next replicas.Deploy, proof ...SoleFleetBox) (*Record, error) {
	var result *Record
	err := release.WithAppMutation(ctx, s, id.Account, id.App, "provision.SetRecordReplicaRelease", func(ctx context.Context) error {
		ctx = context.WithValue(ctx, replicaWriteKey{}, "replica_deploy")
		var err error
		result, err = updateRecord(ctx, s, id.Account, id.App, id.Host, func(rec *Record) error {
			if err := replicaIdentity(rec, id); err != nil {
				return err
			}
			if next.Incarnation != id.Incarnation || next.ID == "" || next.Term == "" || next.Target.Version == "" || next.Target.Digest == "" || len(next.Order) != 0 || len(next.Completed) != 0 || next.ActiveBox != "" {
				return replicas.ErrInvalid
			}
			if len(proof) != 0 && (len(proof) != 1 || rec.Coordinator == nil || !proof[0].matches(rec, rec.Coordinator.Box)) {
				return replicas.ErrFenced
			}
			old := rec.ReplicaDeploy
			// A committed success is evidence even when its reply was lost. Do not
			// advance either revision or record sequence on this exact replay.
			if old != nil && old.Phase == "released" && next.Phase == "released" && old.ID == next.ID && old.Incarnation == next.Incarnation && old.Term == next.Term && old.Target == next.Target && old.Previous == next.Previous {
				return errRecordUnchanged
			}
			c := rec.Coordinator
			if c == nil || c.Term != next.Term || !time.Now().Before(c.ExpiresAt) || (rec.ReplicaAssignment != nil && ReplicaCoordinatorBox(rec, time.Now()) != c.Box) || (rec.ReplicaAssignment == nil && ((rec.FleetBox != "" && rec.FleetBox != c.Box) || (rec.FleetBox == "" && len(rec.Region) >= 6 && rec.Region[:6] == "fleet/" && len(proof) == 0))) {
				return replicas.ErrFenced
			}
			revision := uint64(0)
			if old != nil {
				revision = old.Revision
			}
			// An identical begin can be replayed after a lost reply, including
			// with the pre-commit revision carried by that attempt.
			if old != nil && old.Phase == "pending" && next.Phase == "pending" && old.ID == next.ID && old.Term == next.Term && old.Incarnation == next.Incarnation && old.Target == next.Target && old.Previous == next.Previous {
				return errRecordUnchanged
			}
			if revision != expectedRevision || revision == math.MaxUint64 {
				return replicas.ErrFenced
			}
			if old == nil || old.ID != next.ID {
				if next.Phase != "pending" || (old != nil && old.Phase != "released" && old.Phase != "failed" && old.Phase != "unknown" && !(old.Phase == "pending" && old.Term != next.Term)) {
					return replicas.ErrInvalid
				}
			} else {
				if old.Incarnation != next.Incarnation || old.Target != next.Target || old.Previous != next.Previous {
					return replicas.ErrFenced
				}
				// Pending precedes command admission: a successor may retake it.
				// Releasing may only be closed as unknown by a successor.
				retake := old.Phase == "pending" && old.Term != next.Term && next.Phase == "pending"
				if old.Term != next.Term && !retake && !(old.Phase == "releasing" && next.Phase == "unknown") {
					return replicas.ErrFenced
				}
				legal := retake || old.Phase == "pending" && (next.Phase == "releasing" || next.Phase == "released" || next.Phase == "failed") || old.Phase == "releasing" && (next.Phase == "released" || next.Phase == "failed" || next.Phase == "unknown")
				if !legal {
					return replicas.ErrInvalid
				}
			}
			next.Revision = revision + 1
			rec.ReplicaDeploy = &next
			return nil
		})
		return err
	})
	return result, err
}
