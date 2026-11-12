package provision

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

type replicaWriteKey struct{}

// SoleFleetBox carries the console registry's sole-active-box decision. It is
// only valid for an unlabelled legacy record; writers recheck that shape on CAS.
type SoleFleetBox struct {
	Fleet string
	Box   string
}

func (p SoleFleetBox) matches(rec *Record, box string) bool {
	return p.Fleet != "" && p.Box != "" && p.Box == box && rec.FleetBox == "" && rec.ReplicaAssignment == nil && rec.Region == "fleet/"+p.Fleet
}

func replicaIdentity(rec *Record, id replicas.Identity) error {
	incarnation, err := Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil || rec.Retired || id.Account != rec.Account || id.App != rec.App || id.Host != rec.Host || id.Incarnation != incarnation {
		return replicas.ErrFenced
	}
	return nil
}

func SetRecordCoordinator(ctx context.Context, s release.Store, id replicas.Identity, change replicas.CoordinatorChange, now time.Time, proof ...SoleFleetBox) (*Record, error) {
	started := time.Now()
	var result *Record
	err := release.WithAppMutation(ctx, s, id.Account, id.App, "provision.SetRecordCoordinator", func(ctx context.Context) error {
		var err error
		ctx = context.WithValue(ctx, replicaWriteKey{}, "coordinator")
		result, err = updateRecord(ctx, s, id.Account, id.App, id.Host, func(rec *Record) error {
			if err := replicaIdentity(rec, id); err != nil {
				return err
			}
			if len(proof) != 0 && (len(proof) != 1 || !proof[0].matches(rec, change.Box)) {
				return replicas.ErrFenced
			}
			if rec.ReplicaAssignment != nil {
				if !(change.Op == "release" && rec.Coordinator != nil && rec.Coordinator.Box == change.Box) && ReplicaCoordinatorBox(rec, now.Add(time.Since(started))) != change.Box {
					if change.Op == "acquire" && rec.ReplicaAssignment.Contains(change.Box) && !rec.ReplicaAssignment.HasUnknownFields() && replicas.ValidateAssignment(*rec.ReplicaAssignment) == nil {
						retryAt := now.Add(time.Since(started)).Add(replicas.CoordinatorRenewAfter)
						if c := rec.Coordinator; c != nil && now.Add(time.Since(started)).Before(c.ExpiresAt) {
							retryAt = c.ExpiresAt
						}
						return &replicas.CoordinatorHeldError{RetryAt: retryAt}
					}
					return replicas.ErrFenced
				}
			} else if (strings.HasPrefix(rec.Region, "fleet/") && rec.FleetBox == "" && len(proof) == 0) || (rec.FleetBox != "" && rec.FleetBox != change.Box) {
				return replicas.ErrFenced
			}
			next, err := replicas.ChangeCoordinator(rec.Coordinator, change, now.Add(time.Since(started)))
			if err != nil {
				return err
			}
			rec.Coordinator = &next
			return nil
		})
		return err
	})
	return result, err
}

func replicaFieldsFixed(ctx context.Context, before, body []byte) error {
	nextFields, _, err := RecordSequence(body)
	if err != nil {
		return err
	}
	if isTombstoneOf(before, nextFields) {
		return nil
	}
	var old, next struct {
		ReplicaAssignment *replicas.Assignment  `json:"replica_assignment"`
		Coordinator       *replicas.Coordinator `json:"coordinator"`
		ReplicaDeploy     *replicas.Deploy      `json:"replica_deploy"`
	}
	if json.Unmarshal(before, &old) != nil || json.Unmarshal(body, &next) != nil {
		return ErrRecordSequence
	}
	field, _ := ctx.Value(replicaWriteKey{}).(string)
	// replica_retired is RecordReplicaRetired: it removes a retiring box and
	// may resolve that box's halted permit in the same write.
	if field != "replica_assignment" && field != "replica_retired" && !reflect.DeepEqual(old.ReplicaAssignment, next.ReplicaAssignment) {
		return replicas.ErrFenced
	}
	if field != "coordinator" && !reflect.DeepEqual(old.Coordinator, next.Coordinator) {
		return replicas.ErrFenced
	}
	if field != "replica_deploy" && field != "replica_retired" && !reflect.DeepEqual(old.ReplicaDeploy, next.ReplicaDeploy) {
		return replicas.ErrFenced
	}
	return nil
}
